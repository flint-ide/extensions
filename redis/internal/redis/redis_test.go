package redis

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func parse(in string) (Reply, error) {
	return (&reader{r: bufio.NewReader(strings.NewReader(in))}).read()
}

func TestRead(t *testing.T) {
	str := func(s string) Reply { return Reply{Kind: '$', Str: []byte(s), Size: int64(len(s))} }
	for _, tt := range []struct {
		in   string
		want Reply
	}{
		{"+OK\r\n", Reply{Kind: '+', Str: []byte("OK"), Size: 2}},
		{":-5\r\n", Reply{Kind: ':', Int: -5}},
		{"$5\r\na\r\nb\x00\r\n", str("a\r\nb\x00")},
		{"$0\r\n\r\n", str("")},
		{"$-1\r\n", Reply{Kind: '$', Null: true}},
		{"*-1\r\n", Reply{Kind: '*', Null: true}},
		{"*2\r\n$1\r\n0\r\n*1\r\n:3\r\n", Reply{Kind: '*', Items: []Reply{str("0"), {Kind: '*', Items: []Reply{{Kind: ':', Int: 3}}}}}},
	} {
		got, err := parse(tt.in)
		if err != nil || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%q = %+v, %v", tt.in, got, err)
		}
	}
	var refused Error
	if _, err := parse("-WRONGTYPE no\r\n"); !errors.As(err, &refused) || refused != "WRONGTYPE no" {
		t.Errorf("error reply: %v", err)
	}
	for _, bad := range []string{"", "+OK", "HTTP/1.1 400 Bad Request\r\n", "$x\r\n", "$-2\r\n", "$3\r\nab", "$2\r\nabcd", "*-3\r\n", "+OK\n", strings.Repeat("*1\r\n", 20) + ":1\r\n", "+" + strings.Repeat("x", 2*maxLine) + "\r\n"} {
		if got, err := parse(bad); err == nil || errors.As(err, &refused) {
			t.Errorf("%.40q = %+v, %v, want a broken connection", bad, got, err)
		}
	}
}

// What is over a limit is dropped, and the stream stays in step.
func TestReadIsBounded(t *testing.T) {
	big := strings.Repeat("x", KeepBytes+100)
	r := &reader{r: bufio.NewReader(strings.NewReader(fmt.Sprintf("$%d\r\n%s\r\n*%d\r\n%s+next\r\n", len(big), big, KeepItems+5, strings.Repeat("$1\r\na\r\n", KeepItems+5))))}
	got, err := r.read()
	if err != nil || len(got.Str) != KeepBytes || got.Size != int64(len(big)) {
		t.Errorf("string: %d of %d bytes, %v", len(got.Str), got.Size, err)
	}
	if got, err = r.read(); err != nil || len(got.Items) != KeepItems {
		t.Errorf("list: %d items, %v", len(got.Items), err)
	}
	if got, err = r.read(); err != nil || string(got.Str) != "next" {
		t.Errorf("after them: %q, %v", got.Str, err)
	}
	// A length over the limit ends it before anything is read or allocated.
	if _, err := parse("$9000000000\r\n"); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("err = %v", err)
	}
	if _, err := parse("*9000000000\r\n:1\r\n"); err == nil {
		t.Error("a list without its items is no error")
	}
}

func TestAppendCommand(t *testing.T) {
	c := Cmd("GETRANGE", "a\r\nDEL x", 0, []byte{0xff})
	want := "*4\r\n$8\r\nGETRANGE\r\n$8\r\na\r\nDEL x\r\n$1\r\n0\r\n$1\r\n\xff\r\n"
	if got := appendCommand(nil, c.Name, c.Args); string(got) != want {
		t.Errorf("got %q", got)
	}
}

// server answers every command with answer and keeps what it got.
type server struct {
	net.Listener
	mu     sync.Mutex
	got    []string
	answer func(command string) string
}

func serve(t *testing.T, l net.Listener, answer func(string) string) *server {
	t.Helper()
	s := &server{Listener: l, answer: answer}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go s.talk(c)
		}
	}()
	return s
}

func (s *server) talk(c net.Conn) {
	defer func() { _ = c.Close() }()
	r := &reader{r: bufio.NewReader(c)}
	for {
		m, err := r.read()
		if err != nil {
			return
		}
		var words []string
		for _, i := range m.Items {
			words = append(words, string(i.Str))
		}
		cmd := strings.Join(words, " ")
		s.mu.Lock()
		s.got = append(s.got, cmd)
		s.mu.Unlock()
		if _, err := io.WriteString(c, s.answer(cmd)); err != nil {
			return
		}
	}
}

func (s *server) commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.got)
}

func (s *server) options() Options {
	a := s.Addr().(*net.TCPAddr)
	return Options{Host: "127.0.0.1", Port: a.Port}
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func ok(string) string { return "+OK\r\n" }

func TestDial(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		user, password string
		db             int
		want           []string
	}{
		{"", "", 0, []string{"SELECT 0"}},
		{"", "pw", 2, []string{"AUTH pw", "SELECT 2"}},
		{"app", "pw", 0, []string{"AUTH app pw", "SELECT 0"}},
	} {
		s := serve(t, listen(t), ok)
		o := s.options()
		o.User, o.Password, o.DB = tt.user, tt.password, tt.db
		c, err := Dial(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
		if got := s.commands(); !slices.Equal(got, tt.want) {
			t.Errorf("sent %q, want %q", got, tt.want)
		}
	}
	s := serve(t, listen(t), func(cmd string) string {
		if strings.HasPrefix(cmd, "AUTH") {
			return "-WRONGPASS invalid\r\n"
		}
		return "-NOAUTH first\r\n"
	})
	o := s.options()
	o.Password = "x"
	var refused Error
	if _, err := Dial(ctx, o); !errors.As(err, &refused) || refused != "WRONGPASS invalid" {
		t.Errorf("err = %v, want the first one", err)
	}
}

// The list of commands holds in the client, whatever the panel offers.
func TestAllowedCommands(t *testing.T) {
	ctx := context.Background()
	s := serve(t, listen(t), ok)
	reading, err := Dial(ctx, s.options())
	if err != nil {
		t.Fatal(err)
	}
	defer reading.Close()
	o := s.options()
	o.AllowWrites = true
	writing, err := Dial(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	defer writing.Close()
	before := len(s.commands())
	for _, name := range []string{"KEYS", "SET", "DEL", "FLUSHALL", "FLUSHDB", "CONFIG", "EVAL", "SCRIPT", "SHUTDOWN", "DEBUG", "MONITOR", "SUBSCRIBE", "AUTH", "SELECT", "get", "scan", ""} {
		for _, c := range []*Client{reading, writing} {
			if _, err := c.Do(ctx, name, "x"); err == nil {
				t.Errorf("%q was sent", name)
			}
		}
	}
	for _, name := range []string{"UNLINK", "PEXPIRE", "PERSIST"} {
		if _, err := reading.Do(ctx, name, "x"); !errors.Is(err, ErrReadOnly) {
			t.Errorf("%s on a read-only connection: %v", name, err)
		}
	}
	// One command that isn't allowed stops all of a pipeline.
	if _, err := reading.Pipeline(ctx, []Command{Cmd("PING"), Cmd("UNLINK", "x")}); err == nil {
		t.Error("the pipeline was sent")
	}
	if got := s.commands(); len(got) != before {
		t.Errorf("sent %q", got[before:])
	}
	if _, err := writing.Do(ctx, "UNLINK", "x"); err != nil {
		t.Errorf("UNLINK where changes are allowed: %v", err)
	}
	for name := range writeCommands {
		if readCommands[name] {
			t.Errorf("%s is on both lists", name)
		}
	}
}

func TestPipelineKeepsOrder(t *testing.T) {
	s := serve(t, listen(t), func(cmd string) string {
		if cmd == "TYPE bad" {
			return "-ERR bad\r\n"
		}
		return fmt.Sprintf("$%d\r\n%s\r\n", len(cmd), cmd)
	})
	c, err := Dial(context.Background(), s.options())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var cmds []Command
	for i := range 3*pipelineSize + 7 {
		cmds = append(cmds, Cmd("TYPE", i))
	}
	cmds[5] = Cmd("TYPE", "bad")
	rs, err := c.Pipeline(context.Background(), cmds)
	if err != nil || len(rs) != len(cmds) {
		t.Fatalf("%d replies, %v", len(rs), err)
	}
	if rs[5].Err == nil || string(rs[606].Str) != "TYPE 606" || c.Broken() {
		t.Errorf("replies out of order: %v, %q", rs[5].Err, rs[606].Str)
	}
}

func TestTimeoutAndCancel(t *testing.T) {
	s := serve(t, listen(t), func(cmd string) string {
		if strings.HasPrefix(cmd, "SELECT") {
			return "+OK\r\n"
		}
		return "" // never answers
	})
	soon := 30 * time.Millisecond
	for want, start := range map[error]func() (context.Context, context.CancelFunc){
		context.DeadlineExceeded: func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), soon)
		},
		context.Canceled: func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(soon, cancel)
			return ctx, cancel
		},
	} {
		c, err := Dial(context.Background(), s.options())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := start()
		if _, err = c.Do(ctx, "PING"); !errors.Is(err, want) {
			t.Errorf("err = %v, want %v", err, want)
		}
		cancel()
		if !c.Broken() {
			t.Errorf("%v: a late answer would be read as the next one", want)
		}
	}
}

// A certificate nobody the system trusts signed is refused before the
// password is sent.
func TestTLSVerifies(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}, &x509.Certificate{SerialNumber: big.NewInt(1)}, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	s := serve(t, tls.NewListener(listen(t), &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}), ok)
	a := s.Addr().(*net.TCPAddr)
	_, err = Dial(context.Background(), Options{Host: "127.0.0.1", Port: a.Port, TLS: true, Password: "pw"})
	if err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("err = %v", err)
	}
	if got := s.commands(); len(got) != 0 {
		t.Errorf("sent %q", got)
	}
}

func TestScanRefusesNonsense(t *testing.T) {
	for _, answer := range []string{"+OK\r\n", "*1\r\n$1\r\n0\r\n", "*2\r\n$2\r\nxx\r\n*0\r\n", "*2\r\n$0\r\n\r\n*0\r\n"} {
		s := serve(t, listen(t), func(cmd string) string {
			if strings.HasPrefix(cmd, "SELECT") {
				return "+OK\r\n"
			}
			return answer
		})
		c, err := Dial(context.Background(), s.options())
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := c.Scan(context.Background(), "SCAN", "0"); err == nil {
			t.Errorf("%q is a page", answer)
		}
		c.Close()
	}
	if got := Pairs([]Reply{{Int: 1}, {Int: 2}, {Int: 3}}); len(got) != 1 || !bytes.Equal(got[0][0].Str, nil) {
		t.Errorf("pairs = %v", got)
	}
}
