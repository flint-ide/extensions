package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/flint-ide/extensions/argocd/internal/kubeconfig"
)

func submit(t *testing.T, e *ext, values any) map[string]any {
	t.Helper()
	r, err := request[map[string]any](t, e, "form/submit", map[string]any{"view": scopeID, "key": "scope", "values": values})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestScopeForm(t *testing.T) {
	e, fl, _ := testExt(t)
	v := resolve(t, e, scopeID, "")
	if v.Kind != "form" || len(v.Fields) != 2 || !slices.Equal(v.Fields[0].Enum, []string{followText, "dev", "prod"}) || v.Fields[0].Value != followText {
		t.Fatalf("%+v", v)
	}
	r := submit(t, e, map[string]string{"context": "prod", "namespace": " shop "})
	if r["errors"] != nil || e.chosen() != (kubeconfig.Scope{Context: "prod", Namespace: "shop"}) || fl.count("view/refresh") != 1 {
		t.Errorf("%v, %+v", r, e.chosen())
	}
	if v = resolve(t, e, scopeID, ""); v.Fields[0].Value != "prod" || v.Fields[1].Value != "shop" {
		t.Errorf("the form doesn't show the choice: %+v", v.Fields)
	}
	// It is remembered, and nothing invalid is.
	if again := newTestExt(t, fl, newFakeArgo(), e.dir); again.chosen() != e.chosen() {
		t.Errorf("after a restart: %+v", again.chosen())
	}
	r = submit(t, e, map[string]string{"context": "--kubeconfig=/x", "namespace": "A B"})
	if errs, _ := r["errors"].(map[string]any); len(errs) != 2 || e.chosen().Context != "prod" {
		t.Errorf("invalid names: %v", r)
	}
	if err := os.WriteFile(filepath.Join(e.dir, stateFile), []byte(`{"context": "-x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if again := newTestExt(t, fl, newFakeArgo(), e.dir); again.chosen() != (kubeconfig.Scope{}) {
		t.Errorf("a changed file: %+v", again.chosen())
	}
	submit(t, e, map[string]string{"context": followText, "namespace": ""})
	if e.chosen() != (kubeconfig.Scope{}) {
		t.Errorf("the current context: %+v", e.chosen())
	}
}

// Contexts that don't fit a menu, or can't be read, leave a text field.
func TestScopeFormWithoutAMenu(t *testing.T) {
	e, _, _ := testExt(t)
	for name, contexts := range map[string]func(context.Context) ([]string, string, error){
		"no kubectl": func(context.Context) ([]string, string, error) { return nil, "", kubeconfig.ErrNoKubectl },
		"too many":   func(context.Context) ([]string, string, error) { return make([]string, 50), "dev", nil },
		"too long":   func(context.Context) ([]string, string, error) { return []string{strings.Repeat("x", 101)}, "dev", nil },
	} {
		e.contexts = contexts
		if f := resolve(t, e, scopeID, "").Fields[0]; f.Enum != nil || f.Placeholder != followText || f.Value != "" {
			t.Errorf("%s: %+v", name, f)
		}
	}
}

func TestPollingOnlyWhileVisible(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, fl, _ := testExt(t)
		show := func(on bool) {
			if on {
				e.notified("view/visible", []byte(`{"view": "`+panelID+`", "visible": true}`))
			} else {
				e.notified("view/visible", []byte(`{"view": "`+panelID+`", "visible": false}`))
			}
		}
		pass := func(d time.Duration) int {
			before := fl.count("view/refresh")
			time.Sleep(d)
			synctest.Wait()
			return fl.count("view/refresh") - before
		}
		if n := pass(5 * defaultRefresh * time.Second); n != 0 {
			t.Errorf("%d refreshes before it was shown", n)
		}
		show(true)
		show(true)
		if n := pass((2*defaultRefresh + 1) * time.Second); n != 2 {
			t.Errorf("%d refreshes in two intervals", n)
		}
		e.notified("settings/changed", []byte(`{"settings": {"refreshSeconds": 60}}`))
		if n := pass(61 * time.Second); n != 1 {
			t.Errorf("%d refreshes in one longer interval", n)
		}
		show(false)
		if n := pass(10 * time.Minute); n != 0 {
			t.Errorf("%d refreshes while hidden", n)
		}
		show(true)
		e.stop()
		synctest.Wait()
	})
}

func TestAgo(t *testing.T) {
	now := time.Now()
	for d, want := range map[time.Duration]string{time.Second: "just now", 5 * time.Minute: "5m ago", 30 * time.Hour: "30h ago", 72 * time.Hour: "3d ago"} {
		if got := ago(now.Add(-d), now); got != want {
			t.Errorf("%s: %q", d, got)
		}
	}
	if ago(time.Time{}, now) != "" {
		t.Error("no time has an age")
	}
}

func TestUnknownRequests(t *testing.T) {
	e, _, _ := testExt(t)
	for method, params := range map[string]any{
		"view/resolve":    map[string]string{"view": "other"},
		"view/action":     map[string]string{"view": "other"},
		"form/submit":     map[string]string{"view": panelID},
		"command/execute": map[string]string{"id": "other"},
		"agentTool/call":  map[string]string{"name": "other"},
		"other":           nil,
	} {
		_, err := request[any](t, e, method, params)
		var re *rpcError
		if !errors.As(err, &re) {
			t.Errorf("%s: %v", method, err)
		}
	}
	if r, err := request[map[string]any](t, e, "initialize", map[string]any{"settings": map[string]int{"refreshSeconds": 1}}); err != nil || r["contract"] != 1.0 || e.interval != minRefresh*time.Second {
		t.Errorf("initialize: %v, %v, %s", r, err, e.interval)
	}
	if _, err := request[any](t, e, "shutdown", nil); err != nil || e.ctx.Err() == nil {
		t.Errorf("shutdown: %v", err)
	}
}

// The form doesn't wait longer for kubectl than Flint waits for the form.
func TestScopeFormWithASlowKubectl(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newTestExt(t, &fakeFlint{}, newFakeArgo(), "")
		e.contexts = func(ctx context.Context) ([]string, string, error) {
			<-ctx.Done()
			return nil, "", ctx.Err()
		}
		start := time.Now()
		v := resolve(t, e, scopeID, "")
		if took := time.Since(start); took > patience {
			t.Errorf("answered after %s", took)
		}
		if v.Kind != "form" || len(v.Fields) != 2 || v.Fields[0].Enum != nil {
			t.Errorf("%+v", v)
		}
	})
}
