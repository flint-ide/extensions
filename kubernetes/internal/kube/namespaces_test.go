package kube

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// scriptKubectl is a kubectl that logs its arguments and runs script.
func scriptKubectl(t *testing.T, script string) (*Kubectl, func() []string) {
	t.Helper()
	dir := t.TempDir()
	log, bin := filepath.Join(dir, "args.log"), filepath.Join(dir, "kubectl")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nset -f; echo $(echo \"$@\") >> "+log+"\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Kubectl{bin: bin}, func() []string {
		b, _ := os.ReadFile(log)
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
}

// Two namespaces with the same names: shop's web is fine, billing's crashes.
const twoNamespaces = `{"items": [
 {"kind": "Deployment", "metadata": {"name": "web", "namespace": "shop", "annotations": {"deployment.kubernetes.io/revision": "2"}, "labels": {"app": "web"}},
  "spec": {"replicas": 1, "template": {"metadata": {"labels": {"app": "web"}}}}, "status": {"replicas": 1, "updatedReplicas": 1, "readyReplicas": 1, "availableReplicas": 1}},
 {"kind": "Deployment", "metadata": {"name": "web", "namespace": "billing", "annotations": {"deployment.kubernetes.io/revision": "9"}, "labels": {"app": "web"}},
  "spec": {"replicas": 1, "template": {"metadata": {"labels": {"app": "web"}}}}, "status": {"replicas": 1, "updatedReplicas": 1}},
 {"kind": "ReplicaSet", "metadata": {"name": "web-x", "namespace": "shop", "ownerReferences": [{"kind": "Deployment", "name": "web"}], "annotations": {"deployment.kubernetes.io/revision": "2"}}},
 {"kind": "ReplicaSet", "metadata": {"name": "web-x", "namespace": "billing", "ownerReferences": [{"kind": "Deployment", "name": "web"}], "annotations": {"deployment.kubernetes.io/revision": "9"}}},
 {"kind": "Pod", "metadata": {"name": "web-x-1", "namespace": "shop", "labels": {"app": "web"}, "ownerReferences": [{"kind": "ReplicaSet", "name": "web-x"}]},
  "spec": {"containers": [{"name": "c", "resources": {"requests": {"cpu": "100m", "memory": "64Mi"}, "limits": {"memory": "128Mi"}}}, {"name": "d", "resources": {"requests": {"cpu": "1"}, "limits": {"cpu": "2", "memory": "1Gi"}}}]},
  "status": {"phase": "Running", "containerStatuses": [{"name": "c", "ready": true, "state": {}}, {"name": "d", "ready": true, "state": {}}]}},
 {"kind": "Pod", "metadata": {"name": "web-x-1", "namespace": "billing", "labels": {"app": "web"}, "ownerReferences": [{"kind": "ReplicaSet", "name": "web-x"}]},
  "spec": {"containers": [{"name": "c"}]}, "status": {"phase": "Running", "containerStatuses": [{"name": "c", "state": {"waiting": {"reason": "CrashLoopBackOff"}}}]}},
 {"kind": "Service", "metadata": {"name": "web", "namespace": "shop"}, "spec": {"selector": {"app": "web"}}},
 {"kind": "Service", "metadata": {"name": "web", "namespace": "billing"}, "spec": {"selector": {"app": "web"}}}
]}`

func TestAllNamespacesNeverMix(t *testing.T) {
	core, err := parseItems([]byte(twoNamespaces))
	if err != nil {
		t.Fatal(err)
	}
	event := eventRaw{Reason: "BackOff", Message: "restarting", LastTimestamp: "2026-10-31T09:55:00Z"}
	event.InvolvedObject.Kind, event.InvolvedObject.Name, event.InvolvedObject.Namespace = "Pod", "web-x-1", "billing"
	ov := buildOverview(core, nil, []eventRaw{event}, nil, time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC))
	if len(ov.Apps) != 2 || ov.Apps[0].Key != ov.Apps[1].Key {
		t.Fatalf("apps %+v", ov.Apps)
	}
	bad, ok := ov.Apps[0], ov.Apps[1]
	if bad.Namespace != "billing" || bad.Health != HealthBad || !slices.Contains(bad.Problems, "service web has no ready pods") || !strings.Contains(strings.Join(bad.Problems, "\n"), "BackOff: restarting") {
		t.Errorf("billing's app %+v", bad)
	}
	if ok.Namespace != "shop" || ok.Health != HealthOK || len(ok.Workloads) != 1 || len(ok.Services) != 1 {
		t.Errorf("shop's app %+v", ok)
	}
	for _, p := range ov.Pods {
		if p.Owner != "web" || p.Old {
			t.Errorf("pod %s/%s: owner %q, old %v", p.Namespace, p.Name, p.Owner, p.Old)
		}
	}
	for _, s := range ov.Services {
		if want := map[string]int{"shop": 1, "billing": 0}[s.Namespace]; s.Backends != 1 || s.Ready != want {
			t.Errorf("service of %s: %d of %d", s.Namespace, s.Ready, s.Backends)
		}
	}
	// Requests are summed; a limit needs every container to have one.
	if r := ov.Pods[1].Resources; ov.Pods[1].Namespace != "shop" || r != (Resources{CPURequest: 1100, MemoryRequest: 64 << 20, MemoryLimit: 1152 << 20}) {
		t.Errorf("resources of %s: %+v", ov.Pods[1].Namespace, r)
	}
}

func TestAllNamespacesIsAFlagOfTheListing(t *testing.T) {
	k, calls := scriptKubectl(t, `echo '{"items":[]}'`)
	if _, err := k.Overview(t.Context(), "dev", AllNamespaces); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(calls(), "--context=dev --request-timeout=15s get "+coreKinds+" -o json --all-namespaces") {
		t.Errorf("calls %q", calls())
	}
	n := len(calls())
	// What acts on one object never takes them all.
	for _, err := range []error{
		k.DeletePod(t.Context(), "dev", AllNamespaces, "web"),
		k.RolloutRestart(t.Context(), "dev", AllNamespaces, "Deployment", "web"),
		k.Scale(t.Context(), "dev", AllNamespaces, "Deployment", "web", 1),
	} {
		if err == nil {
			t.Error("an action took all namespaces")
		}
	}
	if len(calls()) != n {
		t.Errorf("kubectl ran: %q", calls()[n:])
	}
}

func TestNoClusterWideAccessIsExplained(t *testing.T) {
	script := ""
	for _, kind := range strings.Split(coreKinds, ",") {
		script += `echo 'Error from server (Forbidden): ` + kind + ` is forbidden: User "dev" cannot list resource "` + kind + `" in API group "" at the cluster scope' >&2` + "\n"
	}
	k, _ := scriptKubectl(t, script+"exit 1")
	if _, err := k.Overview(t.Context(), "dev", AllNamespaces); !errors.Is(err, ErrNoClusterWide) {
		t.Errorf("all namespaces: %v", err)
	}
	if _, err := k.Overview(t.Context(), "dev", "shop"); err == nil || errors.Is(err, ErrNoClusterWide) {
		t.Errorf("one namespace: %v", err)
	}
}
