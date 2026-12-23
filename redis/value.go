package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/flint-ide/extensions/redis/internal/redis"
)

// Limits on a value tab.
const (
	maxMembers  = 1000 // elements asked for
	maxEntries  = 200  // of a stream
	maxLines    = 2000 // of a string
	maxCell     = 1000 // characters
	maxHexBytes = 4096
	stringBytes = redis.KeepBytes
)

type column struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Type  string `json:"type,omitempty"`
}

type row struct {
	ID    string         `json:"id"`
	Cells map[string]any `json:"cells"`
}

type table struct {
	Kind    string   `json:"kind"` // "table"
	Columns []column `json:"columns"`
	Rows    []row    `json:"rows"`
}

func newTable(cols ...column) *table { return &table{Kind: "table", Columns: cols, Rows: []row{}} }

// add appends a row; cells are in the order of the columns, nil for none.
func (t *table) add(cells ...any) {
	m := map[string]any{}
	for i, c := range cells {
		if c != nil {
			m[t.Columns[i].ID] = c
		}
	}
	t.Rows = append(t.Rows, row{ID: strconv.Itoa(len(t.Rows)), Cells: m})
}

// more says, in the last column of a last row, that something isn't shown.
func (t *table) more(note string) {
	cells := make([]any, len(t.Columns))
	cells[len(cells)-1] = "… " + note
	t.add(cells...)
}

func cell(r redis.Reply) string {
	if r.Kind == ':' {
		return strconv.FormatInt(r.Int, 10)
	}
	return show(r.Str, r.Size, maxCell)
}

// valueTable reads the beginning of a key's value, by its type.
func valueTable(ctx context.Context, c *redis.Client, key string) (any, error) {
	fs, err := keyFacts(ctx, c, []string{key})
	if err != nil {
		return nil, err
	}
	f := fs[0]
	name := column{ID: "field", Title: "Field"}
	value := column{ID: "value", Title: "Value"}
	switch f.kind {
	case "none":
		return note("This key doesn't exist any more: it was deleted or it expired."), nil
	case "string":
		r, err := c.Do(ctx, "GETRANGE", key, 0, stringBytes-1)
		if err != nil {
			return nil, err
		}
		return stringTable(r.Str, max(f.size, r.Size)), nil
	case "hash":
		items, err := members(ctx, c, "HSCAN", key, 2*maxMembers)
		if err != nil {
			return nil, err
		}
		t := newTable(name, value)
		for _, p := range redis.Pairs(items) {
			t.add(cell(p[0]), cell(p[1]))
		}
		return t.done(f), nil
	case "set":
		items, err := members(ctx, c, "SSCAN", key, maxMembers)
		if err != nil {
			return nil, err
		}
		t := newTable(column{ID: "member", Title: "Member"})
		for _, m := range items {
			t.add(cell(m))
		}
		return t.done(f), nil
	case "list":
		r, err := c.Do(ctx, "LRANGE", key, 0, maxMembers-1)
		if err != nil {
			return nil, err
		}
		t := newTable(column{ID: "index", Title: "Index", Type: "number"}, value)
		for i, v := range r.Items {
			t.add(i, cell(v))
		}
		return t.done(f), nil
	case "zset":
		r, err := c.Do(ctx, "ZRANGE", key, 0, maxMembers-1, "WITHSCORES")
		if err != nil {
			return nil, err
		}
		t := newTable(column{ID: "rank", Title: "Rank", Type: "number"}, column{ID: "score", Title: "Score"}, column{ID: "member", Title: "Member"})
		for i, p := range redis.Pairs(r.Items) {
			t.add(i, cell(p[1]), cell(p[0])) // as text: a score may be inf; Rank sorts by it
		}
		return t.done(f), nil
	case "stream":
		r, err := c.Do(ctx, "XREVRANGE", key, "+", "-", "COUNT", maxEntries)
		if err != nil {
			return nil, err
		}
		t := newTable(column{ID: "id", Title: "Id"}, column{ID: "time", Title: "Time", Type: "date"}, column{ID: "fields", Title: "Fields"})
		for _, e := range r.Items {
			if len(e.Items) == 2 {
				id := cell(e.Items[0])
				t.add(id, entryTime(id), fields(e.Items[1].Items))
			}
		}
		return t.done(f), nil
	}
	return note(fmt.Sprintf("Flint can't show values of the type %s.", text(f.kind, 40))), nil
}

// done notes the elements that aren't shown.
func (t *table) done(f facts) *table {
	if left := f.size - int64(len(t.Rows)); left > 0 {
		t.more(number(left) + " more not shown")
	}
	return t
}

// members reads up to limit elements of a hash or set. A small one comes
// whole in one page, whatever COUNT says.
func members(ctx context.Context, c *redis.Client, command, key string, limit int) ([]redis.Reply, error) {
	var out []redis.Reply
	for cursor := "0"; ; {
		next, items, err := c.Scan(ctx, command, key, cursor, "COUNT", 200)
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
		if len(out) >= limit || next == "0" {
			return out[:min(len(out), limit)], nil
		}
		cursor = next
	}
}

// entryTime is when a stream's entry was added: its id starts with it.
func entryTime(id string) any {
	ms, _, _ := strings.Cut(id, "-")
	n, err := strconv.ParseInt(ms, 10, 64)
	if err != nil || n < 1e11 || n > 1e14 { // an id of the application's own
		return nil
	}
	return time.UnixMilli(n).UTC().Format(time.RFC3339)
}

func fields(items []redis.Reply) string {
	var out []string
	for _, p := range redis.Pairs(items) {
		out = append(out, show(p[0].Str, p[0].Size, 100)+"="+show(p[1].Str, p[1].Size, 300))
	}
	return text(strings.Join(out, "  "), maxCell)
}

// stringTable shows a string by lines, JSON laid out, and anything that isn't
// text as a hex dump. size is its full length.
func stringTable(b []byte, size int64) *table {
	cut := int64(len(b)) < size
	if !isText(b, cut) {
		t := newTable(column{ID: "offset", Title: "Offset"}, column{ID: "hex", Title: "Bytes"}, column{ID: "text", Title: "Text"})
		part := b[:min(len(b), maxHexBytes)]
		for i := 0; i < len(part); i += 16 {
			line := part[i:min(i+16, len(part))]
			t.add(fmt.Sprintf("%08x", i), spaced(line), ascii(line))
		}
		if left := size - int64(len(part)); left > 0 {
			t.more(bytesText(left) + " more not shown")
		}
		return t
	}
	t := newTable(column{ID: "line", Title: "Line", Type: "number"}, column{ID: "value", Title: "Value"})
	var laid bytes.Buffer
	if trimmed := bytes.TrimSpace(b); !cut && len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') && json.Indent(&laid, trimmed, "", "  ") == nil {
		b = laid.Bytes()
	}
	lines := bytes.Split(b, []byte("\n"))
	for i, l := range lines[:min(len(lines), maxLines)] {
		l = bytes.TrimSuffix(l, []byte("\r"))
		l = bytes.ReplaceAll(l, []byte("\t"), []byte("    "))
		t.add(i+1, show(l, int64(len(l)), maxCell))
	}
	switch {
	case len(lines) > maxLines:
		t.more(plural(int64(len(lines)-maxLines), "line") + " or more not shown")
	case cut:
		t.more(bytesText(size-int64(len(b))) + " more not shown")
	}
	return t
}

func spaced(b []byte) string {
	h := hex.EncodeToString(b)
	var out strings.Builder
	for i := 0; i < len(h); i += 2 {
		if i > 0 {
			out.WriteByte(' ')
		}
		out.WriteString(h[i : i+2])
	}
	return out.String()
}

func ascii(b []byte) string {
	out := bytes.Clone(b)
	for i, c := range out {
		if c < 0x20 || c > 0x7e {
			out[i] = '.'
		}
	}
	return string(out)
}

// infoTable is the server's INFO by section.
func infoTable(info []byte) *table {
	t := newTable(column{ID: "section", Title: "Section"}, column{ID: "name", Title: "Name"}, column{ID: "value", Title: "Value"})
	section := ""
	for _, l := range strings.Split(string(info), "\n") {
		l = strings.TrimSpace(l)
		if s, ok := strings.CutPrefix(l, "#"); ok {
			section = strings.TrimSpace(s)
			continue
		}
		if k, v, ok := strings.Cut(l, ":"); ok && len(t.Rows) < maxLines {
			t.add(text(section, 60), text(k, 100), text(v, maxCell))
		}
	}
	return t
}
