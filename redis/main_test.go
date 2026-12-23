package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/flint-ide/extensions/redis/internal/redis"
)

var testData = [][]string{
	{"SET", "config", `{"beta":true,"limits":[1]}`},
	{"HSET", "user:1:profile", "name", "Ann"},
	{"HSET", "user:10:profile", "name", "Bob"},
	{"SET", "user:2:visits", "7"},
	{"SET", "user:2:note", "one\ntwo\x1b[31m"},
	{"RPUSH", "queue", "a", "b\x00"},
	{"SADD", "tags", "red"},
	{"ZADD", "board", "10.5", "ann"},
	{"ZADD", "board", "inf", "bob"},
	{"XADD", "events", "1760000000000-0", "type", "login"},
	{"SET", "bin", "\x00\xffPNG"},
	{"SET", "odd\u202ekey\n", "x"},
}

// The same browsing against the server in memory and a real redis-server.
func TestBrowse(t *testing.T) {
	for name, start := range map[string]func(t *testing.T) int{
		"in memory":    func(t *testing.T) int { return newMiniRedis(t, "").port() },
		"redis-server": realRedis,
	} {
		t.Run(name, func(t *testing.T) {
			port := start(t)
			seed(t, port, testData...)
			seed(t, port, []string{"PEXPIRE", "user:2:visits", "7500000"})
			e, f := newTestExt(t)
			connect(t, e, "r1", map[string]any{"port": port})
			top := resolve(t, e, "")
			if len(top) != 1 || top[0].Label != "Test" || top[0].Description != fmt.Sprintf("127.0.0.1:%d · db 0", port) {
				t.Fatalf("connections = %+v", top)
			}
			keys := resolve(t, e, top[0].ID)
			want := []string{"user:", "bin", "board", "config", "events", `odd\u202ekey\n`, "queue", "tags"}
			if got := labels(keys); !slices.Equal(got, want) {
				t.Fatalf("keys = %q\nwant %q", got, want)
			}
			users := find(t, keys, "user:")
			if users.Description != "4" || !users.HasChildren {
				t.Errorf("group = %+v", users)
			}
			in := resolve(t, e, users.ID)
			if got := labels(in); !slices.Equal(got, []string{"2:", "1:profile", "10:profile"}) {
				t.Errorf("under user: %q", got)
			}
			two := resolve(t, e, find(t, in, "2:").ID)
			if d := find(t, two, "visits").Description; !strings.HasPrefix(d, "string · 1 byte · expires in 2 h") {
				t.Errorf("visits: %q", d)
			}
			for _, tt := range []struct {
				items      []item
				key, about string
				cols       []string
				rows       [][]string
			}{
				{keys, "config", "string · 26 bytes", []string{"line", "value"}, [][]string{{"1", "{"}, {"2", `  "beta": true,`}, {"3", `  "limits": [`}, {"4", "    1"}, {"5", "  ]"}, {"6", "}"}}},
				{two, "note", "string · 12 bytes", []string{"line", "value"}, [][]string{{"00000000", "6f 6e 65 0a 74 77 6f 1b 5b 33 31 6d", "one.two.[31m"}}},
				{in, "1:profile", "hash · 1 field", []string{"field", "value"}, [][]string{{"name", "Ann"}}},
				{keys, "queue", "list · 2 items", []string{"index", "value"}, [][]string{{"0", "a"}, {"1", `b\x00`}}},
				{keys, "tags", "set · 1 member", []string{"member"}, [][]string{{"red"}}},
				{keys, "board", "zset · 2 members", []string{"rank", "score", "member"}, [][]string{{"0", "10.5", "ann"}, {"1", "inf", "bob"}}},
				{keys, "events", "stream · 1 entry", []string{"id", "time", "fields"}, [][]string{{"1760000000000-0", "2025-10-09T08:53:20Z", "type=login"}}},
				{keys, "bin", "string · 5 bytes", []string{"offset", "hex", "text"}, [][]string{{"00000000", "00 ff 50 4e 47", "..PNG"}}},
			} {
				if tt.key == "note" {
					tt.cols = []string{"offset", "hex", "text"} // it holds an escape character
				}
				it := find(t, tt.items, tt.key)
				if it.Description != tt.about {
					t.Errorf("%s: %q, want %q", tt.key, it.Description, tt.about)
				}
				cols, rows := openTable(t, e, f, it)
				if !slices.Equal(cols, tt.cols) || !reflect.DeepEqual(rows, tt.rows) {
					t.Errorf("%s: %q\n%q", tt.key, cols, rows)
				}
			}

			// The filter goes to SCAN's MATCH; the note about it opens it again.
			if err := act(t, e, top[0].ID, "filter"); err != nil || f.last("window/openTab")["view"] != tabFilter {
				t.Fatalf("filter: %v", err)
			}
			if _, err := request(t, e, "form/submit", map[string]any{"view": tabFilter, "key": "r1", "values": map[string]string{"pattern": "user:1*"}}); err != nil {
				t.Fatal(err)
			}
			keys = resolve(t, e, top[0].ID)
			if got := labels(keys); !slices.Equal(got, []string{"Filter: user:1*", "user:"}) {
				t.Errorf("filtered: %q", got)
			}
			if err := act(t, e, keys[0].ID, "clear"); err != nil {
				t.Fatal(err)
			}
			if got := resolve(t, e, top[0].ID); len(got) != len(want) {
				t.Errorf("after Clear Filter: %q", labels(got))
			}

			res, err := request(t, e, "view/resolve", map[string]string{"view": tabInfo, "key": "r1"})
			if err != nil || !strings.Contains(fmt.Sprint(res), "redis_version") {
				t.Errorf("info = %v, %v", res, err)
			}
			out, err := request(t, e, "agentTool/call", map[string]any{"name": toolKeyspace, "arguments": map[string]string{}})
			if err != nil {
				t.Fatal(err)
			}
			if s := out["text"].(string); !strings.Contains(s, "user:*:profile | hash | 2 | 1 field | 0") || strings.Contains(s, "Ann") || strings.Contains(s, "beta") {
				t.Errorf("keyspace = %s", s)
			}
		})
	}
}

// Changes need the connection's own permission, and an answer to a question.
func TestChanges(t *testing.T) {
	for name, start := range map[string]func(t *testing.T) int{
		"in memory":    func(t *testing.T) int { return newMiniRedis(t, "").port() },
		"redis-server": realRedis,
	} {
		t.Run(name, func(t *testing.T) {
			port := start(t)
			seed(t, port, []string{"SET", "a", "1"}, []string{"SET", "b", "2"})
			e, f := newTestExt(t)
			connect(t, e, "r1", map[string]any{"port": port, "allowWrites": true})
			a := find(t, resolve(t, e, "conn:r1"), "a")
			describe := func(key string) string { return find(t, resolve(t, e, "conn:r1"), key).Description }

			// Cancelling changes nothing.
			if err := act(t, e, a.ID, "delete"); err != nil {
				t.Fatal(err)
			}
			e.wg.Wait()
			if q := f.last("window/showMessageRequest")["message"].(string); !strings.Contains(q, "Delete the key a from Test (127.0.0.1:") {
				t.Errorf("question = %q", q)
			}
			if got := describe("a"); got != "string · 1 byte" {
				t.Errorf("after Cancel: %q", got)
			}

			expiry := func(seconds int) {
				t.Helper()
				if err := act(t, e, a.ID, "expiry"); err != nil {
					t.Fatal(err)
				}
				tab := f.last("window/openTab")
				if res, err := request(t, e, "view/resolve", map[string]any{"view": tab["view"], "key": tab["key"], "data": tab["data"]}); err != nil || res["kind"] != "form" {
					t.Fatalf("form = %v, %v", res, err)
				}
				res, err := request(t, e, "form/submit", map[string]any{"view": tab["view"], "key": tab["key"], "values": map[string]int{"seconds": seconds}})
				if err != nil || res["error"] != nil || res["errors"] != nil {
					t.Fatalf("submit = %v, %v", res, err)
				}
				e.wg.Wait()
			}
			f.yes = "Set Expiry"
			expiry(120)
			if got := describe("a"); !strings.Contains(got, "expires in") {
				t.Errorf("after Set Expiry: %q", got)
			}
			expiry(0)
			if got := describe("a"); strings.Contains(got, "expires in") {
				t.Errorf("after removing the expiry: %q", got)
			}
			f.yes = "Delete"
			if err := act(t, e, a.ID, "delete"); err != nil {
				t.Fatal(err)
			}
			e.wg.Wait()
			if got := labels(resolve(t, e, "conn:r1")); !slices.Equal(got, []string{"b"}) {
				t.Errorf("after Delete: %q", got)
			}

			// The connection becomes read-only while the question is open.
			b := find(t, resolve(t, e, "conn:r1"), "b")
			f.asked = func() {
				all, _ := e.store.load()
				all[0].AllowWrites = false
				_ = e.store.save(all)
				e.disconnect("r1")
			}
			if err := act(t, e, b.ID, "delete"); err != nil {
				t.Fatal(err)
			}
			e.wg.Wait()
			if msg := f.last("window/showMessage"); msg["type"] != "error" || !strings.Contains(msg["message"].(string), "read-only") {
				t.Errorf("message = %v", msg)
			}
			f.asked = nil

			// Read-only from here on: not offered, and refused all the same.
			b = find(t, resolve(t, e, "conn:r1"), "b")
			if len(b.Actions) != 1 {
				t.Errorf("actions = %v", b.Actions)
			}
			for _, action := range []string{"delete", "expiry"} {
				if err := act(t, e, b.ID, action); !errors.Is(err, redis.ErrReadOnly) {
					t.Errorf("%s: %v", action, err)
				}
			}
			res, err := request(t, e, "form/submit", map[string]any{"view": tabExpiry, "key": b.ID, "values": map[string]int{"seconds": 1}})
			if err != nil || res["error"] == nil {
				t.Errorf("submit = %v, %v", res, err)
			}
			if got := labels(resolve(t, e, "conn:r1")); !slices.Equal(got, []string{"b"}) {
				t.Errorf("keys = %q", got)
			}
		})
	}
}

func TestConnections(t *testing.T) {
	m := newMiniRedis(t, "s3cret-pw")
	e, f := newTestExt(t)
	if res, err := request(t, e, "view/resolve", map[string]string{"view": panelID}); err != nil || res["kind"] != "message" {
		t.Fatalf("without connections: %v, %v", res, err)
	}
	if err := act(t, e, "", "add"); err != nil {
		t.Fatal(err)
	}
	id := f.last("window/openTab")["key"].(string)
	if !idPattern.MatchString(id) {
		t.Fatalf("id = %q", id)
	}
	// Nothing is saved when the connection doesn't work.
	for _, tt := range []struct {
		values map[string]any
		want   string
	}{
		{map[string]any{"port": m.port()}, "wants a password"},
		{map[string]any{"port": m.port(), "password": "wrong"}, "refused the user or password"},
		{map[string]any{"port": 1}, "refused"},
		{map[string]any{"host": "redis://x"}, "host name"},
		{map[string]any{"name": " "}, "1 to 60"},
	} {
		if res := save(t, e, id, tt.values); !strings.Contains(fmt.Sprint(res), tt.want) {
			t.Errorf("%v: %v, want %q", tt.values, res, tt.want)
		}
	}
	if all, _ := e.store.load(); len(all) != 0 || len(f.secrets) != 0 {
		t.Fatalf("saved %v, %v", all, f.secrets)
	}

	connect(t, e, id, map[string]any{"port": m.port(), "password": "s3cret-pw"})
	if f.secrets["password."+id] != "s3cret-pw" {
		t.Errorf("secrets = %v", f.secrets)
	}
	file, err := os.ReadFile(e.store.path)
	if err != nil || strings.Contains(string(file), "s3cret") {
		t.Errorf("file = %s, %v", file, err)
	}
	if st, _ := os.Stat(e.store.path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", st.Mode())
	}
	// The form never shows the password, and an empty field keeps it.
	form, err := request(t, e, "view/resolve", map[string]string{"view": tabConnection, "key": id})
	if err != nil || strings.Contains(fmt.Sprint(form), "s3cret") || !strings.Contains(fmt.Sprint(form), "forget") {
		t.Errorf("form = %v, %v", form, err)
	}
	connect(t, e, id, map[string]any{"port": m.port(), "name": "Renamed"})
	if got := resolve(t, e, ""); len(got) != 1 || got[0].Label != "Renamed" {
		t.Errorf("connections = %+v", got)
	}
	resolve(t, e, "conn:"+id)
	if strings.Contains(f.everything(), "s3cret") {
		t.Errorf("the password left the keyring:\n%s", f.everything())
	}
	// Forgetting it removes it from the keyring.
	connect(t, e, id, map[string]any{"port": m.port(), "forget": true, "test": false})
	if len(f.secrets) != 0 {
		t.Errorf("secrets = %v", f.secrets)
	}
	if _, err := request(t, e, "view/resolve", map[string]string{"view": panelID, "parent": "conn:" + id}); err == nil || !strings.Contains(err.Error(), "wants a password") {
		t.Errorf("without its password: %v", err)
	}

	// Removing asks, and takes the password along.
	connect(t, e, id, map[string]any{"port": m.port(), "password": "s3cret-pw"})
	_ = act(t, e, "conn:"+id, "remove")
	e.wg.Wait()
	if got := resolve(t, e, ""); len(got) != 1 {
		t.Error("removed after Cancel")
	}
	f.yes = "Remove"
	_ = act(t, e, "conn:"+id, "remove")
	e.wg.Wait()
	if res, _ := request(t, e, "view/resolve", map[string]string{"view": panelID}); res["kind"] != "message" || len(f.secrets) != 0 {
		t.Errorf("after Remove: %v, %v", res, f.secrets)
	}
	if err := act(t, e, "conn:"+id, "info"); err == nil {
		t.Error("an action on a removed connection: no error")
	}
}

// Without a keyring a password can't be kept, and the user is told; a server
// without a password works.
func TestNoKeyring(t *testing.T) {
	e, f := newTestExt(t)
	f.noKeyring = true
	m := newMiniRedis(t, "pw")
	res := save(t, e, "r1", map[string]any{"port": m.port(), "password": "pw"})
	if errs, _ := res["errors"].(map[string]any); !strings.Contains(fmt.Sprint(errs["password"]), "keyring") {
		t.Errorf("save = %v", res)
	}
	if all, _ := e.store.load(); len(all) != 0 {
		t.Errorf("saved %v", all)
	}
	connect(t, e, "r2", map[string]any{"port": newMiniRedis(t, "").port()})
	resolve(t, e, "conn:r2")
}

func TestLoadMoreAndRefresh(t *testing.T) {
	m := newMiniRedis(t, "")
	for i := range 250 {
		seed(t, m.port(), []string{"SET", fmt.Sprintf("k%d", i), "x"})
	}
	e, f := newTestExt(t)
	e.notified("settings/changed", json.RawMessage(`{"settings":{"separator":"","maxKeys":100}}`))
	connect(t, e, "r1", map[string]any{"port": m.port()})
	items := resolve(t, e, "conn:r1")
	more := items[0]
	if more.Label != "Load more keys" || more.Description != "102 of 250 read" || len(items) != 103 {
		t.Fatalf("first page: %+v, %d items", more, len(items))
	}
	for range 2 {
		if _, err := request(t, e, "command/execute", map[string]any{"id": cmdOpen, "args": more.Command.Args}); err != nil {
			t.Fatal(err)
		}
	}
	scans := len(m.ran("SCAN"))
	if items = resolve(t, e, "conn:r1"); len(items) != 250 {
		t.Errorf("after Load more keys: %d items", len(items))
	}
	if got := len(m.ran("SCAN")); got != scans {
		t.Errorf("drawing them scanned again (%d, %d)", scans, got)
	}
	if got := m.ran("KEYS"); len(got) != 0 {
		t.Errorf("ran %q", got)
	}

	// The panel's Refresh button resolves again: a new key shows up, and the
	// groups are drawn once more from the same listing.
	seed(t, m.port(), []string{"SET", "new", "x"})
	refreshes := f.count("view/refresh")
	if items = resolve(t, e, "conn:r1"); len(items) != 251 {
		t.Errorf("after a refresh: %d items", len(items))
	}
	if got := f.count("view/refresh"); got != refreshes+1 {
		t.Errorf("%d refreshes, want 1", got-refreshes)
	}
	resolve(t, e, "conn:r1")
	resolve(t, e, "conn:r1") // nothing changed: this doesn't go on for ever
	if got := f.count("view/refresh"); got != refreshes+1 {
		t.Errorf("%d refreshes for no change", got-refreshes-1)
	}
}

// A server that closed an idle connection is no error for the user.
func TestReconnects(t *testing.T) {
	m := newMiniRedis(t, "")
	seed(t, m.port(), []string{"SET", "a", "1"})
	e, _ := newTestExt(t)
	connect(t, e, "r1", map[string]any{"port": m.port()})
	a := find(t, resolve(t, e, "conn:r1"), "a")
	m.drop()
	if got := labels(resolve(t, e, "conn:r1")); !slices.Equal(got, []string{"a"}) {
		t.Errorf("keys = %q", got)
	}
	_ = m.Close()
	m.drop()
	if _, err := request(t, e, "view/resolve", map[string]string{"view": panelID, "parent": "conn:r1"}); err == nil {
		t.Error("the server is gone: no error")
	}
	// A key of an earlier run: the tab has all it needs.
	d := tabData{Connection: "gone", Key: "YQ=="}
	res, err := request(t, e, "view/resolve", map[string]any{"view": tabValue, "key": a.ID, "data": d})
	if err != nil || res["kind"] != "message" {
		t.Errorf("a value of a removed connection: %v, %v", res, err)
	}
}

func TestUnknownRequests(t *testing.T) {
	e, _ := newTestExt(t)
	for _, tt := range []struct {
		method string
		params any
	}{
		{"nope", nil},
		{"view/resolve", map[string]string{"view": "other"}},
		{"view/action", map[string]string{"view": "other"}},
		{"form/submit", map[string]any{"view": "other", "values": map[string]any{}}},
		{"command/execute", map[string]string{"id": "other"}},
		{"command/execute", map[string]string{"id": cmdOpen}}, // no key opened yet
		{"agentTool/call", map[string]string{"name": "other"}},
		{"agentTool/call", map[string]string{"name": toolKeyspace}}, // no connection
		{"view/resolve", map[string]any{"view": 5}},
	} {
		if res, err := request(t, e, tt.method, tt.params); err == nil {
			t.Errorf("%s %v = %v, want an error", tt.method, tt.params, res)
		}
	}
	// A tab Flint opens without what it needs is a message, not an error.
	for _, view := range []string{tabValue, tabExpiry, tabInfo, tabFilter} {
		if res, err := request(t, e, "view/resolve", map[string]string{"view": view, "key": "x"}); err != nil || res["kind"] != "message" {
			t.Errorf("%s = %v, %v", view, res, err)
		}
	}
	if _, err := request(t, e, "shutdown", nil); err != nil {
		t.Error(err)
	}
}

func TestAgentToolNamesConnections(t *testing.T) {
	e, _ := newTestExt(t)
	port := newMiniRedis(t, "").port()
	connect(t, e, "r1", map[string]any{"name": "One", "port": port})
	connect(t, e, "r2", map[string]any{"name": "Two", "port": port})
	call := func(name string) (map[string]any, error) {
		return request(t, e, "agentTool/call", map[string]any{"name": toolKeyspace, "arguments": map[string]string{"connection": name}})
	}
	if _, err := call(""); err == nil || !strings.Contains(err.Error(), `"One", "Two"`) {
		t.Errorf("err = %v", err)
	}
	res, err := call("Two")
	if err != nil || !strings.Contains(fmt.Sprint(res), `"Two", database 0: 0 keys`) || strings.Contains(fmt.Sprint(res), "127.0.0.1") {
		t.Errorf("got %v, %v", res, err)
	}
}
