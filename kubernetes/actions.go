package main

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"

	"github.com/flint-ide/extensions/kubernetes/internal/kube"
)

// view/action: a toolbar control (item "", with a value for the pickers and
// the view), a banner's or a message's button (item ""), or an entry of an
// item's menu (item is the item's id, which names what it acts on).
// Terminal tabs open before the answer; kubectl actions, which may take up
// to 30 seconds after a confirmation the user may think about, run after
// it, with the row's badge showing it, a toast with the result and
// view/refresh.

// viewAction answers view/action for the panel.
func (e *ext) viewAction(item, act string, value *string) error {
	if item == "" {
		return e.toolbarAction(act, value)
	}
	e.mu.Lock()
	c, ns := e.scopeLocked()
	e.mu.Unlock()
	if c.Name == "" {
		return fmt.Errorf("no context is shown")
	}
	scope := args{Context: c.Name, Namespace: ns}
	kind, rest, _ := strings.Cut(item, ":")
	switch kind {
	case "app":
		if act != "diagnose" {
			break
		}
		app, _ := e.findApp(c.Name, ns, rest)
		e.diagnoseInBackground(item, scope, rest, app.Name)
		return nil
	case "wl":
		wkind, name, ok := strings.Cut(rest, "/")
		if !ok {
			break
		}
		return e.workloadAction(item, scope, wkind, name, act)
	case "pod":
		if strings.Contains(rest, "#") {
			break // a problem line has no actions
		}
		return e.podAction(item, scope, rest, act)
	case "svc":
		return e.portForwardOrDescribe(scope, "Service", "service/"+rest, rest, act)
	case "ing":
		name, _, _ := strings.Cut(rest, "#")
		if act == "describe" {
			scope.Kind, scope.Name = "Ingress", name
			return e.request(context.Background(), "describe", scope)
		}
	case "job":
		jkind, name, ok := strings.Cut(rest, "/")
		if ok && act == "describe" {
			scope.Kind, scope.Name = jkind, name
			return e.request(context.Background(), "describe", scope)
		}
	case "ks":
		// The Kustomization's own namespace (often flux-system).
		ksNamespace, name, ok := strings.Cut(rest, "/")
		if !ok {
			break
		}
		switch act {
		case "reconcile":
			return e.request(context.Background(), "reconcile", args{Context: c.Name, Namespace: ksNamespace, Name: name})
		case "describe":
			scope.Kind, scope.Name = "kustomizations.kustomize.toolkit.fluxcd.io", name
			return e.request(context.Background(), "describe", scope)
		}
	}
	return &rpcError{Code: -32602, Message: fmt.Sprintf("unknown action %q for %q", act, item)}
}

// toolbarAction: the pickers and the view choice (Flint resolves again after
// the answer), the buttons, and the banners' and messages' buttons.
func (e *ext) toolbarAction(act string, value *string) error {
	switch act {
	case ctlContext, ctlNamespace, ctlView:
		if value == nil {
			return &rpcError{Code: -32602, Message: act + " needs a value"}
		}
		return e.choose(act, *value)
	case ctlRefresh:
		e.refreshAll()
		return nil
	case ctlTerminal:
		e.mu.Lock()
		c, ns := e.scopeLocked()
		e.mu.Unlock()
		if c.Name == "" {
			return fmt.Errorf("no context is shown")
		}
		return e.request(context.Background(), "shell", args{Context: c.Name, Namespace: ns})
	case ctlUseCurrent:
		e.mu.Lock()
		c, _ := e.scopeLocked()
		e.mu.Unlock()
		if c.Name == "" {
			return fmt.Errorf("no context is shown")
		}
		e.background(func() {
			if err := e.request(context.Background(), "useContext", args{Context: c.Name}); err != nil {
				e.toast("error", err.Error())
				return
			}
			e.toast("info", "Current context: "+shortContext(c.Name))
			e.loadContexts()
		})
		return nil
	case actAWSRefresh, actFixRefresh, actAWSLogin, actFixLogin:
		e.mu.Lock()
		c, _ := e.scopeLocked()
		e.mu.Unlock()
		if c.AWSProfile == "" {
			return fmt.Errorf("the context %s has no AWS profile", shortContext(c.Name))
		}
		if act == actAWSLogin || act == actFixLogin {
			return e.awsLogin(c.AWSProfile)
		}
		return e.awsRefresh(c.AWSProfile)
	}
	return &rpcError{Code: -32602, Message: "unknown action " + act}
}

// choose applies a picker's or the view's new value and remembers it
// (state.json); reads of what is now shown start at once.
func (e *ext) choose(control, value string) error {
	e.mu.Lock()
	p := e.stateLocked()
	ui := p.ui.clean() // a copy
	switch control {
	case ctlContext:
		if !slices.ContainsFunc(p.contexts, func(c kube.Context) bool { return c.Name == value }) {
			e.mu.Unlock()
			return fmt.Errorf("no context %q in the kubeconfig", value)
		}
		ui.Context = value
	case ctlNamespace:
		value = strings.TrimSpace(value)
		if !kube.ValidName(value) {
			e.mu.Unlock()
			return fmt.Errorf("invalid namespace %q", value)
		}
		c, _ := e.scopeLocked()
		ui.Context = c.Name
		ui.Namespaces[c.Name] = value
	case ctlView:
		if value != viewApps && value != viewResources {
			e.mu.Unlock()
			return fmt.Errorf("unknown view %q", value)
		}
		ui.View = value
	}
	p.ui = ui
	e.mu.Unlock()
	if err := saveState(e.data, ui); err != nil {
		log.Printf("saving the panel's state: %v", err) // not remembered: nothing breaks
	}
	if control != ctlView {
		e.loadScope(false)
	}
	return nil
}

func (e *ext) workloadAction(item string, scope args, kind, name, act string) error {
	scope.Kind, scope.Name = kind, name
	w, _ := e.findWorkload(scope.Context, scope.Namespace, kind, name)
	ctx := context.Background()
	switch act {
	case "logs":
		scope.Target = resourceRef(kind, name)
		return e.request(ctx, "logs", scope)
	case "describe", "rollout-status", "rollout-history":
		method := map[string]string{"describe": "describe", "rollout-status": "rolloutStatus", "rollout-history": "rolloutHistory"}[act]
		return e.request(ctx, method, scope)
	case "diagnose":
		app, ok := e.findApp(scope.Context, scope.Namespace, w.App)
		if !ok {
			return fmt.Errorf("%s belongs to no app shown", name)
		}
		e.diagnoseInBackground(appID(app.Key), scope, app.Key, app.Name)
		return nil
	case "restart":
		q := fmt.Sprintf("Restart all pods of %s %s in %s?", kind, name, shortContext(scope.Context))
		e.act(item, "restarting…", q, "Restart", "restart", scope, "Restarting "+name)
		return nil
	case "undo":
		from := ""
		if w.Revision != "" {
			from = " from revision " + w.Revision
		}
		q := fmt.Sprintf("Roll %s %s back%s to the previous revision in %s?", kind, name, from, shortContext(scope.Context))
		e.act(item, "rolling back…", q, "Undo Rollout", "undo", scope, "Rolling back "+name)
		return nil
	}
	if n, ok := strings.CutPrefix(act, "scale:"); ok {
		replicas, err := strconv.Atoi(n)
		if err != nil || replicas < 0 {
			return &rpcError{Code: -32602, Message: "invalid replicas " + n}
		}
		scope.Replicas = &replicas
		q := ""
		if replicas == 0 {
			q = fmt.Sprintf("Scale %s to 0? All its pods stop.", name)
		}
		e.act(item, "scaling…", q, "Scale to 0", "scale", scope, fmt.Sprintf("%s scaled to %d", name, replicas))
		return nil
	}
	return &rpcError{Code: -32602, Message: fmt.Sprintf("unknown action %q for %q", act, item)}
}

func (e *ext) podAction(item string, scope args, name, act string) error {
	ctx := context.Background()
	scope.Pod = name
	switch act {
	case "logs":
		scope.Target = "pod/" + name
		return e.request(ctx, "logs", scope)
	case "shell":
		return e.request(ctx, "exec", scope)
	case "delete":
		p, _ := e.findPod(scope.Context, scope.Namespace, name)
		q := "Delete pod " + name + "?"
		if p.Owner != "" {
			q += " " + p.Owner + " starts a new one."
		}
		scope.Name = name
		e.act(item, "deleting…", q, "Delete", "deletePod", scope, "Deleting "+name)
		return nil
	}
	if c, ok := strings.CutPrefix(act, "shell:"); ok {
		scope.Container = c
		return e.request(ctx, "exec", scope)
	}
	return e.portForwardOrDescribe(scope, "Pod", "pod/"+name, name, act)
}

func (e *ext) portForwardOrDescribe(scope args, kind, target, name, act string) error {
	if act == "describe" {
		scope.Kind, scope.Name = kind, name
		return e.request(context.Background(), "describe", scope)
	}
	if n, ok := strings.CutPrefix(act, "pf:"); ok {
		port, err := strconv.Atoi(n)
		if err != nil {
			return &rpcError{Code: -32602, Message: "invalid port " + n}
		}
		scope.Target, scope.Port = target, port
		return e.request(context.Background(), "portForward", scope)
	}
	return &rpcError{Code: -32602, Message: fmt.Sprintf("unknown action %q for %s %q", act, kind, name)}
}

// act asks first when question isn't empty (Flint's native question:
// window/showMessageRequest), then runs a kubectl action after the answer,
// with the row's badge saying so, and reports it as a toast.
func (e *ext) act(item, busy, question, yes, method string, a args, done string) {
	e.background(func() {
		if question != "" && !e.confirm(question, yes) {
			return
		}
		e.mu.Lock()
		p := e.stateLocked()
		if p.busy[item] != "" {
			e.mu.Unlock()
			e.toast("warning", "Wait for the running action to finish.")
			return
		}
		p.busy[item] = busy
		e.mu.Unlock()
		e.refreshView()
		err := e.request(context.Background(), method, a)
		e.mu.Lock()
		delete(e.stateLocked().busy, item)
		e.mu.Unlock()
		if err != nil {
			e.toast("error", err.Error())
		} else {
			e.toast("info", done)
		}
		e.tick() // the read's end refreshes the panel
		e.refreshView()
	})
}

// diagnoseInBackground gathers an app's state and failing pods' logs into the
// agent chat's draft; the app's badge says so meanwhile.
func (e *ext) diagnoseInBackground(item string, scope args, appKey, appName string) {
	scope.App, scope.Name = appKey, appName
	e.act(item, "diagnosing…", "", "", "diagnose", scope, "Diagnosis ready in the agent chat: review it and press Enter to send")
}

// confirm asks the user with Flint's native question; false when they cancel.
func (e *ext) confirm(question, yes string) bool {
	var r struct {
		Action string `json:"action"`
	}
	if err := e.c.call("window/showMessageRequest", map[string]any{"type": "warning", "message": question, "actions": []string{yes}}, &r); err != nil {
		log.Printf("confirmation: %v", err)
		return false
	}
	return r.Action == yes
}

// toast is a notification in Flint (window/showMessage, ≤ 1,000 characters).
func (e *ext) toast(kind, msg string) {
	e.c.notify("window/showMessage", map[string]string{"type": kind, "message": cutText(msg, 1000)})
}

// The shown overview's objects, for the confirmations' details.

func (e *ext) shownOverview(context, namespace string) *kube.Overview {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stateLocked().overviews[scopeKey(context, namespace)].ov
}

func (e *ext) findWorkload(context, namespace, kind, name string) (kube.Workload, bool) {
	if ov := e.shownOverview(context, namespace); ov != nil {
		for _, w := range ov.Workloads {
			if w.Kind == kind && w.Name == name {
				return w, true
			}
		}
	}
	return kube.Workload{}, false
}

func (e *ext) findPod(context, namespace, name string) (kube.Pod, bool) {
	if ov := e.shownOverview(context, namespace); ov != nil {
		for _, p := range ov.Pods {
			if p.Name == name {
				return p, true
			}
		}
	}
	return kube.Pod{}, false
}

func (e *ext) findApp(context, namespace, key string) (kube.App, bool) {
	if ov := e.shownOverview(context, namespace); ov != nil && key != "" {
		for _, a := range ov.Apps {
			if a.Key == key {
				return a, true
			}
		}
	}
	return kube.App{Key: key}, false
}
