package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
)

// accepted is form/submit's answer.
type accepted struct {
	Errors  map[string]string `json:"errors,omitempty"`
	Error   string            `json:"error,omitempty"`
	Message string            `json:"message,omitempty"`
}

var errGone = errors.New("the issue isn't in the list any more: refresh the issues")

func (e *ext) openForm() error {
	return e.fl.call("window/openTab", map[string]string{"view": tabConnection, "key": "project", "title": "Sentry Project"}, nil)
}

func (e *ext) connectionForm() (any, error) {
	p, err := e.store.load()
	if err != nil {
		log.Print(err) // a file that can't be read is written anew
	}
	token := map[string]any{"id": "token", "type": "string", "title": "Token", "secret": true, "maxLength": 4096, "description": "A personal token, made in your user settings in Sentry, with the permission Issue & Event: Read (event:read), or Write to resolve and archive issues here. Kept in the system keyring."}
	if p == nil {
		p = &project{URL: defaultURL}
	} else {
		token["placeholder"] = "Unchanged"
	}
	return map[string]any{"kind": "form", "id": "connection", "submit": "Save", "description": "The project whose issues the panel shows.", "fields": []map[string]any{
		{"id": "url", "type": "string", "title": "Server", "required": true, "maxLength": 500, "value": p.URL, "description": "https://sentry.io, or the address of your own server."},
		{"id": "organization", "type": "string", "title": "Organization", "required": true, "maxLength": 100, "value": p.Organization, "description": "The short name in Sentry's addresses, such as acme in acme.sentry.io."},
		{"id": "project", "type": "string", "title": "Project", "required": true, "maxLength": 100, "value": p.Project},
		token,
		{"id": "test", "type": "boolean", "title": "Connect before saving", "default": true},
	}}, nil
}

// connect answers the form: it saves the project and its token.
func (e *ext) connect(values json.RawMessage) (any, error) {
	var v struct {
		URL, Organization, Project, Token string
		Test                              bool
	}
	if err := json.Unmarshal(values, &v); err != nil {
		return nil, err
	}
	p := project{URL: cleanURL(v.URL), Organization: strings.TrimSpace(v.Organization), Project: strings.TrimSpace(v.Project)}
	if bad := p.check(); len(bad) > 0 {
		return accepted{Errors: bad}, nil
	}
	old, _ := e.store.load()
	entered := strings.TrimSpace(v.Token)
	token := entered
	switch {
	case strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' }):
		return accepted{Errors: map[string]string{"token": "has characters a token can't have"}}, nil
	case token == "" && (old == nil || old.URL != p.URL):
		return accepted{Errors: map[string]string{"token": "is needed for this server"}}, nil
	case token == "":
		var err error
		if token, err = e.token(p); err != nil {
			return accepted{Errors: map[string]string{"token": reason(err)}}, nil
		}
	}
	if v.Test {
		ctx, cancel := context.WithTimeout(e.ctx, requestLimit)
		defer cancel()
		if _, err := e.api.issues(ctx, p, token, "", "24h", 1); err != nil {
			return accepted{Error: "Not saved: " + reason(err) + "."}, nil
		}
	}
	if entered != "" {
		if err := e.fl.call("secrets/set", map[string]string{"key": p.secretKey(), "value": entered}, nil); err != nil {
			return accepted{Errors: map[string]string{"token": "can't be kept in the system keyring: " + reason(err)}}, nil
		}
	}
	if err := e.store.save(p); err != nil {
		return nil, err
	}
	if old != nil && old.URL != p.URL {
		if err := e.fl.call("secrets/delete", map[string]string{"key": old.secretKey()}, nil); err != nil {
			log.Printf("the old server's token stays in the keyring: %v", err)
		}
	}
	e.changed()
	return accepted{Message: "Saved. The issues are in the Sentry panel."}, nil
}

// changed: the panel is about another project.
func (e *ext) changed() {
	e.mu.Lock()
	e.forget()
	e.mu.Unlock()
	e.refreshView()
}

// action answers view/action.
func (e *ext) action(it, act string) error {
	switch act {
	case "connect":
		return e.openForm()
	case "refresh":
		e.refresh()
		return nil
	}
	p, err := e.store.load()
	if err != nil {
		return err
	}
	if p == nil {
		return errors.New("no Sentry project is connected")
	}
	if it == "project" {
		switch act {
		case "browse":
			return e.fl.call("window/openUrl", map[string]string{"url": p.URL + "/organizations/" + p.Organization + "/issues/"}, nil)
		case "disconnect":
			e.background(func() { e.disconnect(*p) })
			return nil
		}
		return unknown("action", act)
	}
	_, id, _ := splitItem(it)
	i, ok := e.issue(id)
	if !ok {
		return errGone
	}
	switch act {
	case "browse":
		return e.fl.call("window/openUrl", map[string]string{"url": p.issueURL(i.ID)}, nil)
	case "ask":
		return e.ask(*p, i)
	case "resolve":
		e.background(func() { e.setStatus(*p, i, "Resolve", "resolved") })
		return nil
	case "archive":
		e.background(func() { e.setStatus(*p, i, "Archive", "ignored") })
		return nil
	}
	return unknown("action", act)
}

// disconnect asks, and forgets the project and its token.
func (e *ext) disconnect(p project) {
	if !e.confirm(fmt.Sprintf("Disconnect %s and remove its token from the system keyring? Nothing in Sentry changes.", p.name()), "Disconnect") {
		return
	}
	if err := e.fl.call("secrets/delete", map[string]string{"key": p.secretKey()}, nil); err != nil {
		e.toast("error", "The token couldn't be removed from the system keyring: "+reason(err))
		return
	}
	if err := e.store.remove(); err != nil {
		e.toast("error", "The project couldn't be forgotten: "+err.Error())
		return
	}
	e.changed()
}

// setStatus asks, changes an issue in Sentry and takes it off the list.
func (e *ext) setStatus(p project, i issue, verb, status string) {
	if !e.confirm(fmt.Sprintf("%s %s in %s? Everyone in the project sees it.\n\n%s", verb, line(i.ShortID, 60), p.name(), line(i.Title, 300)), verb) {
		return
	}
	ctx, cancel := context.WithTimeout(e.ctx, requestLimit)
	defer cancel()
	token, err := e.token(p)
	if err == nil {
		err = e.api.setStatus(ctx, p, token, i.ID, status)
	}
	if err != nil {
		e.toast("error", fmt.Sprintf("%s couldn't be changed: %s", line(i.ShortID, 60), reason(err)))
		return
	}
	e.mu.Lock()
	e.issues = slices.DeleteFunc(slices.Clone(e.issues), func(o issue) bool { return o.ID == i.ID })
	e.tried = e.now() // Sentry's search may still find it for a moment
	e.mu.Unlock()
	e.refreshView()
}

// openFrame opens the file of a frame. From the palette, without an item, the
// first frame of the issue shown last that has a file in the workspace.
func (e *ext) openFrame(it string) error {
	kind, id, at := splitItem(it)
	if it == "" {
		e.mu.Lock()
		id = e.last
		e.mu.Unlock()
		if id == "" {
			return errors.New("expand an issue in the Sentry panel first")
		}
	} else if kind != "frame" || len(at) != 2 {
		return unknown("item", it)
	}
	e.mu.Lock()
	l := e.events[id]
	e.mu.Unlock()
	if l == nil || l.event == nil {
		return errGone
	}
	files := e.index()
	var frames []frame
	for xi, x := range l.event.Exceptions {
		if it == "" {
			frames = append(frames, x.Frames...)
		} else if xi == at[0] && at[1] < len(x.Frames) {
			frames = x.Frames[at[1] : at[1]+1]
		}
	}
	for _, f := range frames {
		if s, ok := files.find(f); ok {
			params := map[string]any{"path": s.path()}
			if f.Line > 0 {
				params["line"] = f.Line
			}
			return e.fl.call("window/openFile", params, nil)
		}
	}
	return errors.New("no file of this stack trace was found in the open folders")
}

// ask puts the issue in the agent chat's draft for the user to send.
func (e *ext) ask(p project, i issue) error {
	ev, done, err := e.event(p, i.ID)
	switch {
	case err != nil:
		return err
	case !done:
		return errors.New("Sentry is slow to answer: try again in a moment")
	case ev == nil:
		return errGone
	}
	return e.fl.call("agent/ask", map[string]string{"prompt": prompt(i, ev, e.index())}, nil)
}

// confirm asks the user with a native question; false when they cancel.
func (e *ext) confirm(question, yes string) bool {
	var r struct {
		Action string `json:"action"`
	}
	err := e.fl.call("window/showMessageRequest", map[string]any{"type": "warning", "message": question, "actions": []string{yes}}, &r)
	if err != nil {
		log.Printf("confirmation: %v", err)
		return false
	}
	return r.Action == yes
}

func (e *ext) toast(kind, msg string) {
	e.fl.notify("window/showMessage", map[string]string{"type": kind, "message": cut(msg, 1000)})
}
