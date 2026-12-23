package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Limits on what the panel sends (Flint cuts text at 2,000 characters).
const (
	maxLabel = 200
	maxText  = 2000
)

type action struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// missing says which program would be needed to run anything.
func (e *ext) missing() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if p := e.settings.Program; p == "terraform" || p == "tofu" {
		return p + " is not on your PATH"
	}
	return "Neither terraform nor tofu is on your PATH"
}

// itemID is a module's item id: a path can be longer than Flint's 256
// characters for one.
func itemID(m module) string {
	sum := sha256.Sum256([]byte(m.Dir))
	return "module:" + hex.EncodeToString(sum[:12])
}

// find looks an item up: a module's, or one of its problems' ("<module>/3").
func (e *ext) find(item string) (m module, p *problem, ok bool) {
	id, index, isProblem := strings.Cut(item, "/")
	for _, m := range e.list() {
		if itemID(m) != id {
			continue
		}
		if !isProblem {
			return m, nil, true
		}
		r := e.result(m)
		if i, err := strconv.Atoi(index); err == nil && r != nil && i >= 0 && i < len(r.problems) {
			return m, &r.problems[i], true
		}
	}
	return module{}, nil, false
}

func (e *ext) result(m module) *result {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.results[m.Dir]
}

// view is the panel's content for parent ("" for the top level).
func (e *ext) view(parent string) map[string]any {
	if parent != "" {
		m, _, ok := e.find(parent)
		if !ok {
			return treeView(nil) // a module that is gone
		}
		return treeView(e.problemItems(m))
	}
	e.mu.Lock()
	folders := len(e.roots)
	e.mu.Unlock()
	modules := e.list()
	switch {
	case folders == 0:
		return note("Open a folder you trust to see its Terraform and OpenTofu modules.")
	case len(modules) == 0:
		return note("No Terraform or OpenTofu files (.tf, .tofu) in the open folders.")
	}
	items := []map[string]any{}
	if e.programFor(modules[0]) == "" {
		items = append(items, map[string]any{"id": "no-program", "label": e.missing(), "tooltip": e.missing() + ". Install Terraform or OpenTofu to run init, validate, plan and apply from here."})
	}
	for _, m := range modules {
		items = append(items, e.moduleItem(m))
	}
	return treeView(items)
}

func treeView(items []map[string]any) map[string]any {
	if items == nil {
		items = []map[string]any{}
	}
	return map[string]any{"kind": "tree", "items": items}
}

func note(text string) map[string]any {
	return map[string]any{"kind": "message", "text": text, "actions": []action{{"refresh", "Refresh"}}}
}

func (e *ext) moduleItem(m module) map[string]any {
	program, r := e.programFor(m), e.result(m)
	desc, tip := e.state(m, r)
	tips := []string{m.Dir, tip}
	var acts []action
	if program != "" {
		tips = append(tips, "Runs "+program)
		acts = []action{
			{"init", "Init"}, {"validate", "Validate"}, {"plan", "Plan"}, {"apply", "Apply…"}, {"destroy", "Destroy…"},
			{"fmt", "Format"}, {"validate-terminal", "Validate in Terminal"},
		}
	}
	if r != nil && len(r.problems) > 0 {
		acts = append(acts, action{"ask", "Ask the Agent to Fix Problems"})
	}
	return map[string]any{
		"id": itemID(m), "label": cut(m.Label, maxLabel), "description": cut(desc, maxText), "tooltip": cut(strings.Join(tips, " · "), maxText),
		"icon": "files", "hasChildren": r != nil && (len(r.problems) > 0 || r.err != nil), "actions": acts,
	}
}

// state is what the panel says about a module, short and in full.
func (e *ext) state(m module, r *result) (short, full string) {
	e.mu.Lock()
	busy := e.busy[m.Dir]
	e.mu.Unlock()
	switch {
	case busy:
		return "Validating…", "Validating"
	case r == nil && !m.Initialized:
		return "not initialized", "Run Init first: it downloads the providers and modules"
	case r == nil:
		return "", "Not validated yet"
	case r.err != nil:
		return "couldn't validate", r.err.Error()
	case needsInit(r.problems):
		short = "needs init"
	case len(r.problems) == 0:
		short = "valid"
	default:
		short = count(r.problems)
	}
	full = "Validated " + r.at.Format("15:04")
	if m.Changed.After(r.at) {
		short += " · changed since"
		full += ", and changed since"
	}
	return short, full
}

// count is "2 errors, 1 warning".
func count(ps []problem) string {
	errs := 0
	for _, p := range ps {
		if p.Error {
			errs++
		}
	}
	var out []string
	for _, n := range []struct {
		n    int
		name string
	}{{errs, "error"}, {len(ps) - errs, "warning"}} {
		switch {
		case n.n == 1:
			out = append(out, "1 "+n.name)
		case n.n > 1:
			out = append(out, fmt.Sprintf("%d %ss", n.n, n.name))
		}
	}
	return strings.Join(out, ", ")
}

func (e *ext) problemItems(m module) []map[string]any {
	r := e.result(m)
	if r == nil {
		return nil
	}
	if r.err != nil {
		return []map[string]any{{"id": itemID(m) + "/failed", "label": cut(r.err.Error(), maxLabel), "tooltip": cut(r.err.Error(), maxText)}}
	}
	items := []map[string]any{}
	for i, p := range r.problems {
		id := itemID(m) + "/" + strconv.Itoa(i)
		it := map[string]any{
			"id": id, "label": cut(severity(p)+": "+p.Summary, maxLabel), "description": place(m, p),
			"tooltip": cut(p.Summary+"\n"+p.Detail, maxText), "actions": []action{{"ask", "Ask the Agent to Fix This"}},
		}
		if p.File != "" {
			it["command"] = map[string]any{"id": cmdOpenProblem, "args": map[string]string{"item": id}}
		}
		items = append(items, it)
	}
	return items
}

func severity(p problem) string {
	if p.Error {
		return "Error"
	}
	return "Warning"
}

// place is "main.tf:12", relative to the module.
func place(m module, p problem) string {
	if p.File == "" {
		return ""
	}
	rel, err := filepath.Rel(m.Dir, p.File)
	if err != nil {
		rel = p.File
	}
	return cut(fmt.Sprintf("%s:%d", rel, p.Line), maxText)
}

// cut shortens s to limit runes.
func cut(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit-1]) + "…"
}
