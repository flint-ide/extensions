package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxIssues = 100     // a page of Sentry's API
	maxAnswer = 8 << 20 // bytes of an answer
	// holdDefault is how long to wait after a 429 that doesn't say.
	holdDefault = time.Minute
	holdMax     = time.Hour
)

// issue is a group of the same error. Counts come as text.
type issue struct {
	ID          string    `json:"id"`
	ShortID     string    `json:"shortId"`
	Title       string    `json:"title"`
	Culprit     string    `json:"culprit"`
	Level       string    `json:"level"`
	Status      string    `json:"status"`
	Count       string    `json:"count"`
	UserCount   int64     `json:"userCount"`
	FirstSeen   time.Time `json:"firstSeen"`
	LastSeen    time.Time `json:"lastSeen"`
	IsUnhandled bool      `json:"isUnhandled"`
}

func (i issue) events() string {
	n, err := strconv.ParseInt(i.Count, 10, 64)
	if err != nil {
		return ""
	}
	return plural(n, "event")
}

// event is one time an error happened. Only what the extension uses is
// decoded: the request, the user, breadcrumbs and local variables, where the
// personal data is, are never looked at.
type event struct {
	Title      string
	Release    string
	Platform   string
	Tags       []tag
	Exceptions []exception // the one that was reported first, then its causes
}

type tag struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type exception struct {
	Type   string
	Value  string
	Frames []frame // the most recent call first
}

type frame struct {
	Filename string  `json:"filename"`
	AbsPath  string  `json:"absPath"`
	Module   string  `json:"module"`
	Function string  `json:"function"`
	Line     int     `json:"lineNo"`
	InApp    bool    `json:"inApp"`
	Context  [][]any `json:"context"` // [number, text] of the lines around it
}

// code is the text of the frame's own line.
func (f frame) code() string {
	for _, l := range f.Context {
		if len(l) == 2 && l[0] == float64(f.Line) {
			s, _ := l[1].(string)
			return s
		}
	}
	return ""
}

// client talks to one Sentry server's API. It is safe for concurrent use.
type client struct {
	http *http.Client
	turn chan struct{} // how many requests run at the same time
	now  func() time.Time

	mu   sync.Mutex
	hold time.Time // the server asked for no requests until then
}

func newClient(now func() time.Time) *client {
	return &client{
		// A redirect could take the token to another server: it is an error.
		http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		turn: make(chan struct{}, 2),
		now:  now,
	}
}

// held is when requests may go on; zero for now.
func (c *client) held() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.now().Before(c.hold) {
		return c.hold
	}
	return time.Time{}
}

// errHeld: the server's rate limit is reached.
type errHeld struct{ until time.Time }

func (e errHeld) Error() string {
	return "Sentry's rate limit is reached; requests go on at " + e.until.Local().Format("15:04:05")
}

// statusError is an answer that isn't a success.
type statusError struct {
	code   int
	detail string // the server's words: untrusted text
}

func (e statusError) Error() string {
	switch e.code {
	case http.StatusUnauthorized:
		return "Sentry refused the token"
	case http.StatusForbidden:
		return "the token may not do this, or there is no such project. Reading needs the permission event:read, resolving and archiving event:write"
	case http.StatusNotFound:
		return "Sentry doesn't know this organization, project or issue"
	}
	s := fmt.Sprintf("Sentry answered with status %d", e.code)
	if e.code >= 300 && e.code < 400 {
		return s + ", a redirect: check the address of the server"
	}
	if e.detail != "" {
		s += ": " + e.detail
	}
	return s
}

// do sends a request to a path of the API and decodes the answer.
func (c *client) do(ctx context.Context, p project, token, method, path string, query url.Values, body, answer any) error {
	select {
	case c.turn <- struct{}{}:
		defer func() { <-c.turn }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if until := c.held(); !until.IsZero() {
		return errHeld{until}
	}
	var in io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		in = strings.NewReader(string(b))
	}
	address := p.URL + "/api/0/organizations/" + p.Organization + path
	if len(query) > 0 {
		address += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, address, in)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "flint-sentry")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) { // without the address and its query
			err = ue.Err
		}
		if ctx.Err() == context.DeadlineExceeded {
			return errors.New("Sentry didn't answer in time")
		}
		return err
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer+1))
	if err != nil {
		return err
	}
	if res.StatusCode == http.StatusTooManyRequests {
		until := c.now().Add(holdFor(res.Header, c.now()))
		c.mu.Lock()
		c.hold = until
		c.mu.Unlock()
		return errHeld{until}
	}
	if res.StatusCode/100 != 2 {
		var d struct{ Detail string }
		_ = json.Unmarshal(data, &d) // a page of a proxy has none
		return statusError{res.StatusCode, line(d.Detail, 300)}
	}
	if len(data) > maxAnswer {
		return errors.New("Sentry's answer is too large")
	}
	if answer == nil {
		return nil
	}
	if err := json.Unmarshal(data, answer); err != nil {
		return errors.New("the answer is not from Sentry's API: check the address of the server")
	}
	return nil
}

// holdFor reads how long a 429 asks to wait: Retry-After, or the second at
// which Sentry's own window ends.
func holdFor(h http.Header, now time.Time) time.Duration {
	d := holdDefault
	if s, err := strconv.ParseInt(h.Get("Retry-After"), 10, 32); err == nil {
		d = time.Duration(s) * time.Second
	} else if t, err := http.ParseTime(h.Get("Retry-After")); err == nil {
		d = t.Sub(now)
	} else if s, err := strconv.ParseInt(h.Get("X-Sentry-Rate-Limit-Reset"), 10, 64); err == nil {
		d = time.Unix(s, 0).Sub(now)
	}
	return max(time.Second, min(d, holdMax))
}

var idPattern = regexp.MustCompile(`^[0-9]{1,30}$`)

// issues lists the issues a search finds, the one seen last first.
func (c *client) issues(ctx context.Context, p project, token, query, period string, limit int) ([]issue, error) {
	var all []issue
	err := c.do(ctx, p, token, http.MethodGet, "/issues/", url.Values{
		"projectSlug": {p.Project}, "query": {query}, "statsPeriod": {period}, "limit": {strconv.Itoa(limit)}, "sort": {"date"},
	}, nil, &all)
	if err != nil {
		return nil, err
	}
	out := []issue{}
	for _, i := range all {
		if idPattern.MatchString(i.ID) && len(out) < limit { // it goes into addresses
			out = append(out, i)
		}
	}
	return out, nil
}

// setStatus resolves ("resolved") or archives ("ignored") an issue.
func (c *client) setStatus(ctx context.Context, p project, token, id, status string) error {
	return c.do(ctx, p, token, http.MethodPut, "/issues/"+id+"/", nil, map[string]string{"status": status}, nil)
}

// latest reads the newest event of an issue.
func (c *client) latest(ctx context.Context, p project, token, id string) (*event, error) {
	var raw struct {
		Title    string `json:"title"`
		Platform string `json:"platform"`
		Release  *struct {
			Version string `json:"version"`
		} `json:"release"`
		Tags    []tag `json:"tags"`
		Entries []struct {
			Type string          `json:"type"`
			Data json.RawMessage `json:"data"`
		} `json:"entries"`
	}
	if err := c.do(ctx, p, token, http.MethodGet, "/issues/"+id+"/events/latest/", nil, nil, &raw); err != nil {
		return nil, err
	}
	ev := &event{Title: raw.Title, Platform: raw.Platform, Tags: raw.Tags}
	if raw.Release != nil {
		ev.Release = raw.Release.Version
	}
	var threads []exception
	for _, e := range raw.Entries {
		switch e.Type {
		case "exception":
			ev.Exceptions = append(ev.Exceptions, values(e.Data, false)...)
		case "threads":
			threads = values(e.Data, true)
		}
	}
	if !hasFrames(ev.Exceptions) { // a crash, or a message with a stack trace
		ev.Exceptions = append(ev.Exceptions, threads...)
	}
	return ev, nil
}

func hasFrames(xs []exception) bool {
	for _, x := range xs {
		if len(x.Frames) > 0 {
			return true
		}
	}
	return false
}

// values reads the exceptions of an event, or of its threads the one that
// crashed. Sentry has the oldest first, of causes and of calls; people read
// them the other way round. A value of a type nobody expects is skipped.
func values(data json.RawMessage, threads bool) []exception {
	var d struct {
		Values []struct {
			Type       string `json:"type"`
			Value      string `json:"value"`
			Name       string `json:"name"`
			Crashed    bool   `json:"crashed"`
			Current    bool   `json:"current"`
			Stacktrace *struct {
				Frames []frame `json:"frames"`
			} `json:"stacktrace"`
		} `json:"values"`
	}
	_ = json.Unmarshal(data, &d)
	var out []exception
	for i := len(d.Values) - 1; i >= 0; i-- {
		v := d.Values[i]
		if threads && !v.Crashed && !v.Current {
			continue
		}
		x := exception{Type: v.Type, Value: v.Value}
		if threads {
			x.Type = "Thread " + v.Name
		}
		if v.Stacktrace != nil {
			for j := len(v.Stacktrace.Frames) - 1; j >= 0; j-- {
				x.Frames = append(x.Frames, v.Stacktrace.Frames[j])
			}
		}
		out = append(out, x)
	}
	return out
}
