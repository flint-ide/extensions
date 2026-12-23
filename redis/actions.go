package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/flint-ide/extensions/redis/internal/redis"
)

var errItemGone = errors.New("this isn't in the last listing any more: refresh the keys")

// action answers view/action.
func (e *ext) action(ctx context.Context, it, act string) error {
	if act == "add" {
		return e.openForm(newID(), "New Redis Connection")
	}
	kind, id, _ := splitItem(it)
	c, err := e.connection(id)
	if err != nil {
		e.refreshView()
		return err
	}
	switch kind + "/" + act {
	case "conn/refresh":
		e.refresh(id)
		return nil
	case "conn/filter", "filter/filter":
		return e.openTab(tabFilter, id, "Filter "+c.Name, nil)
	case "filter/clear":
		return e.setFilter(id, "")
	case "conn/info":
		return e.openTab(tabInfo, id, c.Name+" Info", nil)
	case "conn/edit":
		return e.openForm(id, "Edit "+c.Name)
	case "conn/remove":
		e.background(func() { e.remove(c) })
		return nil
	case "node/open":
		return e.open(ctx, it)
	case "node/expiry", "node/delete":
		return e.change(c, it, act)
	}
	return unknown("action", act)
}

func (e *ext) openTab(view, key, title string, data any) error {
	params := map[string]any{"view": view, "key": key, "title": title}
	if data != nil {
		params["data"] = data
	}
	return e.fl.call("window/openTab", params, nil)
}

// open is the command behind a click: a key's value in a tab, more keys, or
// the filter. From the palette, without an item, the key opened last.
func (e *ext) open(ctx context.Context, it string) error {
	if it == "" {
		e.mu.Lock()
		it = e.last
		e.mu.Unlock()
		if it == "" {
			return errors.New("choose a key in the Redis panel first")
		}
	}
	kind, id, _ := splitItem(it)
	switch kind {
	case "filter":
		return e.action(ctx, it, "filter")
	case "more":
		return e.more(ctx, id)
	case "node":
		return e.openKey(tabValue, it, "")
	}
	return unknown("item", it)
}

// openKey opens a tab about a key.
func (e *ext) openKey(view, it, title string) error {
	_, id, hash := splitItem(it)
	key, ok := e.key(id, hash)
	if !ok {
		return errItemGone
	}
	e.mu.Lock()
	e.last = it
	e.mu.Unlock()
	d := tabData{Connection: id, Key: base64.StdEncoding.EncodeToString([]byte(key))}
	if len(d.Key) > 48<<10 {
		return errors.New("the key's name is too long for a tab")
	}
	return e.openTab(view, it, title+text(key, 80), d)
}

func (e *ext) more(ctx context.Context, id string) error {
	c, err := e.connection(id)
	if err != nil {
		return err
	}
	s := e.config()
	return e.with(ctx, c, func(l *live, rc *redis.Client) error {
		next := &listing{}
		if l.listing != nil {
			*next = *l.listing // go on where it stopped
		}
		if err := next.scan(ctx, rc, e.filter(id), s.Separator, len(next.keys)+s.MaxKeys); err != nil {
			return err
		}
		l.listing, l.want = next, len(next.keys)
		e.redraw(l)
		return nil
	})
}

// remove asks, and forgets a connection and its password.
func (e *ext) remove(c connection) {
	if !e.confirm(fmt.Sprintf("Remove the connection %s? Nothing on the server changes.", c.Name), "Remove") {
		return
	}
	if c.HasPassword {
		if err := e.fl.call("secrets/delete", map[string]string{"key": c.secretKey()}, nil); err != nil {
			e.toast("error", "The password couldn't be removed from the system keyring: "+reason(err))
			return
		}
	}
	all, err := e.store.load()
	if err == nil {
		err = e.store.save(slices.DeleteFunc(all, func(o connection) bool { return o.ID == c.ID }))
	}
	if err != nil {
		e.toast("error", "The connection couldn't be removed: "+err.Error())
		return
	}
	e.disconnect(c.ID)
	e.refreshView()
}

// change starts Set Expiry or Delete Key. The menu offers them only for a
// connection that allows changes; the check here, and the one in the client,
// don't depend on the menu.
func (e *ext) change(c connection, it, act string) error {
	if !c.AllowWrites {
		return redis.ErrReadOnly
	}
	if act == "expiry" {
		return e.openKey(tabExpiry, it, "Expiry of ")
	}
	_, id, hash := splitItem(it)
	key, ok := e.key(id, hash)
	if !ok {
		return errItemGone
	}
	e.background(func() {
		e.write(c, it, fmt.Sprintf("Delete the key %s from %s (%s)? This can't be undone.", text(key, 300), c.Name, c.address()), "Delete",
			redis.Cmd("UNLINK", key), "Deleted "+text(key, 200)+".")
	})
	return nil
}

func (e *ext) submitExpiry(it string, seconds int64) (any, error) {
	_, id, hash := splitItem(it)
	c, err := e.connection(id)
	if err != nil {
		return nil, err
	}
	if !c.AllowWrites {
		return accepted{Error: "This connection is read-only."}, nil
	}
	if seconds < 0 || seconds > maxExpiry {
		return accepted{Errors: map[string]string{"seconds": fmt.Sprintf("must be 0 to %d", maxExpiry)}}, nil
	}
	key, ok := e.key(id, hash)
	if !ok {
		return accepted{Error: "The key isn't in the last listing any more: refresh the keys and open this again."}, nil
	}
	name, where := text(key, 300), c.Name+" ("+c.address()+")"
	question := fmt.Sprintf("Let the key %s in %s live on without an expiry?", name, where)
	cmd, done := redis.Cmd("PERSIST", key), "The key has no expiry now."
	if seconds > 0 {
		in := span(time.Duration(seconds) * time.Second)
		question = fmt.Sprintf("Let the key %s in %s expire in %s? The server deletes it then.", name, where, in)
		cmd, done = redis.Cmd("PEXPIRE", key, seconds*1000), "The key expires in "+in+"."
	}
	e.background(func() { e.write(c, it, question, "Set Expiry", cmd, done) })
	return accepted{Message: "Answer the question to set it."}, nil
}

// write asks, sends one command that changes a key and shows the result.
func (e *ext) write(c connection, it, question, yes string, cmd redis.Command, done string) {
	if !e.confirm(question, yes) {
		return
	}
	ctx, cancel := context.WithTimeout(e.ctx, requestLimit)
	defer cancel()
	// The connection may have become read-only while the question was open.
	c, err := e.connection(c.ID)
	var changed int64
	if err == nil {
		err = e.with(ctx, c, func(_ *live, rc *redis.Client) error {
			rs, err := rc.Pipeline(ctx, []redis.Command{cmd})
			if err != nil {
				return err
			}
			changed = rs[0].Int
			return rs[0].Err
		})
	}
	switch {
	case err != nil:
		e.toast("error", "The change failed: "+reason(err))
		return
	case changed == 0:
		done = "Nothing to change: the key is gone, or it had no expiry."
	}
	e.toast("info", done)
	e.refresh(c.ID)
	e.fl.notify("view/refresh", map[string]string{"view": tabValue, "key": it})
}

// confirm asks the user with a native question; false when they cancel.
func (e *ext) confirm(question, yes string) bool {
	var r struct {
		Action string `json:"action"`
	}
	err := e.fl.call("window/showMessageRequest", map[string]any{"type": "warning", "message": question, "actions": []string{yes}}, &r)
	if err != nil {
		log.Printf("confirmation: %v", err)
		return false
	}
	return r.Action == yes
}
