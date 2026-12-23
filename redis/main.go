// Command redis-ext is Flint's Redis extension: a panel with the keys of your
// servers by prefix, their values in tabs, and, for a connection that allows
// it, deleting a key and setting its expiry. It speaks the Redis protocol
// itself (internal/redis, standard library only) and only sends the commands
// on that package's list.
//
// Build it next to its manifest and install the folder from Flint
// (Install Extension from Folder…):
//
//	go build -o redis-ext .
package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/flint-ide/extensions/redis/internal/redis"
)

// Ids from flint-extension.json.
const (
	panelID        = "flint.redis.keys"
	tabConnection  = "flint.redis.connection"
	tabFilter      = "flint.redis.filter"
	tabExpiry      = "flint.redis.expiry"
	tabValue       = "flint.redis.value"
	tabInfo        = "flint.redis.info"
	cmdAdd         = "flint.redis.add"
	cmdRefresh     = "flint.redis.refresh"
	cmdOpen        = "flint.redis.open"
	toolKeyspace   = "keyspace"
	viewLimit      = 4500 * time.Millisecond // Flint waits 5 s for a view
	requestLimit   = 25 * time.Second        // and 30 s for a submit or an action
	idleConnection = time.Minute
)

// flint is the other side of the connection: *conn, or a fake in tests.
type flint interface {
	notify(method string, params any)
	call(method string, params, result any) error
}

// settings are the extension's settings (Settings ▸ Redis).
type settings struct {
	Separator string `json:"separator"`
	MaxKeys   int    `json:"maxKeys"`
}

// normalize keeps the settings in the bounds of the manifest's schema.
func (s settings) normalize() settings {
	if s.MaxKeys == 0 {
		s.MaxKeys = 10_000
	}
	s.MaxKeys = max(100, min(100_000, s.MaxKeys))
	return s
}

type ext struct {
	fl    flint
	store store

	ctx    context.Context // ends at shutdown
	cancel context.CancelFunc
	wg     sync.WaitGroup // actions waiting for the user's answer

	mu       sync.Mutex
	settings settings
	live     map[string]*live // connection id → its state
	filters  map[string]string
	last     string // the item of the key opened last
}

// live is what is known of a connection while the extension runs. Its lock is
// held while it talks to the server: one command after the other.
type live struct {
	mu      sync.Mutex
	client  *redis.Client
	idle    *time.Timer
	listing *listing
	// want is how many keys were asked for with Load more keys (0: the setting).
	want int
	// current: until then the listing is new enough to draw the connection
	// without another scan.
	current time.Time
}

func newExt(fl flint, dataDir string) *ext {
	ctx, cancel := context.WithCancel(context.Background())
	return &ext{fl: fl, store: store{filepath.Join(dataDir, "connections.json")}, ctx: ctx, cancel: cancel, settings: settings{Separator: ":"}.normalize(), live: map[string]*live{}, filters: map[string]string{}}
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("redis: ") // stderr is Flint's log of the extension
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
		View, Parent, Key, Item, Action string
		ID, Name                        string
		Args                            struct{ Item string }
		Arguments                       struct{ Connection, Pattern string }
		Data                            tabData
		Values                          json.RawMessage
		Settings                        settings
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &rpcError{Code: -32602, Message: err.Error()}
		}
	}
	switch method {
	case "initialize":
		e.mu.Lock()
		e.settings = p.Settings.normalize()
		e.mu.Unlock()
		return map[string]any{"contract": 1, "capabilities": map[string]any{}}, nil
	case "shutdown":
		e.stop()
		return nil, nil
	case "view/resolve":
		ctx, cancel := context.WithTimeout(e.ctx, viewLimit)
		defer cancel()
		return e.resolve(ctx, p.View, p.Parent, p.Key, p.Data)
	case "view/action":
		if p.View != panelID {
			return nil, unknown("view", p.View)
		}
		ctx, cancel := context.WithTimeout(e.ctx, requestLimit)
		defer cancel()
		return nil, e.action(ctx, p.Item, p.Action)
	case "form/submit":
		ctx, cancel := context.WithTimeout(e.ctx, requestLimit)
		defer cancel()
		return e.submit(ctx, p.View, p.Key, p.Values)
	case "command/execute":
		ctx, cancel := context.WithTimeout(e.ctx, requestLimit)
		defer cancel()
		switch p.ID {
		case cmdAdd:
			return nil, e.openForm(newID(), "New Redis Connection")
		case cmdRefresh:
			e.refresh("")
			return nil, nil
		case cmdOpen:
			return nil, e.open(ctx, p.Args.Item)
		}
		return nil, unknown("command", p.ID)
	case "agentTool/call":
		if p.Name != toolKeyspace {
			return nil, unknown("tool", p.Name)
		}
		ctx, cancel := context.WithTimeout(e.ctx, requestLimit)
		defer cancel()
		out, err := e.keyspace(ctx, p.Arguments.Connection, p.Arguments.Pattern)
		if err != nil {
			return nil, err
		}
		return map[string]string{"text": out}, nil
	}
	return nil, &rpcError{Code: -32601, Message: "method not found: " + method}
}

func unknown(what, name string) error {
	return &rpcError{Code: -32602, Message: "unknown " + what + " " + name}
}

// notified handles Flint's notifications.
func (e *ext) notified(method string, params json.RawMessage) {
	if method != "settings/changed" {
		return
	}
	var p struct{ Settings settings }
	if json.Unmarshal(params, &p) == nil {
		e.mu.Lock()
		e.settings = p.Settings.normalize()
		e.mu.Unlock()
		e.refresh("")
	}
}

// stop closes the connections and ends the background work (shutdown, or
// stdin closed).
func (e *ext) stop() {
	e.cancel()
	e.mu.Lock()
	all := e.live
	e.live = map[string]*live{}
	e.mu.Unlock()
	for _, l := range all {
		l.mu.Lock()
		l.close()
		l.mu.Unlock()
	}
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

// refresh forgets what was listed, of one connection or ("") of all, and has
// the panel drawn again.
func (e *ext) refresh(id string) {
	e.mu.Lock()
	var some []*live
	for k, l := range e.live {
		if id == "" || k == id {
			some = append(some, l)
		}
	}
	e.mu.Unlock()
	for _, l := range some {
		l.mu.Lock()
		l.listing = nil
		l.mu.Unlock()
	}
	e.refreshView()
}

func (e *ext) refreshView() { e.fl.notify("view/refresh", map[string]string{"view": panelID}) }

func (e *ext) toast(kind, msg string) {
	e.fl.notify("window/showMessage", map[string]string{"type": kind, "message": text(msg, 1000)})
}

func (e *ext) config() settings {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.settings
}

// filter is the pattern the user set for a connection's keys ("" for all).
func (e *ext) filter(id string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.filters[id]
}

// connection finds a saved connection.
func (e *ext) connection(id string) (connection, error) {
	all, err := e.store.load()
	if err != nil {
		return connection{}, err
	}
	i := slices.IndexFunc(all, func(c connection) bool { return c.ID == id })
	if i < 0 {
		return connection{}, errGone
	}
	return all[i], nil
}

var errGone = errors.New("the connection was removed")

func (e *ext) liveOf(id string) *live {
	e.mu.Lock()
	defer e.mu.Unlock()
	l := e.live[id]
	if l == nil {
		l = &live{}
		e.live[id] = l
	}
	return l
}

// password reads a connection's password from the system keyring.
func (e *ext) password(c connection) (string, error) {
	if !c.HasPassword {
		return "", nil
	}
	var r struct{ Value string }
	if err := e.fl.call("secrets/get", map[string]string{"key": c.secretKey()}, &r); err != nil {
		return "", errors.New("the password can't be read from the system keyring: " + reason(err))
	}
	if r.Value == "" {
		return "", errors.New("the system keyring has no password for this connection")
	}
	return r.Value, nil
}

// with runs fn with a client of the connection, which stays connected for a
// minute. A server may have closed an idle connection: then fn runs once more
// with a new one.
func (e *ext) with(ctx context.Context, c connection, fn func(l *live, rc *redis.Client) error) error {
	l := e.liveOf(c.ID)
	l.mu.Lock()
	defer l.mu.Unlock()
	reused := l.client != nil
	for {
		if l.client == nil {
			pw, err := e.password(c)
			if err != nil {
				return err
			}
			if l.client, err = redis.Dial(ctx, c.options(pw)); err != nil {
				return explain(err)
			}
		}
		err := fn(l, l.client)
		if l.client.Broken() {
			l.close()
			if reused && ctx.Err() == nil {
				reused = false
				continue
			}
		}
		if l.client != nil {
			l.keep(idleConnection)
		}
		if err != nil {
			return explain(err)
		}
		return nil
	}
}

// close ends the client; l.mu is held.
func (l *live) close() {
	if l.idle != nil {
		l.idle.Stop()
		l.idle = nil
	}
	if l.client != nil {
		l.client.Close()
		l.client = nil
	}
}

// keep closes the client when it isn't used for d; l.mu is held.
func (l *live) keep(d time.Duration) {
	if l.idle != nil {
		l.idle.Reset(d)
		return
	}
	l.idle = time.AfterFunc(d, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.close()
	})
}
