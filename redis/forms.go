package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/flint-ide/extensions/redis/internal/redis"
)

// newID makes a connection's id: also the key of the tab that adds it, so the
// form that saved it goes on as the form that edits it.
func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b) // never fails
	return "r" + hex.EncodeToString(b)
}

// accepted is form/submit's answer.
type accepted struct {
	Errors  map[string]string `json:"errors,omitempty"`
	Error   string            `json:"error,omitempty"`
	Message string            `json:"message,omitempty"`
}

func (e *ext) openForm(id, title string) error {
	return e.fl.call("window/openTab", map[string]string{"view": tabConnection, "key": id, "title": title}, nil)
}

type fieldSpec map[string]any

func (e *ext) connectionForm(id string) (any, error) {
	c, err := e.connection(id)
	if errors.Is(err, errGone) {
		c, err = connection{Host: "localhost", Port: 6379}, nil
	}
	if err != nil {
		return nil, err
	}
	password := fieldSpec{"id": "password", "type": "string", "title": "Password", "secret": true, "maxLength": 4096, "description": "Kept in the system keyring."}
	if c.HasPassword {
		password["placeholder"] = "Unchanged"
		password["description"] = "Kept in the system keyring. Leave it empty to keep the saved one."
	}
	fields := []fieldSpec{
		{"id": "name", "type": "string", "title": "Name", "required": true, "maxLength": 60, "value": c.Name, "placeholder": "Staging"},
		{"id": "host", "type": "string", "title": "Host", "required": true, "maxLength": 254, "value": c.Host},
		{"id": "port", "type": "integer", "title": "Port", "minimum": 1, "maximum": 65535, "default": 6379, "value": c.Port},
		{"id": "db", "type": "integer", "title": "Database", "minimum": 0, "maximum": maxDB, "default": 0, "value": c.DB},
		{"id": "user", "type": "string", "title": "User", "maxLength": 256, "value": c.User, "description": "Empty for the default user."},
		password,
	}
	if c.HasPassword {
		fields = append(fields, fieldSpec{"id": "forget", "type": "boolean", "title": "Forget the saved password"})
	}
	fields = append(fields,
		fieldSpec{"id": "tls", "type": "boolean", "title": "TLS", "value": c.TLS, "description": "Encrypts the connection and verifies the server's certificate and name."},
		fieldSpec{"id": "allowWrites", "type": "boolean", "title": "Allow changes", "value": c.AllowWrites, "description": "Adds Set Expiry and Delete Key to the keys of this connection. Each asks first. Without it the extension refuses every command that writes."},
		fieldSpec{"id": "test", "type": "boolean", "title": "Connect before saving", "default": true},
	)
	return map[string]any{"kind": "form", "id": "connection", "submit": "Save", "fields": fields, "description": "A Redis server, or one that speaks its protocol, such as Valkey."}, nil
}

func (e *ext) filterForm(id string) (any, error) {
	if _, err := e.connection(id); err != nil {
		return note(sentence(err)), nil
	}
	return map[string]any{"kind": "form", "id": "filter", "submit": "Filter", "fields": []fieldSpec{
		{"id": "pattern", "type": "string", "title": "Keys that match", "maxLength": 500, "value": e.filter(id), "placeholder": "user:*:profile", "description": "* is any text, ? one character, [ab] one of these. Upper and lower case differ. Empty shows every key."},
	}}, nil
}

func (e *ext) expiryForm(d tabData) (any, error) {
	c, key, err := e.tabKey(d)
	switch {
	case err != nil:
		return note(sentence(err)), nil
	case !c.AllowWrites:
		return note("This connection is read-only."), nil
	}
	return map[string]any{"kind": "form", "id": "expiry", "submit": "Set Expiry", "description": "When " + text(key, 200) + " expires, the server deletes it.", "fields": []fieldSpec{
		{"id": "seconds", "type": "integer", "title": "Expires in (seconds)", "minimum": 0, "maximum": maxExpiry, "default": 3600, "description": "0 removes the expiry: the key stays until it is deleted."},
	}}, nil
}

const maxExpiry = 10 * 365 * 24 * 3600

// submit answers form/submit.
func (e *ext) submit(ctx context.Context, view, key string, values json.RawMessage) (any, error) {
	switch view {
	case tabConnection:
		return e.saveConnection(ctx, key, values)
	case tabFilter:
		var v struct{ Pattern string }
		if err := json.Unmarshal(values, &v); err != nil {
			return nil, err
		}
		if err := e.setFilter(key, v.Pattern); err != nil {
			return nil, err
		}
		return accepted{Message: "The panel shows the keys that match."}, nil
	case tabExpiry:
		var v struct{ Seconds int64 }
		if err := json.Unmarshal(values, &v); err != nil {
			return nil, err
		}
		return e.submitExpiry(key, v.Seconds)
	}
	return nil, unknown("view", view)
}

func (e *ext) setFilter(id, pattern string) error {
	if _, err := e.connection(id); err != nil {
		return err
	}
	e.mu.Lock()
	e.filters[id] = pattern
	e.mu.Unlock()
	e.refresh(id)
	return nil
}

func (e *ext) saveConnection(ctx context.Context, id string, values json.RawMessage) (any, error) {
	var v struct {
		Name, Host, User, Password     string
		Port, DB                       int
		TLS, AllowWrites, Forget, Test bool
	}
	if err := json.Unmarshal(values, &v); err != nil {
		return nil, err
	}
	if !idPattern.MatchString(id) {
		return nil, unknown("connection", id)
	}
	all, err := e.store.load()
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(all, func(c connection) bool { return c.ID == id })
	c := connection{ID: id, Name: strings.TrimSpace(v.Name), Host: strings.TrimSpace(v.Host), Port: v.Port, DB: v.DB, User: v.User, TLS: v.TLS, AllowWrites: v.AllowWrites}
	if bad := c.check(); len(bad) > 0 {
		return accepted{Errors: bad}, nil
	}
	if at < 0 && len(all) >= maxConnections {
		return accepted{Error: fmt.Sprintf("There are %d connections already; remove one first.", maxConnections)}, nil
	}
	had := at >= 0 && all[at].HasPassword
	c.HasPassword = v.Password != "" || had && !v.Forget
	password := v.Password
	if password == "" && c.HasPassword && v.Test {
		if password, err = e.password(c); err != nil {
			return accepted{Errors: map[string]string{"password": reason(err)}}, nil
		}
	}
	if v.Test {
		if err := try(ctx, c.options(password)); err != nil {
			return accepted{Error: "Not saved: " + reason(explain(err))}, nil
		}
	}
	switch {
	case v.Password != "":
		if err := e.fl.call("secrets/set", map[string]string{"key": c.secretKey(), "value": v.Password}, nil); err != nil {
			return accepted{Errors: map[string]string{"password": "can't be kept in the system keyring: " + reason(err)}}, nil
		}
	case had && !c.HasPassword:
		if err := e.fl.call("secrets/delete", map[string]string{"key": c.secretKey()}, nil); err != nil {
			return accepted{Errors: map[string]string{"forget": "the system keyring refused: " + reason(err)}}, nil
		}
	}
	if at < 0 {
		all = append(all, c)
	} else {
		all[at] = c
	}
	if err := e.store.save(all); err != nil {
		return nil, err
	}
	e.disconnect(id)
	e.refreshView()
	return accepted{Message: "Saved. The keys are in the Redis panel."}, nil
}

// try connects once.
func try(ctx context.Context, o redis.Options) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c, err := redis.Dial(ctx, o)
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = c.Do(ctx, "PING")
	return err
}

// disconnect forgets what is known of a connection: its settings changed.
func (e *ext) disconnect(id string) {
	e.mu.Lock()
	l := e.live[id]
	delete(e.live, id)
	e.mu.Unlock()
	if l != nil {
		l.mu.Lock()
		l.close()
		l.mu.Unlock()
	}
}
