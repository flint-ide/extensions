package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path"
	"slices"
	"strconv"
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
	notes     []sent
	calls     []sent
	secrets   map[string]string
	noKeyring bool
	// yes is the answer to every question ("" cancels).
	yes string
	// asked runs while a question is open.
	asked func()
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

func (f *fakeFlint) call(method string, params, result any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := decodeParams(params)
	f.calls = append(f.calls, sent{method, p})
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
	if method == "window/showMessageRequest" {
		if f.asked != nil {
			f.asked()
		}
		if f.yes != "" {
			answer = map[string]string{"action": f.yes}
		}
	}
	if answer != nil && result != nil {
		b, _ := json.Marshal(answer)
		return json.Unmarshal(b, result)
	}
	return nil
}

// last is the params of the last call or notification of method.
func (f *fakeFlint) last(method string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, list := range [][]sent{f.calls, f.notes} {
		for _, s := range slices.Backward(list) {
			if s.Method == method {
				return s.Params
			}
		}
	}
	return nil
}

func (f *fakeFlint) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, s := range append(slices.Clone(f.calls), f.notes...) {
		if s.Method == method {
			n++
		}
	}
	return n
}

// everything is all the extension said to Flint, except to its keyring.
func (f *fakeFlint) everything() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b strings.Builder
	for _, s := range append(slices.Clone(f.calls), f.notes...) {
		if !strings.HasPrefix(s.Method, "secrets/") {
			fmt.Fprintln(&b, s)
		}
	}
	return b.String()
}

// miniRedis is a server with the commands the tests need, in memory. Keys
// are listed in the order they were made, three to a page.
type miniRedis struct {
	net.Listener
	password string

	mu    sync.Mutex
	keys  []string
	data  map[string]stored
	got   []string
	conns []net.Conn
}

type stored struct {
	kind  string
	items []string // the string; or fields, members, scores and entries, flat
	ttl   int64    // milliseconds, 0 for none
}

func newMiniRedis(t *testing.T, password string) *miniRedis {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	m := &miniRedis{Listener: l, password: password, data: map[string]stored{}}
	t.Cleanup(func() { _ = l.Close(); m.drop() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			m.mu.Lock()
			m.conns = append(m.conns, c)
			m.mu.Unlock()
			go m.talk(c)
		}
	}()
	return m
}

// drop closes every connection, as a server does with idle ones.
func (m *miniRedis) drop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.conns {
		_ = c.Close()
	}
	m.conns = nil
}

func (m *miniRedis) port() int { return m.Addr().(*net.TCPAddr).Port }

// ran are the commands got so far with this name.
func (m *miniRedis) ran(name string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, c := range m.got {
		if strings.HasPrefix(c+" ", name+" ") {
			out = append(out, c)
		}
	}
	return out
}

func (m *miniRedis) talk(c net.Conn) {
	defer func() { _ = c.Close() }()
	r := bufio.NewReader(c)
	signedIn := m.password == ""
	for {
		args, err := readCommand(r)
		if err != nil {
			return
		}
		var out string
		m.mu.Lock()
		m.got = append(m.got, strings.Join(args, " "))
		switch {
		case args[0] == "AUTH" && m.password == "":
			out = "-ERR AUTH <password> called without any password configured for the default user. Are you sure your configuration is correct?\r\n"
		case args[0] == "AUTH" && args[len(args)-1] != m.password:
			out = "-WRONGPASS invalid username-password pair or user is disabled.\r\n"
		case args[0] == "AUTH":
			signedIn, out = true, "+OK\r\n"
		case !signedIn:
			out = "-NOAUTH Authentication required.\r\n"
		default:
			out = m.run(args)
		}
		m.mu.Unlock()
		if _, err := io.WriteString(c, out); err != nil {
			return
		}
	}
}

func readCommand(r *bufio.Reader) ([]string, error) {
	count := func() (int, error) {
		l, err := r.ReadString('\n')
		if err != nil || len(l) < 4 {
			return 0, errors.Join(err, io.ErrUnexpectedEOF)
		}
		return strconv.Atoi(l[1 : len(l)-2])
	}
	n, err := count()
	if err != nil {
		return nil, io.EOF
	}
	args := make([]string, n)
	for i := range args {
		size, err := count()
		if err != nil {
			return nil, err
		}
		b := make([]byte, size+2)
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, err
		}
		args[i] = string(b[:size])
	}
	return args, nil
}

func bulk(s string) string { return fmt.Sprintf("$%d\r\n%s\r\n", len(s), s) }
func integer(n int) string { return fmt.Sprintf(":%d\r\n", n) }
func bulks(items []string) string {
	out := fmt.Sprintf("*%d\r\n", len(items))
	for _, s := range items {
		out += bulk(s)
	}
	return out
}

// makes are the commands that make a value, and its type.
var makes = map[string]string{"SET": "string", "HSET": "hash", "RPUSH": "list", "SADD": "set", "ZADD": "zset", "XADD": "stream"}

func (m *miniRedis) run(args []string) string {
	name, key := args[0], ""
	if len(args) > 1 {
		key = args[1]
	}
	v, there := m.data[key]
	if kind := makes[name]; kind != "" {
		if !there {
			m.keys = append(m.keys, key)
		}
		m.data[key] = stored{kind: kind, items: append(v.items, args[2:]...)}
		return "+OK\r\n"
	}
	per := map[string]int{"hash": 2, "zset": 2, "stream": 3}[v.kind]
	switch name {
	case "SELECT", "PING":
		return "+OK\r\n"
	case "DBSIZE":
		return integer(len(m.keys))
	case "INFO":
		return bulk("# Server\r\nredis_version:7.2.4\r\n\r\n# Memory\r\nused_memory_human:1.00M\r\n")
	case "SCAN":
		at, _ := strconv.Atoi(key)
		pattern := "*"
		if i := slices.Index(args, "MATCH"); i > 0 {
			pattern = args[i+1]
		}
		end := min(at+3, len(m.keys))
		var page []string
		for _, k := range m.keys[at:end] {
			if ok, _ := path.Match(pattern, k); ok {
				page = append(page, k)
			}
		}
		if end == len(m.keys) {
			end = 0
		}
		return "*2\r\n" + bulk(strconv.Itoa(end)) + bulks(page)
	case "TYPE":
		if !there {
			return "+none\r\n"
		}
		return "+" + v.kind + "\r\n"
	case "PTTL":
		if v.ttl > 0 {
			return integer(int(v.ttl))
		}
		return integer(-1)
	case "STRLEN":
		return integer(len(v.items[0]))
	case "HLEN", "LLEN", "SCARD", "ZCARD", "XLEN":
		return integer(len(v.items) / max(per, 1))
	case "GETRANGE":
		end, _ := strconv.Atoi(args[3])
		return bulk(v.items[0][:min(len(v.items[0]), end+1)])
	case "HSCAN", "SSCAN":
		return "*2\r\n" + bulk("0") + bulks(v.items)
	case "LRANGE":
		end, _ := strconv.Atoi(args[3])
		return bulks(v.items[:min(len(v.items), end+1)])
	case "ZRANGE": // ZADD's order: score, member
		var out []string
		for i := 0; i < len(v.items); i += 2 {
			out = append(out, v.items[i+1], v.items[i])
		}
		return bulks(out)
	case "XREVRANGE":
		out := fmt.Sprintf("*%d\r\n", len(v.items)/3)
		for i := len(v.items) - 3; i >= 0; i -= 3 {
			out += "*2\r\n" + bulk(v.items[i]) + bulks(v.items[i+1:i+3])
		}
		return out
	case "PEXPIRE":
		v.ttl, _ = strconv.ParseInt(args[2], 10, 64)
		m.data[key] = v
		return integer(1)
	case "PERSIST":
		had := v.ttl > 0
		v.ttl = 0
		m.data[key] = v
		if had {
			return integer(1)
		}
		return integer(0)
	case "UNLINK":
		if !there {
			return integer(0)
		}
		delete(m.data, key)
		m.keys = slices.DeleteFunc(m.keys, func(k string) bool { return k == key })
		return integer(1)
	}
	return "-ERR unknown command '" + name + "'\r\n"
}

// realRedis starts a redis-server of the system on a port of its own, without
// persistence, or skips the test.
func realRedis(t *testing.T) int {
	t.Helper()
	program, err := exec.LookPath("redis-server")
	if err != nil {
		t.Skip("no redis-server on PATH")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	cmd := exec.Command(program, "--port", strconv.Itoa(port), "--bind", "127.0.0.1", "--save", "", "--appendonly", "no", "--dir", t.TempDir())
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			_ = c.Close()
			return port
		}
		if time.Now().After(end) {
			t.Fatal("redis-server didn't start")
		}
	}
}

// seed sends commands the extension's own client refuses to send.
func seed(t *testing.T, port int, commands ...[]string) {
	t.Helper()
	c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	r := bufio.NewReader(c)
	for _, cmd := range commands {
		if _, err := io.WriteString(c, bulks(cmd)); err != nil {
			t.Fatal(err)
		}
		answer, err := r.ReadString('\n')
		if err == nil && answer[0] == '$' { // XADD answers with the entry's id
			_, err = r.ReadString('\n')
		}
		if err != nil || answer[0] == '-' {
			t.Fatalf("%q: %s%v", cmd, answer, err)
		}
	}
}

func newTestExt(t *testing.T) (*ext, *fakeFlint) {
	t.Helper()
	f := &fakeFlint{secrets: map[string]string{}}
	e := newExt(f, t.TempDir())
	t.Cleanup(e.stop)
	res, err := request(t, e, "initialize", map[string]any{"contract": 1, "settings": map[string]any{"separator": ":", "maxKeys": 10000}})
	if err != nil || res["contract"] != float64(1) {
		t.Fatalf("initialize = %v, %v", res, err)
	}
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
		return nil, err
	}
	return decodeParams(res), nil
}

// save submits the connection form and returns its answer.
func save(t *testing.T, e *ext, id string, values map[string]any) map[string]any {
	t.Helper()
	all := map[string]any{"name": "Test", "host": "127.0.0.1", "port": 6379, "db": 0, "user": "", "password": "", "tls": false, "allowWrites": false, "test": true}
	for k, v := range values {
		all[k] = v
	}
	res, err := request(t, e, "form/submit", map[string]any{"view": tabConnection, "key": id, "values": all})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// connect saves a connection that has to work.
func connect(t *testing.T, e *ext, id string, values map[string]any) {
	t.Helper()
	if res := save(t, e, id, values); res["error"] != nil || res["errors"] != nil {
		t.Fatalf("save = %v", res)
	}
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

func labels(items []item) []string {
	var out []string
	for _, i := range items {
		out = append(out, i.Label)
	}
	return out
}

func act(t *testing.T, e *ext, it, action string) error {
	t.Helper()
	_, err := request(t, e, "view/action", map[string]string{"view": panelID, "item": it, "action": action})
	return err
}

// openTable clicks a key and resolves the tab Flint would open.
func openTable(t *testing.T, e *ext, f *fakeFlint, it item) (cols []string, rows [][]string) {
	t.Helper()
	if _, err := request(t, e, "command/execute", map[string]any{"id": it.Command.ID, "args": it.Command.Args}); err != nil {
		t.Fatal(err)
	}
	tab := f.last("window/openTab")
	res, err := request(t, e, "view/resolve", map[string]any{"view": tab["view"], "key": tab["key"], "data": tab["data"]})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	var tb table
	if err := json.Unmarshal(b, &tb); err != nil || tb.Kind != "table" {
		t.Fatalf("view = %s, %v", b, err)
	}
	for _, c := range tb.Columns {
		cols = append(cols, c.ID)
	}
	for _, r := range tb.Rows {
		var cells []string
		for _, c := range tb.Columns {
			if v, ok := r.Cells[c.ID]; ok {
				cells = append(cells, fmt.Sprint(v))
			} else {
				cells = append(cells, "")
			}
		}
		rows = append(rows, cells)
	}
	return cols, rows
}
