package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/flint-ide/extensions/helm/internal/helmcli"
	"github.com/flint-ide/extensions/helm/internal/kubeconfig"
)

// Item ids: what a row is, then the release ("release:shop/web").
const (
	prefixRelease  = "release:"
	prefixRevision = "revision:" // + number + ":" + namespace/name
)

// listing is one reading of the releases, in the scope it was read with.
type listing struct {
	scope    kubeconfig.Scope
	releases []helmcli.Release // those that need attention first, then by name
}

func releaseKey(r helmcli.Release) string { return r.Namespace + "/" + r.Name }

func (e *ext) list(ctx context.Context, s kubeconfig.Scope) (listing, error) {
	s = e.pin(ctx, s)
	releases, err := e.helm.List(ctx, s)
	if err != nil {
		return listing{}, explain(err, s)
	}
	slices.SortFunc(releases, func(a, b helmcli.Release) int {
		if a.Failing() != b.Failing() {
			if a.Failing() {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Namespace, b.Namespace))
	})
	return listing{s, releases}, nil
}

// explain says what a refusal means: Helm keeps its releases in Secrets, which
// an account often may not read in every namespace, or at all.
func explain(err error, s kubeconfig.Scope) error {
	if !strings.Contains(err.Error(), "is forbidden") {
		return err
	}
	if s.Namespace == "" {
		return errors.New("Helm keeps its releases in Secrets, and your account may not list those in all namespaces of this cluster. Choose one namespace.\n\n" + err.Error())
	}
	return fmt.Errorf("Helm keeps its releases in Secrets, and your account may not list those in %s.\n\n%w", s.In(), err)
}

// releases is the listing the panel shows; ok is false while the first one is
// still being read.
func (e *ext) releases(maxAge time.Duration) (listing, bool, error) {
	s := e.chosen()
	return e.lists.get(s.Context+"\n"+s.Namespace, maxAge, func(ctx context.Context) (listing, error) { return e.list(ctx, s) })
}

// find looks a release up in what the panel shows.
func (e *ext) find(key string) (kubeconfig.Scope, helmcli.Release, error) {
	l, _, err := e.releases(time.Hour)
	for _, r := range l.releases {
		if releaseKey(r) == key {
			return kubeconfig.Scope{Context: l.scope.Context, Namespace: r.Namespace}, r, nil
		}
	}
	if err == nil {
		err = errors.New("the release is gone")
	}
	return kubeconfig.Scope{}, helmcli.Release{}, err
}

// history is a release's revisions. They can't change while the release's
// latest revision and its status stay the same, so they are read once.
func (e *ext) history(s kubeconfig.Scope, r helmcli.Release) ([]helmcli.Revision, bool, error) {
	key := fmt.Sprintf("%s\n%s\n%d %s %s", s.Context, releaseKey(r), r.Revision, r.Status, r.Updated)
	return e.histories.get(key, time.Hour, func(ctx context.Context) ([]helmcli.Revision, error) { return e.helm.History(ctx, s, r.Name) })
}

// view is the panel's content for parent ("" for the top level).
func (e *ext) view(parent string) map[string]any {
	if key, ok := strings.CutPrefix(parent, prefixRelease); ok {
		s, r, err := e.find(key)
		if err != nil {
			return treeView(nil)
		}
		return treeView(e.releaseRows(s, r))
	}
	if parent != "" {
		return treeView(nil) // no other row has children
	}
	l, ok, err := e.releases(freshFor)
	switch {
	case err != nil:
		return messageView(err.Error(), retryAction, scopeAction)
	case !ok:
		return messageView("Reading the releases of "+e.chosen().In()+"…", scopeAction)
	}
	items := []item{scopeRow(l.scope)}
	if len(l.releases) == 0 {
		items = append(items, item{ID: "empty", Label: "No Helm releases"})
	}
	now := time.Now()
	for _, r := range l.releases {
		items = append(items, e.releaseItem(l.scope, r, now))
	}
	if len(l.releases) >= helmcli.MaxReleases {
		items = append(items, item{ID: "more", Label: fmt.Sprintf("Only the first %d releases are shown", helmcli.MaxReleases), Description: "choose a namespace"})
	}
	return treeView(items)
}

func (e *ext) releaseItem(s kubeconfig.Scope, r helmcli.Release, now time.Time) item {
	it := item{ID: prefixRelease + releaseKey(r), Label: r.Name, Icon: "puzzle", HasChildren: true}
	status, namespace := r.Status, ""
	if status == "deployed" {
		status = ""
	}
	if s.Namespace == "" {
		namespace = r.Namespace
	}
	it.Description = join(status, namespace, r.Chart, "rev "+strconv.Itoa(r.Revision), ago(r.Updated, now))
	it.Tooltip = fmt.Sprintf("%s in %s\nStatus: %s\nChart: %s\nApp version: %s\nRevision: %d\nUpdated: %s",
		r.Name, r.Namespace, r.Status, r.Chart, cmp.Or(r.AppVersion, "none"), r.Revision, r.Updated.Local().Format(time.DateTime))
	if busy := e.running(it.ID); busy != "" {
		it.Description = busy
		return it
	}
	if r.Failing() {
		it.Actions = append(it.Actions, action{"ask", "Ask the Agent"})
	}
	it.Actions = append(it.Actions, action{"values", "Show Values"}, action{"manifest", "Show Manifest"}, action{"notes", "Show Notes"},
		action{"rollback", "Roll Back…"}, action{"uninstall", "Uninstall…"})
	return it
}

// releaseRows are a release's children: a way to the agent when it is broken,
// then its history.
func (e *ext) releaseRows(s kubeconfig.Scope, r helmcli.Release) []item {
	var items []item
	key := releaseKey(r)
	if r.Failing() {
		items = append(items, item{ID: "ask:" + key, Label: "Ask the Agent", Description: "what went wrong and how to fix it", Icon: "search", Command: &itemLink{cmdAsk, []any{key}}})
	}
	revisions, ok, err := e.history(s, r)
	switch {
	case err != nil:
		return append(items, item{ID: "error:" + key, Label: "The history can't be read", Description: err.Error(), Tooltip: err.Error()})
	case !ok:
		return append(items, item{ID: "reading:" + key, Label: "Reading the history…"})
	}
	now := time.Now()
	for i, v := range revisions {
		it := item{ID: fmt.Sprintf("%s%d:%s", prefixRevision, v.Revision, key), Label: "Revision " + strconv.Itoa(v.Revision)}
		it.Description = join(v.Status, ago(v.Updated, now), v.Chart, v.Description)
		if v.Status == "failed" { // why comes first: the sidebar is narrow
			it.Description = join(v.Status, v.Description, ago(v.Updated, now), v.Chart)
		}
		it.Tooltip = fmt.Sprintf("%s\nChart: %s\nApp version: %s\nUpdated: %s\n%s", v.Status, v.Chart, cmp.Or(v.AppVersion, "none"), v.Updated.Local().Format(time.DateTime), v.Description)
		if i > 0 {
			it.Actions = []action{{"rollback", "Roll Back to This Revision…"}}
		}
		items = append(items, it)
	}
	return items
}
