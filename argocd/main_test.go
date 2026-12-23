package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/flint-ide/extensions/argocd/internal/argo"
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
	if want := []string{"scope", "app:argocd/payments", "app:argocd/search", "app:argocd/web", "app:team/web"}; !slices.Equal(ids(v.Items), want) {
		t.Fatalf("items %v", ids(v.Items))
	}
	broken, fine := v.Items[1], v.Items[3]
	if broken.Description != "Degraded · OutOfSync · SyncError · last sync failed · argocd · 3f1c2ab · 3h ago" || labels(broken.Actions) != "ask sync refresh hardRefresh open describe" {
		t.Errorf("broken %+v", broken)
	}
	if fine.Description != "argocd · 3f1c2ab · 3h ago" || labels(fine.Actions) != "sync refresh hardRefresh open describe" {
		t.Errorf("fine %+v", fine)
	}
	rows := resolve(t, e, panelID, "app:argocd/payments").Items
	if want := []string{"ask:argocd/payments", "condition:0", "condition:1", "operation", "resource:0", "resource:1", "more"}; !slices.Equal(ids(rows), want) {
		t.Fatalf("rows %v", ids(rows))
	}
	if rows[0].Command.ID != cmdAsk || rows[0].Command.Args[0] != "argocd/payments" || rows[3].Label != "Last sync failed" ||
		rows[4].Description != "OutOfSync · Degraded · deadline exceeded" || rows[5].Description != "OutOfSync · not in the source any more" || rows[6].Label != "3 more resources" {
		t.Errorf("rows %+v", rows)
	}
	if rows := resolve(t, e, panelID, "app:argocd/web").Items; len(rows) != 1 || rows[0].Description != "all 3 synced and healthy" {
		t.Errorf("rows of a fine one %+v", rows)
	}
	if v := resolve(t, e, panelID, "app:gone/web"); v.Kind != "tree" || len(v.Items) != 0 {
		t.Errorf("an application that is gone: %+v", v)
	}
	// Everything one refresh asks for is one listing; the address is read once.
	e.lists.drop()
	resolve(t, e, panelID, "")
	if want := []string{"list dev/", "url dev/argocd", "list dev/"}; !slices.Equal(h.ran(), want) {
		t.Errorf("ran %v", h.ran())
	}
}

func TestStates(t *testing.T) {
	for want, a := range map[string]argo.App{
		"":                                {Sync: "Synced", Health: "Healthy", Phase: "Succeeded"},
		"sync unknown · InvalidSpecError": {Sync: "Unknown", Health: "Healthy", Conditions: []argo.Condition{{Type: "InvalidSpecError"}, {Type: "ExcludedResourceWarning"}}},
		"Progressing · syncing…":          {Sync: "Synced", Health: "Progressing", Operating: true, Phase: "Failed"},
		"health unknown · OutOfSync":      {Sync: "OutOfSync", Health: "Unknown"},
	} {
		if got := state(a); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	for in, want := range map[string]string{commit: "3f1c2ab", commit + ", 1.2.3": "3f1c2ab, 1.2.3", "": ""} {
		if got := shortRevision(in); got != want {
			t.Errorf("revision %q: %q", in, got)
		}
	}
	if rows := appRows(argo.App{}); len(rows) != 1 || rows[0].Label != "No resources" {
		t.Errorf("an empty application: %+v", rows)
	}
	if rows := appRows(argo.App{Operating: true, Message: "waiting"}); len(rows) != 1 || rows[0].Label != "Syncing…" || rows[0].Description != "waiting" {
		t.Errorf("a running sync: %+v", rows)
	}
}

func TestPanelWithoutApplications(t *testing.T) {
	e, _, h := testExt(t)
	h.apps = nil
	if v := resolve(t, e, panelID, ""); !slices.Equal(ids(v.Items), []string{"scope", "empty"}) {
		t.Errorf("%+v", v)
	}
	for text, err := range map[string]error{
		"has no Argo CD applications":                                         argo.ErrNoArgoCD,
		"in all namespaces of this cluster. Choose the namespace they are in": errors.New(`Error from server (Forbidden): applications.argoproj.io is forbidden: User "dev" cannot list`),
	} {
		e, _, h := testExt(t)
		h.err = err
		if v := resolve(t, e, panelID, ""); v.Kind != "message" || !strings.Contains(v.Text, text) || labels(v.Actions) != "refresh scope" {
			t.Errorf("%v: %+v", err, v)
		}
	}
}

func TestSyncAndRefresh(t *testing.T) {
	e, fl, h := testExt(t)
	resolve(t, e, panelID, "")
	// The kubeconfig's current context moves on: the row's cluster doesn't.
	e.contexts = func(context.Context) ([]string, string, error) { return []string{"dev", "prod"}, "prod", nil }
	h.done = nil
	if err := act(t, e, "app:argocd/payments", "sync"); err != nil {
		t.Fatal(err)
	}
	q := fl.last("window/showMessageRequest")
	for _, want := range []string{"Sync payments in argocd (dev)?", "path payments, main to shop", "no longer in the source are kept"} {
		if !strings.Contains(q, want) {
			t.Errorf("no %q in the question %s", want, q)
		}
	}
	if n := fl.last("window/showMessage"); !strings.Contains(n, "Asked for a sync of payments.") {
		t.Errorf("toast %s", n)
	}
	if err := errors.Join(act(t, e, "app:team/web", "refresh"), act(t, e, "app:team/web", "hardRefresh")); err != nil {
		t.Fatal(err)
	}
	want := []string{"sync dev/argocd payments", "list prod/", "url prod/argocd", "refresh prod/team web false", "list prod/", "refresh prod/team web true"}
	if !slices.Equal(h.ran(), want) || fl.count("window/showMessageRequest") != 1 {
		t.Errorf("ran %v", h.ran())
	}
	h.done, fl.confirm = nil, false
	if err := act(t, e, "app:argocd/payments", "sync"); err != nil || slices.ContainsFunc(h.ran(), func(s string) bool { return strings.HasPrefix(s, "sync") }) {
		t.Errorf("synced without consent: %v, %v", err, h.ran())
	}
	fl.confirm, h.err = true, argo.ErrOperating
	if err := act(t, e, "app:argocd/web", "sync"); err != nil || !strings.Contains(fl.last("window/showMessage"), "Couldn't sync web: another operation is running") {
		t.Errorf("%v, %s", err, fl.last("window/showMessage"))
	}
}

func TestOtherActions(t *testing.T) {
	e, fl, h := testExt(t)
	resolve(t, e, panelID, "")
	if err := act(t, e, "app:argocd/web", "open"); err != nil || !strings.Contains(fl.last("window/openUrl"), `"https://argocd.acme.example/applications/argocd/web"`) {
		t.Errorf("open: %v, %s", err, fl.last("window/openUrl"))
	}
	if err := act(t, e, "app:argocd/web", "describe"); err != nil {
		t.Fatal(err)
	}
	var p struct{ Command []string }
	_ = json.Unmarshal([]byte(fl.last("window/openTerminal")), &p)
	if want := []string{"kubectl", "describe", "applications.argoproj.io", "web", "--context=dev", "--namespace=argocd"}; !slices.Equal(p.Command, want) {
		t.Errorf("%v", p.Command)
	}
	for _, bad := range [][2]string{{"app:argocd/none", "sync"}, {"app:argocd/web", "other"}, {"scope", "sync"}} {
		if act(t, e, bad[0], bad[1]) == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if err := errors.Join(act(t, e, "", "refresh"), act(t, e, "", "scope")); err != nil || !strings.Contains(fl.last("window/openTab"), scopeID) {
		t.Errorf("the message's buttons: %v", err)
	}

	// Without an address there is no link, and no request for one either.
	e, fl, h = testExt(t)
	h.url = ""
	if v := resolve(t, e, panelID, ""); strings.Contains(labels(v.Items[1].Actions), "open") {
		t.Errorf("a link without an address: %+v", v.Items[1].Actions)
	}
	if act(t, e, "app:argocd/web", "open") == nil || fl.count("window/openUrl") != 0 {
		t.Error("opened a link without an address")
	}
}

func TestAskTheAgent(t *testing.T) {
	e, fl, h := testExt(t)
	run := func(args ...any) (string, error) {
		_, err := request[any](t, e, "command/execute", map[string]any{"id": cmdAsk, "args": args})
		return fl.last("agent/ask"), err
	}
	fromRow, err := run("argocd/payments")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"The Argo CD application payments in argocd (dev) is not well: Degraded · OutOfSync", "DB_PASSWORD=[redacted] is duplicated", "https://[credentials]@git/x.git", "… 3 more resources"} {
		if !strings.Contains(fromRow, want) {
			t.Errorf("no %q in %s", want, fromRow)
		}
	}
	if strings.Contains(fromRow, "hunter2") || strings.Contains(fromRow, "s3cret") {
		t.Errorf("a credential went to the agent: %s", fromRow)
	}
	if fromPalette, err := run(); err != nil || fromPalette != fromRow || fl.count("agent/ask") != 2 {
		t.Errorf("from the palette: %v, %s", err, fromPalette)
	}
	if _, err := run(7); err == nil {
		t.Error("a number was taken as an application")
	}
	h.apps = h.apps[:3]
	e.lists.drop()
	if _, err := run(); err == nil || !strings.Contains(err.Error(), "no degraded or failed application in all namespaces (dev)") {
		t.Errorf("without a broken application: %v", err)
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
	for _, want := range []string{"Argo CD applications in all namespaces (dev): 2 need attention, 2 are synced and healthy.\nargocd/payments: sync OutOfSync, health Degraded", "\nargocd/search: ", "DB_PASSWORD=[redacted]"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "hunter2") || strings.Contains(text, "s3cret") || strings.Contains(text, "/web") {
		t.Errorf("too much in:\n%s", text)
	}
	h.done = nil
	if text, err = call(map[string]string{"namespace": "team", "application": "web"}); err != nil || !strings.HasPrefix(text, "Argo CD in team (dev):\nargocd/web: sync Synced") {
		t.Errorf("one application: %v\n%s", err, text)
	}
	if !slices.Equal(h.ran(), []string{"list dev/team"}) {
		t.Errorf("ran %v", h.ran())
	}
	if text, err = call(map[string]string{"application": "none"}); err != nil || text != "No Argo CD application \"none\" in all namespaces (dev).\n" {
		t.Errorf("%q, %v", text, err)
	}
	if _, err = call(map[string]string{"namespace": "--all"}); err == nil {
		t.Error("a flag was taken as a namespace")
	}
	many := make([]argo.App, maxToolApps+3)
	h.apps = many
	if text, err = call(nil); err != nil || !strings.HasSuffix(text, "… 3 more that need attention\n") {
		t.Errorf("many applications: %v, …%s", err, text[max(0, len(text)-100):])
	}
}

func TestLongListsAreCut(t *testing.T) {
	e, _, h := testExt(t)
	h.apps = make([]argo.App, argo.MaxApps+7)
	v := resolve(t, e, panelID, "")
	if len(v.Items) != argo.MaxApps+2 || v.Items[len(v.Items)-1].Label != "7 more applications" {
		t.Errorf("%d items, last %+v", len(v.Items), v.Items[len(v.Items)-1])
	}
}
