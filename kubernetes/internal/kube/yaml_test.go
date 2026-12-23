package kube

import (
	"slices"
	"strings"
	"testing"
)

func TestYAMLDropsLastApplied(t *testing.T) {
	only := `apiVersion: v1
data:
  manifest: |
    kubectl.kubernetes.io/last-applied-configuration: kept
kind: ConfigMap
metadata:
  annotations:
    kubectl.kubernetes.io/last-applied-configuration: |
      {"apiVersion":"v1"}
  name: web
`
	want := `apiVersion: v1
data:
  manifest: |
    kubectl.kubernetes.io/last-applied-configuration: kept
kind: ConfigMap
metadata:
  name: web
`
	if got := dropLastApplied(only); got != want {
		t.Errorf("got:\n%s", got)
	}
	others := strings.Replace(only, "  name: web\n", "    other: \"1\"\n  name: web\n", 1)
	if got := dropLastApplied(others); got != strings.Replace(want, "  name: web\n", "  annotations:\n    other: \"1\"\n  name: web\n", 1) {
		t.Errorf("with another annotation:\n%s", got)
	}
	if got := dropLastApplied("metadata:\n  annotations:\n    kubectl.kubernetes.io/last-applied-configuration: x"); got != "metadata:\n" {
		t.Errorf("at the end: %q", got)
	}
	if got := dropLastApplied(want); got != want {
		t.Errorf("without the annotation:\n%s", got)
	}
}

func TestYAMLCallsAndLimits(t *testing.T) {
	k, calls := scriptKubectl(t, "head -c 2000000 /dev/zero | tr '\\0' 'x' | fold -w 100")
	text, err := k.YAML(t.Context(), "dev", "shop", "Ingress", "web")
	if err != nil || len(text) > maxYAML+100 || !strings.HasSuffix(text, "larger than 1 MiB\n") {
		t.Errorf("%d bytes, %v", len(text), err)
	}
	if want := []string{"--context=dev --request-timeout=15s --namespace=shop get ingresses.networking.k8s.io web -o yaml"}; !slices.Equal(calls(), want) {
		t.Errorf("calls %q", calls())
	}
	for _, bad := range [][3]string{{"shop", "secrets", "web"}, {"shop", "Node", "a"}, {"shop", "Pod", "--all"}, {AllNamespaces, "Pod", "web"}} {
		if _, err := k.YAML(t.Context(), "dev", bad[0], bad[1], bad[2]); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if len(calls()) != 1 {
		t.Errorf("kubectl ran for a refused request: %q", calls())
	}
}
