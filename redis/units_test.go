package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestShow(t *testing.T) {
	for _, tt := range []struct {
		in    string
		size  int64
		limit int
		want  string
	}{
		{"zażółć 🙂", 0, 20, "zażółć 🙂"},
		{"a\nb\t\x00\x7f", 0, 50, `a\nb\t\x00\x7f`},
		{"\xff\xfe", 0, 50, `\xff\xfe`},
		{"user\u202egnp.exe\u200b", 0, 50, `user\u202egnp.exe\u200b`},
		{"abcdef", 0, 4, "abc…"},
		{"abcd", 0, 4, "abcd"},
		{"ab\n\n", 0, 5, `ab\n…`},
		{"ab", 10, 20, "ab…"},
		{"ab\xc5", 10, 20, "ab…"}, // cut inside "ż"
	} {
		if got := show([]byte(tt.in), max(tt.size, int64(len(tt.in))), tt.limit); got != tt.want {
			t.Errorf("show(%q, %d) = %q, want %q", tt.in, tt.limit, got, tt.want)
		}
	}
}

func TestStringTable(t *testing.T) {
	last := func(tb *table) string { return fmt.Sprint(tb.Rows[len(tb.Rows)-1].Cells) }
	long := stringTable([]byte(strings.Repeat("line\n", maxLines+10)), 0)
	if len(long.Rows) != maxLines+1 || !strings.Contains(last(long), "more not shown") {
		t.Errorf("%d rows, %s", len(long.Rows), last(long))
	}
	cut := stringTable([]byte("{\"a\":1"), 5000) // the beginning of a long value
	if len(cut.Rows) != 2 || !strings.Contains(last(cut), "4.9 KB more not shown") {
		t.Errorf("%+v", cut.Rows)
	}
	half := stringTable([]byte("za\xc5"), 5000)
	if half.Columns[0].ID != "line" {
		t.Error("text cut inside a character is shown as bytes")
	}
	bin := stringTable(make([]byte, 60000), 60000)
	if len(bin.Rows) != maxHexBytes/16+1 {
		t.Errorf("%d rows of bytes", len(bin.Rows))
	}
	if empty := stringTable(nil, 0); len(empty.Rows) != 1 {
		t.Errorf("an empty string: %+v", empty.Rows)
	}
}

func TestTree(t *testing.T) {
	outline := func(n *node) string {
		var walk func(n *node, in string) string
		walk = func(n *node, in string) (s string) {
			for _, c := range n.children {
				s += fmt.Sprintf("%s%s %d\n", in, c.label, c.keys)
				s += walk(c, in+" ")
			}
			return s
		}
		return walk(n, "")
	}
	got := outline(tree([]string{"app:cache:b", "app:cache:a:10", "app:cache:a:2", "solo:key", "x", "x:1", "x:2", ":", "::"}, ":"))
	want := " 2\n : 1\n :: 1\napp:cache 3\n a 2\n  2 1\n  10 1\n b 1\nx 2\n 1 1\n 2 1\nsolo:key 1\nx 1\n"
	if got != strings.ReplaceAll(want, " : 1\n :: 1\n", "  1\n : 1\n") {
		t.Errorf("tree:\n%s", got)
	}
	if flat := tree([]string{"a:1", "a:2"}, ""); len(flat.children) != 2 {
		t.Errorf("without a separator: %s", outline(flat))
	}
	deep := strings.Repeat("a:", 5000)
	if n := tree([]string{deep + "1", deep + "2"}, ":"); n.keys != 2 {
		t.Error("a very deep key")
	}
}

func TestNatural(t *testing.T) {
	in := []string{"b", "a10", "a2", "a02", "a", "a2b", "10", "9"}
	slices.SortFunc(in, natural)
	if want := []string{"9", "10", "a", "a2", "a2b", "a02", "a10", "b"}; !slices.Equal(in, want) {
		t.Errorf("order = %q", in)
	}
}

// What an agent sees of key names: patterns, never what a key is about.
func TestShapes(t *testing.T) {
	keys := []string{
		"user:42:profile", "session:f3a9c1d27be84410", "mail:ann@example.com", "cache:v2:page",
		"token:eyJhbGciOiJIUzI1NiJ9abc", "id:550e8400-e29b-41d4-a716-446655440000", "żółć:x", "config:flags",
	}
	want := []string{"user:*:profile", "session:*", "mail:*", "cache:v*:page", "token:*", "id:*", "*:x", "config:flags"}
	for i := range maxNames + 1 { // many names in one place are data
		name := strings.Repeat(string(rune('a'+i)), 5)
		keys, want = append(keys, "member:"+name+":cart"), append(want, "member:*:cart")
	}
	if got := shapes(keys, ":"); !slices.Equal(got, want) {
		t.Errorf("shapes = %q\nwant %q", got, want)
	}
}

func TestTexts(t *testing.T) {
	for d, want := range map[time.Duration]string{
		200 * time.Millisecond: "less than 1 s", 59 * time.Second: "59 s", time.Hour: "1 h", 3*time.Minute + 20*time.Second: "3 min 20 s", 50 * time.Hour: "2 d 2 h",
	} {
		if got := span(d); got != want {
			t.Errorf("span(%s) = %q, want %q", d, got, want)
		}
	}
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 1234567: "1,234,567", -1000: "-1,000"} {
		if got := number(n); got != want {
			t.Errorf("number(%d) = %q", n, got)
		}
	}
	for n, want := range map[int64]string{1: "1 byte", 1023: "1023 bytes", 1536: "1.5 KB", 5 << 20: "5.0 MB", 3 << 30: "3.0 GB"} {
		if got := bytesText(n); got != want {
			t.Errorf("bytesText(%d) = %q", n, got)
		}
	}
}

// A hand-edited file can't bring in a connection the form would refuse.
func TestStore(t *testing.T) {
	s := store{filepath.Join(t.TempDir(), "connections.json")}
	if all, err := s.load(); err != nil || len(all) != 0 {
		t.Errorf("without a file: %v, %v", all, err)
	}
	if err := os.WriteFile(s.path, []byte(`[{"id":"a","name":"A","host":"h","port":1},{"id":"../b","name":"B","host":"h","port":1},{"id":"c","name":"C","host":"-x","port":1}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if all, err := s.load(); err != nil || len(all) != 1 || all[0].ID != "a" {
		t.Errorf("all = %v, %v", all, err)
	}
	if err := os.WriteFile(s.path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.load(); err == nil {
		t.Error("a broken file: no error")
	}
}

func TestInTheClear(t *testing.T) {
	for _, tt := range []struct {
		c    connection
		want bool
	}{
		{connection{Host: "redis.example.com", HasPassword: true}, true},
		{connection{Host: "redis.example.com", HasPassword: true, TLS: true}, false},
		{connection{Host: "redis.example.com"}, false},
		{connection{Host: "localhost", HasPassword: true}, false},
		{connection{Host: "::1", HasPassword: true}, false},
		{connection{Host: "10.0.0.1", HasPassword: true}, true},
	} {
		if got := tt.c.inTheClear(); got != tt.want {
			t.Errorf("%+v: %v", tt.c, got)
		}
	}
}
