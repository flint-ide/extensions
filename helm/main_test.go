package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/flint-ide/extensions/helm/internal/helmcli"
	"github.com/flint-ide/extensions/helm/internal/kubeconfig"
)

func ids(items []item) []string {
	out := []string{}
	for _, i := range items {
		out = append(out, i.ID)
	}
	return out
}

func labels(actions []action) string {
	out := []string{}
	for _, a := range actions {
		out = append(out, a.ID)
	}
	return strings.Join(out, " ")
}

func TestPanel(t *testing.T) {
	e, _, h := testExt(t)
	v := resolve(t, e, panelID, "")
	if want := []string{"scope", "release:billing/web", "release:shop/api", "release:shop/web"}; !slices.Equal(ids(v.Items), want) {
		t.Fatalf("items %v", ids(v.Items))
	}
	if s := v.Items[0]; s.Label != "dev" || s.Description != "all namespaces" || s.Command.ID != cmdScope {
		t.Errorf("scope %+v", s)
	}
	failed, fine := v.Items[1], v.Items[3]
	if failed.Description != "failed · billing · web-1.2.0 · rev 3 · 3h ago" || labels(failed.Actions) != "ask values manifest notes rollback uninstall" {
		t.Errorf("failed %+v", failed)
	}
	if fine.Description != "shop · web-1.2.0 · rev 2 · 3h ago" || labels(fine.Actions) != "values manifest notes rollback uninstall" {
		t.Errorf("fine %+v", fine)
	}

	rows := resolve(t, e, panelID, "release:billing/web").Items
	if want := []string{"ask:billing/web", "revision:3:billing/web", "revision:2:billing/web", "revision:1:billing/web"}; !slices.Equal(ids(rows), want) {
		t.Fatalf("rows %v", ids(rows))
	}
	if rows[0].Command.ID != cmdAsk || rows[0].Command.Args[0] != "billing/web" || len(rows[1].Actions) != 0 || labels(rows[2].Actions) != "rollback" {
		t.Errorf("rows %+v", rows)
	}
	if !strings.HasPrefix(rows[1].Description, "failed · Upgrade \"web\" failed: ") || strings.Contains(rows[1].Description, "\n") {
		t.Errorf("description %q", rows[1].Description)
	}
	resolve(t, e, panelID, "release:billing/web")
	// Everything one refresh asks for is one listing and one history.
	if want := []string{"list dev/", "history dev/billing web"}; !slices.Equal(h.ran(), want) {
		t.Errorf("ran %v", h.ran())
	}
	if v := resolve(t, e, panelID, "release:gone/web"); v.Kind != "tree" || len(v.Items) != 0 {
		t.Errorf("a release that is gone: %+v", v)
	}
}

func TestPanelWithoutReleases(t *testing.T) {
	e, _, h := testExt(t)
	h.releases = nil
	if v := resolve(t, e, panelID, ""); !slices.Equal(ids(v.Items), []string{"scope", "empty"}) {
		t.Errorf("%+v", v)
	}
	for text, err := range map[string]error{
		"helm is not installed": helmcli.ErrNoHelm,
		"not list those in all namespaces of this cluster. Choose one namespace": errors.New(`secrets is forbidden: User "dev" cannot list resource "secrets" at the cluster scope`),
	} {
		e, _, h := testExt(t)
		h.err = err
		if v := resolve(t, e, panelID, ""); v.Kind != "message" || !strings.Contains(v.Text, text) || labels(v.Actions) != "refresh scope" {
			t.Errorf("%v: %+v", err, v)
		}
	}
}

func TestRollbackAndUninstall(t *testing.T) {
	e, fl, h := testExt(t)
	resolve(t, e, panelID, "")
	// The kubeconfig's current context moves on: the row's cluster doesn't.
	e.contexts = func(context.Context) ([]string, string, error) { return []string{"dev", "prod"}, "prod", nil }
	if err := act(t, e, "release:billing/web", "rollback"); err != nil {
		t.Fatal(err)
	}
	if q := fl.last("window/showMessageRequest"); !strings.Contains(q, "Roll back web in billing (dev) to revision 1 (web-1.0.0, 3h ago)?") {
		t.Errorf("question %s", q)
	}
	if n := fl.last("window/showMessage"); !strings.Contains(n, "Rolled web back to revision 1.") {
		t.Errorf("toast %s", n)
	}
	h.done = nil
	resolve(t, e, panelID, "")
	if !slices.Equal(h.ran(), []string{"list prod/"}) {
		t.Errorf("the list wasn't read again: %v", h.ran())
	}
	h.done = nil
	if err := errors.Join(act(t, e, "revision:2:billing/web", "rollback"), act(t, e, "release:shop/web", "uninstall")); err != nil {
		t.Fatal(err)
	}
	if want := []string{"history prod/billing web", "rollback prod/billing web 2", "list prod/", "uninstall prod/shop web"}; !slices.Equal(h.ran(), want) {
		t.Errorf("ran %v", h.ran())
	}
}

func TestNothingHappensWithoutConsent(t *testing.T) {
	e, fl, h := testExt(t)
	fl.confirm = false
	if err := errors.Join(act(t, e, "release:shop/web", "uninstall"), act(t, e, "release:billing/web", "rollback")); err != nil {
		t.Fatal(err)
	}
	if fl.count("window/showMessageRequest") != 2 || slices.ContainsFunc(h.ran(), func(s string) bool { return strings.HasPrefix(s, "rollback") || strings.HasPrefix(s, "uninstall") }) {
		t.Errorf("ran %v", h.ran())
	}
}

func TestActionErrors(t *testing.T) {
	e, fl, h := testExt(t)
	resolve(t, e, panelID, "")
	h.history = h.history[:2] // only failed ones
	if err := act(t, e, "release:billing/web", "rollback"); err != nil || !strings.Contains(fl.last("window/showMessage"), "no such earlier revision") {
		t.Errorf("%v, %s", err, fl.last("window/showMessage"))
	}
	h.err = errors.New("timed out")
	if err := act(t, e, "release:shop/web", "uninstall"); err != nil || !strings.Contains(fl.last("window/showMessage"), "Couldn't uninstall web: timed out") {
		t.Errorf("%v, %s", err, fl.last("window/showMessage"))
	}
	h.err = nil
	for _, bad := range [][2]string{{"release:shop/none", "uninstall"}, {"release:shop/web", "other"}, {"scope", "uninstall"}, {"revision:x:shop/web", "rollback"}, {"revision:1:shop/web", "uninstall"}} {
		if act(t, e, bad[0], bad[1]) == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if err := errors.Join(act(t, e, "", "refresh"), act(t, e, "", "scope")); err != nil || !strings.Contains(fl.last("window/openTab"), scopeID) {
		t.Errorf("the message's buttons: %v", err)
	}
}

func TestTerminalTabs(t *testing.T) {
	e, fl, _ := testExt(t)
	for _, what := range []string{"values", "manifest", "notes"} {
		if err := act(t, e, "release:shop/web", what); err != nil {
			t.Fatal(err)
		}
		var p struct{ Command []string }
		_ = json.Unmarshal([]byte(fl.last("window/openTerminal")), &p)
		if want := []string{"helm", "get", what, "web", "--kube-context=dev", "--namespace=shop"}; !slices.Equal(p.Command, want) {
			t.Errorf("%v", p.Command)
		}
	}
}

func TestAskTheAgent(t *testing.T) {
	e, fl, h := testExt(t)
	run := func(args ...any) (string, error) {
		_, err := request[any](t, e, "command/execute", map[string]any{"id": cmdAsk, "args": args})
		e.wg.Wait()
		return fl.last("agent/ask"), err
	}
	fromRow, err := run("billing/web")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"The Helm release web in billing (dev) is failed.", "revision 3: failed, 3h ago", "DB_PASSWORD=[redacted]"} {
		if !strings.Contains(fromRow, want) {
			t.Errorf("no %q in %s", want, fromRow)
		}
	}
	if strings.Contains(fromRow, "hunter2") {
		t.Errorf("a password went to the agent: %s", fromRow)
	}
	if fromPalette, err := run(); err != nil || fromPalette != fromRow || fl.count("agent/ask") != 2 {
		t.Errorf("from the palette: %v, %s", err, fromPalette)
	}
	if _, err := run(7); err == nil {
		t.Error("a number was taken as a release")
	}
	h.releases = h.releases[:2]
	e.changed()
	if _, err := run(); err == nil || !strings.Contains(err.Error(), "no failed release in all namespaces (dev)") {
		t.Errorf("without a failed release: %v", err)
	}
	h.history = []helmcli.Revision{{Description: strings.Repeat("é", 3000)}}
	for range 6 {
		h.history = append(h.history, h.history...)
	}
	if p := askPrompt(kubeconfig.Scope{}, h.releases[0], h.history, time.Now()); len([]rune(p)) != maxPrompt {
		t.Errorf("a prompt of %d characters", len([]rune(p)))
	}
}

func TestStatusTool(t *testing.T) {
	e, _, h := testExt(t)
	call := func(arguments any) (string, error) {
		r, err := request[map[string]string](t, e, "agentTool/call", map[string]any{"name": "status", "root": "/p", "arguments": arguments})
		return r["text"], err
	}
	text, err := call(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Helm releases in all namespaces (dev):\nbilling/web: failed, chart web-1.2.0, revision 3, updated 3h ago\n  revision 3: failed", "\nshop/api: deployed", "DB_PASSWORD=[redacted]"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "hunter2") {
		t.Errorf("a password in:\n%s", text)
	}
	h.done = nil
	if text, err = call(map[string]string{"namespace": "shop", "release": "api"}); err != nil || strings.Contains(text, "web:") || !strings.Contains(text, "revision 1: deployed") {
		t.Errorf("one release: %v\n%s", err, text)
	}
	if want := []string{"list dev/shop", "history dev/shop api"}; !slices.Equal(h.ran(), want) {
		t.Errorf("ran %v", h.ran())
	}
	if text, err = call(map[string]string{"release": "none"}); err != nil || text != "No Helm release \"none\" in all namespaces (dev).\n" {
		t.Errorf("%q, %v", text, err)
	}
	if _, err = call(map[string]string{"namespace": "--all"}); err == nil {
		t.Error("a flag was taken as a namespace")
	}
}
