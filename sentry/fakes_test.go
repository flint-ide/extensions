package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// sent is a message the extension sent to Flint, with its params decoded.
type sent struct {
	Method string
	Params map[string]any
}

// fakeFlint records what the extension sends and answers its calls. Its
// secrets stand for the system keyring; noKeyring for a system without one.
type fakeFlint struct {
	mu        sync.Mutex
	sent      []sent
	secrets   map[string]string
	noKeyring bool
	yes       string // the answer to every question ("" cancels)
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
	f.sent = append(f.sent, sent{method, decodeParams(params)})
}

func (f *fakeFlint) call(method string, params, result any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := decodeParams(params)
	f.sent = append(f.sent, sent{method, p})
	var answer any
	if name, ok := strings.CutPrefix(method, "secrets/"); ok {
		if f.noKeyring {
			return &rpcError{Code: -32603, Message: "no secret service"}
		}
		key := p["key"].(string)
		switch name {
		case "get":
			answer = map[string]string{"value": f.secrets[key]}
		case "set":
			f.secrets[key] = p["value"].(string)
		case "delete":
			delete(f.secrets, key)
		}
	}
	if method == "window/showMessageRequest" && f.yes != "" {
		answer = map[string]string{"action": f.yes}
	}
	if answer != nil && result != nil {
		b, _ := json.Marshal(answer)
		return json.Unmarshal(b, result)
	}
	return nil
}

// last is the params of the last message of a method.
func (f *fakeFlint) last(method string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range slices.Backward(f.sent) {
		if s.Method == method {
			return s.Params
		}
	}
	return nil
}

func (f *fakeFlint) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, s := range f.sent {
		if s.Method == method {
			n++
		}
	}
	return n
}

// clock is a time the test moves.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

const testToken = "sntryu_0123456789abcdef"

// fakeSentry is a Sentry server with one project, acme/web.
type fakeSentry struct {
	*httptest.Server

	mu       sync.Mutex
	requests []string // "GET /path?query" as they came
	bodies   []string
	issues   []map[string]any
	event    string
	// answer, when set, takes the place of the server's answers.
	answer func(w http.ResponseWriter, r *http.Request) bool
}

func newFakeSentry(t *testing.T, now time.Time) *fakeSentry {
	t.Helper()
	event, err := os.ReadFile(filepath.Join("testdata", "event.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeSentry{event: string(event), issues: []map[string]any{
		{"id": "101", "shortId": "WEB-1", "title": "TypeError: Cannot read properties of undefined (reading 'total')", "culprit": "checkout(src/cart/total)", "level": "error", "status": "unresolved", "count": "1234", "userCount": 34, "isUnhandled": true, "firstSeen": now.Add(-50 * time.Hour), "lastSeen": now.Add(-3 * time.Minute)},
		{"id": "102", "shortId": "WEB-2", "title": "Slow\nquery\u202e \u0007", "culprit": "", "level": "warning", "status": "unresolved", "count": "1", "userCount": 0, "firstSeen": now.Add(-26 * time.Hour), "lastSeen": now.Add(-25 * time.Hour)},
		{"id": "../../secrets", "title": "an id that isn't one"},
	}}
	s.Server = httptest.NewServer(s)
	t.Cleanup(s.Close)
	return s
}

func (s *fakeSentry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	s.requests = append(s.requests, r.Method+" "+r.URL.String())
	s.bodies = append(s.bodies, string(body))
	fail := func(code int, detail string) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": detail})
	}
	const api = "/api/0/organizations/acme"
	switch {
	case s.answer != nil && s.answer(w, r):
	case r.Header.Get("Authorization") != "Bearer "+testToken:
		fail(401, "Invalid token")
	case r.URL.Path == api+"/issues/" && r.URL.Query().Get("projectSlug") != "web":
		fail(403, "You do not have permission to perform this action.")
	case r.URL.Path == api+"/issues/" && strings.Contains(r.URL.Query().Get("query"), "bad:"):
		fail(400, "Invalid query: \u202ebad")
	case r.URL.Path == api+"/issues/":
		_ = json.NewEncoder(w).Encode(s.issues)
	case strings.HasSuffix(r.URL.Path, "/events/latest/"):
		_, _ = io.WriteString(w, s.event)
	case r.Method == http.MethodPut:
		_, _ = io.WriteString(w, "{}")
	default:
		fail(404, "Not found")
	}
}

func (s *fakeSentry) got(prefix string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return !strings.HasPrefix(r, prefix) })
}

// set changes the server under its lock.
func (s *fakeSentry) set(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn()
}

// workspace writes files into a new folder.
func workspace(t *testing.T, files ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, f := range files {
		p := filepath.Join(root, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func newTestExt(t *testing.T, roots ...string) (*ext, *fakeFlint, *clock) {
	t.Helper()
	f := &fakeFlint{secrets: map[string]string{}}
	c := &clock{t: time.Date(2026, 5, 4, 12, 0, 0, 0, time.UTC)}
	e := newExt(f, t.TempDir())
	e.now, e.api.now = c.now, c.now
	t.Cleanup(func() { e.stop(); e.wg.Wait() })
	var rs []map[string]any
	for _, r := range roots {
		rs = append(rs, map[string]any{"path": r, "trusted": true})
	}
	res, err := request(t, e, "initialize", map[string]any{"contract": 1, "roots": rs, "settings": map[string]any{"query": "is:unresolved", "period": "14d", "pollMinutes": 5}})
	if err != nil || res["contract"] != float64(1) {
		t.Fatalf("initialize = %v, %v", res, err)
	}
	return e, f, c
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
		return nil, err
	}
	return decodeParams(res), nil
}

// save submits the connection form for the project acme/web of url.
func save(t *testing.T, e *ext, url string, values map[string]any) map[string]any {
	t.Helper()
	all := map[string]any{"url": url, "organization": "acme", "project": "web", "token": testToken, "test": true}
	for k, v := range values {
		all[k] = v
	}
	res, err := request(t, e, "form/submit", map[string]any{"view": tabConnection, "key": "project", "values": all})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func connect(t *testing.T, e *ext, s *fakeSentry) {
	t.Helper()
	if res := save(t, e, s.URL, nil); res["error"] != nil || res["errors"] != nil {
		t.Fatalf("save = %v", res)
	}
}

func resolve(t *testing.T, e *ext, parent string) map[string]any {
	t.Helper()
	res, err := request(t, e, "view/resolve", map[string]string{"view": panelID, "parent": parent})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func tree(t *testing.T, e *ext, parent string) []item {
	t.Helper()
	res := resolve(t, e, parent)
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

func rows(items []item) []string {
	var out []string
	for _, i := range items {
		out = append(out, strings.TrimSpace(fmt.Sprintf("%s | %s", i.Label, i.Description)))
	}
	return out
}

func act(t *testing.T, e *ext, it, action string) error {
	t.Helper()
	_, err := request(t, e, "view/action", map[string]string{"view": panelID, "item": it, "action": action})
	return err
}

func run(t *testing.T, e *ext, c *command) error {
	t.Helper()
	_, err := request(t, e, "command/execute", map[string]any{"id": c.ID, "args": c.Args})
	return err
}
