package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Keys, values and the server's messages are written by strangers: any bytes
// at all. They reach the screen as plain text in which nothing is invisible.

// show writes b as text of at most limit characters: what isn't printable is
// escaped as in redis-cli (\n, \x00), and so are the characters that reorder
// or hide text. size is the full length of a value cut before it got here.
func show(b []byte, size int64, limit int) string {
	var out strings.Builder
	n := 0
	for i := 0; i < len(b); {
		r, w := utf8.DecodeRune(b[i:])
		var s string
		switch {
		case r == utf8.RuneError && w == 1:
			if !utf8.FullRune(b[i:]) && int64(len(b)) < size {
				i = len(b) // the cut went through a character
				continue
			}
			s = fmt.Sprintf(`\x%02x`, b[i])
		case r == ' ' || unicode.IsPrint(r):
			s = string(r)
		default:
			s = strings.Trim(strconv.QuoteRuneToASCII(r), "'")
		}
		if n += utf8.RuneCountInString(s); n > limit-1 && i+w < len(b) || n > limit {
			return out.String() + "…"
		}
		out.WriteString(s)
		i += w
	}
	if size > int64(len(b)) {
		out.WriteString("…")
	}
	return out.String()
}

// text shows a whole string.
func text(s string, limit int) string { return show([]byte(s), int64(len(s)), limit) }

// isText: b can be shown as lines of text. A cut may have gone through its
// last character.
func isText(b []byte, cut bool) bool {
	if cut {
		for i := 0; i < utf8.UTFMax && len(b) > 0 && !utf8.Valid(b); i++ {
			b = b[:len(b)-1]
		}
	}
	return utf8.Valid(b) && !strings.ContainsFunc(string(b), func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
	})
}

// bytesText is "512 bytes", "1.4 KB".
func bytesText(n int64) string {
	switch {
	case n == 1:
		return "1 byte"
	case n < 1024:
		return fmt.Sprintf("%d bytes", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	case n < 1<<30:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
}

// number is "12,345".
func number(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func plural(n int64, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return number(n) + " " + one + "s"
}

// span is a duration in its two largest units: "2 h 5 min".
func span(d time.Duration) string {
	units := []struct {
		d    time.Duration
		name string
	}{{24 * time.Hour, "d"}, {time.Hour, "h"}, {time.Minute, "min"}, {time.Second, "s"}}
	for i, u := range units {
		if d < u.d {
			continue
		}
		out := fmt.Sprintf("%d %s", d/u.d, u.name)
		if i+1 < len(units) {
			if rest := d % u.d / units[i+1].d; rest > 0 {
				out += fmt.Sprintf(" %d %s", rest, units[i+1].name)
			}
		}
		return out
	}
	return "less than 1 s"
}
