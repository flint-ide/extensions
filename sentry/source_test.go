package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFind(t *testing.T) {
	root := workspace(t, "src/app/main.ts", "src/util/index.ts", "src/cart/index.ts", "manage.py", "shop/views.py", "admin/views.py",
		"core/src/main/java/com/acme/Cart.java", "other/src/main/java/org/x/Cart.java", "cmd/web/main.go", "cmd/job/main.go", "lib/shop/tax.py", "shop/tax.py",
		"node_modules/pkg/lib/only.js", ".cache/hidden.py", "Pages/Home.cs")
	outside := workspace(t, "secret/outside.py")
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret/outside.py"), filepath.Join(root, "outside.py")); err != nil {
		t.Fatal(err)
	}
	x := newIndex([]string{root}, time.Now)
	for _, tt := range []struct {
		name string
		f    frame
		want string // "" for none
	}{
		{"webpack", frame{Filename: "./src/app/main.ts", AbsPath: "webpack:///./src/app/main.ts?a1b2"}, "src/app/main.ts"},
		{"webpack with a name", frame{AbsPath: "webpack://shop/src/cart/index.ts"}, "src/cart/index.ts"},
		{"app", frame{Filename: "app:///src/util/index.ts"}, "src/util/index.ts"},
		{"same name twice", frame{Filename: "index.ts"}, ""},
		{"deployed elsewhere", frame{Filename: "shop/views.py", AbsPath: "/srv/releases/42/shop/views.py"}, "shop/views.py"},
		{"at the top", frame{Filename: "manage.py", AbsPath: "/srv/app/manage.py"}, "manage.py"},
		{"the top one of two", frame{AbsPath: "/srv/app/shop/tax.py"}, "shop/tax.py"},
		{"the deeper one of two", frame{AbsPath: "/srv/app/lib/shop/tax.py"}, "lib/shop/tax.py"},
		{"go", frame{Filename: "main.go", AbsPath: "/build/cmd/job/main.go", Module: "main"}, "cmd/job/main.go"},
		{"java", frame{Filename: "Cart.java", AbsPath: "Cart.java", Module: "com.acme.Cart$Line"}, "core/src/main/java/com/acme/Cart.java"},
		{"java of a library", frame{Filename: "Cart.java", Module: "net.lib.Cart"}, ""},
		{"windows", frame{AbsPath: `C:\build\Pages\Home.cs`}, "Pages/Home.cs"},
		{"only the name in common", frame{AbsPath: "/usr/lib/python3/other/views.py"}, ""},
		{"a web address", frame{AbsPath: "https://x.example/assets/manage.py"}, ""},
		{"way out", frame{Filename: "../../../../etc/passwd"}, ""},
		{"a link to a folder", frame{AbsPath: "/srv/linked/outside.py"}, ""},
		{"a link to a file", frame{Filename: "outside.py"}, ""},
		{"skipped folders", frame{AbsPath: "/srv/pkg/lib/only.js"}, ""},
		{"hidden folders", frame{AbsPath: "/srv/.cache/hidden.py"}, ""},
		{"nothing", frame{}, ""},
	} {
		got, ok := x.find(tt.f)
		if ok != (tt.want != "") || got.rel != tt.want {
			t.Errorf("%s: %q, %v, want %q", tt.name, got.rel, ok, tt.want)
		}
	}
	// The same project open twice: there is no telling which one.
	if s, ok := newIndex([]string{root, workspace(t, "manage.py")}, time.Now).find(frame{AbsPath: "/srv/manage.py"}); ok {
		t.Errorf("found %v", s)
	}
}

// A folder in Restricted Mode is not looked at.
func TestUntrustedFolders(t *testing.T) {
	e, _, _ := newTestExt(t)
	root := workspace(t, "shop/views.py")
	e.notified("workspace/rootsChanged", []byte(`{"roots":[{"path":"`+filepath.ToSlash(root)+`","trusted":false}]}`))
	if len(e.index()) != 0 {
		t.Errorf("index = %v", e.index())
	}
	e.notified("workspace/rootsChanged", []byte(`{"roots":[{"path":"`+filepath.ToSlash(root)+`","trusted":true}]}`))
	if len(e.index()) != 1 {
		t.Errorf("index = %v", e.index())
	}
}

func TestAgo(t *testing.T) {
	now := time.Unix(10_000_000, 0)
	for d, want := range map[time.Duration]string{-time.Hour: "just now", 30 * time.Second: "just now", 90 * time.Second: "1 min ago", 5 * time.Hour: "5 h ago", 100 * time.Hour: "4 d ago"} {
		if got := ago(now.Add(-d), now); got != want {
			t.Errorf("%s: %q", d, got)
		}
	}
	if got := ago(time.Time{}, now); got != "" {
		t.Errorf("no time: %q", got)
	}
}
