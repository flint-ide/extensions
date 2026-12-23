package helmcli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flint-ide/extensions/helm/internal/kubeconfig"
)

// fakeHelm puts a helm on PATH that logs its arguments and runs script.
func fakeHelm(t *testing.T, script string) (calls func() string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "args.log")
	if err := os.WriteFile(filepath.Join(dir, "helm"), []byte("#!/bin/sh\necho \"$@\" >> "+log+"\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		b, _ := os.ReadFile(log)
		return strings.TrimSpace(string(b))
	}
}

// As helm 3.22 and 4.3 print it.
const listJSON = `[{"name":"cache","namespace":"billing","revision":"3","updated":"2026-12-23 07:52:28.122014587 +0000 UTC","status":"failed","chart":"cache-1.2.0","app_version":"7.4"},` +
	`{"name":"--bad","namespace":"shop","revision":"2","updated":"2026-12-23 09:52:27 +0200 CEST","status":"deployed","chart":"cache-1.2.0","app_version":"7.4"},` +
	`{"name":"web","namespace":"shop","revision":"2","updated":"2026-12-23 09:52:27.4 +0200 CEST","status":"deployed","chart":"web-1.0.0","app_version":""}]`

const historyJSON = `[{"revision":1,"updated":"2026-12-23T07:52:27.725551614Z","status":"deployed","chart":"cache-1.2.0","app_version":"7.4","description":"Install complete"},` +
	`{"revision":2,"updated":"2026-12-23T07:52:27.91Z","status":"failed","chart":"cache-1.2.0","app_version":"7.4","description":"Upgrade \"cache\" failed: x\ny"},` +
	`{"revision":3,"updated":"2026-12-23T07:52:28.12Z","status":"failed","chart":"cache-1.2.0","app_version":"7.4","description":"Upgrade \"cache\" failed: z"}]`

func TestList(t *testing.T) {
	calls := fakeHelm(t, "echo '"+listJSON+"'")
	got, err := CLI{}.List(t.Context(), kubeconfig.Scope{Context: "prod"})
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v, %v", got, err)
	}
	if r := got[0]; r.Name != "cache" || r.Revision != 3 || !r.Failing() || r.Updated.UTC().Format(time.DateTime) != "2026-12-23 07:52:28" {
		t.Errorf("first %+v", r)
	}
	if r := got[1]; r.Failing() || r.Updated.UTC().Format(time.DateTime) != "2026-12-23 07:52:27" {
		t.Errorf("second %+v", r)
	}
	if _, err := (CLI{}).List(t.Context(), kubeconfig.Scope{Namespace: "shop"}); err != nil {
		t.Fatal(err)
	}
	flags := "list --deployed --failed --pending --uninstalling --max=1000 --output=json "
	if want := flags + "--all-namespaces --kube-context=prod\n" + flags + "--namespace=shop"; calls() != want {
		t.Errorf("calls\n%s\nwant\n%s", calls(), want)
	}
}

func TestHistoryAndPrevious(t *testing.T) {
	calls := fakeHelm(t, "printf '%s' '"+historyJSON+"'")
	h, err := CLI{}.History(t.Context(), kubeconfig.Scope{Context: "prod", Namespace: "billing"}, "cache")
	if err != nil || len(h) != 3 || h[0].Revision != 3 {
		t.Fatalf("%+v, %v", h, err)
	}
	if p, ok := Previous(h); !ok || p.Revision != 1 {
		t.Errorf("previous %+v, %v", p, ok)
	}
	if _, ok := Previous(h[:2]); ok {
		t.Error("a failed revision was taken as the previous one")
	}
	if want := "history cache --max=20 --output=json --kube-context=prod --namespace=billing"; calls() != want {
		t.Errorf("calls %s", calls())
	}
}

func TestActions(t *testing.T) {
	calls := fakeHelm(t, "")
	s := kubeconfig.Scope{Context: "prod", Namespace: "billing"}
	if err := (CLI{}).Rollback(t.Context(), s, "cache", 1); err != nil {
		t.Fatal(err)
	}
	if err := (CLI{}).Uninstall(t.Context(), s, "cache"); err != nil {
		t.Fatal(err)
	}
	want := "rollback cache 1 --kube-context=prod --namespace=billing\nuninstall cache --kube-context=prod --namespace=billing"
	if calls() != want {
		t.Errorf("calls\n%s", calls())
	}
	for _, err := range []error{
		CLI{}.Rollback(t.Context(), s, "cache", 0),
		CLI{}.Rollback(t.Context(), kubeconfig.Scope{Context: "prod"}, "cache", 1),
		CLI{}.Uninstall(t.Context(), s, "--all"),
		CLI{}.Uninstall(t.Context(), kubeconfig.Scope{Context: "-x", Namespace: "billing"}, "cache"),
		CLI{}.Uninstall(t.Context(), kubeconfig.Scope{Context: "prod", Namespace: "--x"}, "cache"),
	} {
		if err == nil {
			t.Error("unsafe input accepted")
		}
	}
	if calls() != want {
		t.Errorf("helm ran for a refused call: %s", calls())
	}
}

func TestErrors(t *testing.T) {
	fakeHelm(t, "echo 'WARNING: Kubernetes configuration file is group-readable.' >&2; echo 'Error: UPGRADE FAILED: x' >&2; echo 'context deadline exceeded' >&2; exit 1")
	if _, err := (CLI{}).List(t.Context(), kubeconfig.Scope{}); err == nil || err.Error() != "UPGRADE FAILED: x\ncontext deadline exceeded" {
		t.Errorf("%v", err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := (CLI{}).List(t.Context(), kubeconfig.Scope{}); !errors.Is(err, ErrNoHelm) {
		t.Errorf("without helm: %v", err)
	}
	if got := errorText("", errors.New("exit status 2")); got != "exit status 2" {
		t.Errorf("silent failure: %q", got)
	}
	if got := errorText("Error: x", nil); got != "x" {
		t.Errorf("one line: %q", got)
	}
}
