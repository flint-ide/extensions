// Package redis is a small client for Redis and what speaks its protocol
// (Valkey, KeyDB, Dragonfly): RESP version 2 over TCP or TLS, with a fixed
// list of commands it may send and bounds on what it keeps of an answer.
package redis

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
)

// Limits on one reply. A value in Redis can be 512 MB and a server is not
// trusted to be kind: what is over a limit is read and dropped, and a reply
// over maxReply ends the connection.
const (
	maxReply = 64 << 20
	maxLine  = 64 << 10
	maxDepth = 8
	// KeepBytes and KeepItems are what is kept of a string and of a list.
	KeepBytes = 64 << 10
	KeepItems = 5000
)

// Reply is an answer of the server.
type Reply struct {
	// Kind is the RESP type: '+' (status), ':' (integer), '$' (string) or '*' (list).
	Kind byte
	Int  int64
	// Str is a status or the first KeepBytes of a string; Size is the
	// string's full length.
	Str  []byte
	Size int64
	// Items are the first KeepItems of a list.
	Items []Reply
	// Null: the server answered with no value.
	Null bool
}

// Error is an error the server answered with ("WRONGTYPE Operation …").
type Error string

func (e Error) Error() string { return string(e) }

// errProtocol wraps what isn't RESP: the connection can't be used after it.
var errProtocol = errors.New("the server doesn't speak the Redis protocol")

type reader struct {
	r    *bufio.Reader
	left int64 // of maxReply
}

// read reads one reply. A server's error comes back as Error; any other
// error means the connection is broken.
func (r *reader) read() (Reply, error) {
	r.left = maxReply
	return r.value(0, true)
}

func (r *reader) line() ([]byte, error) {
	var out []byte
	for {
		part, err := r.r.ReadSlice('\n')
		out = append(out, part...)
		if err == nil {
			break
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, noEOF(err)
		}
		if len(out) > maxLine {
			return nil, fmt.Errorf("%w: a line is too long", errProtocol)
		}
	}
	if err := r.take(int64(len(out))); err != nil {
		return nil, err
	}
	if len(out) < 3 || out[len(out)-2] != '\r' {
		return nil, errProtocol
	}
	return out[:len(out)-2], nil
}

func (r *reader) take(n int64) error {
	if r.left -= n; n < 0 || r.left < 0 {
		return fmt.Errorf("the answer is larger than %d MB", maxReply>>20)
	}
	return nil
}

// value reads a value; with keep false it is read and dropped.
func (r *reader) value(depth int, keep bool) (Reply, error) {
	line, err := r.line()
	if err != nil {
		return Reply{}, err
	}
	kind, rest := line[0], line[1:]
	switch kind {
	case '+':
		return Reply{Kind: kind, Str: rest, Size: int64(len(rest))}, nil
	case '-':
		if depth > 0 { // an error inside a list is a value of the list
			return Reply{Kind: '+', Str: rest, Size: int64(len(rest))}, nil
		}
		return Reply{}, Error(rest)
	case ':', '$', '*':
	default:
		return Reply{}, errProtocol
	}
	n, err := strconv.ParseInt(string(rest), 10, 64)
	if err != nil {
		return Reply{}, errProtocol
	}
	switch {
	case kind == ':':
		return Reply{Kind: kind, Int: n}, nil
	case n == -1:
		return Reply{Kind: kind, Null: true}, nil
	case kind == '$':
		return r.bulk(n, keep)
	}
	return r.list(n, depth, keep)
}

func (r *reader) bulk(n int64, keep bool) (Reply, error) {
	if err := r.take(n); err != nil {
		return Reply{}, err
	}
	out := Reply{Kind: '$', Size: n}
	if keep {
		out.Str = make([]byte, min(n, KeepBytes))
		if _, err := io.ReadFull(r.r, out.Str); err != nil {
			return Reply{}, noEOF(err)
		}
	}
	if _, err := io.CopyN(io.Discard, r.r, n-int64(len(out.Str))); err != nil {
		return Reply{}, noEOF(err)
	}
	var end [2]byte
	if _, err := io.ReadFull(r.r, end[:]); err != nil {
		return Reply{}, noEOF(err)
	}
	if end != [2]byte{'\r', '\n'} {
		return Reply{}, errProtocol
	}
	return out, nil
}

func (r *reader) list(n int64, depth int, keep bool) (Reply, error) {
	if n < 0 || depth == maxDepth {
		return Reply{}, errProtocol
	}
	out := Reply{Kind: '*'}
	for i := range n {
		kept := keep && i < KeepItems
		v, err := r.value(depth+1, kept)
		if err != nil {
			return Reply{}, err
		}
		if kept {
			out.Items = append(out.Items, v)
		}
	}
	return out, nil
}

// noEOF: the end of the stream inside a reply is never a normal end.
func noEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// appendCommand writes a command as RESP: a list of strings with their
// lengths, so no argument can be read as another command.
func appendCommand(b []byte, name string, args [][]byte) []byte {
	b = fmt.Appendf(b, "*%d\r\n$%d\r\n%s\r\n", len(args)+1, len(name), name)
	for _, a := range args {
		b = fmt.Appendf(b, "$%d\r\n", len(a))
		b = append(b, a...)
		b = append(b, "\r\n"...)
	}
	return b
}
