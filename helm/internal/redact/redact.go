// Package redact takes credentials and the home directory out of text that goes
// to AI agents. It is Flint's internal/redact, without what only Flint uses.
package redact

import (
	"os"
	"regexp"
	"strings"
)

// secretPatterns match credentials by their shape; each is replaced by its
// label. Private keys come first: a BEGIN/END pair, then a key cut off by the
// end of the text, then one whose BEGIN line was cut off at the start. Text
// handed to an agent is often cut to a bound (with "…") before it gets here,
// so a URL's credentials cut off before the "@" are matched too.
var secretPatterns = []struct {
	re    *regexp.Regexp
	label string
}{
	{regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`), "[private key]"},
	{regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*$`), "[private key]"},
	{regexp.MustCompile(`\A[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`), "[private key]"},
	{regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), "[aws key id]"},
	{regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b|\bgithub_pat_[A-Za-z0-9_]{20,}\b`), "[github token]"},
	{regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}\b`), "[slack token]"},
	{regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}\b`), "[api key]"},
	// A Google API key: fixed prefix and length. It may end in "-", so the
	// end is checked by the next character (kept), not by \b.
	{regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}([^0-9A-Za-z_-]|$)`), "[google api key]$1"},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`), "[jwt]"},
	{regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`), "$1 [redacted]"},
	{regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^\s/:@]+:[^\s/@]+@`), "$1[credentials]@"},
	{regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^\s/:@…]+:[^\s/@…]*…`), "$1[credentials]…"},
	// SQL: CREATE/ALTER USER|ROLE … [ENCRYPTED] PASSWORD '…', MySQL's IDENTIFIED [WITH plugin] BY '…'.
	{regexp.MustCompile(`(?im)\b(password|identified(?:\s+with\s+\w+)?\s+by)(\s+)'(?:[^'\n]|'')*(?:'|…|$)`), "$1$2'[redacted]'"},
	{regexp.MustCompile(`(?im)\b(password|identified(?:\s+with\s+\w+)?\s+by)(\s+)"[^"\n]*(?:"|…|$)`), `$1$2"[redacted]"`},
}

// keyValue matches an assignment to a name that says it holds a secret:
// DB_PASSWORD=…, dbPassword = "…", "api_key": "…", token: …. The name may
// carry any identifier prefix or suffix (AWS_SECRET_ACCESS_KEY, clientSecret).
// Groups: 1 line start (export), 2 name, 3 separator, then the value: 4 "…",
// 5 '…', 6 `…`, 7 unquoted. A quoted value whose closing quote was cut off
// (it ends the line, or at the "…" of a cut) counts as quoted.
var keyValue = regexp.MustCompile(`(?im)(^[ \t]*(?:export[ \t]+)?)?\b([a-z0-9_.-]*(?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|authorization|credentials?)[a-z0-9_]*)` +
	`(["']?[ \t]*(?::=|[:=])[ \t]*)` +
	`(?:"([^"\n]*)(?:"|$)|'([^'\n]*)(?:'|$)|` + "`([^`\\n]*)(?:`|$)" + `|([^\s"'` + "`" + `,;\[][^\s"'` + "`" + `,;]*))`)

// codeValue: an unquoted value that is code, not a secret — a call, a member
// access (process.env.X, cfg.Secret), a variable reference, an operator.
var codeValue = regexp.MustCompile(`^(?:[=>(){}\[&*!<|$#@]|[A-Za-z_$][\w$]*(?:\.[A-Za-z_$][\w$]*)+|.*\()`)

// typeNames are unquoted values that name a type or a constant (token: string).
var typeNames = map[string]bool{
	"string": true, "str": true, "bool": true, "boolean": true, "int": true, "number": true, "any": true,
	"bytes": true, "byte": true, "none": true, "null": true, "nil": true, "undefined": true, "true": true,
	"false": true, "new": true, "const": true, "let": true, "var": true, "func": true, "function": true,
	"lambda": true, "await": true, "optional": true, "[]byte": true,
}

// labels are what an earlier pattern left behind ("[github token]").
var labelValue = regexp.MustCompile(`^\[[a-z ]+\]$`)

// String removes credentials and replaces the home directory with ~ (user
// names and project paths are personal).
func String(s string) string {
	s = Secrets(s)
	if home, err := os.UserHomeDir(); err == nil && len(home) > 1 {
		s = strings.ReplaceAll(s, home, "~")
	}
	return s
}

// Secrets removes credentials only (paths stay usable, e.g. in saved sessions).
// It errs on the side of redacting: an unquoted value of a secret-named key is
// redacted unless it is plainly code.
func Secrets(s string) string {
	for _, p := range secretPatterns {
		s = p.re.ReplaceAllString(s, p.label)
	}
	return keyValue.ReplaceAllStringFunc(s, func(m string) string {
		kv := parseKeyValue(m, keyValue.FindStringSubmatchIndex(m))
		if !secretValue(kv.value, kv.quote) {
			return m
		}
		return kv.lead + kv.name + kv.sep + kv.quote + "[redacted]" + kv.quote
	})
}

// keyValueMatch is one keyValue match taken apart.
type keyValueMatch struct {
	lead, name, sep, value, quote string
}

func parseKeyValue(s string, idx []int) keyValueMatch {
	group := func(i int) string {
		if idx[2*i] < 0 {
			return ""
		}
		return s[idx[2*i]:idx[2*i+1]]
	}
	kv := keyValueMatch{lead: group(1), name: group(2), sep: group(3)}
	for i, q := range []string{`"`, `'`, "`"} {
		if idx[2*(4+i)] >= 0 {
			kv.value, kv.quote = group(4+i), q
			return kv
		}
	}
	kv.value = group(7)
	return kv
}

func secretValue(value, quote string) bool {
	switch {
	case value == "" || labelValue.MatchString(value):
		return false
	case quote != "":
		return !strings.HasPrefix(value, "${") && !strings.HasPrefix(value, "{{")
	case strings.HasPrefix(value, "${") || codeValue.MatchString(value):
		return false
	}
	return !typeNames[strings.ToLower(value)]
}
