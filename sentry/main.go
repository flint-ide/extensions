// Command sentry-ext is Flint's Sentry extension: a panel with the unresolved
// issues of a project and the stack trace of their latest event, whose frames
// open in the editor, and a hand-off of an error to the agent without the
// personal data in it. It uses Sentry's web API, of sentry.io or of your own
// server.
//
// Build it next to its manifest and install the folder from Flint
// (Install Extension from Folder…):
//
//	go build -o sentry-ext .
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Ids from flint-extension.json.
const (
	panelID       = "flint.sentry.issues"
	tabConnection = "flint.sentry.connection"
	tabTable      = "flint.sentry.table"
	cmdConnect    = "flint.sentry.connect"
	cmdRefresh    = "flint.sentry.refresh"
	cmdOpenTable  = "flint.sentry.openTable"
	cmdOpenFrame  = "flint.sentry.openFrame"
)

const (
	// viewWait is how long a view waits for Sentry (Flint waits 5 s for the
	// view, and looking for files may take 2): then it says "Loading…" and is drawn again when the answer is there.
	viewWait     = 2500 * time.Millisecond
	requestLimit = 25 * time.Second // Flint waits 30 s for a submit or an action
	// fresh: the list is not read again when it is newer than this, however
	// often the panel is drawn.
	fresh = 10 * time.Second
)

// flint is the other side of the connection: *conn, or a fake in tests.
type flint interface {
	notify(method string, params any)
	call(method string, params, result any) error
}

// settings are the extension's settings (Settings ▸ Sentry).
type settings struct {
	Query       string `json:"query"`
	Period      string `json:"period"`
	PollMinutes *int   `json:"pollMinutes"`
}

// poll is the time between two refreshes, 0 for none.
func (s settings) poll() time.Duration {
	if s.PollMinutes == nil {
		return 5 * time.Minute
	}
	return time.Duration(max(0, *s.PollMinutes)) * time.Minute
}

func (s settings) period() string { return cmp.Or(s.Period, "14d") }

type ext struct {
	fl    flint
	store store
	api   *client
	now   func() time.Time

	ctx    context.Context // ends at shutdown
	cancel context.CancelFunc
	wg     sync.WaitGroup // requests and questions in the background

	mu       sync.Mutex
	settings settings
	roots    []string
	loads    map[string]*load
	visible  map[string]bool // the panel and the table, while they are on the screen
	timer    *time.Timer     // the next refresh

	// What was read. gen changes when it is about another project or search:
	// an answer that was asked for before then is dropped.
	gen    int
	issues []issue
	read   time.Time // when issues was read
	tried  time.Time // when it was last asked for
	failed error     // what the last try said
	events map[string]*latest
	last   string // the issue whose stack trace was shown last

	files   index
	indexed time.Time
}

// latest is an issue's newest event, as of the time the issue was last seen.
type latest struct {
	seen  time.Time
	event *event
	err   error
}

// load is a request that runs in the background.
type load struct {
	done chan struct{}
	late bool // someone stopped waiting: draw the panel when it is done
}

func newExt(fl flint, dataDir string) *ext {
	ctx, cancel := context.WithCancel(context.Background())
	return &ext{
		fl: fl, store: store{filepath.Join(dataDir, "project.json")}, api: newClient(time.Now), now: time.Now,
		ctx: ctx, cancel: cancel, loads: map[string]*load{}, visible: map[string]bool{}, events: map[string]*latest{},
	}
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("sentry: ") // stderr is Flint's log of the extension
	c := newConn(os.Stdout)
	e := newExt(c, os.Getenv("FLINT_EXTENSION_DATA"))
	if err := c.serve(os.Stdin, e.handle, e.notified); err != nil {
		log.Fatal(err)
	}
	e.stop()
}

// handle answers Flint's requests.
func (e *ext) handle(method string, params json.RawMessage) (any, error) {
	var p struct {
		View, Parent, Item, Action string
		ID                         string
		Args                       struct{ Item string }
		Values                     json.RawMessage
		Settings                   settings
		Roots                      []root
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &rpcError{Code: -32602, Message: err.Error()}
		}
	}
	switch method {
	case "initialize":
		e.mu.Lock()
		e.settings, e.roots = p.Settings, trusted(p.Roots)
		e.mu.Unlock()
		return map[string]any{"contract": 1, "capabilities": map[string]any{}}, nil
	case "shutdown":
		e.stop()
		return nil, nil
	case "view/resolve":
		switch p.View {
		case panelID:
			return e.resolve(p.Parent)
		case tabTable:
			return e.table()
		case tabConnection:
			return e.connectionForm()
		}
		return nil, unknown("view", p.View)
	case "view/action":
		if p.View != panelID && p.View != tabTable {
			return nil, unknown("view", p.View)
		}
		return nil, e.action(p.Item, p.Action)
	case "form/submit":
		if p.View != tabConnection {
			return nil, unknown("view", p.View)
		}
		return e.connect(p.Values)
	case "command/execute":
		switch p.ID {
		case cmdConnect:
			return nil, e.openForm()
		case cmdRefresh:
			e.refresh()
			return nil, nil
		case cmdOpenTable:
			return nil, e.fl.call("window/openTab", map[string]string{"view": tabTable, "key": "issues", "title": "Sentry Issues"}, nil)
		case cmdOpenFrame:
			return nil, e.openFrame(p.Args.Item)
		}
		return nil, unknown("command", p.ID)
	}
	return nil, &rpcError{Code: -32601, Message: "method not found: " + method}
}

func unknown(what, name string) error {
	return &rpcError{Code: -32602, Message: "unknown " + what + " " + name}
}

// notified handles Flint's notifications.
func (e *ext) notified(method string, params json.RawMessage) {
	var p struct {
		View     string
		Visible  bool
		Settings settings
		Roots    []root
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	switch method {
	case "settings/changed":
		e.mu.Lock()
		e.settings = p.Settings
		e.forget()
		e.schedule()
		e.mu.Unlock()
		e.refreshView()
	case "workspace/rootsChanged":
		e.mu.Lock()
		e.roots, e.files = trusted(p.Roots), nil
		e.mu.Unlock()
		e.refreshView()
	case "view/visible":
		if p.View == panelID || p.View == tabTable {
			e.mu.Lock()
			e.visible[p.View] = p.Visible
			e.schedule()
			e.mu.Unlock()
		}
	}
}

type root struct {
	Path    string `json:"path"`
	Trusted bool   `json:"trusted"`
}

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
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cancel()
	e.schedule()
}

// forget drops what was read: it is about another project or search now.
// e.mu is held.
func (e *ext) forget() {
	e.gen++
	e.issues, e.read, e.tried, e.failed, e.last = nil, time.Time{}, time.Time{}, nil, ""
	e.events = map[string]*latest{}
}

// refresh reads the issues again. The list on the screen stays until then.
func (e *ext) refresh() {
	e.mu.Lock()
	e.tried = time.Time{}
	e.mu.Unlock()
	e.refreshView()
}

// refreshView has the panel and the table drawn again.
func (e *ext) refreshView() {
	e.fl.notify("view/refresh", map[string]string{"view": panelID})
	e.fl.notify("view/refresh", map[string]string{"view": tabTable})
}

// schedule sets the timer of the next refresh, or stops it when the issues
// are not on the screen. e.mu is held.
func (e *ext) schedule() {
	if e.timer != nil {
		e.timer.Stop()
		e.timer = nil
	}
	every := e.settings.poll()
	if !e.visible[panelID] && !e.visible[tabTable] || every == 0 || e.ctx.Err() != nil {
		return
	}
	next := every
	if !e.tried.IsZero() {
		next = every - e.now().Sub(e.tried)
	}
	if held := e.api.held(); !held.IsZero() {
		next = max(next, held.Sub(e.now()))
	}
	// Drawing the panel reads the issues, and that sets the next timer.
	e.timer = time.AfterFunc(max(next, fresh), e.refreshView)
}

// background runs fn after the request is answered: a question to the user
// may stay open for longer than Flint waits for an answer.
func (e *ext) background(fn func()) {
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		fn()
	}()
}

// wait runs fn in the background, once at a time for a key, and waits for it.
// It is false when that takes longer than a view may: the panel is drawn
// again when fn is done.
func (e *ext) wait(key string, fn func(ctx context.Context)) bool {
	e.mu.Lock()
	l := e.loads[key]
	if l == nil {
		l = &load{done: make(chan struct{})}
		e.loads[key] = l
		e.background(func() {
			ctx, cancel := context.WithTimeout(e.ctx, requestLimit)
			defer cancel()
			fn(ctx)
			e.mu.Lock()
			delete(e.loads, key)
			late := l.late
			close(l.done)
			e.mu.Unlock()
			if late && e.ctx.Err() == nil {
				e.refreshView()
			}
		})
	}
	e.mu.Unlock()
	t := time.NewTimer(viewWait)
	defer t.Stop()
	select {
	case <-l.done:
		return true
	case <-t.C:
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	select {
	case <-l.done:
		return true
	default:
		l.late = true
		return false
	}
}

// token reads the project's token from the system keyring.
func (e *ext) token(p project) (string, error) {
	var r struct{ Value string }
	if err := e.fl.call("secrets/get", map[string]string{"key": p.secretKey()}, &r); err != nil {
		return "", errors.New("the token can't be read from the system keyring: " + reason(err))
	}
	if r.Value == "" {
		return "", errors.New("the system keyring has no token for this server")
	}
	return r.Value, nil
}

// reason is an error's text without the code of a JSON-RPC error.
func reason(err error) string {
	var re *rpcError
	if errors.As(err, &re) {
		return re.Message
	}
	return err.Error()
}
