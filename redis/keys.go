package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"time"

	"github.com/flint-ide/extensions/redis/internal/redis"
)

// Limits on a listing. Flint waits 5 seconds for a view, so the scan stops
// before that and says that it isn't complete.
const (
	scanPage   = 1000
	scanBudget = 2500 * time.Millisecond
	maxLevels  = 12
	// maxChildren keys and groups are shown under one node.
	maxChildren = 500
)

// listing is what SCAN found in a connection's database so far.
type listing struct {
	total  int64 // DBSIZE
	keys   []string
	cursor string // where to go on; "0" at the end
	root   *node
	byHash map[string]*node // see node.hash
}

func (l *listing) complete() bool { return l.cursor == "0" }

// node is a key, or a group of keys with the same prefix.
type node struct {
	label    string // what the group adds to its parent's prefix, or the key's own part
	prefix   string // the group's whole prefix, or the key
	group    bool
	keys     int
	children []*node
}

// hash names a node in item ids: a key can hold any bytes and be longer than
// the 256 characters of an id.
func (n *node) hash() string {
	kind := "k"
	if n.group {
		kind = "g"
	}
	sum := sha256.Sum256([]byte(n.prefix))
	return kind + hex.EncodeToString(sum[:16])
}

// scan goes on listing keys that match pattern until there are limit of them,
// the end, or the end of its time.
func (l *listing) scan(ctx context.Context, c *redis.Client, pattern, separator string, limit int) error {
	total, err := c.Do(ctx, "DBSIZE")
	if err != nil {
		return err
	}
	l.total = total.Int
	seen := make(map[string]bool, len(l.keys)) // SCAN may return a key twice
	for _, k := range l.keys {
		seen[k] = true
	}
	for end := time.Now().Add(scanBudget); len(l.keys) < limit && time.Now().Before(end); {
		args := []any{cmp.Or(l.cursor, "0")}
		if pattern != "" {
			args = append(args, "MATCH", pattern)
		}
		next, items, err := c.Scan(ctx, "SCAN", append(args, "COUNT", scanPage)...)
		if err != nil {
			return err
		}
		for _, it := range items {
			// A key whose name was cut can't be asked about.
			if k := string(it.Str); it.Size == int64(len(it.Str)) && !seen[k] {
				seen[k] = true
				l.keys = append(l.keys, k)
			}
		}
		if l.cursor = next; next == "0" {
			break
		}
	}
	l.root = tree(l.keys, separator)
	l.byHash = map[string]*node{}
	l.root.index(l.byHash)
	return nil
}

func (n *node) index(m map[string]*node) {
	for _, c := range n.children {
		m[c.hash()] = c
		c.index(m)
	}
}

// tree groups keys by the parts between separators. A group of one key is
// that key, and a group whose only child is a group is one group
// ("app:cache").
func tree(keys []string, separator string) *node {
	keys = slices.Clone(keys)
	slices.SortFunc(keys, natural)
	root := &node{group: true}
	root.children = group(keys, "", separator, 0)
	root.keys = len(keys)
	return root
}

func group(keys []string, prefix, separator string, level int) []*node {
	var groups, single []*node
	byPart := map[string][]string{}
	var parts []string
	for _, k := range keys {
		part, _, more := strings.Cut(k[len(prefix):], separator)
		if separator == "" || !more || level == maxLevels {
			single = append(single, &node{label: k[len(prefix):], prefix: k, keys: 1})
			continue
		}
		if byPart[part] == nil {
			parts = append(parts, part)
		}
		byPart[part] = append(byPart[part], k)
	}
	for _, part := range parts {
		in := byPart[part]
		if len(in) == 1 {
			single = append(single, &node{label: in[0][len(prefix):], prefix: in[0], keys: 1})
			continue
		}
		g := &node{label: part, prefix: prefix + part + separator, group: true, keys: len(in)}
		g.children = group(in, g.prefix, separator, level+1)
		if len(g.children) == 1 && g.children[0].group {
			only := g.children[0]
			only.label = g.label + separator + only.label
			g = only
		}
		groups = append(groups, g)
	}
	slices.SortStableFunc(single, func(a, b *node) int { return natural(a.label, b.label) })
	return append(groups, single...)
}

// natural orders text with the numbers in it by value: user:2 before user:10.
func natural(a, b string) int {
	for a != "" && b != "" {
		da, db := digits(a), digits(b)
		if da == 0 || db == 0 {
			if a[0] != b[0] {
				return cmp.Compare(a[0], b[0])
			}
			a, b = a[1:], b[1:]
			continue
		}
		na, nb := strings.TrimLeft(a[:da], "0"), strings.TrimLeft(b[:db], "0")
		if c := cmp.Or(cmp.Compare(len(na), len(nb)), cmp.Compare(na, nb), cmp.Compare(da, db)); c != 0 {
			return c
		}
		a, b = a[da:], b[db:]
	}
	return cmp.Compare(len(a), len(b))
}

func digits(s string) int {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return i
}

// facts are what the panel says about a key.
type facts struct {
	kind string        // TYPE; "none" for a key that is gone
	ttl  time.Duration // -1: no expiry
	size int64         // elements, or bytes of a string; -1 unknown
}

// sizeOf are the commands that count a type's elements; each is O(1).
var sizeOf = map[string]struct{ command, unit string }{
	"string": {"STRLEN", ""}, "hash": {"HLEN", "field"}, "list": {"LLEN", "item"},
	"set": {"SCARD", "member"}, "zset": {"ZCARD", "member"}, "stream": {"XLEN", "entry"},
}

func keyFacts(ctx context.Context, c *redis.Client, keys []string) ([]facts, error) {
	var cmds []redis.Command
	for _, k := range keys {
		cmds = append(cmds, redis.Cmd("TYPE", k), redis.Cmd("PTTL", k))
	}
	rs, err := c.Pipeline(ctx, cmds)
	if err != nil {
		return nil, err
	}
	out := make([]facts, len(keys))
	cmds = nil
	var sized []int
	for i, k := range keys {
		if err := rs[2*i].Err; err != nil {
			return nil, err
		}
		f := facts{kind: string(rs[2*i].Str), ttl: -1, size: -1}
		if ttl := rs[2*i+1]; ttl.Err == nil && ttl.Int >= 0 {
			f.ttl = time.Duration(ttl.Int) * time.Millisecond
		}
		if s, ok := sizeOf[f.kind]; ok {
			cmds, sized = append(cmds, redis.Cmd(s.command, k)), append(sized, i)
		}
		out[i] = f
	}
	if rs, err = c.Pipeline(ctx, cmds); err != nil {
		return nil, err
	}
	for j, i := range sized {
		if rs[j].Err == nil {
			out[i].size = rs[j].Int
		}
	}
	return out, nil
}

// describe is "hash · 12 fields · expires in 2 h".
func (f facts) describe() string {
	if f.kind == "none" {
		return "gone"
	}
	out := []string{text(f.kind, 40)}
	switch unit := sizeOf[f.kind].unit; {
	case f.size < 0:
	case f.kind == "string":
		out = append(out, bytesText(f.size))
	case unit == "entry" && f.size != 1:
		out = append(out, number(f.size)+" entries")
	default:
		out = append(out, plural(f.size, unit))
	}
	if f.ttl >= 0 {
		out = append(out, "expires in "+span(f.ttl))
	}
	return strings.Join(out, " · ")
}
