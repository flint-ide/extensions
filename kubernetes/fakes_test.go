package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/flint-ide/extensions/kubernetes/internal/awsprof"
	"github.com/flint-ide/extensions/kubernetes/internal/kube"
)

// fakeCluster stands in for kubectl and records what was asked.
type fakeCluster struct {
	mu       sync.Mutex
	contexts []kube.Context
	ov       kube.Overview
	err      error
	ovErr    error         // Overview's own error
	nsErr    error         // Namespaces' own error (listing forbidden)
	gate     chan struct{} // when set, Overview and actions wait for it
	diag     string
	asked    []string
}

func (f *fakeCluster) wait() {
	f.mu.Lock()
	g := f.gate
	f.mu.Unlock()
	if g != nil {
		<-g
	}
}

func (f *fakeCluster) note(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, s)
}

func (f *fakeCluster) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.asked...)
}

func (f *fakeCluster) Contexts(context.Context) ([]kube.Context, error) {
	f.note("contexts")
	return f.contexts, f.err
}
func (f *fakeCluster) Namespaces(_ context.Context, c string) ([]string, error) {
	f.note("namespaces " + c)
	if f.nsErr != nil {
		return nil, f.nsErr
	}
	return []string{"default", "shop"}, f.err
}
func (f *fakeCluster) Overview(_ context.Context, c, ns string) (kube.Overview, error) {
	f.note("overview " + c + "/" + ns)
	f.wait()
	if f.ovErr != nil {
		return kube.Overview{}, f.ovErr
	}
	return f.ov, f.err
}
func (f *fakeCluster) RolloutRestart(_ context.Context, c, ns, kind, name string) error {
	f.note("restart " + c + "/" + ns + " " + kind + "/" + name)
	f.wait()
	return f.err
}
func (f *fakeCluster) RolloutUndo(_ context.Context, c, ns, kind, name string) error {
	f.note("undo " + c + "/" + ns + " " + kind + "/" + name)
	return f.err
}
func (f *fakeCluster) Scale(_ context.Context, c, ns, kind, name string, replicas int) error {
	f.note("scale " + c + "/" + ns + " " + kind + "/" + name + " " + strings.Repeat("|", replicas))
	return f.err
}
func (f *fakeCluster) DeletePod(_ context.Context, c, ns, name string) error {
	f.note("delete " + c + "/" + ns + " " + name)
	return f.err
}
func (f *fakeCluster) UseContext(_ context.Context, name string) error {
	f.note("use " + name)
	return f.err
}
func (f *fakeCluster) Diagnose(_ context.Context, c, ns, app string) (string, error) {
	f.note("diagnose " + c + "/" + ns + " " + app)
	return f.diag, f.err
}

// sent is one call or notification to Flint.
type sent struct {
	method string
	params json.RawMessage
}

// fakeFlint answers the extension's calls and records everything sent.
type fakeFlint struct {
	mu      sync.Mutex
	calls   []sent
	notes   []sent
	callErr error
	// answer is the user's choice in window/showMessageRequest ("" cancels).
	answer string
}

func newFakeFlint() *fakeFlint { return &fakeFlint{} }

func raw(v any) json.RawMessage {
	data, _ := json.Marshal(v)
	return data
}

func (f *fakeFlint) call(method string, params, result any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, sent{method, raw(params)})
	if f.callErr != nil {
		return f.callErr
	}
	if method == "window/showMessageRequest" && result != nil {
		answer := map[string]any{}
		if f.answer != "" {
			answer["action"] = f.answer
		}
		return json.Unmarshal(raw(answer), result)
	}
	return nil
}

func (f *fakeFlint) notify(method string, params any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notes = append(f.notes, sent{method, raw(params)})
}

// notified is the params of every notification of method sent so far.
func (f *fakeFlint) notified(method string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, n := range f.notes {
		if n.method == method {
			out = append(out, string(n.params))
		}
	}
	return out
}

// called is the params of every call of method made so far.
func (f *fakeFlint) called(method string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if c.method == method {
			out = append(out, string(c.params))
		}
	}
	return out
}

// lastCall is the last call's params decoded into v.
func (f *fakeFlint) lastCall(t *testing.T, method string, v any) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 || f.calls[len(f.calls)-1].method != method {
		t.Fatalf("calls %v, want %s last", f.calls, method)
	}
	if err := json.Unmarshal(f.calls[len(f.calls)-1].params, v); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeFlint) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// fakeRefresher renews AWS credentials in tests.
type fakeRefresher struct {
	out  string
	err  error
	gate chan struct{}
}

func (r *fakeRefresher) Refresh(context.Context, awsprof.Profile) (string, error) {
	if r.gate != nil {
		<-r.gate
	}
	return r.out, r.err
}

// testExt is an extension wired to fakes, with its data in a temporary folder.
func testExt(t *testing.T, k *fakeCluster) (*ext, *fakeFlint) {
	t.Helper()
	f := newFakeFlint()
	e := newExt(f, t.TempDir())
	e.kubectl = func() (cluster, error) {
		if k == nil {
			return nil, kube.ErrNoKubectl
		}
		return k, nil
	}
	e.profiles = func() ([]awsprof.Profile, error) {
		return []awsprof.Profile{
			{Name: "dev", Kind: awsprof.KindSSO, Status: awsprof.StatusExpired, ExpiresAt: "2020-01-01T00:00:00Z", Region: "eu-central-1", Login: []string{"aws", "sso", "login", "--profile", "dev"}, Refreshable: true},
			{Name: "keys", Kind: awsprof.KindKeys, Status: awsprof.StatusStatic},
		}, nil
	}
	e.aws = &fakeRefresher{out: "Attempting to open your browser\nSuccessfully logged into Start URL"}
	return e, f
}

// resolve answers view/resolve for the panel and decodes the view model.
func resolve(t *testing.T, e *ext) viewModel {
	t.Helper()
	res, err := e.handle("view/resolve", raw(map[string]any{"view": panelID}))
	if err != nil {
		t.Fatal(err)
	}
	var v viewModel
	if err := json.Unmarshal(res.(json.RawMessage), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// viewAction sends view/action for the panel as Flint does; value is set
// for a toolbar control with a value.
func viewAction(e *ext, item, act string, value ...string) error {
	p := map[string]any{"view": panelID, "item": item, "action": act}
	if len(value) > 0 {
		p["value"] = value[0]
	}
	_, err := e.handle("view/action", raw(p))
	return err
}

// loaded is an extension whose kubeconfig and shown namespace are read.
func loaded(t *testing.T, k *fakeCluster) (*ext, *fakeFlint) {
	t.Helper()
	e, f := testExt(t, k)
	resolve(t, e)
	e.wg.Wait()
	return e, f
}

var errBoom = errors.New("boom")
