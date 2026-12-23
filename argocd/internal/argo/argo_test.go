package argo

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/flint-ide/extensions/argocd/internal/kubeconfig"
)

// fakeKubectl puts a kubectl on PATH that logs its arguments and runs script.
func fakeKubectl(t *testing.T, script string) (calls func() []string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "args.log")
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte("#!/bin/sh\necho \"$@\" >> "+log+"\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() []string {
		b, _ := os.ReadFile(log)
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
}

var argocd = kubeconfig.Scope{Context: "prod", Namespace: "argocd"}

const broken = `{"metadata": {"name": "payments", "namespace": "team", "resourceVersion": "42"},
 "spec": {"project": "default", "source": {"repoURL": "https://git/x.git", "path": "payments", "targetRevision": "main", "helm": {"parameters": [{"name": "password", "value": "hunter2"}]}},
  "destination": {"server": "https://kubernetes.default.svc", "namespace": "billing"}, "syncPolicy": {"syncOptions": ["CreateNamespace=true"]}},
 "status": {"controllerNamespace": "argocd", "sync": {"status": "OutOfSync", "revision": "abc"}, "health": {"status": "Degraded"},
  "conditions": [{"type": "SyncError", "message": "Failed sync attempt"}],
  "resources": [
   {"kind": "Deployment", "namespace": "billing", "name": "payments", "status": "OutOfSync", "health": {"status": "Degraded", "message": "deadline exceeded"}},
   {"kind": "Service", "namespace": "billing", "name": "payments", "status": "Synced", "health": {"status": "Healthy"}},
   {"kind": "Secret", "namespace": "billing", "name": "payments", "status": "Synced"},
   {"kind": "ConfigMap", "namespace": "billing", "name": "old", "status": "OutOfSync", "requiresPruning": true},
   {"kind": "Ingress", "namespace": "billing", "name": "payments", "status": "Synced", "health": {"status": "Progressing"}}],
  "operationState": {"phase": "Failed", "message": "one or more objects failed to apply", "finishedAt": "2026-12-23T07:41:00Z", "syncResult": {"resources": [
   {"kind": "Deployment", "namespace": "billing", "name": "payments", "status": "SyncFailed", "message": "is invalid"},
   {"kind": "Service", "namespace": "billing", "name": "payments", "status": "SyncFailed", "message": "fixed since"},
   {"kind": "Job", "namespace": "billing", "name": "migrate", "hookPhase": "Failed", "message": "backoff limit"}]}}}}`

const fine = `{"metadata": {"name": "web", "namespace": "argocd", "resourceVersion": "7"},
 "spec": {"sources": [{"repoURL": "https://charts", "chart": "web", "targetRevision": "1.2.3"}, {"repoURL": "https://git/y.git", "path": "values"}], "destination": {"name": "eu"}},
 "status": {"sync": {"status": "Synced", "revisions": ["1.2.3", "def"]}, "health": {"status": "Healthy"}, "operationState": {"phase": "Succeeded"}, "resources": [{"kind": "Service", "name": "web", "status": "Synced"}]}}`

func TestList(t *testing.T) {
	calls := fakeKubectl(t, "cat <<'X'\n{\"items\": ["+broken+","+fine+`, {"metadata": {"name": "new", "namespace": "argocd"}}]}`+"\nX")
	apps, err := Kubectl{}.List(t.Context(), kubeconfig.Scope{Context: "prod"})
	if err != nil || len(apps) != 3 {
		t.Fatalf("%+v, %v", apps, err)
	}
	a := apps[0]
	if !a.Failing() || !a.OperationFailed() || a.Operating || a.Settled() || a.Controller != "argocd" || a.Total != 5 || a.Troubled != 4 ||
		a.Source != "https://git/x.git, path payments, main" || a.Target != "billing on https://kubernetes.default.svc" || a.FinishedAt.IsZero() {
		t.Errorf("broken %+v", a)
	}
	want := []Resource{
		{Kind: "Deployment", Namespace: "billing", Name: "payments", Sync: "OutOfSync", Health: "Degraded", Message: "is invalid"},
		{Kind: "ConfigMap", Namespace: "billing", Name: "old", Sync: "OutOfSync", Prune: true},
		{Kind: "Ingress", Namespace: "billing", Name: "payments", Health: "Progressing"},
		{Kind: "Job", Namespace: "billing", Name: "migrate", Sync: "sync failed", Message: "backoff limit"},
	}
	if !slices.Equal(a.Resources, want) {
		t.Errorf("resources %+v", a.Resources)
	}
	if strings.Contains(fmt.Sprintf("%+v", apps), "hunter2") {
		t.Error("a Helm parameter was kept")
	}
	b := apps[1]
	if !b.Settled() || b.Failing() || b.Revision != "1.2.3, def" || b.Source != "https://charts, chart web, 1.2.3; https://git/y.git, path values" || b.Target != "the namespaces of its manifests on eu" || b.Controller != "argocd" {
		t.Errorf("fine %+v", b)
	}
	if c := apps[2]; c.Sync != "Unknown" || c.Health != "Unknown" || c.Failing() || c.Settled() {
		t.Errorf("new %+v", c)
	}
	if _, err := (Kubectl{}).List(t.Context(), argocd); err != nil {
		t.Fatal(err)
	}
	if want := []string{"get applications.argoproj.io --output=json --all-namespaces --context=prod --request-timeout=25s", "get applications.argoproj.io --output=json --context=prod --namespace=argocd --request-timeout=25s"}; !slices.Equal(calls(), want) {
		t.Errorf("calls %q", calls())
	}
}

func TestTroubledResourcesAreBounded(t *testing.T) {
	one := `{"kind": "Pod", "name": "a", "status": "OutOfSync", "health": {"message": "` + strings.Repeat("x", 3000) + `"}},`
	apps, err := parse([]byte(`{"items": [{"status": {"resources": [` + strings.TrimSuffix(strings.Repeat(one, MaxResources+5), ",") + `]}}]}`))
	if err != nil || len(apps[0].Resources) != MaxResources || apps[0].Troubled != MaxResources+5 || len([]rune(apps[0].Resources[0].Message)) != maxMessage {
		t.Errorf("%v", err)
	}
}

func TestSync(t *testing.T) {
	calls := fakeKubectl(t, "[ \"$1\" = get ] && cat <<'X'\n"+broken+"\nX\ntrue")
	if err := (Kubectl{}).Sync(t.Context(), argocd, "payments"); err != nil {
		t.Fatal(err)
	}
	want := `patch applications.argoproj.io payments --type=merge --patch={"metadata":{"resourceVersion":"42"},"operation":{"initiatedBy":{"username":"flint"},"sync":{"syncOptions":["CreateNamespace=true"],"syncStrategy":{"hook":{}}}}} --context=prod --namespace=argocd --request-timeout=25s`
	if got := calls(); len(got) != 2 || got[1] != want {
		t.Errorf("calls %q", got)
	}
	for _, running := range []string{
		strings.Replace(broken, `"phase": "Failed"`, `"phase": "Running"`, 1),
		strings.Replace(broken, `"status": {"controllerNamespace"`, `"operation": {"sync": {}}, "status": {"controllerNamespace"`, 1),
	} {
		calls := fakeKubectl(t, "cat <<'X'\n"+running+"\nX")
		if err := (Kubectl{}).Sync(t.Context(), argocd, "payments"); !errors.Is(err, ErrOperating) || len(calls()) != 1 {
			t.Errorf("%v, calls %q", err, calls())
		}
	}
}

func TestRefresh(t *testing.T) {
	calls := fakeKubectl(t, "")
	for _, hard := range []bool{false, true} {
		if err := (Kubectl{}).Refresh(t.Context(), argocd, "web", hard); err != nil {
			t.Fatal(err)
		}
	}
	if got := calls(); len(got) != 2 || got[0] != "annotate applications.argoproj.io web argocd.argoproj.io/refresh=normal --overwrite --context=prod --namespace=argocd --request-timeout=25s" || !strings.Contains(got[1], "refresh=hard ") {
		t.Errorf("calls %q", got)
	}
	for _, err := range []error{
		Kubectl{}.Refresh(t.Context(), argocd, "--all", false),
		Kubectl{}.Sync(t.Context(), kubeconfig.Scope{Context: "prod"}, "web"),
		Kubectl{}.Sync(t.Context(), kubeconfig.Scope{Context: "-x", Namespace: "argocd"}, "web"),
	} {
		if err == nil {
			t.Error("unsafe input accepted")
		}
	}
	if len(calls()) != 2 {
		t.Errorf("kubectl ran for a refused call: %q", calls())
	}
}

func TestURL(t *testing.T) {
	calls := fakeKubectl(t, "printf 'https://argocd.acme.example/'")
	if got, err := (Kubectl{}).URL(t.Context(), argocd); err != nil || got != "https://argocd.acme.example" {
		t.Errorf("%q, %v", got, err)
	}
	if want := "get configmap argocd-cm --ignore-not-found --output=jsonpath={.data.url} --context=prod --namespace=argocd --request-timeout=25s"; calls()[0] != want {
		t.Errorf("calls %q", calls())
	}
	for in, want := range map[string]string{"https://x/argo/": "https://x/argo", "http://x:8080?a=b": "http://x:8080", "": "", "javascript:alert(1)": "", "https://u:p@x": "", "x.example": ""} {
		if got := cleanURL(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestErrors(t *testing.T) {
	fakeKubectl(t, `echo 'error: the server doesn'"'"'t have a resource type "applications" in group "argoproj.io"' >&2; exit 1`)
	if _, err := (Kubectl{}).List(t.Context(), argocd); !errors.Is(err, ErrNoArgoCD) {
		t.Errorf("without Argo CD: %v", err)
	}
	fakeKubectl(t, "exit 3")
	if _, err := (Kubectl{}).List(t.Context(), argocd); err == nil || err.Error() != "exit status 3" {
		t.Errorf("silent failure: %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := (Kubectl{}).List(t.Context(), argocd); !errors.Is(err, kubeconfig.ErrNoKubectl) {
		t.Errorf("without kubectl: %v", err)
	}
}
