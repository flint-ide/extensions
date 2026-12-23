package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestFindModules(t *testing.T) {
	dir := write(t, map[string]string{
		"main.tf":                           `module "net" { source = "./modules/net" }`,
		"net.tf":                            "# source = \"./tofu\"\n",
		"modules/net/main.tf":               "module \"dns\" {\n  source = \"../dns\"\n}\n",
		"modules/dns/main.tf.json":          "{}",
		"envs/prod/main.tf":                 "",
		"envs/prod/.terraform/modules/x.tf": "",
		"registry/main.tf":                  "module \"vpc\" {\n  source = \"terraform-aws-modules/vpc/aws\"\n}\n",
		"tofu/main.tofu":                    "",
		"shared/main.tf":                    "",
		"shared/.terraform/marker":          "", // called below, but someone ran init in it
		"caller/main.tf":                    "module \"s\" {\n  source   = \"../shared\"\n}\n",
		"node_modules/pkg/main.tf":          "",
		"docs/readme.md":                    "",
		"values/prod.tfvars":                "",
	})
	got := map[string][2]bool{}
	for _, m := range findModules([]string{dir}, "", time.Now) {
		got[m.Label] = [2]bool{m.Initialized, m.Tofu}
		if m.Changed.IsZero() {
			t.Errorf("%s: no time", m.Label)
		}
	}
	want := map[string][2]bool{
		filepath.Base(dir): {false, false}, filepath.Join("envs", "prod"): {true, false}, "registry": {false, false},
		"tofu": {false, true}, "shared": {true, false}, "caller": {false, false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("modules = %v\nwant %v", got, want)
	}

	other := write(t, map[string]string{"a/main.tf": ""})
	labels := map[string]bool{}
	for _, m := range findModules([]string{dir, other}, "", time.Now) {
		labels[m.Label] = true
	}
	if !labels[filepath.Join(filepath.Base(other), "a")] {
		t.Errorf("with two folders the label names the folder: %v", labels)
	}
}

func TestInitializedWithDataDir(t *testing.T) {
	dir := write(t, map[string]string{"a/main.tf": "", "a/.data/x": "", "b/main.tf": "", "b/.terraform.lock.hcl": ""})
	for _, tt := range []struct {
		dataDir string
		a, b    bool
	}{{"", false, false}, {".data", true, false}, {t.TempDir(), false, true}} {
		if a, b := initialized(filepath.Join(dir, "a"), tt.dataDir), initialized(filepath.Join(dir, "b"), tt.dataDir); a != tt.a || b != tt.b {
			t.Errorf("TF_DATA_DIR=%q: a %v, b %v", tt.dataDir, a, b)
		}
	}
}

// A link inside the folder may lead anywhere: it is not followed.
func TestLinksAreNotFollowed(t *testing.T) {
	outside := write(t, map[string]string{"main.tf": ""})
	dir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "main.tf"), filepath.Join(dir, "main.tf")); err != nil {
		t.Fatal(err)
	}
	if got := findModules([]string{dir}, "", time.Now); len(got) != 0 {
		t.Errorf("modules = %v", got)
	}
}
