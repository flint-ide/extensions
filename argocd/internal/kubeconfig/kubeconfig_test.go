package kubeconfig

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestContexts(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if _, _, err := Contexts(t.Context()); !errors.Is(err, ErrNoKubectl) {
		t.Fatalf("without kubectl: %v", err)
	}
	fake := func(script string) {
		if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fake(`[ "$*" = "config view -o json" ] && echo '{"current-context": "dev", "contexts": [{"name": "prod"}, {"name": "dev"}, {"name": "--bad"}]}'`)
	names, current, err := Contexts(t.Context())
	if err != nil || !slices.Equal(names, []string{"dev", "prod"}) || current != "dev" {
		t.Errorf("%v, %q, %v", names, current, err)
	}
	fake("echo 'error loading config file' >&2; exit 1")
	if _, _, err := Contexts(t.Context()); err == nil || !strings.Contains(err.Error(), "error loading config file") {
		t.Errorf("kubectl's error: %v", err)
	}
}

func TestNames(t *testing.T) {
	for in, want := range map[string]string{
		"arn:aws:eks:eu-central-1:200283852841:cluster/dev": "dev (200283852841)",
		"gke_acme-prod_europe-west1-b_main":                 "main (acme-prod)",
		"docker-desktop":                                    "docker-desktop",
	} {
		if got := Short(in); got != want || !ValidContext(in) {
			t.Errorf("Short(%q) = %q", in, got)
		}
	}
	for _, bad := range []string{"", "-x", "a\nb"} {
		if ValidContext(bad) {
			t.Errorf("context %q accepted", bad)
		}
	}
	for _, bad := range []string{"", "-x", "--all", "A", "a b", "a/b", "*"} {
		if ValidName(bad) {
			t.Errorf("name %q accepted", bad)
		}
	}
}

func TestScope(t *testing.T) {
	for want, s := range map[string]Scope{
		"shop (dev (200283852841))": {Context: "arn:aws:eks:eu-central-1:200283852841:cluster/dev", Namespace: "shop"},
		"all namespaces":            {},
	} {
		if got := s.In(); got != want || s.Check() != nil {
			t.Errorf("%+v: %q, %v", s, got, s.Check())
		}
	}
	for _, bad := range []Scope{{Context: "--kubeconfig=x"}, {Namespace: "-A"}, {Namespace: "*"}} {
		if bad.Check() == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}
