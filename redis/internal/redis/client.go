package redis

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// The commands this client sends, besides the AUTH and SELECT of Dial.
// Everything goes through Client.Pipeline, which refuses any other command
// before a byte is written: what the panel offers has no say in it. KEYS,
// which blocks the server while it walks every key, is not among them.
var (
	readCommands = set("PING", "DBSIZE", "INFO", "SCAN", "TYPE", "PTTL",
		"STRLEN", "HLEN", "LLEN", "SCARD", "ZCARD", "XLEN",
		"GETRANGE", "HSCAN", "LRANGE", "SSCAN", "ZRANGE", "XREVRANGE")
	// writeCommands need Options.AllowWrites.
	writeCommands = set("UNLINK", "PEXPIRE", "PERSIST")
)

func set(names ...string) map[string]bool {
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	return m
}

// ErrReadOnly: the connection doesn't allow changes.
var ErrReadOnly = errors.New("the connection is read-only")

// Options say where the server is and how to sign in.
type Options struct {
	Host     string
	Port     int
	DB       int
	User     string
	Password string
	TLS      bool
	// AllowWrites lets the client send writeCommands.
	AllowWrites bool
}

// Address is host:port.
func (o Options) Address() string { return net.JoinHostPort(o.Host, strconv.Itoa(o.Port)) }

// Client is one connection. It is not safe for concurrent use.
type Client struct {
	conn   net.Conn
	r      reader
	writes bool
	broken bool
}

// Command is a command with its arguments.
type Command struct {
	Name string
	Args [][]byte
}

// Cmd builds a Command; an argument is a string, a []byte or an int.
func Cmd(name string, args ...any) Command {
	c := Command{Name: name}
	for _, a := range args {
		switch a := a.(type) {
		case []byte:
			c.Args = append(c.Args, a)
		default:
			c.Args = append(c.Args, fmt.Append(nil, a))
		}
	}
	return c
}

// Dial connects, signs in and selects the database.
func Dial(ctx context.Context, o Options) (*Client, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", o.Address())
	if err != nil {
		return nil, err
	}
	if o.TLS {
		t := tls.Client(conn, &tls.Config{ServerName: o.Host, MinVersion: tls.VersionTLS12})
		if err := t.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("TLS: %w", err)
		}
		conn = t
	}
	c := &Client{conn: conn, r: reader{r: bufio.NewReader(conn)}, writes: o.AllowWrites}
	var setup []Command
	switch {
	case o.User != "":
		setup = append(setup, Cmd("AUTH", o.User, o.Password))
	case o.Password != "":
		setup = append(setup, Cmd("AUTH", o.Password))
	}
	// SELECT is sent for database 0 too: a server that wants a password says so now.
	setup = append(setup, Cmd("SELECT", o.DB))
	replies, err := c.send(ctx, setup)
	if err != nil {
		return nil, err
	}
	for _, r := range replies {
		if r.Err != nil {
			c.Close()
			return nil, r.Err
		}
	}
	return c, nil
}

// Result is one command's reply, or the server's error for it.
type Result struct {
	Reply
	Err error
}

// Close ends the connection.
func (c *Client) Close() { _ = c.conn.Close(); c.broken = true }

// Broken: the connection can't be used any more.
func (c *Client) Broken() bool { return c.broken }

// Do sends one command.
func (c *Client) Do(ctx context.Context, name string, args ...any) (Reply, error) {
	rs, err := c.Pipeline(ctx, []Command{Cmd(name, args...)})
	if err != nil {
		return Reply{}, err
	}
	return rs[0].Reply, rs[0].Err
}

// pipelineSize commands are sent before their replies are read.
const pipelineSize = 200

// Pipeline sends commands and reads their replies. Its error is about the
// connection (or a command that isn't allowed: then nothing was sent).
func (c *Client) Pipeline(ctx context.Context, cmds []Command) ([]Result, error) {
	for _, cmd := range cmds {
		switch {
		case readCommands[cmd.Name]:
		case writeCommands[cmd.Name] && c.writes:
		case writeCommands[cmd.Name]:
			return nil, ErrReadOnly
		default:
			return nil, fmt.Errorf("the command %q is not on the extension's list", cmd.Name)
		}
	}
	return c.send(ctx, cmds)
}

func (c *Client) send(ctx context.Context, cmds []Command) ([]Result, error) {
	if c.broken {
		return nil, net.ErrClosed
	}
	deadline, _ := ctx.Deadline() // zero: none
	_ = c.conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = c.conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	fail := func(err error) ([]Result, error) {
		c.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, os.ErrDeadlineExceeded) { // the connection noticed before ctx did
			return nil, context.DeadlineExceeded
		}
		return nil, err
	}
	var out []Result
	for len(cmds) > 0 {
		batch := cmds[:min(len(cmds), pipelineSize)]
		cmds = cmds[len(batch):]
		var b []byte
		for _, cmd := range batch {
			b = appendCommand(b, cmd.Name, cmd.Args)
		}
		if _, err := c.conn.Write(b); err != nil {
			return fail(err)
		}
		for range batch {
			reply, err := c.r.read()
			var refused Error
			if err != nil && !errors.As(err, &refused) {
				return fail(err)
			}
			out = append(out, Result{Reply: reply, Err: err})
		}
	}
	return out, nil
}

// Pairs reads a flat list of names and values.
func Pairs(items []Reply) [][2]Reply {
	var out [][2]Reply
	for i := 0; i+1 < len(items); i += 2 {
		out = append(out, [2]Reply{items[i], items[i+1]})
	}
	return out
}

// Scan reads the next page of a SCAN, HSCAN or SSCAN: where to go on ("0" at
// the end) and the items.
func (c *Client) Scan(ctx context.Context, name string, args ...any) (cursor string, items []Reply, err error) {
	r, err := c.Do(ctx, name, args...)
	if err != nil {
		return "", nil, err
	}
	if len(r.Items) != 2 || r.Items[0].Kind != '$' {
		return "", nil, errProtocol
	}
	cursor = string(r.Items[0].Str)
	if strings.Trim(cursor, "0123456789") != "" || cursor == "" {
		return "", nil, errProtocol
	}
	return cursor, r.Items[1].Items, nil
}
