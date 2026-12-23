package main

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/flint-ide/extensions/redis/internal/redis"
)

const (
	maxLabel = 200
	maxText  = 2000
)

type action struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type command struct {
	ID   string            `json:"id"`
	Args map[string]string `json:"args"`
}

type item struct {
	ID          string   `json:"id"`
	Label       string   `json:"label"`
	Description string   `json:"description,omitempty"`
	Tooltip     string   `json:"tooltip,omitempty"`
	Icon        string   `json:"icon,omitempty"`
	HasChildren bool     `json:"hasChildren,omitempty"`
	Actions     []action `json:"actions,omitempty"`
	Command     *command `json:"command,omitempty"`
}

// tabData is the data of a value or expiry tab: enough to show it again after
// the extension was stopped for being idle.
type tabData struct {
	Connection string `json:"connection"`
	Key        string `json:"key"` // base64: a key is bytes
}

func (d tabData) key() (string, error) {
	b, err := base64.StdEncoding.DecodeString(d.Key)
	if err != nil {
		return "", errors.New("the tab's key can't be read")
	}
	return string(b), nil
}

func note(text string, actions ...action) map[string]any {
	return map[string]any{"kind": "message", "text": cutText(text), "actions": actions}
}

func cutText(s string) string {
	if r := []rune(s); len(r) > maxText {
		return string(r[:maxText-1]) + "…"
	}
	return s
}

// Item ids: what a row is, the connection, and for a key or a group its hash.
//
//	conn:<connection>  node:<connection>:<hash>  filter:<connection>  more:<connection>
func splitItem(id string) (kind, conn, hash string) {
	kind, rest, _ := strings.Cut(id, ":")
	conn, hash, _ = strings.Cut(rest, ":")
	return kind, conn, hash
}

func open(id string) *command { return &command{ID: cmdOpen, Args: map[string]string{"item": id}} }

// resolve answers view/resolve.
func (e *ext) resolve(ctx context.Context, view, parent, key string, data tabData) (any, error) {
	switch view {
	case panelID:
		if parent == "" {
			return e.connections()
		}
		items, err := e.children(ctx, parent)
		if err != nil {
			return nil, err
		}
		return map[string]any{"kind": "tree", "items": items}, nil
	case tabConnection:
		return e.connectionForm(key)
	case tabFilter:
		return e.filterForm(key)
	case tabExpiry:
		return e.expiryForm(data)
	case tabInfo:
		return e.info(ctx, key)
	case tabValue:
		return e.value(ctx, data)
	}
	return nil, unknown("view", view)
}

func (e *ext) connections() (any, error) {
	all, err := e.store.load()
	if err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return note("Add a Redis server to browse its keys.", action{"add", "Add Connection"}), nil
	}
	items := []item{}
	for _, c := range all {
		mode := "read-only"
		if c.AllowWrites {
			mode = "changes allowed"
		}
		tips := []string{c.address(), mode}
		if c.User != "" {
			tips = append(tips, "user "+c.User)
		}
		if c.TLS {
			tips = append(tips, "TLS")
		}
		desc := c.address()
		if c.inTheClear() {
			desc += " · no TLS"
			tips = append(tips, "The password is sent unencrypted: turn on TLS if the server has it")
		}
		items = append(items, item{
			ID: "conn:" + c.ID, Label: c.Name, Description: desc, Tooltip: strings.Join(tips, " · "), Icon: "database", HasChildren: true,
			Actions: []action{{"refresh", "Refresh Keys"}, {"filter", "Filter Keys…"}, {"info", "Server Info"}, {"edit", "Edit Connection…"}, {"remove", "Remove Connection…"}, {"add", "Add Connection…"}},
		})
	}
	return map[string]any{"kind": "tree", "items": items}, nil
}

// children lists what is under a connection or a group of keys.
func (e *ext) children(ctx context.Context, parent string) ([]item, error) {
	kind, id, hash := splitItem(parent)
	c, err := e.connection(id)
	if err != nil {
		return nil, err
	}
	items := []item{}
	err = e.with(ctx, c, func(l *live, rc *redis.Client) error {
		items = items[:0] // a second run after a lost connection
		if err := e.list(ctx, id, l, rc, kind == "conn"); err != nil {
			return err
		}
		n := l.listing.root
		if kind == "node" {
			if n = l.listing.byHash[hash]; n == nil {
				return nil // a group that is gone
			}
		} else {
			items = append(items, header(id, e.filter(id), l.listing)...)
		}
		shown := n.children[:min(len(n.children), maxChildren)]
		var keys []string
		for _, ch := range shown {
			if !ch.group {
				keys = append(keys, ch.prefix)
			}
		}
		fs, err := keyFacts(ctx, rc, keys)
		if err != nil {
			return err
		}
		sep := e.config().Separator
		for _, ch := range shown {
			if ch.group {
				items = append(items, groupItem(id, ch, sep))
				continue
			}
			items = append(items, keyItem(c, ch, fs[0]))
			fs = fs[1:]
		}
		if left := len(n.children) - len(shown); left > 0 {
			items = append(items, item{ID: "rest:" + id + ":" + hash, Label: fmt.Sprintf("… and %s more: use Filter Keys", number(int64(left)))})
		}
		return nil
	})
	return items, err
}

// list makes sure that the connection's keys were listed. A group shows what
// the last listing has; the connection itself (anew) lists again, which is
// what the panel's Refresh button asks for. Flint asks for the groups at the
// same time, so when the keys changed the panel is drawn once more, from the
// same listing. l.mu is held.
func (e *ext) list(ctx context.Context, id string, l *live, rc *redis.Client, anew bool) error {
	if l.listing != nil && !anew {
		return nil
	}
	if l.listing != nil && time.Now().Before(l.current) {
		l.current = time.Time{} // once: the next time is the user's
		return nil
	}
	s := e.config()
	next := &listing{}
	if err := next.scan(ctx, rc, e.filter(id), s.Separator, max(l.want, s.MaxKeys)); err != nil {
		return err
	}
	old := l.listing
	l.listing = next
	if old != nil && !slices.Equal(old.keys, next.keys) {
		e.redraw(l)
	}
	return nil
}

// redraw has the panel drawn from the listing there is. l.mu is held.
func (e *ext) redraw(l *live) {
	l.current = time.Now().Add(5 * time.Second)
	e.refreshView()
}

// header are the rows above a connection's keys: the filter, and what the
// listing left out.
func header(id, filter string, l *listing) []item {
	var out []item
	if filter != "" {
		it := "filter:" + id
		out = append(out, item{ID: it, Label: "Filter: " + text(filter, maxLabel), Description: plural(int64(len(l.keys)), "key"), Icon: "search", Command: open(it), Actions: []action{{"filter", "Change Filter…"}, {"clear", "Clear Filter"}}})
	}
	if !l.complete() {
		it := "more:" + id
		out = append(out, item{ID: it, Label: "Load more keys", Description: fmt.Sprintf("%s of %s read", number(int64(len(l.keys))), number(l.total)), Tooltip: "Only a part of the database was listed. Click to go on, or use Filter Keys.", Command: open(it)})
	} else if len(l.keys) == 0 {
		out = append(out, item{ID: "empty:" + id, Label: "No keys"})
	}
	return out
}

func groupItem(conn string, n *node, separator string) item {
	return item{
		ID: "node:" + conn + ":" + n.hash(), Label: cmp.Or(text(n.label, maxLabel), "(empty)") + text(separator, 10), Description: number(int64(n.keys)),
		Tooltip: plural(int64(n.keys), "key") + " starting with " + text(n.prefix, 500), Icon: "files", HasChildren: true,
	}
}

func keyItem(c connection, n *node, f facts) item {
	id := "node:" + c.ID + ":" + n.hash()
	acts := []action{{"open", "Open Value"}}
	if c.AllowWrites {
		acts = append(acts, action{"expiry", "Set Expiry…"}, action{"delete", "Delete Key…"})
	}
	return item{
		ID: id, Label: cmp.Or(text(n.label, maxLabel), "(empty)"), Description: f.describe(),
		Tooltip: text(n.prefix, 1000) + "\n" + f.describe(), Command: open(id), Actions: acts,
	}
}

// key finds a key of the last listing by its item.
func (e *ext) key(id, hash string) (string, bool) {
	l := e.liveOf(id)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.listing == nil {
		return "", false
	}
	n := l.listing.byHash[hash]
	if n == nil || n.group {
		return "", false
	}
	return n.prefix, true
}

func (e *ext) value(ctx context.Context, d tabData) (any, error) {
	c, key, err := e.tabKey(d)
	if err != nil {
		return note(sentence(err)), nil
	}
	var out any
	err = e.with(ctx, c, func(_ *live, rc *redis.Client) (err error) {
		out, err = valueTable(ctx, rc, key)
		return err
	})
	return out, err
}

func (e *ext) tabKey(d tabData) (connection, string, error) {
	if d.Connection == "" {
		return connection{}, "", errors.New("open a key from the Redis panel")
	}
	c, err := e.connection(d.Connection)
	if err != nil {
		return connection{}, "", err
	}
	key, err := d.key()
	return c, key, err
}

func (e *ext) info(ctx context.Context, id string) (any, error) {
	c, err := e.connection(id)
	if err != nil {
		return note(sentence(err)), nil
	}
	var out any
	err = e.with(ctx, c, func(_ *live, rc *redis.Client) error {
		r, err := rc.Do(ctx, "INFO")
		out = infoTable(r.Str)
		return err
	})
	return out, err
}

func sentence(err error) string {
	s := reason(err)
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

// reason is an error's text without the code of a JSON-RPC error.
func reason(err error) string {
	var re *rpcError
	if errors.As(err, &re) {
		return re.Message
	}
	return err.Error()
}

// explain says what an error of the server or the network means here. The
// server's own words are untrusted text.
func explain(err error) error {
	var refused redis.Error
	var ne net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return errors.New("the server didn't answer in time")
	case errors.Is(err, context.Canceled):
		return errors.New("stopped")
	case !errors.As(err, &refused):
		return err
	case strings.HasPrefix(string(refused), "NOAUTH"):
		return errors.New("the server wants a password")
	case strings.HasPrefix(string(refused), "WRONGPASS"), strings.Contains(string(refused), "invalid password"):
		return errors.New("the server refused the user or password")
	case strings.Contains(string(refused), "without any password configured"), strings.Contains(string(refused), "no password is set"):
		return errors.New("the server has no password: leave it empty")
	case strings.HasPrefix(string(refused), "MOVED"), strings.HasPrefix(string(refused), "ASK "):
		return errors.New("the key is on another node of the cluster: add a connection to that node")
	}
	return errors.New("the server says: " + text(string(refused), 500))
}
