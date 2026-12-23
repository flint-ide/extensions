// Package argo reads and changes Argo CD Applications through kubectl and
// their custom resource (applications.argoproj.io): no argocd CLI, no API
// token, only what the kubeconfig's account may do.
package argo

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/flint-ide/extensions/argocd/internal/kubeconfig"
)

var (
	// ErrNoArgoCD: the cluster doesn't know Applications.
	ErrNoArgoCD = errors.New("this cluster has no Argo CD applications (the resource applications.argoproj.io doesn't exist)")
	// ErrOperating: Argo CD runs one operation of an application at a time.
	ErrOperating = errors.New("another operation is running")
)

const timeout = 30 * time.Second

// Limits of one reading.
const (
	MaxApps      = 1000
	MaxResources = 200 // resources of an app that need attention
	maxMessage   = 2000
)

const resource = "applications.argoproj.io"

// App is an Application: what it deploys and what is wrong with it.
type App struct {
	Name      string
	Namespace string
	Project   string
	Source    string // where from: "https://git/x.git, path deploy, main"
	Target    string // the namespace (and cluster) it deploys to
	Revision  string // what was last compared
	Sync      string // Synced, OutOfSync, Unknown
	Health    string // Healthy, Progressing, Degraded, Suspended, Missing, Unknown

	Operating  bool      // a sync was asked for or runs
	Phase      string    // of the last operation: Succeeded, Failed, Error, Running, Terminating
	Message    string    // of the last operation
	FinishedAt time.Time // of the last operation

	Conditions []Condition
	Resources  []Resource // only those out of sync, unhealthy or failed to sync
	Troubled   int        // how many those are, also past MaxResources
	Total      int        // of all resources

	Controller string // the namespace of the Argo CD that manages it
}

// Condition is something Argo CD complains about ("ComparisonError").
type Condition struct{ Type, Message string }

// IsError tells an error from a warning, by Argo CD's naming of the types.
func (c Condition) IsError() bool { return strings.HasSuffix(c.Type, "Error") }

// Resource is an object of an app that needs attention.
type Resource struct {
	Kind, Namespace, Name string
	Sync                  string // "" when synced
	Health                string // "" when healthy or without a health
	Prune                 bool   // no longer in the source
	Message               string // why it is unhealthy, or why its last sync failed
}

// OperationFailed: the last sync didn't work.
func (a App) OperationFailed() bool { return a.Phase == "Failed" || a.Phase == "Error" }

// Failing: broken, not merely out of sync or still rolling out.
func (a App) Failing() bool {
	return a.Health == "Degraded" || (a.OperationFailed() && !a.Operating) ||
		slices.ContainsFunc(a.Conditions, Condition.IsError)
}

// Settled: synced and healthy, with nothing going on.
func (a App) Settled() bool {
	return a.Sync == "Synced" && a.Health == "Healthy" && !a.Operating && !a.Failing()
}

// raw is the part of the custom resource that is read. The rest (Helm
// parameters may hold credentials) is dropped while decoding.
type raw struct {
	Metadata struct {
		Name            string `json:"name"`
		Namespace       string `json:"namespace"`
		ResourceVersion string `json:"resourceVersion"`
	} `json:"metadata"`
	Spec struct {
		Project     string      `json:"project"`
		Source      *rawSource  `json:"source"`
		Sources     []rawSource `json:"sources"`
		Destination struct {
			Server    string `json:"server"`
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"destination"`
		SyncPolicy struct {
			SyncOptions []string `json:"syncOptions"`
		} `json:"syncPolicy"`
	} `json:"spec"`
	Operation *struct{} `json:"operation"`
	Status    struct {
		Sync struct {
			Status    string   `json:"status"`
			Revision  string   `json:"revision"`
			Revisions []string `json:"revisions"`
		} `json:"sync"`
		Health         rawHealth `json:"health"`
		Conditions     []Condition
		OperationState struct {
			Phase      string    `json:"phase"`
			Message    string    `json:"message"`
			FinishedAt time.Time `json:"finishedAt"`
			SyncResult struct {
				Resources []struct {
					rawRef
					Status    string `json:"status"`
					HookPhase string `json:"hookPhase"`
					Message   string `json:"message"`
				} `json:"resources"`
			} `json:"syncResult"`
		} `json:"operationState"`
		Resources []struct {
			rawRef
			Status          string    `json:"status"`
			Health          rawHealth `json:"health"`
			RequiresPruning bool      `json:"requiresPruning"`
		} `json:"resources"`
		ControllerNamespace string `json:"controllerNamespace"`
	} `json:"status"`
}

type rawSource struct {
	RepoURL        string `json:"repoURL"`
	Path           string `json:"path"`
	Chart          string `json:"chart"`
	TargetRevision string `json:"targetRevision"`
}

type rawHealth struct {
	Status  string `json:"status"`
	Message string `json:"message"`
}

type rawRef struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

func (r raw) operating() bool {
	phase := r.Status.OperationState.Phase
	return r.Operation != nil || phase == "Running" || phase == "Terminating"
}

func (r raw) app() App {
	st, op := r.Status, r.Status.OperationState
	a := App{
		Name: r.Metadata.Name, Namespace: r.Metadata.Namespace, Project: r.Spec.Project,
		Target:   cmp.Or(r.Spec.Destination.Namespace, "the namespaces of its manifests"),
		Revision: cmp.Or(st.Sync.Revision, strings.Join(st.Sync.Revisions, ", ")),
		Sync:     cmp.Or(st.Sync.Status, "Unknown"), Health: cmp.Or(st.Health.Status, "Unknown"),
		Operating: r.operating(), Phase: op.Phase, Message: short(op.Message), FinishedAt: op.FinishedAt,
		Total: len(st.Resources), Controller: cmp.Or(st.ControllerNamespace, r.Metadata.Namespace),
	}
	if cluster := cmp.Or(r.Spec.Destination.Name, r.Spec.Destination.Server); cluster != "" {
		a.Target += " on " + cluster
	}
	sources := r.Spec.Sources
	if len(sources) == 0 && r.Spec.Source != nil {
		sources = []rawSource{*r.Spec.Source}
	}
	var from []string
	for _, s := range sources {
		text := s.RepoURL
		if s.Chart != "" {
			text += ", chart " + s.Chart
		}
		if s.Path != "" {
			text += ", path " + s.Path
		}
		if s.TargetRevision != "" {
			text += ", " + s.TargetRevision
		}
		from = append(from, text)
	}
	a.Source = strings.Join(from, "; ")
	for _, c := range st.Conditions {
		a.Conditions = append(a.Conditions, Condition{c.Type, short(c.Message)})
	}

	failed := map[rawRef]string{}
	for _, res := range op.SyncResult.Resources {
		if res.Status == "SyncFailed" || res.HookPhase == "Failed" || res.HookPhase == "Error" {
			failed[res.rawRef] = res.Message
		}
	}
	add := func(res Resource) {
		if a.Troubled++; len(a.Resources) < MaxResources {
			res.Message = short(res.Message)
			a.Resources = append(a.Resources, res)
		}
	}
	for _, res := range st.Resources {
		out := Resource{Kind: res.Kind, Namespace: res.Namespace, Name: res.Name, Prune: res.RequiresPruning, Message: res.Health.Message}
		if res.Status != "Synced" {
			out.Sync = res.Status
		}
		if res.Health.Status != "Healthy" {
			out.Health = res.Health.Status
		}
		why, broke := failed[res.rawRef]
		delete(failed, res.rawRef)
		if broke && out.Sync != "" {
			out.Message = why
		}
		if out.Sync != "" || out.Health != "" {
			add(out)
		}
	}
	// What failed and is not (or no longer) among the resources: hooks.
	for _, res := range op.SyncResult.Resources {
		if why, left := failed[res.rawRef]; left {
			delete(failed, res.rawRef)
			add(Resource{Kind: res.Kind, Namespace: res.Namespace, Name: res.Name, Sync: "sync failed", Message: why})
		}
	}
	return a
}

func short(s string) string {
	if r := []rune(s); len(r) > maxMessage {
		return string(r[:maxMessage-1]) + "…"
	}
	return s
}

// Kubectl runs the kubectl found on PATH.
type Kubectl struct{}

// Args is a kubectl command line in a scope, for this process or a terminal.
// The scope is passed as --flag=value, so it can never read as other flags.
func Args(s kubeconfig.Scope, args ...string) ([]string, error) {
	if err := s.Check(); err != nil {
		return nil, err
	}
	if s.Context != "" {
		args = append(args, "--context="+s.Context)
	}
	if s.Namespace != "" {
		args = append(args, "--namespace="+s.Namespace)
	}
	return args, nil
}

// AppArgs is Args for a command about one application: verb, its name, rest.
func AppArgs(s kubeconfig.Scope, name, verb string, rest ...string) ([]string, error) {
	if s.Namespace == "" || !kubeconfig.ValidName(name) {
		return nil, fmt.Errorf("invalid application %q in namespace %q", name, s.Namespace)
	}
	return Args(s, append([]string{verb, resource, name}, rest...)...)
}

func (Kubectl) run(ctx context.Context, args []string) ([]byte, error) {
	bin, err := exec.LookPath("kubectl") // looked up on each use: it may be installed meanwhile
	if err != nil {
		return nil, kubeconfig.ErrNoKubectl
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, append(args, "--request-timeout=25s")...)
	cmd.WaitDelay = 2 * time.Second // an auth plugin may outlive kubectl
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err == nil {
		return out, nil
	}
	msg := strings.TrimSpace(stderr.String())
	switch {
	case ctx.Err() != nil:
		return nil, fmt.Errorf("kubectl %s: no answer within %s (cluster unreachable?)", args[0], timeout)
	case strings.Contains(msg, `doesn't have a resource type "applications"`):
		return nil, ErrNoArgoCD
	case msg == "":
		return nil, err
	}
	return nil, errors.New(msg)
}

// List reads the applications of a scope.
func (k Kubectl) List(ctx context.Context, s kubeconfig.Scope) ([]App, error) {
	args := []string{"get", resource, "--output=json"}
	if s.Namespace == "" {
		args = append(args, "--all-namespaces")
	}
	args, err := Args(s, args...)
	if err != nil {
		return nil, err
	}
	out, err := k.run(ctx, args)
	if err != nil {
		return nil, err
	}
	return parse(out)
}

func parse(data []byte) ([]App, error) {
	var list struct {
		Items []raw `json:"items"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("unexpected kubectl output: %w", err)
	}
	apps := make([]App, 0, len(list.Items))
	for _, r := range list.Items {
		apps = append(apps, r.app())
	}
	return apps, nil
}

// Refresh asks Argo CD to compare an application with its source again; hard
// also drops the cached manifests. Argo CD removes the annotation when done.
func (k Kubectl) Refresh(ctx context.Context, s kubeconfig.Scope, name string, hard bool) error {
	kind := "normal"
	if hard {
		kind = "hard"
	}
	args, err := AppArgs(s, name, "annotate", "argocd.argoproj.io/refresh="+kind, "--overwrite")
	if err != nil {
		return err
	}
	_, err = k.run(ctx, args)
	return err
}

// Sync asks Argo CD to apply the application's source, as its documentation
// describes for kubectl: by setting the operation field. Nothing is pruned.
func (k Kubectl) Sync(ctx context.Context, s kubeconfig.Scope, name string) error {
	args, err := AppArgs(s, name, "get", "--output=json")
	if err != nil {
		return err
	}
	out, err := k.run(ctx, args)
	if err != nil {
		return err
	}
	var app raw
	if err := json.Unmarshal(out, &app); err != nil {
		return fmt.Errorf("unexpected kubectl output: %w", err)
	}
	if app.operating() {
		return ErrOperating
	}
	patch, err := syncPatch(app)
	if err != nil {
		return err
	}
	args, err = AppArgs(s, name, "patch", "--type=merge", "--patch="+patch)
	if err != nil {
		return err
	}
	_, err = k.run(ctx, args)
	return err
}

// syncPatch starts a sync. The resource version makes the API server refuse it
// when the application changed since it was read: another operation may have
// started. Argo CD takes the sync options (CreateNamespace=true, …) from the
// operation only, so the application's own are repeated there, as its UI does.
func syncPatch(app raw) (string, error) {
	sync := map[string]any{"syncStrategy": map[string]any{"hook": map[string]any{}}}
	if options := app.Spec.SyncPolicy.SyncOptions; len(options) > 0 {
		sync["syncOptions"] = options
	}
	b, err := json.Marshal(map[string]any{
		"metadata":  map[string]any{"resourceVersion": app.Metadata.ResourceVersion},
		"operation": map[string]any{"initiatedBy": map[string]any{"username": "flint"}, "sync": sync},
	})
	return string(b), err
}

// URL is the address of the Argo CD in a namespace, from its configuration
// (data.url of the ConfigMap argocd-cm); "" when none is set there.
func (k Kubectl) URL(ctx context.Context, s kubeconfig.Scope) (string, error) {
	args, err := Args(s, "get", "configmap", "argocd-cm", "--ignore-not-found", "--output=jsonpath={.data.url}")
	if err != nil {
		return "", err
	}
	out, err := k.run(ctx, args)
	if err != nil {
		return "", err
	}
	return cleanURL(string(out)), nil
}

func cleanURL(s string) string {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return ""
	}
	return strings.TrimRight((&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String(), "/")
}
