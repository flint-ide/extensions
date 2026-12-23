package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/flint-ide/extensions/helm/internal/helmcli"
	"github.com/flint-ide/extensions/helm/internal/kubeconfig"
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

// fakeHelm is a cluster with the same release name in two namespaces.
type fakeHelm struct {
	mu       sync.Mutex
	releases []helmcli.Release
	history  []helmcli.Revision
	err      error
	done     []string // what was run
}

func newFakeHelm() *fakeHelm {
	at := time.Now().Add(-3 * time.Hour)
	return &fakeHelm{
		releases: []helmcli.Release{
			{Name: "api", Namespace: "shop", Revision: 1, Status: "deployed", Chart: "api-0.1.0", Updated: at},
			{Name: "web", Namespace: "shop", Revision: 2, Status: "deployed", Chart: "web-1.2.0", AppVersion: "7.4", Updated: at},
			{Name: "web", Namespace: "billing", Revision: 3, Status: "failed", Chart: "web-1.2.0", Updated: at},
		},
		history: []helmcli.Revision{
			{Revision: 3, Status: "failed", Chart: "web-1.2.0", Updated: at, Description: "Upgrade \"web\" failed: env DB_PASSWORD=hunter2 is\ninvalid"},
			{Revision: 2, Status: "failed", Chart: "web-1.1.0", Updated: at, Description: "Upgrade failed"},
			{Revision: 1, Status: "deployed", Chart: "web-1.0.0", Updated: at, Description: "Install complete"},
		},
	}
}

func (f *fakeHelm) note(format string, args ...any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.done = append(f.done, fmt.Sprintf(format, args...))
	return f.err
}

func (f *fakeHelm) ran() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.done)
}

func (f *fakeHelm) List(_ context.Context, s kubeconfig.Scope) ([]helmcli.Release, error) {
	err := f.note("list %s/%s", s.Context, s.Namespace)
	return slices.Clone(f.releases), err
}

func (f *fakeHelm) History(_ context.Context, s kubeconfig.Scope, name string) ([]helmcli.Revision, error) {
	err := f.note("history %s/%s %s", s.Context, s.Namespace, name)
	return f.history, err
}

func (f *fakeHelm) Rollback(_ context.Context, s kubeconfig.Scope, name string, revision int) error {
	return f.note("rollback %s/%s %s %d", s.Context, s.Namespace, name, revision)
}

func (f *fakeHelm) Uninstall(_ context.Context, s kubeconfig.Scope, name string) error {
	return f.note("uninstall %s/%s %s", s.Context, s.Namespace, name)
}

// newTestExt is an extension whose kubeconfig has the contexts dev (current)
// and prod.
func newTestExt(t *testing.T, fl flint, h helm, dir string) *ext {
	e := newExt(fl, h, dir)
	e.contexts = func(context.Context) ([]string, string, error) { return []string{"dev", "prod"}, "dev", nil }
	t.Cleanup(e.stop)
	return e
}

func testExt(t *testing.T) (*ext, *fakeFlint, *fakeHelm) {
	fl, h := &fakeFlint{confirm: true}, newFakeHelm()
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
