package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// sent is a message the extension sent to Flint, with its params decoded.
type sent struct {
	Method string
	Params map[string]any
}

// fakeFlint records what the extension sends and answers its calls.
type fakeFlint struct {
	mu    sync.Mutex
	notes []sent
	calls []sent
}

func decodeParams(v any) map[string]any {
	b, _ := json.Marshal(v)
	m := map[string]any{}
	_ = json.Unmarshal(b, &m)
	return m
}

func (f *fakeFlint) notify(method string, params any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notes = append(f.notes, sent{method, decodeParams(params)})
}

func (f *fakeFlint) call(method string, params, _ any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, sent{method, decodeParams(params)})
	return nil
}

// last is the params of the last call of method, nil without one.
func (f *fakeFlint) last(method string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].Method == method {
			return f.calls[i].Params
		}
	}
	return nil
}

func (f *fakeFlint) refreshes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, s := range f.notes {
		if s.Method == "view/refresh" && s.Params["view"] == panelID {
			n++
		}
	}
	return n
}

// fakeTools stands for the programs on PATH and their answers.
type fakeTools struct {
	mu        sync.Mutex
	installed map[string]bool
	ran       []string // "<program> <folder's name>"
	problems  map[string][]problem
	err       error
	running   chan struct{} // when set, validate waits for it (or the end)
}

func (t *fakeTools) validate(ctx context.Context, program, dir string) ([]problem, error) {
	t.mu.Lock()
	t.ran = append(t.ran, program+" "+filepath.Base(dir))
	wait, ps, err := t.running, t.problems[filepath.Base(dir)], t.err
	t.mu.Unlock()
	if wait != nil {
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return ps, err
}

func newTestExt(t *testing.T, tools *fakeTools) (*ext, *fakeFlint) {
	t.Helper()
	f := &fakeFlint{}
	e := newExt(f, deps{
		installed: func(p string) bool { return tools.installed[p] },
		validate:  tools.validate,
		now:       time.Now,
	})
	t.Cleanup(e.stop)
	return e, f
}

// request sends a request through the extension's handler and decodes the
// answer the way Flint would.
func request(t *testing.T, e *ext, method string, params any) (map[string]any, error) {
	t.Helper()
	b, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.handle(method, b)
	if err != nil {
		var re *rpcError
		if !errors.As(err, &re) {
			t.Errorf("%s: error without a code: %v", method, err)
		}
		return nil, err
	}
	return decodeParams(res), nil
}

func start(t *testing.T, e *ext, program string, roots ...string) {
	t.Helper()
	var rs []root
	for _, r := range roots {
		rs = append(rs, root{Path: r, Trusted: true})
	}
	res, err := request(t, e, "initialize", map[string]any{"contract": 1, "roots": rs, "settings": map[string]any{"program": program}})
	if err != nil || res["contract"] != float64(1) {
		t.Fatalf("initialize = %v, %v", res, err)
	}
}

type item struct {
	ID, Label, Description, Tooltip string
	HasChildren                     bool
	Actions                         []action
	Command                         *struct {
		ID   string
		Args map[string]string
	}
}

func (i item) has(act string) bool {
	for _, a := range i.Actions {
		if a.ID == act {
			return true
		}
	}
	return false
}

func resolve(t *testing.T, e *ext, parent string) []item {
	t.Helper()
	res, err := request(t, e, "view/resolve", map[string]string{"view": panelID, "parent": parent})
	if err != nil {
		t.Fatal(err)
	}
	if res["kind"] != "tree" {
		t.Fatalf("view = %v, want a tree", res)
	}
	b, _ := json.Marshal(res["items"])
	var items []item
	if err := json.Unmarshal(b, &items); err != nil {
		t.Fatal(err)
	}
	return items
}

func find(t *testing.T, items []item, label string) item {
	t.Helper()
	for _, i := range items {
		if i.Label == label {
			return i
		}
	}
	t.Fatalf("no %q in %+v", label, items)
	return item{}
}

// write makes files under a new folder, from path → content.
func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}
