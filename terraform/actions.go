package main

import (
	"fmt"
	"log"
	"strings"

	"github.com/flint-ide/extensions/terraform/internal/redact"
)

// terminalActions are the actions that run in a terminal tab, where the user
// sees them and answers their questions: apply and destroy show their plan and
// ask before they change anything, and init may ask about the backend. They
// never get -auto-approve.
var terminalActions = map[string]struct{ title, subcommand string }{
	"init":              {"Init", "init"},
	"plan":              {"Plan", "plan"},
	"apply":             {"Apply", "apply"},
	"destroy":           {"Destroy", "destroy"},
	"fmt":               {"Format", "fmt"},
	"validate-terminal": {"Validate", "validate"},
}

// action answers view/action.
func (e *ext) action(item, act string) error {
	if item == "" { // the message's button
		if act == "refresh" {
			e.refresh()
		}
		return nil
	}
	m, p, ok := e.find(item)
	if !ok {
		e.refresh()
		return &rpcError{Code: -32602, Message: "the module or problem is gone"}
	}
	if act == "ask" {
		if p != nil {
			return e.ask(m, []problem{*p})
		}
		if r := e.result(m); r != nil && len(r.problems) > 0 {
			return e.ask(m, r.problems)
		}
		return &rpcError{Code: -32602, Message: "there are no problems to ask about"}
	}
	if p != nil {
		return &rpcError{Code: -32602, Message: "unknown action " + act}
	}
	program := e.programFor(m)
	if program == "" {
		return &rpcError{Code: -32603, Message: e.missing()}
	}
	if act == "validate" {
		e.startValidate(m, program)
		return nil
	}
	t, ok := terminalActions[act]
	if !ok {
		return &rpcError{Code: -32602, Message: "unknown action " + act}
	}
	return e.fl.call("window/openTerminal", map[string]any{
		"title": cut(t.title+" "+m.Label, 100), "cwd": m.Dir, "command": []string{program, t.subcommand}, "tag": "Terraform",
	}, nil)
}

// startValidate validates a module in the background, one module at a time;
// the panel shows the result.
func (e *ext) startValidate(m module, program string) {
	e.mu.Lock()
	if e.busy[m.Dir] || e.ctx.Err() != nil {
		e.mu.Unlock()
		return
	}
	e.busy[m.Dir] = true
	e.wg.Add(1)
	e.mu.Unlock()
	e.refreshView()
	go func() {
		defer e.wg.Done()
		select {
		case e.turn <- struct{}{}:
		case <-e.ctx.Done():
			return
		}
		r := &result{at: e.deps.now()} // a file saved while it runs counts as changed since
		r.problems, r.err = e.deps.validate(e.ctx, program, m.Dir)
		<-e.turn
		if r.err != nil {
			log.Printf("validate %s: %v", m.Label, r.err)
		}
		e.mu.Lock()
		delete(e.busy, m.Dir)
		e.results[m.Dir] = r
		e.mu.Unlock()
		if e.ctx.Err() == nil {
			e.refresh() // the folder may have been initialized meanwhile
		}
	}()
}

// validateAll validates every module that was initialized.
func (e *ext) validateAll() error {
	started := 0
	for _, m := range e.list() {
		if program := e.programFor(m); program != "" && m.Initialized {
			e.startValidate(m, program)
			started++
		}
	}
	if started == 0 {
		return &rpcError{Code: -32603, Message: "nothing to validate: no module is initialized, or neither terraform nor tofu is installed"}
	}
	return nil
}

// openProblem opens the place of a problem; without one (the command run from
// the palette) that of the first error found.
func (e *ext) openProblem(item string) error {
	var at *problem
	if item != "" {
		_, at, _ = e.find(item)
	} else {
		for _, m := range e.list() {
			if r := e.result(m); r != nil {
				for i, p := range r.problems {
					if p.File != "" && (at == nil || p.Error && !at.Error) {
						at = &r.problems[i]
					}
				}
			}
		}
	}
	if at == nil || at.File == "" {
		return &rpcError{Code: -32602, Message: "no problem to open; run Validate first"}
	}
	return e.fl.call("window/openFile", map[string]any{"path": at.File, "line": at.Line}, nil)
}

// Limits on a prompt (Flint takes 20,000 bytes).
const (
	maxAskProblems = 30
	maxAskDetail   = 500
	maxPrompt      = 20_000
)

// ask puts the problems in the agent chat's draft for the user to send.
func (e *ext) ask(m module, ps []problem) error {
	program := e.programFor(m)
	if program == "" {
		program = "terraform"
	}
	return e.fl.call("agent/ask", map[string]string{"prompt": prompt(m, program, ps)}, nil)
}

func prompt(m module, program string, ps []problem) string {
	var b strings.Builder
	fmt.Fprintf(&b, "`%s validate` reports these problems in the module `%s`. Find the cause and fix the configuration.\n", program, m.Label)
	for i, p := range ps {
		entry := "\n- " + severity(p) + ": " + p.Summary
		if at := place(m, p); at != "" {
			entry += " (" + at + ")"
		}
		if d := strings.Join(strings.Fields(p.Detail), " "); d != "" {
			entry += "\n  " + cut(d, maxAskDetail)
		}
		entry = redact.String(entry)
		if i == maxAskProblems || b.Len()+len(entry) > maxPrompt-500 {
			fmt.Fprintf(&b, "\n- … and %d more", len(ps)-i)
			break
		}
		b.WriteString(entry)
	}
	fmt.Fprintf(&b, "\n\nCheck the result with `%s validate`. Don't run `%s apply` or `%s destroy`, and don't change state.\n", program, program, program)
	return b.String()
}
