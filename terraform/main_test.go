package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func project(t *testing.T) string {
	return write(t, map[string]string{
		"prod/main.tf":             `module "app" { source = "../modules/app" }`,
		"prod/.terraform.lock.hcl": "",
		"prod/.terraform/x":        "",
		"tofu/main.tofu":           "",
		"modules/app/main.tf":      "",
	})
}

func TestPanelStates(t *testing.T) {
	tools := &fakeTools{installed: map[string]bool{"terraform": true, "tofu": true}}
	e, _ := newTestExt(t, tools)

	res, err := request(t, e, "view/resolve", map[string]string{"view": panelID})
	if err != nil || res["kind"] != "message" || !strings.Contains(res["text"].(string), "trust") {
		t.Errorf("without folders: %v, %v", res, err)
	}
	start(t, e, "auto", t.TempDir())
	if res, _ = request(t, e, "view/resolve", map[string]string{"view": panelID}); res["kind"] != "message" {
		t.Errorf("a folder without modules: %v", res)
	}

	dir := project(t)
	e.notified("workspace/rootsChanged", json.RawMessage(`{"roots":[{"path":`+quote(dir)+`,"trusted":true}]}`))
	items := resolve(t, e, "")
	if len(items) != 2 {
		t.Fatalf("items = %+v, want prod and tofu (modules/app is called by prod)", items)
	}
	prod, tofu := find(t, items, "prod"), find(t, items, "tofu")
	if prod.Description != "" || !strings.Contains(prod.Tooltip, "Runs terraform") {
		t.Errorf("prod = %+v", prod)
	}
	if tofu.Description != "not initialized" || !strings.Contains(tofu.Tooltip, "Runs tofu") {
		t.Errorf("tofu = %+v", tofu)
	}
	for _, act := range []string{"init", "validate", "plan", "apply", "destroy", "fmt"} {
		if !prod.has(act) {
			t.Errorf("prod has no %s", act)
		}
	}
	if prod.has("ask") {
		t.Error("asks about problems before there are any")
	}

	// Neither program installed: modules are listed, nothing can run.
	tools.installed = nil
	items = resolve(t, e, "")
	if len(items) != 3 || !strings.HasPrefix(items[0].Label, "Neither terraform nor tofu") || len(items[1].Actions) != 0 {
		t.Errorf("without a program: %+v", items)
	}
	if _, err := request(t, e, "view/action", map[string]string{"view": panelID, "item": prod.ID, "action": "plan"}); err == nil {
		t.Error("plan ran without a program")
	}
}

// A folder that isn't trusted is never searched, let alone run in.
func TestUntrustedFolder(t *testing.T) {
	tools := &fakeTools{installed: map[string]bool{"terraform": true}}
	e, f := newTestExt(t, tools)
	dir := project(t)
	if _, err := request(t, e, "initialize", map[string]any{"roots": []root{{Path: dir}}}); err != nil {
		t.Fatal(err)
	}
	res, err := request(t, e, "view/resolve", map[string]string{"view": panelID})
	if err != nil || res["kind"] != "message" {
		t.Fatalf("view = %v, %v", res, err)
	}
	if _, err := request(t, e, "command/execute", map[string]string{"id": cmdValidateAll}); err == nil {
		t.Error("validated an untrusted folder")
	}
	id := itemID(module{Dir: filepath.Join(dir, "prod")})
	for _, act := range []string{"validate", "init", "plan", "apply"} {
		if _, err := request(t, e, "view/action", map[string]string{"view": panelID, "item": id, "action": act}); err == nil {
			t.Errorf("%s ran in an untrusted folder", act)
		}
	}
	if len(tools.ran) != 0 || f.last("window/openTerminal") != nil {
		t.Errorf("ran %v, %v", tools.ran, f.calls)
	}
}

func TestTerminalActions(t *testing.T) {
	e, f := newTestExt(t, &fakeTools{installed: map[string]bool{"terraform": true, "tofu": true}})
	dir := project(t)
	start(t, e, "auto", dir)
	items := resolve(t, e, "")
	for _, tt := range []struct {
		module, action string
		command        []any
	}{
		{"prod", "init", []any{"terraform", "init"}},
		{"prod", "plan", []any{"terraform", "plan"}},
		{"prod", "apply", []any{"terraform", "apply"}},
		{"prod", "destroy", []any{"terraform", "destroy"}},
		{"prod", "fmt", []any{"terraform", "fmt"}},
		{"prod", "validate-terminal", []any{"terraform", "validate"}},
		{"tofu", "apply", []any{"tofu", "apply"}},
	} {
		if _, err := request(t, e, "view/action", map[string]string{"view": panelID, "item": find(t, items, tt.module).ID, "action": tt.action}); err != nil {
			t.Fatalf("%s: %v", tt.action, err)
		}
		got := f.last("window/openTerminal")
		if command, _ := got["command"].([]any); !slices.Equal(command, tt.command) {
			t.Errorf("%s ran %v, want %v", tt.action, command, tt.command)
		}
		if got["cwd"] != filepath.Join(dir, tt.module) {
			t.Errorf("%s in %v", tt.action, got["cwd"])
		}
	}
	// The setting wins over what the folder suggests.
	e.notified("settings/changed", json.RawMessage(`{"settings":{"program":"tofu"}}`))
	_, _ = request(t, e, "view/action", map[string]string{"view": panelID, "item": find(t, items, "prod").ID, "action": "plan"})
	if got := f.last("window/openTerminal")["command"].([]any); got[0] != "tofu" {
		t.Errorf("command = %v, want tofu", got)
	}
}

func TestValidate(t *testing.T) {
	dir := project(t)
	mainTF := filepath.Join(dir, "prod", "main.tf")
	tools := &fakeTools{installed: map[string]bool{"terraform": true}, running: make(chan struct{}), problems: map[string][]problem{"prod": {
		{Summary: "Deprecated argument", File: mainTF, Line: 1},
		{Error: true, Summary: "Unsupported argument", Detail: "An argument named \"x\" is not expected here.\npassword = \"hunter2\"", File: mainTF, Line: 7},
		{Error: true, Summary: "No place"},
	}}}
	e, f := newTestExt(t, tools)
	start(t, e, "auto", dir)
	prod := find(t, resolve(t, e, ""), "prod")
	act := func(item, action string) error {
		_, err := request(t, e, "view/action", map[string]string{"view": panelID, "item": item, "action": action})
		return err
	}
	if err := act(prod.ID, "validate"); err != nil {
		t.Fatal(err)
	}
	_ = act(prod.ID, "validate") // a second click while it runs does nothing
	if got := find(t, resolve(t, e, ""), "prod").Description; got != "Validating…" {
		t.Errorf("while it runs: %q", got)
	}
	before := f.refreshes()
	close(tools.running)
	eventually(t, "the result", func() bool { return f.refreshes() > before })
	prod = find(t, resolve(t, e, ""), "prod")
	if prod.Description != "2 errors, 1 warning" || !prod.HasChildren || !prod.has("ask") {
		t.Errorf("prod = %+v", prod)
	}
	if len(tools.ran) != 1 {
		t.Errorf("ran %v, want once", tools.ran)
	}

	problems := resolve(t, e, prod.ID)
	if len(problems) != 3 {
		t.Fatalf("problems = %+v", problems)
	}
	bad := find(t, problems, "Error: Unsupported argument")
	if bad.Description != "main.tf:7" || bad.Command == nil || bad.Command.ID != cmdOpenProblem {
		t.Errorf("problem = %+v", bad)
	}
	if p := find(t, problems, "Error: No place"); p.Command != nil || p.Description != "" {
		t.Errorf("a problem without a place = %+v", p)
	}

	// A click opens the place; the command from the palette the first error.
	for _, args := range []map[string]string{bad.Command.Args, nil} {
		if _, err := request(t, e, "command/execute", map[string]any{"id": cmdOpenProblem, "args": args}); err != nil {
			t.Fatal(err)
		}
		if got := f.last("window/openFile"); got["path"] != mainTF || got["line"] != float64(7) {
			t.Errorf("opened %v", got)
		}
	}

	// Ask about one problem, then about the module.
	if err := act(bad.ID, "ask"); err != nil {
		t.Fatal(err)
	}
	one := f.last("agent/ask")["prompt"].(string)
	if !strings.Contains(one, "Unsupported argument (main.tf:7)") || strings.Contains(one, "Deprecated") || strings.Contains(one, "hunter2") {
		t.Errorf("prompt = %s", one)
	}
	if err := act(prod.ID, "ask"); err != nil {
		t.Fatal(err)
	}
	if all := f.last("agent/ask")["prompt"].(string); !strings.Contains(all, "Deprecated") || !strings.Contains(all, "Don't run `terraform apply`") {
		t.Errorf("prompt = %s", all)
	}

	// A file saved after the validation makes the result old.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(mainTF, later, later); err != nil {
		t.Fatal(err)
	}
	if _, err := request(t, e, "command/execute", map[string]string{"id": cmdRefresh}); err != nil {
		t.Fatal(err)
	}
	if got := find(t, resolve(t, e, ""), "prod").Description; got != "2 errors, 1 warning · changed since" {
		t.Errorf("after a change: %q", got)
	}
}

func TestValidateAllAndFailures(t *testing.T) {
	tools := &fakeTools{installed: map[string]bool{"terraform": true}, err: errors.New("exec format error")}
	e, f := newTestExt(t, tools)
	start(t, e, "auto", project(t))
	if _, err := request(t, e, "command/execute", map[string]string{"id": cmdOpenProblem}); err == nil {
		t.Error("opened a problem before any validation")
	}
	if _, err := request(t, e, "command/execute", map[string]string{"id": cmdValidateAll}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the result", func() bool { return f.refreshes() == 2 })
	if !slices.Equal(tools.ran, []string{"terraform prod"}) {
		t.Errorf("ran %v, want only the initialized module", tools.ran)
	}
	prod := find(t, resolve(t, e, ""), "prod")
	if prod.Description != "couldn't validate" || prod.has("ask") {
		t.Errorf("prod = %+v", prod)
	}
	if kids := resolve(t, e, prod.ID); len(kids) != 1 || kids[0].Label != "exec format error" {
		t.Errorf("children = %+v", kids)
	}
}

// Shutdown ends a validation that is running and leaves nothing behind.
func TestShutdownStopsValidation(t *testing.T) {
	tools := &fakeTools{installed: map[string]bool{"terraform": true}, running: make(chan struct{})}
	e, _ := newTestExt(t, tools)
	start(t, e, "auto", project(t))
	if _, err := request(t, e, "command/execute", map[string]string{"id": cmdValidateAll}); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_, _ = request(t, e, "shutdown", nil)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown waits for the validation")
	}
}

func TestUnknownRequests(t *testing.T) {
	e, f := newTestExt(t, &fakeTools{})
	start(t, e, "auto")
	for method, params := range map[string]any{
		"nope":            nil,
		"view/resolve":    map[string]string{"view": "other"},
		"command/execute": map[string]string{"id": "other"},
	} {
		if _, err := request(t, e, method, params); err == nil {
			t.Errorf("%s: no error", method)
		}
	}
	if _, err := request(t, e, "view/action", map[string]string{"view": panelID, "item": "module:gone", "action": "plan"}); err == nil {
		t.Error("an action on a module that is gone: no error")
	}
	if _, err := request(t, e, "view/action", map[string]string{"view": panelID, "action": "refresh"}); err != nil || f.refreshes() == 0 {
		t.Errorf("the message's button: %v", err)
	}
	if got := resolve(t, e, "module:gone"); len(got) != 0 {
		t.Errorf("children of a module that is gone: %v", got)
	}
}

func TestPromptIsBounded(t *testing.T) {
	var ps []problem
	for range maxProblems {
		ps = append(ps, problem{Error: true, Summary: strings.Repeat("é", 400), Detail: strings.Repeat("x ", 3000)})
	}
	if got := prompt(module{Dir: "/w/prod", Label: "prod"}, "terraform", ps); len(got) > maxPrompt || !strings.Contains(got, "more") {
		t.Errorf("prompt of %d bytes", len(got))
	}
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
