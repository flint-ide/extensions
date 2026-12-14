package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/flint-ide/extensions/kubernetes/internal/kube"
)

var devContexts = []kube.Context{
	{Name: "other", Cluster: "c-other", User: "u-other"},
	{Name: "dev", Cluster: "kind-dev", User: "u-dev", Namespace: "shop", Current: true, AWSProfile: "dev"},
}

const shopKey = "flux:flux-system/shop"

// shopOverview is a namespace with an unhealthy Flux app (a crashing pod,
// an ingress, a service) and a healthy one, plus a failed job.
func shopOverview() kube.Overview {
	return kube.Overview{
		Apps: []kube.App{
			{Key: shopKey, Name: "shop", Source: "flux", Health: kube.HealthBad, Critical: 1,
				Kustomization: &kube.Kustomization{Name: "shop", Namespace: "flux-system", Ready: "False", Revision: "main@sha1:0123456789abcdef", Message: "build failed"},
				Ingresses:     []string{"web"}, Services: []string{"web"}, Workloads: []string{"Deployment/web"},
				Problems: []string{"web-1: CrashLoopBackOff", "Deployment web: 1/2 ready"}},
			{Key: "label:db", Name: "db", Source: "label", Health: kube.HealthOK, Workloads: []string{"StatefulSet/db"}},
		},
		Workloads: []kube.Workload{
			{Kind: "Deployment", Name: "web", Ready: 1, Desired: 2, Revision: "3", Rollout: kube.RolloutProgressing, App: shopKey, Images: []string{"ghcr.io/acme/web:1.2"}},
			{Kind: "StatefulSet", Name: "db", Ready: 1, Desired: 1, Rollout: kube.RolloutComplete, App: "label:db"},
		},
		Pods: []kube.Pod{
			{Name: "web-1", Status: "CrashLoopBackOff", Ready: 0, Total: 2, Restarts: 4, Owner: "web", OwnerKind: "Deployment", Containers: []string{"app", "sidecar"}, Ports: []int{8080}, Problem: "OOMKilled (exit 137) in app"},
			{Name: "web-2", Status: "Running", Healthy: true, Ready: 2, Total: 2, Owner: "web", OwnerKind: "Deployment", Containers: []string{"app", "sidecar"}},
			{Name: "db-0", Status: "Running", Healthy: true, Ready: 1, Total: 1, Owner: "db", OwnerKind: "StatefulSet", Containers: []string{"db"}},
		},
		Services:  []kube.Service{{Name: "web", Type: "ClusterIP", ClusterIP: "10.0.0.1", Ports: []kube.ServicePort{{Port: 80, Target: "http", Protocol: "TCP"}}, Ready: 1, Backends: 2, App: shopKey}},
		Ingresses: []kube.Ingress{{Name: "web", TLS: true, Routes: []kube.IngressRoute{{Host: "shop.example.com", Path: "/", Service: "web", Port: "80"}}, App: shopKey}},
		Jobs:      []kube.Job{{Kind: "Job", Name: "migrate", Status: "failed"}},
		Partial:   []string{},
	}
}

func shopCluster() *fakeCluster {
	return &fakeCluster{contexts: devContexts, ov: shopOverview()}
}

func find(items []item, id string) (item, bool) {
	for _, it := range items {
		if it.ID == id {
			return it, true
		}
		if c, ok := find(it.Children, id); ok {
			return c, true
		}
	}
	return item{}, false
}

func ids(items []item) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

func controlOf(v viewModel, id string) (control, bool) {
	i := slices.IndexFunc(v.Toolbar, func(c control) bool { return c.ID == id })
	if i < 0 {
		return control{}, false
	}
	return v.Toolbar[i], true
}

func TestInitializeAndSettings(t *testing.T) {
	e, _ := testExt(t, &fakeCluster{})
	res, err := e.handle("initialize", raw(map[string]any{"contract": 2, "settings": map[string]any{"refreshSeconds": 30}}))
	if err != nil || res.(map[string]any)["contract"] != 2 {
		t.Fatalf("initialize = %v, %v", res, err)
	}
	if e.settings.refreshSeconds() != 30 {
		t.Errorf("refreshSeconds = %d", e.settings.refreshSeconds())
	}
	// Out of bounds: the default.
	e.handle("initialize", raw(map[string]any{"settings": map[string]any{"refreshSeconds": 9999}}))
	if e.settings.refreshSeconds() != defaultRefreshSeconds {
		t.Errorf("refreshSeconds = %d", e.settings.refreshSeconds())
	}
	if _, err := e.handle("shutdown", raw(map[string]any{})); err != nil {
		t.Fatal(err)
	}
	if _, err := e.handle("nope", nil); err == nil || err.(*rpcError).Code != -32601 {
		t.Errorf("unknown method: %v", err)
	}
}

func TestUnknownViewsAndActions(t *testing.T) {
	e, _ := loaded(t, shopCluster())
	if _, err := e.handle("view/resolve", raw(map[string]any{"view": "flint.kubernetes.other"})); err == nil {
		t.Error("a resolve of another view was answered")
	}
	if _, err := e.handle("view/action", raw(map[string]any{"view": "flint.kubernetes.other", "item": "", "action": "refresh"})); err == nil {
		t.Error("an action of another view was answered")
	}
	// Children are inline: a resolve with a parent has nothing more.
	res, err := e.handle("view/resolve", raw(map[string]any{"view": panelID, "parent": "app:" + shopKey}))
	if err != nil || string(raw(res)) != `{"items":[],"kind":"tree"}` {
		t.Errorf("parent = %s, %v", raw(res), err)
	}
	for _, c := range []struct{ item, act string }{
		{"", "nope"}, {"pod:web-1", "nope"}, {"wl:Deployment/web", "scale:x"}, {"wl:nope", "logs"}, {"what:x", "logs"},
		{"pod:web-1#p", "logs"}, {"svc:web", "pf:http"}, {"app:" + shopKey, "logs"},
	} {
		if err := viewAction(e, c.item, c.act); err == nil {
			t.Errorf("%q %q accepted", c.item, c.act)
		}
	}
	if err := viewAction(e, "", ctlContext); err == nil {
		t.Error("a context without a value was accepted")
	}
}

func TestResolveWithoutKubectl(t *testing.T) {
	e, _ := testExt(t, nil)
	v := resolve(t, e)
	if v.Kind != "message" || !strings.Contains(v.Text, "kubectl is not installed") || len(v.Actions) != 1 || v.Actions[0].ID != ctlRefresh {
		t.Fatalf("view %+v", v)
	}
	if _, err := e.handle("agentTool/call", raw(map[string]any{"name": "status", "arguments": map[string]any{}})); err == nil {
		t.Error("tool answered without kubectl")
	}
}

func TestResolveKubeconfigErrorsAndNoContexts(t *testing.T) {
	k := &fakeCluster{err: errors.New("error loading config file")}
	e, _ := testExt(t, k)
	if v := resolve(t, e); v.Kind != "message" || v.Text != "error loading config file" || v.Actions[0].ID != ctlRefresh {
		t.Fatalf("view %+v", v)
	}
	e2, _ := testExt(t, &fakeCluster{})
	if v := resolve(t, e2); v.Kind != "message" || v.Text != "No contexts in the kubeconfig." {
		t.Fatalf("view %+v", v)
	}
}

func TestResolveToolbar(t *testing.T) {
	e, _ := loaded(t, shopCluster())
	v := resolve(t, e)
	var got []string
	for _, c := range v.Toolbar {
		got = append(got, c.ID+":"+c.Type)
	}
	// dev is the kubeconfig's current context: no ★.
	if want := []string{"context:select", "namespace:select", "terminal:button", "refresh:button", "view:choice", "filter:filter"}; !slices.Equal(got, want) {
		t.Fatalf("toolbar %v, want %v", got, want)
	}
	ctx, _ := controlOf(v, ctlContext)
	if ctx.Value != "dev" || len(ctx.Options) != 2 || ctx.Options[1].Description != "current · aws:dev" {
		t.Errorf("context %+v", ctx)
	}
	ns, _ := controlOf(v, ctlNamespace)
	if ns.Value != "shop" || len(ns.Options) != 2 {
		t.Errorf("namespace %+v", ns)
	}
	if view, _ := controlOf(v, ctlView); view.Value != viewApps || len(view.Options) != 2 {
		t.Errorf("view %+v", view)
	}

	// Another context: the ★ appears; its namespace is "default" (none remembered or set).
	if err := viewAction(e, "", ctlContext, "other"); err != nil {
		t.Fatal(err)
	}
	e.wg.Wait()
	v = resolve(t, e)
	if _, ok := controlOf(v, ctlUseCurrent); !ok {
		t.Error("no ★ for a context that isn't current")
	}
	if ns, _ := controlOf(v, ctlNamespace); ns.Value != "default" {
		t.Errorf("namespace %+v", ns)
	}
}

func TestNamespaceFieldWhenListingIsForbidden(t *testing.T) {
	k := shopCluster()
	k.nsErr = errors.New("namespaces is forbidden")
	e, _ := loaded(t, k)
	ns, _ := controlOf(resolve(t, e), ctlNamespace)
	if ns.Type != "text" || ns.Value != "shop" || ns.MaxLength != 63 {
		t.Errorf("namespace %+v", ns)
	}
	if err := viewAction(e, "", ctlNamespace, " payments "); err != nil {
		t.Fatal(err)
	}
	e.wg.Wait()
	if !slices.Contains(k.calls(), "overview dev/payments") {
		t.Errorf("asked %v", k.calls())
	}
	if err := viewAction(e, "", ctlNamespace, "Not A Name"); err == nil {
		t.Error("an invalid namespace was accepted")
	}
}

func TestAppsView(t *testing.T) {
	e, _ := loaded(t, shopCluster())
	v := resolve(t, e)
	if !slices.Equal(ids(v.Items), []string{"app:" + shopKey, "app:label:db"}) {
		t.Fatalf("apps %v", ids(v.Items))
	}
	shop := v.Items[0]
	if shop.Severity != "error" || shop.Badge != "2 issues" || shop.Description != "Flux" || !shop.Expanded ||
		shop.Tooltip != "web-1: CrashLoopBackOff\nDeployment web: 1/2 ready" {
		t.Errorf("shop %+v", shop)
	}
	if len(shop.Actions) != 1 || shop.Actions[0] != (action{ID: "diagnose", Label: "Diagnose with AI", Inline: true}) {
		t.Errorf("shop's actions %+v", shop.Actions)
	}
	// The pod's own problem is shown under the pod, not under the app.
	want := []string{"ks:flux-system/shop", "app:" + shopKey + "#p1", "ing:web#0", "svc:web", "wl:Deployment/web"}
	if !slices.Equal(ids(shop.Children), want) {
		t.Errorf("children %v, want %v", ids(shop.Children), want)
	}
	ks, _ := find(v.Items, "ks:flux-system/shop")
	if ks.Badge != "not ready" || ks.Severity != "error" || ks.Description != "Kustomization · main@0123456" || ks.Actions[0].ID != "reconcile" {
		t.Errorf("kustomization %+v", ks)
	}
	problem, _ := find(v.Items, "app:"+shopKey+"#p1")
	if problem.Severity != "warning" || problem.Icon != "alert" || len(problem.Actions) != 0 {
		t.Errorf("problem %+v", problem)
	}
	ing, _ := find(v.Items, "ing:web#0")
	if ing.Label != "shop.example.com/" || ing.Description != "→ web:80" || ing.Badge != "tls" {
		t.Errorf("ingress %+v", ing)
	}
	svc, _ := find(v.Items, "svc:web")
	if svc.Badge != "1/2" || svc.Severity != "warning" || svc.Actions[0].ID != "pf:80" {
		t.Errorf("service %+v", svc)
	}
	web, _ := find(v.Items, "wl:Deployment/web")
	if web.Badge != "rolling out" || web.Severity != "warning" || !web.Expanded || web.Description != "D · 1/2 · web:1.2" ||
		!slices.Equal(ids(web.Children), []string{"pod:web-1", "pod:web-2"}) {
		t.Errorf("workload %+v", web)
	}
	var acts []string
	for _, a := range web.Actions {
		acts = append(acts, a.ID)
	}
	if want := []string{"diagnose", "rollout-status", "rollout-history", "logs", "describe", "restart", "undo", "scale:3", "scale:1"}; !slices.Equal(acts, want) {
		t.Errorf("workload actions %v, want %v", acts, want)
	}
	if undo := web.Actions[6]; !undo.Danger || !web.Actions[5].Separator || !web.Actions[1].Inline {
		t.Errorf("workload actions %+v", web.Actions)
	}
	pod, _ := find(v.Items, "pod:web-1")
	if pod.Severity != "error" || pod.Badge != "CrashLoopBackOff" || pod.Description != "↺4" || !pod.Expanded ||
		len(pod.Children) != 1 || pod.Children[0].Label != "OOMKilled (exit 137) in app" {
		t.Errorf("pod %+v", pod)
	}
	if last := pod.Actions[len(pod.Actions)-1]; last.ID != "delete" || !last.Danger || !last.Separator || !pod.Actions[0].Inline {
		t.Errorf("pod actions %+v", pod.Actions)
	}
	db := v.Items[1]
	if db.Severity != "ok" || db.Badge != "healthy" || db.Expanded || len(db.Actions) != 0 {
		t.Errorf("db %+v", db)
	}
	// AWS: dev's profile has expired; the banner offers Refresh.
	if len(v.Banners) != 1 || v.Banners[0].Severity != "error" || !strings.HasPrefix(v.Banners[0].Text, "AWS dev: expired") || v.Banners[0].Actions[0].ID != actAWSRefresh {
		t.Errorf("banners %+v", v.Banners)
	}
}

func TestResourcesView(t *testing.T) {
	k := shopCluster()
	e, _ := loaded(t, k)
	if err := viewAction(e, "", ctlView, viewResources); err != nil {
		t.Fatal(err)
	}
	v := resolve(t, e)
	if !slices.Equal(ids(v.Items), []string{"sec:workloads", "sec:pods", "sec:services", "sec:jobs"}) {
		t.Fatalf("sections %v", ids(v.Items))
	}
	for _, s := range v.Items {
		if !s.Expanded {
			t.Errorf("%s starts closed", s.ID)
		}
	}
	if v.Items[1].Badge != "3" || !slices.Equal(ids(v.Items[1].Children), []string{"pod:web-1", "pod:web-2", "pod:db-0"}) {
		t.Errorf("pods %+v", v.Items[1])
	}
	pod, _ := find(v.Items, "pod:web-1")
	var acts []string
	for _, a := range pod.Actions {
		acts = append(acts, a.ID)
	}
	if want := []string{"logs", "shell:app", "shell:sidecar", "describe", "pf:8080", "delete"}; !slices.Equal(acts, want) {
		t.Errorf("pod actions %v, want %v", acts, want)
	}
	web, _ := find(v.Items, "wl:Deployment/web")
	acts = nil
	for _, a := range web.Actions {
		acts = append(acts, a.ID)
	}
	if want := []string{"logs", "describe", "restart", "scale:3", "scale:1", "scale:0"}; !slices.Equal(acts, want) || !web.Actions[5].Danger {
		t.Errorf("workload actions %v, want %v", acts, want)
	}
	job, _ := find(v.Items, "job:Job/migrate")
	if job.Severity != "error" || job.Badge != "failed" {
		t.Errorf("job %+v", job)
	}
	// The view is remembered.
	if s := loadState(e.data); s.View != viewResources {
		t.Errorf("state %+v", s)
	}
	if err := viewAction(e, "", ctlView, "graphs"); err == nil {
		t.Error("an unknown view was accepted")
	}
}

func TestEmptyNamespaceAndPartial(t *testing.T) {
	k := &fakeCluster{contexts: devContexts, ov: kube.Overview{Partial: []string{"ingresses", "events"}}}
	e, _ := loaded(t, k)
	v := resolve(t, e)
	var texts []string
	for _, b := range v.Banners {
		texts = append(texts, b.Text)
	}
	if len(v.Items) != 0 || !slices.Contains(texts, "Not shown (no access): ingresses, events") || !slices.Contains(texts, "No workloads in this namespace.") {
		t.Errorf("items %v banners %q", v.Items, texts)
	}
}

func TestChoicesAreRemembered(t *testing.T) {
	k := shopCluster()
	e, _ := loaded(t, k)
	if err := viewAction(e, "", ctlContext, "other"); err != nil {
		t.Fatal(err)
	}
	if err := viewAction(e, "", ctlNamespace, "payments"); err != nil {
		t.Fatal(err)
	}
	e.wg.Wait()
	s := loadState(e.data)
	if s.Context != "other" || s.Namespaces["other"] != "payments" {
		t.Errorf("state %+v", s)
	}
	for _, want := range []string{"namespaces other", "overview other/default", "overview other/payments"} {
		if !slices.Contains(k.calls(), want) {
			t.Errorf("asked %v, want %q", k.calls(), want)
		}
	}
	if err := viewAction(e, "", ctlContext, "gone"); err == nil {
		t.Error("a context that isn't in the kubeconfig was accepted")
	}
	// A new process shows what was chosen.
	e2, _ := testExt(t, k)
	e2.data = e.data
	if ctx, _ := controlOf(resolve(t, e2), ctlContext); ctx.Value != "other" {
		t.Errorf("context %+v", ctx)
	}
	e2.wg.Wait()
}

// A slow cluster: the resolve answers from what it has, with a busy banner,
// and the read's end sends view/refresh (protocol.md, "Slow sources").
func TestSlowSourceAnswersAtOnceAndRefreshes(t *testing.T) {
	k := shopCluster()
	k.gate = make(chan struct{})
	e, f := testExt(t, k)
	start := time.Now()
	v := resolve(t, e)
	if time.Since(start) > firstWait+time.Second {
		t.Errorf("the resolve took %v", time.Since(start))
	}
	if len(v.Items) != 0 || len(v.Banners) == 0 || !v.Banners[len(v.Banners)-1].Busy || v.Banners[len(v.Banners)-1].Text != "Loading shop…" {
		t.Fatalf("view %+v", v)
	}
	if _, ok := controlOf(v, ctlContext); !ok {
		t.Error("no toolbar while loading")
	}
	before := len(f.notified("view/refresh"))
	close(k.gate)
	e.wg.Wait()
	if len(f.notified("view/refresh")) <= before {
		t.Error("no view/refresh after the read")
	}
	if v := resolve(t, e); len(v.Items) != 2 {
		t.Errorf("items %v", ids(v.Items))
	}
	// A failed read keeps the last overview, with the error.
	k.ovErr = errors.New("Unable to connect to the server: dial tcp: i/o timeout")
	e.tick()
	e.wg.Wait()
	v = resolve(t, e)
	if len(v.Items) != 2 || v.Banners[0].Severity != "error" || !strings.Contains(v.Banners[0].Text, "i/o timeout") || len(v.Banners[0].Actions) != 0 {
		t.Errorf("view %+v", v.Banners)
	}
}

func TestAuthErrorOffersTheAWSRefresh(t *testing.T) {
	k := shopCluster()
	k.ovErr = errors.New("error: You must be logged in to the server (Unauthorized)")
	e, f := loaded(t, k)
	v := resolve(t, e)
	if len(v.Banners) < 2 || v.Banners[0].Actions[0].ID != actFixRefresh || v.Banners[0].Actions[0].Label != "Refresh AWS credentials (dev)" || v.Banners[1].Actions[0].ID != actAWSRefresh {
		t.Fatalf("banners %+v", v.Banners)
	}
	k.ovErr = nil
	if err := viewAction(e, "", actFixRefresh); err != nil {
		t.Fatal(err)
	}
	e.wg.Wait()
	toasts := strings.Join(f.notified("window/showMessage"), "\n")
	if !strings.Contains(toasts, "Refreshed dev: Successfully logged into Start URL") {
		t.Errorf("toasts %s", toasts)
	}
	if v := resolve(t, e); v.Banners[0].Severity == "error" && strings.Contains(v.Banners[0].Text, "Unauthorized") {
		t.Errorf("the error stayed after the refresh: %+v", v.Banners)
	}

	// A refresh that needs input: the banner offers Log In instead.
	e.aws = &fakeRefresher{err: errors.New("aws sso login needs input")}
	if err := viewAction(e, "", actAWSRefresh); err != nil {
		t.Fatal(err)
	}
	e.wg.Wait()
	v = resolve(t, e)
	if b := v.Banners[0]; b.Actions[0].ID != actAWSLogin {
		t.Errorf("banner %+v", b)
	}
	if err := viewAction(e, "", actAWSLogin); err != nil {
		t.Fatal(err)
	}
	var p struct {
		Title   string            `json:"title"`
		Command []string          `json:"command"`
		Env     map[string]string `json:"env"`
	}
	f.lastCall(t, "window/openTerminal", &p)
	if p.Title != "aws login: dev" || strings.Join(p.Command, " ") != "aws sso login --profile dev" || p.Env["AWS_PROFILE"] != "dev" || p.Env["AWS_REGION"] != "eu-central-1" {
		t.Errorf("login terminal = %+v", p)
	}
}

func TestAWSRefreshRunsOncePerProfile(t *testing.T) {
	e, f := loaded(t, shopCluster())
	r := &fakeRefresher{err: errBoom, gate: make(chan struct{})}
	e.aws = r
	for range 3 {
		if err := viewAction(e, "", actAWSRefresh); err != nil {
			t.Fatal(err)
		}
	}
	v := resolve(t, e)
	if b := v.Banners[0]; !b.Busy || b.Text != "AWS dev: refreshing…" || len(b.Actions) != 0 {
		t.Errorf("banner while refreshing %+v", b)
	}
	close(r.gate)
	e.wg.Wait()
	if toasts := f.notified("window/showMessage"); len(toasts) != 1 || !strings.Contains(toasts[0], "Refreshing dev failed: boom") {
		t.Errorf("toasts %v", toasts)
	}
	// A context without an AWS profile has nothing to refresh.
	if err := viewAction(e, "", ctlContext, "other"); err != nil {
		t.Fatal(err)
	}
	if err := viewAction(e, "", actAWSRefresh); err == nil {
		t.Error("refreshed the AWS profile of a context without one")
	}
	e.wg.Wait()
}

func TestItemActionsOpenTerminals(t *testing.T) {
	e, f := loaded(t, shopCluster())
	for _, c := range []struct {
		item, act, title, argv string
	}{
		{"pod:web-1", "logs", "logs: web-1", "kubectl --context=dev --namespace=shop logs -f --tail=200 --all-containers --prefix pod/web-1"},
		{"pod:web-1", "shell", "sh: web-1", "kubectl --context=dev --namespace=shop exec -it web-1 -- sh -c command -v bash >/dev/null && exec bash || exec sh"},
		{"pod:web-1", "shell:sidecar", "sh: web-1", "kubectl --context=dev --namespace=shop exec -it web-1 -c sidecar -- sh -c command -v bash >/dev/null && exec bash || exec sh"},
		{"pod:web-1", "describe", "describe: web-1", "kubectl --context=dev --namespace=shop describe pod/web-1"},
		{"pod:web-1", "pf:8080", ":8080 → web-1", "kubectl --context=dev --namespace=shop port-forward pod/web-1 8080:8080"},
		{"svc:web", "pf:80", ":80 → web", "kubectl --context=dev --namespace=shop port-forward service/web 80:80"},
		{"svc:web", "describe", "describe: web", "kubectl --context=dev --namespace=shop describe service/web"},
		{"wl:Deployment/web", "logs", "logs: web", "kubectl --context=dev --namespace=shop logs -f --tail=200 --all-containers --prefix deployment/web"},
		{"wl:Deployment/web", "describe", "describe: web", "kubectl --context=dev --namespace=shop describe deployment/web"},
		{"wl:Deployment/web", "rollout-status", "rollout: web", "kubectl --context=dev --namespace=shop rollout status deployment/web"},
		{"wl:StatefulSet/db", "rollout-history", "history: db", "kubectl --context=dev --namespace=shop rollout history statefulset/db"},
		{"ing:web#0", "describe", "describe: web", "kubectl --context=dev --namespace=shop describe ingress/web"},
		{"job:Job/migrate", "describe", "describe: migrate", "kubectl --context=dev --namespace=shop describe job/migrate"},
		{"ks:flux-system/shop", "describe", "describe: shop", "kubectl --context=dev --namespace=shop describe kustomizations.kustomize.toolkit.fluxcd.io/shop"},
		{"ks:flux-system/shop", "reconcile", "flux: shop", "flux --context=dev reconcile kustomization shop --namespace=flux-system --with-source"},
	} {
		if err := viewAction(e, c.item, c.act); err != nil {
			t.Fatalf("%s %s: %v", c.item, c.act, err)
		}
		var p struct {
			Title   string   `json:"title"`
			Command []string `json:"command"`
		}
		f.lastCall(t, "window/openTerminal", &p)
		if p.Title != c.title || strings.Join(p.Command, " ") != c.argv {
			t.Errorf("%s %s: %q %q\nwant %q %q", c.item, c.act, p.Title, strings.Join(p.Command, " "), c.title, c.argv)
		}
	}
	// Values that could read as flags or aren't names never reach a terminal.
	n := f.callCount()
	for _, bad := range []struct{ item, act string }{
		{"pod:-it", "logs"}, {"pod:a", "shell:--x"}, {"wl:Pod/-v", "describe"}, {"pod:a", "pf:0"}, {"svc:a", "pf:70000"},
		{"ks:flux-system/-x", "reconcile"}, {"job:Job/a b", "describe"},
	} {
		if err := viewAction(e, bad.item, bad.act); err == nil {
			t.Errorf("%s %s accepted", bad.item, bad.act)
		}
	}
	if f.callCount() != n {
		t.Error("a refused action opened a terminal")
	}
	// Flint's error (no terminal permission, say) is the answer.
	f.callErr = &rpcError{Code: -32001, Message: "permission denied"}
	if err := viewAction(e, "pod:web-1", "logs"); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("error = %v", err)
	}
}

func TestTerminalButtonUsesAnOverrideKubeconfig(t *testing.T) {
	t.Setenv("KUBECONFIG", "/home/me/.kube/config")
	e, f := loaded(t, shopCluster())
	if err := viewAction(e, "", ctlTerminal); err != nil {
		t.Fatal(err)
	}
	var p struct {
		Env     map[string]string `json:"env"`
		Tag     string            `json:"tag"`
		Command []string          `json:"command"`
	}
	f.lastCall(t, "window/openTerminal", &p)
	if p.Tag != "k8s:dev/shop" || len(p.Command) != 0 {
		t.Errorf("tag %q, command %v", p.Tag, p.Command)
	}
	first, rest, _ := strings.Cut(p.Env["KUBECONFIG"], string(os.PathListSeparator))
	if rest != "/home/me/.kube/config" || filepath.Dir(first) != filepath.Join(e.data, "kube") {
		t.Fatalf("KUBECONFIG = %q", p.Env["KUBECONFIG"])
	}
	data, err := os.ReadFile(first)
	if err != nil || !strings.Contains(string(data), `current-context: "dev"`) || !strings.Contains(string(data), `namespace: "shop"`) {
		t.Errorf("override = %s, %v", data, err)
	}
	if st, err := os.Stat(first); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("override mode: %v %v", st.Mode(), err)
	}
}

func TestOverrideKubeconfigSetsOnlyContextAndNamespace(t *testing.T) {
	c := kube.Context{Name: "arn:aws:eks:eu-central-1:1:cluster/prod", Cluster: "arn:aws:eks:eu-central-1:1:cluster/prod", User: "u: \"x\"", Namespace: "default"}
	got := string(overrideKubeconfig(c, "apps"))
	want := `apiVersion: v1
kind: Config
current-context: "arn:aws:eks:eu-central-1:1:cluster/prod"
contexts:
- name: "arn:aws:eks:eu-central-1:1:cluster/prod"
  context:
    cluster: "arn:aws:eks:eu-central-1:1:cluster/prod"
    user: "u: \"x\""
    namespace: "apps"
`
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if strings.Contains(got, "users:") || strings.Contains(got, "clusters:") {
		t.Fatal("credentials or clusters copied")
	}
}

// Restart, undo, delete and scale to 0 ask with Flint's native question
// first; the action runs after the answer, with the row's badge saying so.
func TestDestructiveActionsAsk(t *testing.T) {
	k := shopCluster()
	e, f := loaded(t, k)
	for _, c := range []struct {
		item, act, answer, question, asked string
	}{
		{"wl:Deployment/web", "restart", "Restart", "Restart all pods of Deployment web in dev?", "restart dev/shop Deployment/web"},
		{"wl:Deployment/web", "undo", "Undo Rollout", "Roll Deployment web back from revision 3 to the previous revision in dev?", "undo dev/shop Deployment/web"},
		{"pod:web-1", "delete", "Delete", "Delete pod web-1? web starts a new one.", "delete dev/shop web-1"},
		{"wl:Deployment/web", "scale:0", "Scale to 0", "Scale web to 0? All its pods stop.", "scale dev/shop Deployment/web "},
		{"pod:web-2", "delete", "", "Delete pod web-2? web starts a new one.", ""}, // cancelled
	} {
		f.answer = c.answer
		before := len(k.calls())
		if err := viewAction(e, c.item, c.act); err != nil {
			t.Fatalf("%s %s: %v", c.item, c.act, err)
		}
		e.wg.Wait()
		qs := f.called("window/showMessageRequest")
		var q struct {
			Type, Message string
			Actions       []string
		}
		_ = json.Unmarshal([]byte(qs[len(qs)-1]), &q)
		if q.Message != c.question || q.Type != "warning" {
			t.Errorf("%s %s asked %+v", c.item, c.act, q)
		}
		calls := k.calls()[before:]
		if c.asked == "" {
			if slices.ContainsFunc(calls, func(s string) bool { return strings.HasPrefix(s, "delete") }) {
				t.Errorf("a cancelled delete ran: %v", calls)
			}
			continue
		}
		if !slices.Contains(calls, c.asked) {
			t.Errorf("%s %s: asked %v, want %q", c.item, c.act, calls, c.asked)
		}
	}
	// Scaling up doesn't ask.
	n := len(f.called("window/showMessageRequest"))
	if err := viewAction(e, "wl:Deployment/web", "scale:3"); err != nil {
		t.Fatal(err)
	}
	e.wg.Wait()
	if len(f.called("window/showMessageRequest")) != n || !slices.Contains(k.calls(), "scale dev/shop Deployment/web |||") {
		t.Errorf("scale up: %v", k.calls())
	}
	toasts := strings.Join(f.notified("window/showMessage"), "\n")
	for _, want := range []string{"Restarting web", "Rolling back web", "Deleting web-1", "web scaled to 0", "web scaled to 3"} {
		if !strings.Contains(toasts, want) {
			t.Errorf("no toast %q in %s", want, toasts)
		}
	}
	// kubectl's error is a toast.
	k.err = errBoom
	f.answer = "Restart"
	if err := viewAction(e, "wl:Deployment/web", "restart"); err != nil {
		t.Fatal(err)
	}
	e.wg.Wait()
	if toasts := f.notified("window/showMessage"); !strings.Contains(toasts[len(toasts)-1], `"type":"error"`) || !strings.Contains(toasts[len(toasts)-1], "boom") {
		t.Errorf("last toast %s", toasts[len(toasts)-1])
	}
}

func TestBusyBadgeWhileAnActionRuns(t *testing.T) {
	k := shopCluster()
	e, f := loaded(t, k)
	f.answer = "Restart"
	k.mu.Lock()
	k.gate = make(chan struct{})
	k.mu.Unlock()
	if err := viewAction(e, "wl:Deployment/web", "restart"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		e.mu.Lock()
		busy := e.panel.busy["wl:Deployment/web"]
		e.mu.Unlock()
		if busy != "" || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The overview is kept, so the resolve doesn't wait for the gated read.
	if web, _ := find(resolve(t, e).Items, "wl:Deployment/web"); web.Badge != "restarting…" {
		t.Errorf("badge %q", web.Badge)
	}
	close(k.gate)
	e.wg.Wait()
	if web, _ := find(resolve(t, e).Items, "wl:Deployment/web"); web.Badge != "rolling out" {
		t.Errorf("badge after %q", web.Badge)
	}
}

func TestDiagnoseAsksTheAgent(t *testing.T) {
	k := shopCluster()
	k.diag = "Problems:\n- pod crashed\n"
	e, f := loaded(t, k)
	if err := viewAction(e, "app:"+shopKey, "diagnose"); err != nil {
		t.Fatal(err)
	}
	e.wg.Wait()
	if !slices.Contains(k.calls(), "diagnose dev/shop "+shopKey) {
		t.Errorf("asked %v", k.calls())
	}
	var p struct{ Prompt string }
	f.lastCall(t, "agent/ask", &p)
	if !strings.Contains(p.Prompt, `"shop" in namespace shop (context dev)`) || !strings.HasSuffix(p.Prompt, "- pod crashed") {
		t.Errorf("prompt:\n%s", p.Prompt)
	}
	if toasts := f.notified("window/showMessage"); !strings.Contains(toasts[len(toasts)-1], "Diagnosis ready in the agent chat") {
		t.Errorf("toasts %v", toasts)
	}
	// From a workload's menu: its app.
	if err := viewAction(e, "wl:Deployment/web", "diagnose"); err != nil {
		t.Fatal(err)
	}
	e.wg.Wait()
	if n := len(f.called("agent/ask")); n != 2 {
		t.Errorf("agent/ask %d times", n)
	}
}

func TestUseCurrentContext(t *testing.T) {
	k := shopCluster()
	e, f := loaded(t, k)
	if err := viewAction(e, "", ctlContext, "other"); err != nil {
		t.Fatal(err)
	}
	if err := viewAction(e, "", ctlUseCurrent); err != nil {
		t.Fatal(err)
	}
	e.wg.Wait()
	calls := k.calls()
	i := slices.Index(calls, "use other")
	if i < 0 || !slices.Contains(calls[i:], "contexts") {
		t.Errorf("asked %v: want use-context, then the kubeconfig read again", calls)
	}
	if toasts := strings.Join(f.notified("window/showMessage"), "\n"); !strings.Contains(toasts, "Current context: other") {
		t.Errorf("toasts %s", toasts)
	}
}

func TestRefreshCommandAndButton(t *testing.T) {
	k := shopCluster()
	e, f := loaded(t, k)
	before := len(k.calls())
	refreshes := len(f.notified("view/refresh"))
	if _, err := e.handle("command/execute", raw(map[string]string{"id": refreshID})); err != nil {
		t.Fatal(err)
	}
	e.wg.Wait()
	calls := k.calls()[before:]
	for _, want := range []string{"contexts", "namespaces dev", "overview dev/shop"} {
		if !slices.Contains(calls, want) {
			t.Errorf("asked %v, want %q", calls, want)
		}
	}
	if len(f.notified("view/refresh")) <= refreshes {
		t.Error("no view/refresh")
	}
	if err := viewAction(e, "", ctlRefresh); err != nil {
		t.Fatal(err)
	}
	e.wg.Wait()
	if _, err := e.handle("command/execute", raw(map[string]string{"id": "flint.kubernetes.nope"})); err == nil {
		t.Error("an unknown command ran")
	}
}

// view/visible starts the refresh timer (and reads at once); hidden, it stops.
func TestVisibilityDrivesTheTimer(t *testing.T) {
	k := shopCluster()
	e, _ := loaded(t, k)
	before := len(k.calls())
	e.notified("view/visible", raw(map[string]any{"view": panelID, "visible": true}))
	e.wg.Wait()
	if !slices.Contains(k.calls()[before:], "overview dev/shop") {
		t.Errorf("no read when shown: %v", k.calls()[before:])
	}
	e.mu.Lock()
	running := e.panel.stop
	e.mu.Unlock()
	if running == nil {
		t.Fatal("no timer while visible")
	}
	e.notified("settings/changed", raw(map[string]any{"settings": map[string]any{"refreshSeconds": 2}}))
	e.mu.Lock()
	restarted := e.panel.stop
	e.mu.Unlock()
	if restarted == nil || restarted == running || e.settings.refreshSeconds() != 2 {
		t.Error("the timer wasn't restarted with the new interval")
	}
	before = len(k.calls())
	time.Sleep(2500 * time.Millisecond)
	e.wg.Wait()
	if !slices.Contains(k.calls()[before:], "overview dev/shop") {
		t.Errorf("no read on the timer: %v", k.calls()[before:])
	}
	e.notified("view/visible", raw(map[string]any{"view": "flint.kubernetes.other", "visible": false}))
	e.mu.Lock()
	stillRunning := e.panel.stop != nil
	e.mu.Unlock()
	if !stillRunning {
		t.Error("another view's visibility stopped the timer")
	}
	e.notified("view/visible", raw(map[string]any{"view": panelID, "visible": false}))
	e.mu.Lock()
	stopped := e.panel.stop == nil
	e.mu.Unlock()
	if !stopped {
		t.Error("the timer runs while hidden")
	}
}

func TestBoundedView(t *testing.T) {
	ov := kube.Overview{}
	for i := range 6000 {
		ov.Pods = append(ov.Pods, kube.Pod{Name: "pod-" + strings.Repeat("x", 200) + string(rune('a'+i%26)) + strings.Repeat("y", i%7), Status: "Running", Problem: strings.Repeat("p", 1500)})
	}
	s := snapshot{contexts: devContexts, contextsLoaded: true, context: "dev", namespace: "shop", view: viewResources, ov: &ov, now: time.Now()}
	data, err := boundedView(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > maxAnswer {
		t.Fatalf("%d bytes", len(data))
	}
	var v viewModel
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	if n := countItems(v.Items); n > maxViewItems {
		t.Errorf("%d items", n)
	}
	if !strings.HasPrefix(v.Banners[0].Text, "Showing the first") {
		t.Errorf("banners %+v", v.Banners)
	}
}

func TestAgentTool(t *testing.T) {
	k := &fakeCluster{contexts: devContexts, ov: kube.Overview{
		Apps: []kube.App{{Name: "web", Source: "helm", Health: kube.HealthBad, Problems: []string{"0/2 pods ready"}}},
	}}
	e, _ := testExt(t, k)
	res, err := e.handle("agentTool/call", raw(map[string]any{"name": "status", "root": "/p", "arguments": map[string]any{"namespace": "kube-system"}}))
	if err != nil {
		t.Fatal(err)
	}
	text := res.(map[string]string)["text"]
	if !strings.Contains(text, "Context: dev (cluster kind-dev), namespace: kube-system") || !strings.Contains(text, "- web (helm, bad): 0/2 pods ready") {
		t.Errorf("text:\n%s", text)
	}
	if _, err := e.handle("agentTool/call", raw(map[string]any{"name": "other"})); err == nil {
		t.Error("an unknown tool answered")
	}
}

func TestStateIsCleaned(t *testing.T) {
	dir := t.TempDir()
	if s := loadState(dir); s.View != viewApps || s.Context != "" {
		t.Fatalf("empty state = %+v", s)
	}
	in := uiState{Context: "dev", View: "resources", Namespaces: map[string]string{"dev": "shop", "bad": "Not A Name"}}
	if err := saveState(dir, in); err != nil {
		t.Fatal(err)
	}
	s := loadState(dir)
	if s.Context != "dev" || s.View != viewResources || len(s.Namespaces) != 1 || s.Namespaces["dev"] != "shop" {
		t.Errorf("state = %+v", s)
	}
}

func TestBoundOverview(t *testing.T) {
	ov := kube.Overview{}
	for i := range 2000 {
		ov.Pods = append(ov.Pods, kube.Pod{Name: "pod-" + strings.Repeat("x", 100) + string(rune('a'+i%26)), Status: "Running"})
		ov.Events = append(ov.Events, kube.Event{Kind: "Pod", Name: "p", Message: strings.Repeat("m", 100)})
	}
	small := boundOverview(kube.Overview{Pods: ov.Pods[:2]}, 1<<20)
	if len(small.Pods) != 2 || len(small.Partial) != 0 {
		t.Errorf("a small overview was changed: %+v", small.Partial)
	}
	cut := boundOverview(ov, 100<<10)
	data, _ := json.Marshal(cut)
	if len(data) > 100<<10 {
		t.Fatalf("%d bytes", len(data))
	}
	if len(cut.Partial) == 0 || !strings.HasPrefix(cut.Partial[0], "events (first") {
		t.Errorf("partial = %v", cut.Partial)
	}
	if len(ov.Pods) != 2000 || len(ov.Partial) != 0 {
		t.Error("the input was changed")
	}
}
