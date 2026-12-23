package main

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/flint-ide/extensions/redis/internal/redis"
)

// The agent tool: what kinds of keys a database holds. It never reads a
// value, and it names patterns instead of keys, because a key is often made
// of data: a user's id or email, a session token.

const (
	maxSample   = 2000
	maxPatterns = 100
	// maxNames different texts at one place of a pattern are names; more are data.
	maxNames = 20
)

var (
	number09 = regexp.MustCompile(`[0-9]+`)
	// opaque: an address, or a long run that has the look of an id or a token.
	opaque = regexp.MustCompile(`@|[^\x21-\x7e]|^[0-9A-Fa-f-]{16,}$|^.{33,}$`)
)

// shape is a key with the parts that look like data replaced by *.
func shape(key, separator string) []string {
	parts := []string{key}
	if separator != "" {
		parts = strings.Split(key, separator)
	}
	for i, p := range parts {
		switch {
		case opaque.MatchString(p), len(p) >= 12 && number09.MatchString(p):
			parts[i] = "*"
		default:
			parts[i] = number09.ReplaceAllString(p, "*")
		}
	}
	return parts
}

// shapes turns keys into patterns: a place where more than maxNames
// different texts follow the same beginning is data as well.
func shapes(keys []string, separator string) []string {
	split := make([][]string, len(keys))
	longest := 0
	for i, k := range keys {
		split[i] = shape(k, separator)
		longest = max(longest, len(split[i]))
	}
	for at := range longest {
		seen := map[string]map[string]bool{}
		before := func(p []string) string { return strings.Join(p[:at], "\x00") }
		for _, p := range split {
			if at < len(p) {
				if seen[before(p)] == nil {
					seen[before(p)] = map[string]bool{}
				}
				seen[before(p)][p[at]] = true
			}
		}
		for _, p := range split {
			if at < len(p) && len(seen[before(p)]) > maxNames {
				p[at] = "*"
			}
		}
	}
	out := make([]string, len(keys))
	for i, p := range split {
		out[i] = strings.Join(p, separator)
	}
	return out
}

// keyspace answers the agent tool.
func (e *ext) keyspace(ctx context.Context, name, pattern string) (string, error) {
	c, err := e.named(name)
	if err != nil {
		return "", err
	}
	separator := e.config().Separator
	var l *listing
	var fs []facts
	err = e.with(ctx, c, func(_ *live, rc *redis.Client) (err error) {
		l = &listing{}
		if err = l.scan(ctx, rc, pattern, separator, maxSample); err != nil {
			return err
		}
		l.keys = l.keys[:min(len(l.keys), maxSample)]
		fs, err = keyFacts(ctx, rc, l.keys)
		return err
	})
	if err != nil {
		return "", err
	}
	type line struct {
		pattern, kind  string
		keys, expiring int
		size           int64
	}
	byID := map[string]*line{}
	var lines []*line
	for i, s := range shapes(l.keys, separator) {
		id := fs[i].kind + " " + s
		if byID[id] == nil {
			byID[id] = &line{pattern: s, kind: fs[i].kind}
			lines = append(lines, byID[id])
		}
		n := byID[id]
		n.keys++
		n.size += max(fs[i].size, 0)
		if fs[i].ttl >= 0 {
			n.expiring++
		}
	}
	slices.SortStableFunc(lines, func(a, b *line) int { return cmp.Or(cmp.Compare(b.keys, a.keys), cmp.Compare(a.pattern, b.pattern)) })
	var b strings.Builder
	fmt.Fprintf(&b, "Redis connection %q, database %d: %s in all, %s looked at.\n", c.Name, c.DB, plural(l.total, "key"), number(int64(len(l.keys))))
	b.WriteString("Parts of key names that vary or look like data are shown as *; values are not read.\n\n")
	b.WriteString("pattern | type | keys looked at | average size | with an expiry\n")
	for _, n := range lines[:min(len(lines), maxPatterns)] {
		avg := facts{kind: n.kind, size: n.size / int64(n.keys), ttl: -1}.describe()
		_, size, _ := strings.Cut(avg, " · ")
		fmt.Fprintf(&b, "%s | %s | %d | %s | %d\n", text(n.pattern, 200), text(n.kind, 40), n.keys, cmp.Or(size, "-"), n.expiring)
	}
	if left := len(lines) - maxPatterns; left > 0 {
		fmt.Fprintf(&b, "… and %d more patterns\n", left)
	}
	return b.String(), nil
}

// named finds the connection an agent asked for; the only one needs no name.
func (e *ext) named(name string) (connection, error) {
	all, err := e.store.load()
	if err != nil {
		return connection{}, err
	}
	var names []string
	for _, c := range all {
		if c.Name == name || name == "" && len(all) == 1 {
			return c, nil
		}
		names = append(names, fmt.Sprintf("%q", c.Name))
	}
	if len(all) == 0 {
		return connection{}, fmt.Errorf("the user has added no Redis connection in Flint")
	}
	return connection{}, fmt.Errorf("say which connection: %s", strings.Join(names, ", "))
}
