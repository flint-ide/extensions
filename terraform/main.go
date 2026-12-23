// Command terraform-ext is Flint's Terraform and OpenTofu extension: a panel
// with the root modules of the workspace, terminal tabs for init, plan, apply,
// destroy and fmt, and the problems `validate` finds, with a hand-off to the
// agent. The language part (highlighting, terraform-ls) is data in the
// manifest and needs no program.
//
// Build it next to its manifest and install the folder from Flint
// (Install Extension from Folder…):
//
//	go build -o terraform-ext .
package main

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"os/exec"
	"sync"
	"time"
)

// Ids from flint-extension.json.
const (
	panelID        = "flint.terraform.modules"
	cmdRefresh     = "flint.terraform.refresh"
	cmdValidateAll = "flint.terraform.validateAll"
	cmdOpenProblem = "flint.terraform.openProblem"
)

// flint is the other side of the connection: *conn, or a fake in tests.
type flint interface {
	notify(method string, params any)
	call(method string, params, result any) error
}

// deps are the extension's ways into the system, replaced in tests.
type deps struct {
	// installed reports whether a program is on PATH.
	installed func(program string) bool
	// validate runs the program's validate in a module's folder.
	validate func(ctx context.Context, program, dir string) ([]problem, error)
	dataDir  string // TF_DATA_DIR
	now      func() time.Time
}

func systemDeps() deps {
	return deps{
		installed: func(program string) bool { _, err := exec.LookPath(program); return err == nil },
		validate:  validate,
		dataDir:   os.Getenv("TF_DATA_DIR"),
		now:       time.Now,
	}
}

// settings are the extension's settings (Settings ▸ Terraform).
type settings struct {
	// Program is "auto", "terraform" or "tofu".
	Program string `json:"program"`
}

// result is a module's last validation.
type result struct {
	at       time.Time
	problems []problem
	err      error
}

type ext struct {
	fl   flint
	deps deps

	ctx    context.Context // ends at shutdown
	cancel context.CancelFunc
	wg     sync.WaitGroup // validations running in the background
	turn   chan struct{}  // one validation at a time

	mu       sync.Mutex
	settings settings
	roots    []string
	modules  []module // the last search
	searched time.Time
	busy     map[string]bool    // module folder → being validated, or waiting for it
	results  map[string]*result // module folder → its last validation
}

func newExt(fl flint, d deps) *ext {
	ctx, cancel := context.WithCancel(context.Background())
	return &ext{fl: fl, deps: d, ctx: ctx, cancel: cancel, turn: make(chan struct{}, 1), busy: map[string]bool{}, results: map[string]*result{}}
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("terraform: ") // stderr is Flint's log of the extension
	c := newConn(os.Stdout)
	e := newExt(c, systemDeps())
	if err := c.serve(os.Stdin, e.handle, e.notified); err != nil {
		log.Fatal(err)
	}
	e.stop()
}

// handle answers Flint's requests.
func (e *ext) handle(method string, params json.RawMessage) (any, error) {
	switch method {
	case "initialize":
		var p struct {
			Roots    []root   `json:"roots"`
			Settings settings `json:"settings"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &rpcError{Code: -32602, Message: err.Error()}
		}
		e.mu.Lock()
		e.settings, e.roots = p.Settings, trusted(p.Roots)
		e.mu.Unlock()
		return map[string]any{"contract": 1, "capabilities": map[string]any{}}, nil
	case "shutdown":
		e.stop()
		return nil, nil
	case "view/resolve":
		var p struct{ View, Parent string }
		_ = json.Unmarshal(params, &p)
		if p.View != panelID {
			return nil, &rpcError{Code: -32602, Message: "unknown view " + p.View}
		}
		return e.view(p.Parent), nil
	case "view/action":
		var p struct{ View, Item, Action string }
		_ = json.Unmarshal(params, &p)
		if p.View != panelID {
			return nil, &rpcError{Code: -32602, Message: "unknown view " + p.View}
		}
		return nil, e.action(p.Item, p.Action)
	case "command/execute":
		var p struct {
			ID   string
			Args struct{ Item string }
		}
		_ = json.Unmarshal(params, &p)
		switch p.ID {
		case cmdRefresh:
			e.refresh()
			return nil, nil
		case cmdValidateAll:
			return nil, e.validateAll()
		case cmdOpenProblem:
			return nil, e.openProblem(p.Args.Item)
		}
		return nil, &rpcError{Code: -32602, Message: "unknown command " + p.ID}
	}
	return nil, &rpcError{Code: -32601, Message: "method not found: " + method}
}

// notified handles Flint's notifications.
func (e *ext) notified(method string, params json.RawMessage) {
	switch method {
	case "settings/changed":
		var p struct{ Settings settings }
		if json.Unmarshal(params, &p) == nil {
			e.mu.Lock()
			e.settings = p.Settings
			e.mu.Unlock()
			e.refresh()
		}
	case "workspace/rootsChanged":
		var p struct{ Roots []root }
		if json.Unmarshal(params, &p) == nil {
			e.mu.Lock()
			e.roots = trusted(p.Roots)
			e.mu.Unlock()
			e.refresh()
		}
	}
}

type root struct {
	Path    string `json:"path"`
	Trusted bool   `json:"trusted"`
}

// trusted are the folders the extension may look at and run in. Flint leaves
// folders in Restricted Mode out of the list; the flag is checked all the
// same, because Terraform runs providers a folder chooses.
func trusted(rs []root) []string {
	out := []string{}
	for _, r := range rs {
		if r.Trusted {
			out = append(out, r.Path)
		}
	}
	return out
}

// stop ends the background work (shutdown, or stdin closed).
func (e *ext) stop() {
	e.mu.Lock() // no validation starts after this
	e.cancel()
	e.mu.Unlock()
	e.wg.Wait()
}

// refresh drops the last search and asks Flint to resolve the panel again.
func (e *ext) refresh() {
	e.mu.Lock()
	e.searched = time.Time{}
	e.mu.Unlock()
	e.refreshView()
}

func (e *ext) refreshView() {
	e.fl.notify("view/refresh", map[string]string{"view": panelID})
}

// searchTTL lets the nodes Flint resolves together after one refresh (the
// top level, then each expanded module) share one search.
const searchTTL = time.Second

// list is the root modules in the trusted folders.
func (e *ext) list() []module {
	e.mu.Lock()
	defer e.mu.Unlock()
	if now := e.deps.now(); e.searched.IsZero() || now.Sub(e.searched) >= searchTTL {
		e.modules, e.searched = findModules(e.roots, e.deps.dataDir, e.deps.now), now
	}
	return e.modules
}

// programFor is the program for a module, "" when none is installed: the one
// from the settings; else OpenTofu for a folder with .tofu files, Terraform
// for the others, and the one that is there when only one is.
func (e *ext) programFor(m module) string {
	e.mu.Lock()
	want := e.settings.Program
	e.mu.Unlock()
	order := []string{"terraform", "tofu"}
	switch {
	case want == "terraform" || want == "tofu":
		order = []string{want}
	case m.Tofu:
		order = []string{"tofu", "terraform"}
	}
	for _, p := range order {
		if e.deps.installed(p) {
			return p
		}
	}
	return ""
}
