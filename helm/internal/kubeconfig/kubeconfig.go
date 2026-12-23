// Package kubeconfig lists the contexts of the kubeconfig through kubectl,
// which finds and merges the files itself. No credentials are read.
package kubeconfig

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ErrNoKubectl: kubectl isn't on PATH.
var ErrNoKubectl = errors.New("kubectl is not installed (or not on the login shell's PATH)")

// Scope is where a panel looks: a context ("" is the kubeconfig's current one)
// and a namespace ("" is all of them).
type Scope struct {
	Context   string `json:"context"`
	Namespace string `json:"namespace"`
}

// Check refuses values that aren't names, before they reach a command line.
func (s Scope) Check() error {
	if s.Context != "" && !ValidContext(s.Context) {
		return fmt.Errorf("invalid context %q", s.Context)
	}
	if s.Namespace != "" && !ValidName(s.Namespace) {
		return fmt.Errorf("invalid namespace %q", s.Namespace)
	}
	return nil
}

// In names the place in a sentence: "shop (prod)", "all namespaces (prod)".
func (s Scope) In() string {
	where := s.Namespace
	if where == "" {
		where = "all namespaces"
	}
	if s.Context != "" {
		where += " (" + Short(s.Context) + ")"
	}
	return where
}

const timeout = 10 * time.Second

// Contexts are the names of the kubeconfig's contexts, sorted, and the current
// one ("" when none is set).
func Contexts(ctx context.Context) (names []string, current string, err error) {
	bin, err := exec.LookPath("kubectl")
	if err != nil {
		return nil, "", ErrNoKubectl
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "config", "view", "-o", "json")
	cmd.WaitDelay = time.Second // kubectl may be a wrapper that leaves a child behind
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			err = errors.New(strings.TrimSpace(string(exit.Stderr)))
		}
		return nil, "", fmt.Errorf("reading the kubeconfig: %w", err)
	}
	return parse(out)
}

func parse(data []byte) ([]string, string, error) {
	var cfg struct {
		CurrentContext string `json:"current-context"`
		Contexts       []struct {
			Name string `json:"name"`
		} `json:"contexts"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, "", fmt.Errorf("unexpected kubectl config output: %w", err)
	}
	names := make([]string, 0, len(cfg.Contexts))
	for _, c := range cfg.Contexts {
		if ValidContext(c.Name) {
			names = append(names, c.Name)
		}
	}
	slices.Sort(names)
	return names, cfg.CurrentContext, nil
}

// ValidContext: context names are free-form (EKS uses ARNs); only control
// characters and a leading dash, which would read as a flag, are refused.
func ValidContext(s string) bool {
	return s != "" && len(s) <= 512 && !strings.HasPrefix(s, "-") && !strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

var nameRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)

// ValidName: a Kubernetes object, namespace or Helm release name.
func ValidName(s string) bool { return nameRe.MatchString(s) }

var (
	eksContext = regexp.MustCompile(`^arn:aws:eks:[^:]+:(\d+):cluster/(.+)$`)
	gkeContext = regexp.MustCompile(`^gke_([^_]+)_[^_]+_(.+)$`)
)

// Short is a readable context name: EKS ARNs become "cluster (account)", GKE
// names "cluster (project)"; anything else stays.
func Short(name string) string {
	if m := eksContext.FindStringSubmatch(name); m != nil {
		return m[2] + " (" + m[1] + ")"
	}
	if m := gkeContext.FindStringSubmatch(name); m != nil {
		return m[2] + " (" + m[1] + ")"
	}
	return name
}
