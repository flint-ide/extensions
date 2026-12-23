package redact

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestString(t *testing.T) {
	home, _ := os.UserHomeDir()
	in := strings.Join([]string{
		"open " + filepath.Join(home, "projects", "acme") + " failed",
		"key AKIAIOSFODNN7EXAMPLE and token ghp_abcdefghijklmnopqrstuvwxyz0123456789",
		"Authorization: Bearer abc.def.ghi-123456",
		`{"password": "hunter2", "api_key":"k-123"}`,
		"DB_PASSWORD=hunter3, clientSecret: 'hunter4'",
		"https://bot:s3cret@git.internal/acme/deploy.git",
		"-----BEGIN RSA PRIVATE KEY-----\nMIIEow\n-----END RSA PRIVATE KEY-----",
		"cut https://bot:s3cr…",
	}, "\n")
	out := String(in)
	for _, leak := range []string{home, "AKIAIOSFODNN7EXAMPLE", "ghp_abc", "abc.def.ghi", "hunter", "k-123", "s3cr", "MIIEow"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q survived:\n%s", leak, out)
		}
	}
	for _, kept := range []string{"~/projects/acme", "git.internal/acme/deploy.git", "[aws key id]", "[private key]"} {
		if !strings.Contains(out, kept) {
			t.Errorf("%q missing:\n%s", kept, out)
		}
	}
	for _, code := range []string{"token: string", "password: ${DB_PASSWORD}", "secretName: {{ .Values.name }}"} {
		if got := String(code); got != code {
			t.Errorf("%q became %q", code, got)
		}
	}
}
