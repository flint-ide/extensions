package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/flint-ide/extensions/argocd/internal/argo"
	"github.com/flint-ide/extensions/argocd/internal/kubeconfig"
)

// sent is a message the extension sent to Flint.
type sent struct {
	Method string
	Params json.RawMessage
}

// fakeFlint records what the extension sends and answers its calls.
type fakeFlint struct {
	mu      sync.Mutex
	notes   []sent
	calls   []sent
	confirm bool // the user agrees to every question
	err     error
}

func (f *fakeFlint) notify(method string, params any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, _ := json.Marshal(params)
	f.notes = append(f.notes, sent{method, b})
}

func (f *fakeFlint) call(method string, params, result any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, _ := json.Marshal(params)
	f.calls = append(f.calls, sent{method, b})
	if f.err != nil {
		return f.err
	}
	if method == "window/showMessageRequest" && f.confirm {
		var p struct{ Actions []string }
		_ = json.Unmarshal(b, &p)
		b, _ = json.Marshal(map[string]string{"action": p.Actions[0]})
		return json.Unmarshal(b, result)
	}
	return nil
}

// last is the newest message of a method, sent or called; "" without one.
func (f *fakeFlint) last(method string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range slices.Backward(slices.Concat(f.notes, f.calls)) {
		if s.Method == method {
			return string(s.Params)
		}
	}
	return ""
}

func (f *fakeFlint) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, s := range slices.Concat(f.notes, f.calls) {
		if s.Method == method {
			n++
		}
	}
	return n
}

// fakeArgo is a cluster with a broken, an unsettled and two fine applications,
// one of them in a namespace of its own with the name of the other.
type fakeArgo struct {
	mu   sync.Mutex
	apps []argo.App
	url  string
	err  error
	done []string // what was run
}

const commit = "3f1c2ab94d5e6f708192a3b4c5d6e7f8091a2b3c"

func newFakeArgo() *fakeArgo {
	at := time.Now().Add(-3 * time.Hour)
	fine := argo.App{Name: "web", Namespace: "argocd", Controller: "argocd", Project: "default", Source: "https://git/x.git, path web, main", Target: "shop",
		Revision: commit, Sync: "Synced", Health: "Healthy", Phase: "Succeeded", FinishedAt: at, Total: 3}
	other := fine
	other.Namespace = "team"
	search := fine
	search.Name, search.Sync, search.Revision, search.Phase, search.FinishedAt = "search", "OutOfSync", "2.1.0", "", time.Time{}
	search.Resources, search.Troubled = []argo.Resource{{Kind: "Service", Namespace: "search", Name: "search", Sync: "OutOfSync"}}, 1
	payments := fine
	payments.Name, payments.Sync, payments.Health, payments.Phase = "payments", "OutOfSync", "Degraded", "Failed"
	payments.Source, payments.Message = "https://bot:s3cret@git/x.git, path payments, main", "env DB_PASSWORD=hunter2 is\nduplicated"
	payments.Conditions = []argo.Condition{{Type: "SyncError", Message: "failed"}, {Type: "OrphanedResourceWarning", Message: "1 orphan"}}
	payments.Resources, payments.Troubled = []argo.Resource{
		{Kind: "Deployment", Namespace: "billing", Name: "payments", Sync: "OutOfSync", Health: "Degraded", Message: "deadline exceeded"},
		{Kind: "ConfigMap", Namespace: "billing", Name: "old", Sync: "OutOfSync", Prune: true},
	}, 5
	return &fakeArgo{url: "https://argocd.acme.example", apps: []argo.App{other, search, fine, payments}}
}

func (f *fakeArgo) note(format string, args ...any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.done = append(f.done, fmt.Sprintf(format, args...))
	return f.err
}

func (f *fakeArgo) ran() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.done)
}

func (f *fakeArgo) List(_ context.Context, s kubeconfig.Scope) ([]argo.App, error) {
	err := f.note("list %s/%s", s.Context, s.Namespace)
	return slices.Clone(f.apps), err
}

func (f *fakeArgo) Refresh(_ context.Context, s kubeconfig.Scope, name string, hard bool) error {
	return f.note("refresh %s/%s %s %v", s.Context, s.Namespace, name, hard)
}

func (f *fakeArgo) Sync(_ context.Context, s kubeconfig.Scope, name string) error {
	return f.note("sync %s/%s %s", s.Context, s.Namespace, name)
}

func (f *fakeArgo) URL(_ context.Context, s kubeconfig.Scope) (string, error) {
	return f.url, f.note("url %s/%s", s.Context, s.Namespace)
}

// newTestExt is an extension whose kubeconfig has the contexts dev (current)
// and prod.
func newTestExt(t *testing.T, fl flint, h cluster, dir string) *ext {
	e := newExt(fl, h, dir)
	e.contexts = func(context.Context) ([]string, string, error) { return []string{"dev", "prod"}, "dev", nil }
	t.Cleanup(e.stop)
	return e
}

func testExt(t *testing.T) (*ext, *fakeFlint, *fakeArgo) {
	fl, h := &fakeFlint{confirm: true}, newFakeArgo()
	return newTestExt(t, fl, h, t.TempDir()), fl, h
}

// request sends a request the way Flint does and decodes the answer.
func request[T any](t *testing.T, e *ext, method string, params any) (T, error) {
	t.Helper()
	b, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	var out T
	v, err := e.handle(method, b)
	if err == nil {
		b, _ = json.Marshal(v)
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
	}
	return out, err
}

// view is a view model as Flint gets it.
type view struct {
	Kind, Text string
	Items      []item
	Actions    []action
	Fields     []field
}

func resolve(t *testing.T, e *ext, id, parent string) view {
	t.Helper()
	v, err := request[view](t, e, "view/resolve", map[string]string{"view": id, "parent": parent})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func act(t *testing.T, e *ext, item, action string) error {
	t.Helper()
	_, err := request[any](t, e, "view/action", map[string]string{"view": panelID, "item": item, "action": action})
	e.wg.Wait()
	return err
}
