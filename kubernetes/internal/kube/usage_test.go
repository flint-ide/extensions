package kube

import (
	"errors"
	"testing"
)

func TestQuantity(t *testing.T) {
	for in, want := range map[string]float64{"250m": 0.25, "2": 2, "0.5": 0.5, "128Mi": 128 << 20, "1G": 1e9, "1e3": 1000, "1500000n": 0.0015} {
		if got, ok := quantity(in); !ok || got != want {
			t.Errorf("quantity(%q) = %v, %v", in, got, ok)
		}
	}
	for _, bad := range []string{"", "<unknown>", "12Xi", "m"} {
		if _, ok := quantity(bad); ok {
			t.Errorf("%q read as a quantity", bad)
		}
	}
}

func TestParseUsage(t *testing.T) {
	got, err := parseUsage("shop   web-1   212m   180Mi\nshop   web-2   <unknown>   <unknown>\n", AllNamespaces)
	if err != nil || len(got) != 1 || got[0] != (Usage{Namespace: "shop", Pod: "web-1", CPU: 212, Memory: 180 << 20}) {
		t.Errorf("all namespaces: %+v, %v", got, err)
	}
	got, err = parseUsage("web-1   2   1Gi\n", "shop")
	if err != nil || len(got) != 1 || got[0] != (Usage{Namespace: "shop", Pod: "web-1", CPU: 2000, Memory: 1 << 30}) {
		t.Errorf("one namespace: %+v, %v", got, err)
	}
	if _, err := parseUsage("something else entirely, in words\n", "shop"); err == nil {
		t.Error("nonsense was read")
	}
}

func TestUsageWithoutMetricsServer(t *testing.T) {
	for msg, want := range map[string]error{
		"error: Metrics API not available": ErrNoMetrics,
		`Error from server (Forbidden): pods.metrics.k8s.io is forbidden: User "dev" cannot list resource`: ErrNoMetrics,
		"error: metrics not available yet": nil, // new pods, not measured yet
	} {
		k, _ := scriptKubectl(t, "echo '"+msg+"' >&2; exit 1")
		got, err := k.Usage(t.Context(), "dev", "shop")
		if !errors.Is(err, want) || (want == nil && got == nil) {
			t.Errorf("%s: %v, %v", msg, got, err)
		}
	}
	k, _ := scriptKubectl(t, "echo 'Unable to connect to the server' >&2; exit 1")
	if _, err := k.Usage(t.Context(), "dev", "shop"); err == nil || errors.Is(err, ErrNoMetrics) {
		t.Errorf("unreachable: %v", err)
	}
}
