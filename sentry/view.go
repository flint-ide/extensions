package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	maxLabel   = 200
	maxText    = 2000 // Flint's limit
	maxFrames  = 200  // of an exception
	maxReasons = 10   // exceptions of an event
)

type action struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type command struct {
	ID   string            `json:"id"`
	Args map[string]string `json:"args"`
}

type item struct {
	ID          string   `json:"id"`
	Label       string   `json:"label"`
	Description string   `json:"description,omitempty"`
	Tooltip     string   `json:"tooltip,omitempty"`
	Icon        string   `json:"icon,omitempty"`
	HasChildren bool     `json:"hasChildren,omitempty"`
	Actions     []action `json:"actions,omitempty"`
	Command     *command `json:"command,omitempty"`
}

func note(text string, actions ...action) map[string]any {
	return map[string]any{"kind": "message", "text": cut(text, maxText), "actions": actions}
}

func treeView(items []item) map[string]any {
	return map[string]any{"kind": "tree", "items": items}
}

// Item ids:
//
//	project
//	issue:<issue>
//	exception:<issue>:<exception>
//	frame:<issue>:<exception>:<frame>
//	library:<issue>:<exception>:<first frame>:<number of frames>
func splitItem(id string) (kind, issue string, at []int) {
	parts := strings.Split(id, ":")
	kind = parts[0]
	if len(parts) > 1 {
		issue = parts[1]
		for _, s := range parts[2:] {
			n, err := strconv.Atoi(s)
			if err != nil || n < 0 {
				return "", "", nil
			}
			at = append(at, n)
		}
	}
	return kind, issue, at
}

// resolve answers view/resolve for the panel.
func (e *ext) resolve(parent string) (any, error) {
	p, err := e.store.load()
	if err != nil {
		return nil, err
	}
	if p == nil {
		return notConnected(), nil
	}
	if parent == "" {
		return e.list(*p)
	}
	kind, id, at := splitItem(parent)
	if kind != "issue" && kind != "library" {
		return nil, unknown("item", parent)
	}
	ev, done, err := e.event(*p, id)
	switch {
	case err != nil:
		return nil, err
	case !done:
		return treeView([]item{{ID: "loading:" + id, Label: "Loading…"}}), nil
	case ev == nil:
		return treeView([]item{}), nil // an issue that left the list
	case kind == "library":
		return treeView(e.library(ev, id, at)), nil
	}
	e.mu.Lock()
	e.last = id
	e.mu.Unlock()
	return treeView(e.stack(ev, id)), nil
}

// readIssues reads the issues, unless that was just done.
func (e *ext) readIssues(p project) {
	e.mu.Lock()
	due := e.tried.IsZero() || e.now().Sub(e.tried) >= fresh
	s, gen := e.settings, e.gen
	e.mu.Unlock()
	if due {
		e.wait(fmt.Sprintf("issues %d", gen), func(ctx context.Context) {
			token, err := e.token(p)
			var is []issue
			if err == nil {
				is, err = e.api.issues(ctx, p, token, s.Query, s.period(), maxIssues)
			}
			e.mu.Lock()
			defer e.mu.Unlock()
			if e.gen != gen {
				return
			}
			e.tried, e.failed = e.now(), err
			if err == nil {
				e.issues, e.read = is, e.tried
			}
			e.schedule()
		})
	}
}

// problem is what a view says instead of the issues.
func problem(err error) any {
	return note(sentence(err), action{"refresh", "Try Again"}, action{"connect", "Edit Connection"})
}

var loading = note("Loading the issues…")

// list shows the issues in the panel. When they can't be read the last list
// stays, with a row that says so.
func (e *ext) list(p project) (any, error) {
	e.readIssues(p)
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case e.read.IsZero() && e.failed != nil:
		return problem(e.failed), nil
	case e.read.IsZero():
		return loading, nil
	}
	now, s := e.now(), e.settings
	found := number(int64(len(e.issues)))
	if len(e.issues) == maxIssues {
		found = "the latest " + found
	}
	items := []item{{
		ID: "project", Label: p.name(), Description: found + " · last " + s.period(), Icon: "puzzle",
		Tooltip: cut(p.URL+" · "+line(cmp.Or(s.Query, "all issues"), 500)+" · read at "+e.read.Local().Format("15:04"), maxText),
		Command: &command{ID: cmdOpenTable},
		Actions: []action{{"refresh", "Refresh Issues"}, {"browse", "Open in Sentry"}, {"connect", "Edit Connection…"}, {"disconnect", "Disconnect…"}},
	}}
	if e.failed != nil {
		items = append(items, item{ID: "failed", Label: "Not refreshed since " + e.read.Local().Format("15:04"), Description: cut(e.failed.Error(), maxLabel), Tooltip: cut(sentence(e.failed), maxText)})
	}
	if len(e.issues) == 0 {
		items = append(items, item{ID: "none", Label: "No issues", Tooltip: "Change the search in Settings ▸ Sentry"})
	}
	for _, i := range e.issues {
		items = append(items, issueItem(i, now))
	}
	return treeView(items), nil
}

func issueItem(i issue, now time.Time) item {
	users := ""
	if i.UserCount > 0 {
		users = plural(i.UserCount, "user")
	}
	kind := i.Level
	if i.IsUnhandled {
		kind += ", unhandled"
	}
	return item{
		ID: "issue:" + i.ID, Label: cmp.Or(line(i.Title, maxLabel), "(no title)"), Description: join(" · ", line(i.Level, 20), i.events(), users, ago(i.LastSeen, now)),
		Tooltip:     cut(join("\n", line(i.Title, 1000), join(" · ", i.events(), users), line(i.Culprit, 300), join(" · ", line(i.ShortID, 60), line(kind, 40), line(i.Status, 20)), "First seen "+i.FirstSeen.Local().Format("2006-01-02 15:04")+", last "+i.LastSeen.Local().Format("2006-01-02 15:04")), maxText),
		HasChildren: true,
		Actions:     issueActions,
	}
}

var issueActions = []action{{"ask", "Fix with Agent"}, {"browse", "Open in Sentry"}, {"resolve", "Resolve…"}, {"archive", "Archive…"}}

// table shows the issues with a column for every fact, which a panel has no
// room for.
func (e *ext) table() (any, error) {
	p, err := e.store.load()
	if err != nil {
		return nil, err
	}
	if p == nil {
		return notConnected(), nil
	}
	e.readIssues(*p)
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case e.failed != nil: // a table has no place for a note about an old list
		return problem(e.failed), nil
	case e.read.IsZero():
		return loading, nil
	}
	rows := []map[string]any{}
	for _, i := range e.issues {
		cells := map[string]any{"level": line(i.Level, 20), "title": cmp.Or(line(i.Title, 500), "(no title)"), "users": i.UserCount, "id": line(i.ShortID, 60)}
		if n, err := strconv.ParseInt(i.Count, 10, 64); err == nil {
			cells["events"] = n
		}
		for column, t := range map[string]time.Time{"last": i.LastSeen, "first": i.FirstSeen} {
			if !t.IsZero() {
				cells[column] = t.UTC().Format(time.RFC3339)
			}
		}
		rows = append(rows, map[string]any{"id": "issue:" + i.ID, "cells": cells})
	}
	return map[string]any{
		"kind": "table", "rows": rows, "actions": issueActions,
		"columns": []map[string]any{
			{"id": "level", "title": "Level", "type": "badge", "badges": map[string]string{"fatal": "error", "error": "error", "warning": "warning", "info": "info"}},
			{"id": "title", "title": "Issue"},
			{"id": "events", "title": "Events", "type": "number"},
			{"id": "users", "title": "Users", "type": "number"},
			{"id": "last", "title": "Last Seen", "type": "date"},
			{"id": "first", "title": "First Seen", "type": "date"},
			{"id": "id", "title": "Id"},
		},
		"sort": map[string]any{"column": "last", "descending": true},
	}, nil
}

func notConnected() any {
	return note("Connect a Sentry project to see its unresolved issues.", action{"connect", "Connect a Project"})
}

func join(sep string, parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), sep)
}

func sentence(err error) string {
	s := reason(err)
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

// issue finds an issue of the list.
func (e *ext) issue(id string) (issue, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	i := slices.IndexFunc(e.issues, func(i issue) bool { return i.ID == id })
	if i < 0 {
		return issue{}, false
	}
	return e.issues[i], true
}

// event reads an issue's latest event once for every time the issue is seen.
// It is nil for an issue that isn't in the list, and done is false when
// Sentry takes longer than a view may.
func (e *ext) event(p project, id string) (ev *event, done bool, err error) {
	i, ok := e.issue(id)
	if !ok {
		return nil, true, nil
	}
	e.mu.Lock()
	l, gen := e.events[id], e.gen
	e.mu.Unlock()
	if l != nil && l.err == nil && l.seen.Equal(i.LastSeen) {
		return l.event, true, nil
	}
	done = e.wait(fmt.Sprintf("event %d %s", gen, id), func(ctx context.Context) {
		l := &latest{seen: i.LastSeen}
		var token string
		if token, l.err = e.token(p); l.err == nil {
			l.event, l.err = e.api.latest(ctx, p, token, id)
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.gen == gen {
			e.events[id] = l
		}
	})
	e.mu.Lock()
	defer e.mu.Unlock()
	if l = e.events[id]; !done || l == nil {
		return nil, done, nil
	}
	return l.event, true, l.err
}

// index is the list of the workspace's files, read again after a minute.
func (e *ext) index() index {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.files == nil || e.now().Sub(e.indexed) >= indexTTL {
		e.files, e.indexed = newIndex(e.roots, e.now), e.now()
	}
	return e.files
}

// stack shows an event's exceptions with their frames, the most recent call
// first. Frames of libraries are folded, unless there are no others.
func (e *ext) stack(ev *event, id string) []item {
	files := e.index()
	items := []item{}
	for xi, x := range ev.Exceptions[:min(len(ev.Exceptions), maxReasons)] {
		label := join(": ", line(x.Type, 100), line(x.Value, maxLabel))
		if xi > 0 {
			label = "Caused by " + label
		}
		items = append(items, item{ID: fmt.Sprintf("exception:%s:%d", id, xi), Label: cut(label, maxLabel), Tooltip: cut(join(": ", line(x.Type, 200), line(x.Value, 1500)), maxText)})
		frames := x.Frames[:min(len(x.Frames), maxFrames)]
		own := slices.ContainsFunc(frames, func(f frame) bool { return f.InApp })
		for i := 0; i < len(frames); {
			if frames[i].InApp || !own {
				items = append(items, frameItem(files, id, xi, i, frames[i]))
				i++
				continue
			}
			n := 0
			for i+n < len(frames) && !frames[i+n].InApp {
				n++
			}
			items = append(items, item{ID: fmt.Sprintf("library:%s:%d:%d:%d", id, xi, i, n), Label: plural(int64(n), "library frame"), HasChildren: true})
			i += n
		}
		if left := len(x.Frames) - len(frames); left > 0 {
			items = append(items, item{ID: fmt.Sprintf("rest:%s:%d", id, xi), Label: fmt.Sprintf("… and %s", plural(int64(left), "more frame"))})
		}
	}
	if !hasFrames(ev.Exceptions) {
		items = append(items, item{ID: "nostack:" + id, Label: "The latest event has no stack trace"})
	}
	return items
}

// library shows a folded run of frames.
func (e *ext) library(ev *event, id string, at []int) []item {
	items := []item{}
	if len(at) != 3 || at[0] >= len(ev.Exceptions) {
		return items
	}
	frames := ev.Exceptions[at[0]].Frames
	files := e.index()
	for i := at[1]; i < min(at[1]+min(at[2], maxFrames), len(frames)); i++ {
		items = append(items, frameItem(files, id, at[0], i, frames[i]))
	}
	return items
}

func frameItem(files index, id string, xi, fi int, f frame) item {
	it := item{ID: fmt.Sprintf("frame:%s:%d:%d", id, xi, fi), Label: cmp.Or(line(f.Function, maxLabel), "(anonymous)"), Description: place(line(cmp.Or(f.Filename, f.AbsPath, f.Module), maxLabel), f.Line)}
	tips := []string{line(cmp.Or(f.AbsPath, f.Filename, f.Module), 500), line(f.code(), 500)}
	if s, ok := files.find(f); ok {
		it.Icon = "files"
		it.Command = &command{ID: cmdOpenFrame, Args: map[string]string{"item": it.ID}}
		tips = append(tips, "Opens "+s.rel)
	} else {
		tips = append(tips, "Not found in the open folders")
	}
	it.Tooltip = cut(join("\n", tips...), maxText)
	return it
}

func place(file string, line int) string {
	if line <= 0 || file == "" {
		return file
	}
	return file + ":" + strconv.Itoa(line)
}
