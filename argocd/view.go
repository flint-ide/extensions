package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/flint-ide/extensions/argocd/internal/argo"
	"github.com/flint-ide/extensions/argocd/internal/kubeconfig"
)

const prefixApp = "app:" // + namespace/name

// maxInstances bounds the Argo CDs of one cluster whose address is looked up.
const maxInstances = 5

// listing is one reading of the applications, in the scope it was read with.
type listing struct {
	scope kubeconfig.Scope
	apps  []argo.App // those that need attention first, then by name
	many  bool       // the applications are in more than one namespace
}

func appKey(a argo.App) string { return a.Namespace + "/" + a.Name }

// rank orders the applications: broken, then not settled, then the rest.
func rank(a argo.App) int {
	switch {
	case a.Failing():
		return 0
	case !a.Settled():
		return 1
	}
	return 2
}

func (e *ext) list(ctx context.Context, s kubeconfig.Scope) (listing, error) {
	s = e.pin(ctx, s)
	apps, err := e.argo.List(ctx, s)
	if err != nil {
		return listing{}, explain(err, s)
	}
	slices.SortFunc(apps, func(a, b argo.App) int {
		return cmp.Or(rank(a)-rank(b), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Namespace, b.Namespace))
	})
	return listing{scope: s, apps: apps, many: slices.ContainsFunc(apps, func(a argo.App) bool { return a.Namespace != apps[0].Namespace })}, nil
}

// explain says what a refusal means.
func explain(err error, s kubeconfig.Scope) error {
	if !strings.Contains(err.Error(), "(Forbidden)") {
		return err
	}
	if s.Namespace == "" {
		return errors.New("Your account may not list Argo CD applications in all namespaces of this cluster. Choose the namespace they are in, usually argocd.\n\n" + err.Error())
	}
	return fmt.Errorf("Your account may not list Argo CD applications in %s.\n\n%w", s.In(), err)
}

// apps is the listing the panel shows; ok is false while the first one is
// still being read.
func (e *ext) apps(maxAge time.Duration) (listing, bool, error) {
	s := e.chosen()
	return e.lists.get(s.Context+"\n"+s.Namespace, maxAge, func(ctx context.Context) (listing, error) {
		l, err := e.list(ctx, s)
		e.findURLs(ctx, l)
		return l, err
	})
}

// find looks an application up in what the panel shows.
func (e *ext) find(key string) (kubeconfig.Scope, argo.App, error) {
	l, _, err := e.apps(time.Hour)
	for _, a := range l.apps {
		if appKey(a) == key {
			return kubeconfig.Scope{Context: l.scope.Context, Namespace: a.Namespace}, a, nil
		}
	}
	if err == nil {
		err = errors.New("the application is gone")
	}
	return kubeconfig.Scope{}, argo.App{}, err
}

// findURLs reads the addresses of the Argo CDs that manage the applications,
// once each. An account that may not read one just has no link.
func (e *ext) findURLs(ctx context.Context, l listing) {
	seen := map[string]bool{}
	for _, a := range l.apps {
		if len(seen) == maxInstances {
			return
		}
		at := kubeconfig.Scope{Context: l.scope.Context, Namespace: a.Controller}
		if seen[a.Controller] {
			continue
		}
		seen[a.Controller] = true
		e.urlMu.Lock()
		_, known := e.urls[at]
		e.urlMu.Unlock()
		if known {
			continue
		}
		address, err := e.argo.URL(ctx, at)
		if err != nil && !strings.Contains(err.Error(), "(Forbidden)") {
			continue // looked up again with the next reading
		}
		e.urlMu.Lock()
		e.urls[at] = address
		e.urlMu.Unlock()
	}
}

// link is an application's page in the Argo CD UI; "" when its address isn't
// known.
func (e *ext) link(kctx string, a argo.App) string {
	e.urlMu.Lock()
	defer e.urlMu.Unlock()
	base := e.urls[kubeconfig.Scope{Context: kctx, Namespace: a.Controller}]
	if base == "" {
		return ""
	}
	return base + "/applications/" + a.Namespace + "/" + a.Name
}

// view is the panel's content for parent ("" for the top level).
func (e *ext) view(parent string) map[string]any {
	if key, ok := strings.CutPrefix(parent, prefixApp); ok {
		_, a, err := e.find(key)
		if err != nil {
			return treeView(nil)
		}
		return treeView(appRows(a))
	}
	if parent != "" {
		return treeView(nil) // no other row has children
	}
	l, ok, err := e.apps(freshFor)
	switch {
	case err != nil:
		return messageView(err.Error(), retryAction, scopeAction)
	case !ok:
		return messageView("Reading the applications of "+e.chosen().In()+"…", scopeAction)
	}
	items := []item{scopeRow(l.scope)}
	if len(l.apps) == 0 {
		items = append(items, item{ID: "empty", Label: "No Argo CD applications"})
	}
	now := time.Now()
	for i, a := range l.apps {
		if i == argo.MaxApps {
			items = append(items, item{ID: "more", Label: fmt.Sprintf("%d more applications", len(l.apps)-i), Description: "choose a namespace"})
			break
		}
		items = append(items, e.appItem(l, a, now))
	}
	return treeView(items)
}

// state is what is notable about an application, "" when it is settled.
func state(a argo.App) string {
	var parts []string
	switch a.Health {
	case "Healthy":
	case "Unknown":
		parts = append(parts, "health unknown")
	default:
		parts = append(parts, a.Health)
	}
	switch a.Sync {
	case "Synced":
	case "Unknown":
		parts = append(parts, "sync unknown")
	default:
		parts = append(parts, a.Sync)
	}
	for _, c := range a.Conditions {
		if c.IsError() {
			parts = append(parts, c.Type)
		}
	}
	switch {
	case a.Operating:
		parts = append(parts, "syncing…")
	case a.OperationFailed():
		parts = append(parts, "last sync failed")
	}
	return join(parts...)
}

func (e *ext) appItem(l listing, a argo.App, now time.Time) item {
	it := item{ID: prefixApp + appKey(a), Label: a.Name, Icon: "updown", HasChildren: true}
	namespace := ""
	if l.many {
		namespace = a.Namespace
	}
	it.Description = join(state(a), namespace, shortRevision(a.Revision), ago(a.FinishedAt, now))
	it.Tooltip = fmt.Sprintf("%s in %s\nSync: %s\nHealth: %s\nProject: %s\nSource: %s\nDeploys to: %s\nRevision: %s\nLast sync: %s",
		a.Name, a.Namespace, a.Sync, a.Health, a.Project, a.Source, a.Target, cmp.Or(a.Revision, "unknown"), cmp.Or(join(a.Phase, ago(a.FinishedAt, now)), "never"))
	if busy := e.running(it.ID); busy != "" {
		it.Description = busy
		return it
	}
	if a.Failing() {
		it.Actions = append(it.Actions, action{"ask", "Ask the Agent"})
	}
	if !a.Operating {
		it.Actions = append(it.Actions, action{"sync", "Sync…"})
	}
	it.Actions = append(it.Actions, action{"refresh", "Refresh"}, action{"hardRefresh", "Hard Refresh"})
	if e.link(l.scope.Context, a) != "" {
		it.Actions = append(it.Actions, action{"open", "Open in Argo CD"})
	}
	it.Actions = append(it.Actions, action{"describe", "Describe"})
	return it
}

// shortRevision cuts commit hashes to seven characters; versions stay.
func shortRevision(revision string) string {
	parts := strings.Split(revision, ", ")
	for i, r := range parts {
		if len(r) == 40 && strings.Trim(r, "0123456789abcdef") == "" {
			parts[i] = r[:7]
		}
	}
	return strings.Join(parts, ", ")
}

// appRows are an application's children: a way to the agent when it is broken,
// what Argo CD complains about, the last sync when it failed or runs, and the
// resources that need attention.
func appRows(a argo.App) []item {
	var items []item
	key := appKey(a)
	if a.Failing() {
		items = append(items, item{ID: "ask:" + key, Label: "Ask the Agent", Description: "what went wrong and how to fix it", Icon: "search", Command: &itemLink{cmdAsk, []any{key}}})
	}
	for i, c := range a.Conditions {
		items = append(items, item{ID: fmt.Sprintf("condition:%d", i), Label: c.Type, Description: c.Message, Tooltip: c.Message})
	}
	switch {
	case a.Operating:
		items = append(items, item{ID: "operation", Label: "Syncing…", Description: a.Message, Tooltip: a.Message})
	case a.OperationFailed():
		items = append(items, item{ID: "operation", Label: "Last sync failed", Description: a.Message, Tooltip: a.Message})
	}
	for i, r := range a.Resources {
		description := resourceState(r)
		items = append(items, item{ID: fmt.Sprintf("resource:%d", i), Label: r.Kind + " " + r.Name, Description: join(description, r.Message),
			Tooltip: strings.TrimSpace(fmt.Sprintf("%s %s\n%s\n%s", r.Kind, strings.TrimPrefix(r.Namespace+"/"+r.Name, "/"), description, r.Message))})
	}
	if more := a.Troubled - len(a.Resources); more > 0 {
		items = append(items, item{ID: "more", Label: fmt.Sprintf("%d more resources", more)})
	}
	switch {
	case a.Troubled > 0:
	case a.Total > 0:
		items = append(items, item{ID: "fine", Label: "Resources", Description: fmt.Sprintf("all %d synced and healthy", a.Total)})
	case len(items) == 0:
		items = append(items, item{ID: "fine", Label: "No resources"})
	}
	return items
}

func resourceState(r argo.Resource) string {
	prune := ""
	if r.Prune {
		prune = "not in the source any more"
	}
	return join(r.Sync, r.Health, prune)
}
