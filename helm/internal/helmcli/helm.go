// Package helmcli reads and changes Helm releases through the helm CLI (3 or
// 4), which finds the kubeconfig and logs in to clusters itself.
package helmcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/flint-ide/extensions/helm/internal/kubeconfig"
)

// ErrNoHelm: helm isn't on PATH.
var ErrNoHelm = errors.New("helm is not installed (or not on the login shell's PATH)")

// Timeouts: reading is quick or the cluster is unreachable; a rollback or an
// uninstall also runs the chart's hooks (helm's own limit is 5 minutes).
const (
	readTimeout   = 30 * time.Second
	actionTimeout = 6 * time.Minute
)

// Limits of one reading.
const (
	MaxReleases  = 1000
	MaxRevisions = 20
)

// Release is the latest revision of a release.
type Release struct {
	Name       string
	Namespace  string
	Revision   int
	Updated    time.Time
	Status     string // deployed, failed, pending-upgrade, uninstalling…
	Chart      string // with its version: "redis-20.1.0"
	AppVersion string
}

// Failing: the release is broken or stuck, not merely changing. A pending
// operation holds the release until it ends, and one that was interrupted
// never does.
func (r Release) Failing() bool {
	return r.Status == "failed" || strings.HasPrefix(r.Status, "pending-")
}

// Revision is one entry of a release's history.
type Revision struct {
	Revision    int       `json:"revision"`
	Updated     time.Time `json:"updated"`
	Status      string    `json:"status"`
	Chart       string    `json:"chart"`
	AppVersion  string    `json:"app_version"`
	Description string    `json:"description"`
}

// Args is a helm command line in a scope, for this process or a terminal.
// Values are passed as --flag=value, so they can never read as other flags.
func Args(s kubeconfig.Scope, args ...string) ([]string, error) {
	if err := s.Check(); err != nil {
		return nil, err
	}
	if s.Context != "" {
		args = append(args, "--kube-context="+s.Context)
	}
	if s.Namespace != "" {
		args = append(args, "--namespace="+s.Namespace)
	}
	return args, nil
}

// ReleaseArgs is Args for a command about one release.
func ReleaseArgs(s kubeconfig.Scope, name string, args ...string) ([]string, error) {
	if s.Namespace == "" || !kubeconfig.ValidName(name) {
		return nil, fmt.Errorf("invalid release %q in namespace %q", name, s.Namespace)
	}
	return Args(s, args...)
}

// CLI runs the helm found on PATH.
type CLI struct{}

func (CLI) run(ctx context.Context, timeout time.Duration, args []string) ([]byte, error) {
	bin, err := exec.LookPath("helm") // looked up on each use: it may be installed meanwhile
	if err != nil {
		return nil, ErrNoHelm
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.WaitDelay = 2 * time.Second // an auth plugin may outlive helm
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("helm %s: no answer within %s (cluster unreachable?)", args[0], timeout)
		}
		return nil, errors.New(errorText(stderr.String(), err))
	}
	return out, nil
}

// errorText is helm's "Error: …" without the warnings before it.
func errorText(stderr string, err error) string {
	if i := strings.LastIndex("\n"+stderr, "\nError: "); i >= 0 {
		stderr = stderr[i+len("Error: "):]
	}
	if msg := strings.TrimSpace(stderr); msg != "" {
		return msg
	}
	return err.Error()
}

// List reads the releases of a scope, whatever their status, except those
// whose history alone was kept (uninstall --keep-history).
func (c CLI) List(ctx context.Context, s kubeconfig.Scope) ([]Release, error) {
	args := []string{"list", "--deployed", "--failed", "--pending", "--uninstalling", "--max=" + strconv.Itoa(MaxReleases), "--output=json"}
	if s.Namespace == "" {
		args = append(args, "--all-namespaces")
	}
	args, err := Args(s, args...)
	if err != nil {
		return nil, err
	}
	out, err := c.run(ctx, readTimeout, args)
	if err != nil {
		return nil, err
	}
	return parseReleases(out)
}

func parseReleases(data []byte) ([]Release, error) {
	var list []struct {
		Name       string `json:"name"`
		Namespace  string `json:"namespace"`
		Revision   string `json:"revision"`
		Updated    string `json:"updated"`
		Status     string `json:"status"`
		Chart      string `json:"chart"`
		AppVersion string `json:"app_version"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("unexpected helm list output: %w", err)
	}
	out := make([]Release, 0, len(list))
	for _, r := range list {
		if !kubeconfig.ValidName(r.Name) || !kubeconfig.ValidName(r.Namespace) {
			continue // nothing could be done with it
		}
		revision, _ := strconv.Atoi(r.Revision)
		updated, _ := time.Parse("2006-01-02 15:04:05.999999999 -0700 MST", r.Updated)
		out = append(out, Release{Name: r.Name, Namespace: r.Namespace, Revision: revision, Updated: updated, Status: r.Status, Chart: r.Chart, AppVersion: r.AppVersion})
	}
	return out, nil
}

// History reads a release's last revisions, newest first. s.Namespace is the
// release's own.
func (c CLI) History(ctx context.Context, s kubeconfig.Scope, name string) ([]Revision, error) {
	args, err := ReleaseArgs(s, name, "history", name, "--max="+strconv.Itoa(MaxRevisions), "--output=json")
	if err != nil {
		return nil, err
	}
	out, err := c.run(ctx, readTimeout, args)
	if err != nil {
		return nil, err
	}
	var revisions []Revision
	if err := json.Unmarshal(out, &revisions); err != nil {
		return nil, fmt.Errorf("unexpected helm history output: %w", err)
	}
	slices.SortFunc(revisions, func(a, b Revision) int { return b.Revision - a.Revision })
	return revisions, nil
}

// Previous is the revision to roll back to: the newest before the latest that
// was in use. Helm marks it superseded, or deployed while a later one failed.
func Previous(newestFirst []Revision) (Revision, bool) {
	for i, r := range newestFirst {
		if i > 0 && (r.Status == "superseded" || r.Status == "deployed") {
			return r, true
		}
	}
	return Revision{}, false
}

// Rollback makes a new revision out of an old one.
func (c CLI) Rollback(ctx context.Context, s kubeconfig.Scope, name string, revision int) error {
	if revision < 1 {
		return fmt.Errorf("invalid revision %d", revision)
	}
	args, err := ReleaseArgs(s, name, "rollback", name, strconv.Itoa(revision))
	if err != nil {
		return err
	}
	_, err = c.run(ctx, actionTimeout, args)
	return err
}

// Uninstall removes a release, its resources and its history.
func (c CLI) Uninstall(ctx context.Context, s kubeconfig.Scope, name string) error {
	args, err := ReleaseArgs(s, name, "uninstall", name)
	if err != nil {
		return err
	}
	_, err = c.run(ctx, actionTimeout, args)
	return err
}
