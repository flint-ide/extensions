package kube

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Resources are a pod's CPU in millicores and memory in bytes. A 0 request or
// limit isn't set.
type Resources struct {
	CPURequest    int64 `json:"cpuRequest,omitempty"`
	CPULimit      int64 `json:"cpuLimit,omitempty"`
	MemoryRequest int64 `json:"memoryRequest,omitempty"`
	MemoryLimit   int64 `json:"memoryLimit,omitempty"`
}

// resourcesOf sums the containers' requests and limits. A limit counts only
// when every container has one: otherwise the pod as a whole has none.
func resourcesOf(containers []container) Resources {
	sum := func(resource string, limit bool, unit float64) int64 {
		total := 0.0
		for _, c := range containers {
			values := c.Resources.Requests
			if limit {
				values = c.Resources.Limits
			}
			q, ok := quantity(values[resource])
			if !ok && limit {
				return 0
			}
			total += q
		}
		return int64(math.Round(total * unit))
	}
	return Resources{
		CPURequest: sum("cpu", false, 1000), CPULimit: sum("cpu", true, 1000),
		MemoryRequest: sum("memory", false, 1), MemoryLimit: sum("memory", true, 1),
	}
}

// Usage is what a pod uses now, by metrics-server: CPU in millicores, memory
// in bytes.
type Usage struct {
	Namespace string `json:"namespace"`
	Pod       string `json:"pod"`
	CPU       int64  `json:"cpu"`
	Memory    int64  `json:"memory"`
}

// maxUsage bounds the pods Usage returns.
const maxUsage = 5000

// ErrNoMetrics: the cluster has no metrics-server, or the user may not ask it.
var ErrNoMetrics = errors.New("the cluster doesn't report CPU and memory (no metrics-server, or no access to it)")

// Usage reads kubectl top pods for a namespace or AllNamespaces.
func (k *Kubectl) Usage(ctx context.Context, kubeContext, namespace string) ([]Usage, error) {
	args, err := list(kubeContext, namespace, "top", "pods", "--no-headers")
	if err != nil {
		return nil, err
	}
	out, err := k.run(ctx, readTimeout, args...)
	if err != nil {
		switch msg := err.Error(); {
		case strings.Contains(msg, "metrics not available yet"): // no pod is measured
			return []Usage{}, nil
		case strings.Contains(msg, "Metrics API not available"), strings.Contains(msg, "(Forbidden)"), strings.Contains(msg, "metrics.k8s.io"):
			return nil, ErrNoMetrics
		}
		return nil, err
	}
	return parseUsage(string(out), namespace)
}

// parseUsage reads "[namespace] pod cpu memory" lines: the namespace column is
// there only for AllNamespaces.
func parseUsage(out, namespace string) ([]Usage, error) {
	usage := []Usage{}
	for line := range strings.Lines(out) {
		f := strings.Fields(line)
		if namespace != AllNamespaces {
			f = append([]string{namespace}, f...)
		}
		if len(f) != 4 {
			return nil, fmt.Errorf("unexpected kubectl top output: %q", truncate(strings.TrimSpace(line), 200))
		}
		cpu, okCPU := quantity(f[2])
		memory, okMemory := quantity(f[3])
		if !okCPU || !okMemory {
			continue // "<unknown>": not measured yet
		}
		usage = append(usage, Usage{Namespace: f[0], Pod: f[1], CPU: int64(math.Round(cpu * 1000)), Memory: int64(memory)})
		if len(usage) == maxUsage {
			break
		}
	}
	return usage, nil
}

// suffixes of a Kubernetes quantity.
var suffixes = map[string]float64{
	"n": 1e-9, "u": 1e-6, "m": 1e-3, "": 1, "k": 1e3, "M": 1e6, "G": 1e9, "T": 1e12, "P": 1e15, "E": 1e18,
	"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40, "Pi": 1 << 50, "Ei": 1 << 60,
}

// quantity reads a Kubernetes quantity: "250m", "0.5", "128Mi", "1e3".
func quantity(s string) (float64, bool) {
	if v, err := strconv.ParseFloat(s, 64); err == nil {
		return v, true // also the exponent form
	}
	i := strings.LastIndexAny(s, "0123456789.") + 1
	unit, ok := suffixes[s[i:]]
	v, err := strconv.ParseFloat(s[:i], 64)
	return v * unit, ok && err == nil
}
