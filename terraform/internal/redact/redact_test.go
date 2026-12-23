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
		"key AKIAIOSFODNN7EXAMPLE and ASIAABCDEFGHIJKLMNOP",
		"token ghp_abcdefghijklmnopqrstuvwxyz0123456789",
		"Authorization: Bearer abc.def.ghi-123456",
		`{"password": "hunter2", "api_key":"k-123"}`,
		"postgres://admin:s3cret@db.internal:5432/app",
		"jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjMifQ.SflKxwRJSMeKKF2QT4fwpM",
		"-----BEGIN RSA PRIVATE KEY-----\nMIIEow\n-----END RSA PRIVATE KEY-----",
	}, "\n")
	out := String(in)
	for _, leak := range []string{home, "AKIAIOSFODNN7EXAMPLE", "ASIAABCDEFGHIJKLMNOP", "ghp_abc", "abc.def.ghi", "hunter2", "k-123", "s3cret", "eyJzdWIi", "MIIEow"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q survived:\n%s", leak, out)
		}
	}
	if got := String("token=ghp_abcdefghijklmnopqrstuvwxyz0123456789"); got != "token=[github token]" {
		t.Errorf("double redaction: %q", got)
	}
	for _, kept := range []string{filepath.Join("~", "projects", "acme"), "db.internal:5432/app", "[aws key id]", "[private key]"} {
		if !strings.Contains(out, kept) {
			t.Errorf("%q missing:\n%s", kept, out)
		}
	}
}

func TestSecretsKeepsPaths(t *testing.T) {
	home, _ := os.UserHomeDir()
	in := filepath.Join(home, "projects") + " token=abc123456"
	if got := Secrets(in); got != filepath.Join(home, "projects")+" token=[redacted]" {
		t.Fatalf("Secrets = %q", got)
	}
}

func TestSecretsKeyNames(t *testing.T) {
	for _, in := range []string{
		"DB_PASSWORD=hunter2",
		"export AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMIK7MDENGbPxRfiCYEXAMPLEKEY",
		`const dbPassword = "hunter2"`,
		`apiKey: 'hunter2'`,
		"GITHUB_TOKEN: hunter2",
		`password := "hunter2"`,
		`client_secret = "hunter2"`,
		"mySessionToken=`hunter2`",
		`"password": "my hunter2 phrase"`,
	} {
		if out := Secrets(in); strings.Contains(out, "hunter2") || strings.Contains(out, "wJalrXUtnFEMI") {
			t.Errorf("Secrets(%q) = %q", in, out)
		}
	}
}

func TestSecretsKeepsOrdinaryCode(t *testing.T) {
	for _, in := range []string{
		"token: string",
		"password: str",
		"apiKey: process.env.API_KEY,",
		`password = os.Getenv("PW")`,
		`secret := cfg.Secret()`,
		`if token == "" {`,
		"tokens := strings.Fields(line)",
		"const onToken = (t) => t",
		`password: ""`,
		"API_KEY=${API_KEY}",
	} {
		if out := Secrets(in); out != in {
			t.Errorf("Secrets(%q) = %q, want it unchanged", in, out)
		}
	}
}

func TestSecretsUnterminatedPrivateKey(t *testing.T) {
	head := "x := 1\n-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA\nabcdef"
	if out := Secrets(head); strings.Contains(out, "MIIEow") || strings.Contains(out, "abcdef") || !strings.HasPrefix(out, "x := 1\n") {
		t.Errorf("unterminated key: %q", out)
	}
	tail := "MIIEowIBAAKCAQEA\nabcdef\n-----END RSA PRIVATE KEY-----\nnext := 2"
	if out := Secrets(tail); strings.Contains(out, "MIIEow") || strings.Contains(out, "abcdef") || !strings.HasSuffix(out, "next := 2") {
		t.Errorf("key whose BEGIN is cut off: %q", out)
	}
}

func TestSecretsCutAndSQL(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"dsn postgres://app:hunter2…", "dsn postgres://[credentials]…"},
		{"postgres://app:hun…", "postgres://[credentials]…"},
		{"postgres://app:hunter2@db:5432/app", "postgres://[credentials]@db:5432/app"},
		{"http://localhost:8080/x", "http://localhost:8080/x"},
		{`password = "hunter2-very-long…`, `password = "[redacted]"`},
		{"dbPassword = \"hunter2\nnext", "dbPassword = \"[redacted]\"\nnext"},
		{`apiKey = 'abc123…`, `apiKey = '[redacted]'`},
		{"CREATE USER app WITH PASSWORD 'hunter2';", "CREATE USER app WITH PASSWORD '[redacted]';"},
		{"ALTER ROLE app ENCRYPTED PASSWORD 'it''s secret' VALID UNTIL 'x'", "ALTER ROLE app ENCRYPTED PASSWORD '[redacted]' VALID UNTIL 'x'"},
		{"create user 'a'@'%' identified by 'hunter2'", "create user 'a'@'%' identified by '[redacted]'"},
		{`ALTER USER a IDENTIFIED WITH mysql_native_password BY "hunter2"`, `ALTER USER a IDENTIFIED WITH mysql_native_password BY "[redacted]"`},
		{"CREATE ROLE r PASSWORD 'hunter2…", "CREATE ROLE r PASSWORD '[redacted]'"},
		{"SELECT * FROM users ORDER BY 'name'", "SELECT * FROM users ORDER BY 'name'"},
	} {
		got := Secrets(tc.in)
		if got != tc.want {
			t.Errorf("Secrets(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if again := Secrets(got); again != got {
			t.Errorf("Secrets not idempotent for %q: %q", got, again)
		}
	}
}

// A Google API key (AIza and 35 more characters) is found by its shape, in
// text and in a URL; a shorter one, or one inside a longer identifier, is
// not a key.
func TestSecretsGoogleAPIKey(t *testing.T) {
	key := "AIzaSyA0123456789abcdefghijklmnopqrstu-" // 39 characters, ends in "-"
	for _, tc := range []struct{ in, want string }{
		{"key " + key + " expired", "key [google api key] expired"},
		{"https://maps.test/api?key=" + key + "&page=2", "https://maps.test/api?key=[google api key]&page=2"},
		{"GET /x?q=" + key, "GET /x?q=[google api key]"},
		{"cut " + key[:30] + "…", "cut " + key[:30] + "…"},
		{"AIzaShort", "AIzaShort"},
		{"xAIza" + key[4:], "xAIza" + key[4:]},
		{key + "abc", key + "abc"},
	} {
		if got := Secrets(tc.in); got != tc.want {
			t.Errorf("Secrets(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
