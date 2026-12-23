package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseReport(t *testing.T) {
	report := `{"format_version":"1.0","valid":false,"error_count":1,"warning_count":1,"diagnostics":[
	  {"severity":"error","summary":"Unsupported argument","detail":"Not expected here.","range":{"filename":"main.tf","start":{"line":15,"column":3,"byte":1},"end":{"line":15,"column":10,"byte":8}}},
	  {"severity":"warning","summary":"Old","range":{"filename":"../modules/app/main.tf","start":{"line":2}}},
	  {"severity":"error","summary":"Missing required provider","detail":"run:\n  terraform init"}]}`
	got, err := parseReport([]byte(report), "/w/prod")
	want := []problem{
		{Error: true, Summary: "Unsupported argument", Detail: "Not expected here.", File: "/w/prod/main.tf", Line: 15},
		{Summary: "Old", File: "/w/modules/app/main.tf", Line: 2},
		{Error: true, Summary: "Missing required provider", Detail: "run:\n  terraform init"},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v", got, err)
	}
	if !needsInit(got) || needsInit(got[:2]) {
		t.Error("needsInit")
	}
	for _, bad := range []string{"", "{}", "Error: no", "[]"} {
		if _, err := parseReport([]byte(bad), "/w"); err == nil {
			t.Errorf("%q is a report", bad)
		}
	}
}

// program writes a shell script that stands for terraform.
func program(t *testing.T, script string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "terraform")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestValidateRuns(t *testing.T) {
	t.Setenv("TF_CLI_CONFIG_FILE", "/home/me/.terraformrc")
	ctx, dir := context.Background(), t.TempDir()

	// Status 1 with a report is a result, not a failure.
	ps, err := validate(ctx, program(t, `[ "$*" = "validate -json -no-color" ] && [ "$TF_CLI_CONFIG_FILE" = /dev/null ] || exit 3
echo '{"valid":false,"diagnostics":[{"severity":"error","summary":"Bad"}]}'; exit 1`), dir)
	if err != nil || len(ps) != 1 || ps[0].Summary != "Bad" {
		t.Errorf("got %v, %v", ps, err)
	}
	if _, err := validate(ctx, program(t, "echo 'Error: state lock' >&2; exit 1"), dir); err == nil || err.Error() != "Error: state lock" {
		t.Errorf("err = %v, want what it printed", err)
	}
	if _, err := validate(ctx, "terraform-that-is-not-there", dir); err == nil {
		t.Error("no error for a program that isn't there")
	}
	denied := program(t, "")
	if err := os.Chmod(denied, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := validate(ctx, denied, dir); err == nil || !strings.Contains(err.Error(), "sandbox") {
		t.Errorf("err = %v", err)
	}
	// Cancelling ends the program and what it started.
	ctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	begin := time.Now()
	if _, err := validate(ctx, program(t, "sleep 30 & wait"), dir); err == nil || time.Since(begin) > 10*time.Second {
		t.Errorf("cancelled after %s: %v", time.Since(begin), err)
	}
}

// OpenTofu's language shares Terraform's grammar; a change must reach both.
func TestLanguages(t *testing.T) {
	data, err := os.ReadFile("flint-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Contributes struct {
			Languages []struct {
				ID      string
				Grammar any
			}
		}
	}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	grammars := map[string]any{}
	for _, l := range m.Contributes.Languages {
		grammars[l.ID] = l.Grammar
	}
	if grammars["terraform"] == nil || !reflect.DeepEqual(grammars["terraform"], grammars["opentofu"]) {
		t.Error("the grammars of terraform and opentofu differ")
	}
}
