package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/flint-ide/extensions/argocd/internal/kubeconfig"
)

// The parts of the panel that don't depend on what it lists: which context and
// namespace it shows and the form to choose them, refreshing while visible,
// actions in the background, toasts and terminal tabs.

// Bounds of what is sent to Flint, and of the refresh setting.
const (
	maxLabel     = 200
	maxText      = 2000
	maxPrompt    = 20000
	patience     = 2500 * time.Millisecond // Flint waits 5 s for a view, the start of this program included
	freshFor     = 2 * time.Second         // the views Flint asks for together share a read
	minRefresh   = 5
	maxRefresh   = 600
	stateFile    = "scope.json"
	followText   = "Current context"
	maxFormNames = 49 // Flint's menus hold 50 values of 100 characters
	maxFormName  = 100
)

// flint is the other side of the connection: *conn, or a fake in tests.
type flint interface {
	notify(method string, params any)
	call(method string, params, result any) error
}

type item struct {
	ID          string    `json:"id"`
	Label       string    `json:"label"`
	Description string    `json:"description,omitempty"`
	Tooltip     string    `json:"tooltip,omitempty"`
	Icon        string    `json:"icon,omitempty"`
	HasChildren bool      `json:"hasChildren,omitempty"`
	Actions     []action  `json:"actions,omitempty"`
	Command     *itemLink `json:"command,omitempty"`
}

type action struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// itemLink is the command a click on an item runs.
type itemLink struct {
	ID   string `json:"id"`
	Args []any  `json:"args,omitempty"`
}

func treeView(items []item) map[string]any {
	for i := range items {
		items[i].Label = cut(items[i].Label, maxLabel)
		items[i].Description = cut(oneLine(items[i].Description), maxLabel)
		items[i].Tooltip = cut(items[i].Tooltip, maxText)
	}
	if items == nil {
		items = []item{}
	}
	return map[string]any{"kind": "tree", "items": items}
}

// messageView is a text in place of the tree, with ways out of it.
func messageView(text string, actions ...action) map[string]any {
	return map[string]any{"kind": "message", "text": cut(text, maxText), "actions": actions}
}

var (
	retryAction = action{"refresh", "Retry"}
	scopeAction = action{"scope", "Choose Context and Namespace…"}
)

type panel struct {
	fl       flint
	dir      string // the extension's data folder; "" keeps the scope in memory
	contexts func(context.Context) (names []string, current string, err error)

	ctx    context.Context // ends at shutdown
	cancel context.CancelFunc
	wg     sync.WaitGroup // actions running in the background

	mu       sync.Mutex
	scope    kubeconfig.Scope
	busy     map[string]string // item id → what runs on it ("Rolling back…")
	interval time.Duration
	stopPoll chan struct{} // closed to stop polling; nil while the panel is hidden
}

func newPanel(fl flint, dir string) *panel {
	ctx, cancel := context.WithCancel(context.Background())
	p := &panel{fl: fl, dir: dir, contexts: kubeconfig.Contexts, ctx: ctx, cancel: cancel, busy: map[string]string{}, interval: defaultRefresh * time.Second}
	if dir != "" {
		var s kubeconfig.Scope
		if data, err := os.ReadFile(filepath.Join(dir, stateFile)); err == nil && json.Unmarshal(data, &s) == nil && s.Check() == nil {
			p.scope = s
		}
	}
	return p
}

// stop ends polling and background work (shutdown, or stdin closed).
func (p *panel) stop() {
	p.setPolling(false)
	p.cancel()
}

func (p *panel) chosen() kubeconfig.Scope {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.scope
}

// pin names the context to read when none is chosen, so that what is done to a
// row later goes to the cluster the row came from, wherever the kubeconfig's
// current context points by then.
func (p *panel) pin(ctx context.Context, s kubeconfig.Scope) kubeconfig.Scope {
	if s.Context == "" {
		if _, current, err := p.contexts(ctx); err == nil && kubeconfig.ValidContext(current) {
			s.Context = current
		}
	}
	return s
}

// setRefresh sets how often the panel is read, from the settings.
func (p *panel) setRefresh(seconds int) {
	if seconds == 0 {
		seconds = defaultRefresh
	}
	p.mu.Lock()
	p.interval = time.Duration(max(minRefresh, min(maxRefresh, seconds))) * time.Second
	visible := p.stopPoll != nil
	p.mu.Unlock()
	if visible {
		p.setPolling(false)
		p.setPolling(true)
	}
}

// setPolling starts or stops refreshing the panel on a timer: only while it is
// on screen, as the protocol asks.
func (p *panel) setPolling(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !on {
		if p.stopPoll != nil {
			close(p.stopPoll)
			p.stopPoll = nil
		}
		return
	}
	if p.stopPoll != nil || p.ctx.Err() != nil {
		return
	}
	stop, every := make(chan struct{}), p.interval
	p.stopPoll = stop
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-p.ctx.Done():
				return
			case <-t.C:
				p.refreshView()
			}
		}
	}()
}

// refreshView asks Flint to resolve the panel again, which reads the cluster
// unless that was done just now.
func (p *panel) refreshView() { p.fl.notify("view/refresh", map[string]string{"view": panelID}) }

// scopeRow is the first row: what the panel shows. A click changes it.
func scopeRow(s kubeconfig.Scope) item {
	label, ns := kubeconfig.Short(s.Context), s.Namespace
	if label == "" {
		label = followText
	}
	if ns == "" {
		ns = "all namespaces"
	}
	return item{ID: "scope", Label: label, Description: ns, Icon: "cloud", Command: &itemLink{ID: cmdScope},
		Tooltip: strings.TrimSpace(s.Context+"\n") + "\nClick to choose the context and the namespace"}
}

func (p *panel) openScope() error {
	return p.fl.call("window/openTab", map[string]any{"view": scopeID, "key": "scope", "title": panelTitle + ": Context and Namespace"}, nil)
}

type field struct {
	ID          string   `json:"id"`
	Type        string   `json:"type"`
	Title       string   `json:"title"`
	Description string   `json:"description,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Placeholder string   `json:"placeholder,omitempty"`
	MaxLength   int      `json:"maxLength,omitempty"`
	Value       string   `json:"value"`
}

// scopeForm is the tab where the context and the namespace are chosen: a menu
// of the contexts, or a text field when they don't fit one or can't be read.
func (p *panel) scopeForm() map[string]any {
	s := p.chosen()
	ctx, cancel := context.WithTimeout(p.ctx, patience)
	defer cancel()
	names, current, err := p.contexts(ctx)
	about := "The kubeconfig's current context follows kubectl config use-context."
	if current != "" {
		about = "The kubeconfig's current context is " + current + "."
	}
	kctx := field{ID: "context", Type: "string", Title: "Context", Description: cut(about, maxText)}
	if err == nil && len(names) <= maxFormNames && !slices.ContainsFunc(names, func(n string) bool { return utf8.RuneCountInString(n) > maxFormName }) {
		kctx.Enum = append([]string{followText}, names...)
		kctx.Value = s.Context
		if !slices.Contains(names, s.Context) {
			kctx.Value = followText
		}
	} else {
		kctx.Placeholder, kctx.MaxLength, kctx.Value = followText, 512, s.Context
	}
	return map[string]any{"kind": "form", "id": "scope", "submit": "Show",
		"description": "What the " + panelTitle + " panel shows. Your kubeconfig is not changed.",
		"fields": []field{kctx,
			{ID: "namespace", Type: "string", Title: "Namespace", Description: "Empty shows all namespaces, which your account must be allowed to list.",
				Placeholder: "All namespaces", MaxLength: 253, Value: s.Namespace},
		}}
}

// chooseScope answers the form.
func (p *panel) chooseScope(values json.RawMessage) (any, error) {
	var s kubeconfig.Scope
	if err := json.Unmarshal(values, &s); err != nil {
		return nil, &rpcError{Code: -32602, Message: err.Error()}
	}
	s.Context, s.Namespace = strings.TrimSpace(s.Context), strings.TrimSpace(s.Namespace)
	if s.Context == followText {
		s.Context = ""
	}
	errs := map[string]string{}
	if s.Context != "" && !kubeconfig.ValidContext(s.Context) {
		errs["context"] = "not a context name"
	}
	if s.Namespace != "" && !kubeconfig.ValidName(s.Namespace) {
		errs["namespace"] = "not a namespace name (small letters, digits and dashes)"
	}
	if len(errs) > 0 {
		return map[string]any{"errors": errs}, nil
	}
	p.mu.Lock()
	p.scope = s
	p.mu.Unlock()
	if p.dir != "" {
		data, err := json.Marshal(s)
		if err == nil {
			err = os.WriteFile(filepath.Join(p.dir, stateFile), data, 0o600)
		}
		if err != nil {
			log.Printf("remembering the context and namespace: %v", err)
		}
	}
	p.refreshView()
	return map[string]string{"message": "The panel shows it now."}, nil
}

// run marks an item busy, runs fn in the background once the user agreed, and
// reports the result as a toast. changed is called before the panel is read
// again.
func (p *panel) run(id, busy, question, yes string, fn func(context.Context) error, changed func(), done, failed string) {
	p.background(func() {
		if question != "" && !p.confirm(question, yes) {
			return
		}
		p.mu.Lock()
		if p.busy[id] != "" {
			p.mu.Unlock()
			p.toast("warning", "Wait for the running action to finish.")
			return
		}
		p.busy[id] = busy
		p.mu.Unlock()
		p.refreshView()

		err := fn(p.ctx)

		p.mu.Lock()
		delete(p.busy, id)
		p.mu.Unlock()
		changed()
		p.refreshView()
		if err != nil {
			log.Print(failed) // the reason may quote values of the cluster: it is shown, not logged
			p.toast("error", failed+": "+err.Error())
			return
		}
		p.toast("info", done)
	})
}

// running is what runs on an item ("" when nothing does).
func (p *panel) running(id string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.busy[id]
}

// background runs fn after the request is answered: a question to the user or
// a slow cluster may take longer than Flint waits for an answer.
func (p *panel) background(fn func()) {
	p.wg.Go(fn)
}

// confirm asks the user with a native question; false when they cancel.
func (p *panel) confirm(question, yes string) bool {
	var r struct {
		Action string `json:"action"`
	}
	err := p.fl.call("window/showMessageRequest", map[string]any{"type": "warning", "message": cut(question, 1000), "actions": []string{yes}}, &r)
	if err != nil {
		log.Printf("confirmation: %v", err)
		return false
	}
	return r.Action == yes
}

func (p *panel) toast(kind, msg string) {
	p.fl.notify("window/showMessage", map[string]string{"type": kind, "message": cut(msg, 1000)})
}

// openTerminal opens a terminal tab that types command, so the user sees it.
func (p *panel) openTerminal(title string, command []string) error {
	return p.fl.call("window/openTerminal", map[string]any{"title": cut(title, 100), "command": command, "tag": panelTitle}, nil)
}

func cut(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit-1]) + "…"
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// ago is how long ago t was: "5m ago", "3d ago"; "" for no time.
func ago(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	switch d := now.Sub(t); {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", d/time.Minute)
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", d/time.Hour)
	default:
		return fmt.Sprintf("%dd ago", d/(24*time.Hour))
	}
}

// join is the parts that say something, with dots between them.
func join(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), " · ")
}
