// Command kubernetes-ext is Flint's Kubernetes extension: a panel showing
// any context of the kubeconfig without switching the global one — apps with
// their health and problems, workloads, pods, services and jobs, with actions
// (rollout restart and undo, scale, delete pod, logs, a shell, use-context, a
// diagnosis for an agent) — and the agent tool kubernetes_status. kubectl
// does the work. The panel is a declarative tree that Flint draws from the
// answer to view/resolve (view.go), with a toolbar and banners; its controls
// and menus come back as view/action (actions.go). The process opens terminal
// tabs (window/openTerminal), asks before destructive actions
// (window/showMessageRequest) and asks the agent (agent/ask).
//
// Build it next to its manifest and install the folder from Flint
// (Install Extension from Folder…):
//
//	go build -o kubernetes-ext .
package main

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"sync"
	"time"

	"github.com/flint-ide/extensions/kubernetes/internal/awsprof"
	"github.com/flint-ide/extensions/kubernetes/internal/kube"
)

const (
	panelID   = "flint.kubernetes.panel"
	refreshID = "flint.kubernetes.refresh"
	toolName  = "status"
)

// Refresh interval bounds, as Flint's refresh.kubernetesSeconds.
const (
	defaultRefreshSeconds = 5
	minRefreshSeconds     = 2
	maxRefreshSeconds     = 600
)

// cluster is what the extension asks of kubectl (implemented by
// *kube.Kubectl; tests use a fake).
type cluster interface {
	Contexts(ctx context.Context) ([]kube.Context, error)
	Namespaces(ctx context.Context, kubeContext string) ([]string, error)
	Overview(ctx context.Context, kubeContext, namespace string) (kube.Overview, error)
	RolloutRestart(ctx context.Context, kubeContext, namespace, kind, name string) error
	RolloutUndo(ctx context.Context, kubeContext, namespace, kind, name string) error
	Scale(ctx context.Context, kubeContext, namespace, kind, name string, replicas int) error
	DeletePod(ctx context.Context, kubeContext, namespace, name string) error
	UseContext(ctx context.Context, name string) error
	Diagnose(ctx context.Context, kubeContext, namespace, appKey string) (string, error)
}

// peer is Flint, seen from the extension (implemented by *conn).
type peer interface {
	call(method string, params, result any) error
	notify(method string, params any)
}

// refresher renews AWS credentials without a terminal (*awsprof.Refresher).
type refresher interface {
	Refresh(ctx context.Context, p awsprof.Profile) (string, error)
}

type settings struct {
	RefreshSeconds int `json:"refreshSeconds"`
}

// refreshSeconds is the setting within its bounds.
func (s settings) refreshSeconds() int {
	if s.RefreshSeconds < minRefreshSeconds || s.RefreshSeconds > maxRefreshSeconds {
		return defaultRefreshSeconds
	}
	return s.RefreshSeconds
}

type ext struct {
	c        peer
	kubectl  func() (cluster, error)
	profiles func() ([]awsprof.Profile, error)
	aws      refresher
	data     string // FLINT_EXTENSION_DATA

	mu       sync.Mutex
	settings settings

	refreshing sync.Map // AWS profiles with a refresh running

	panel panelState     // guarded by mu (panel.go)
	wg    sync.WaitGroup // background reads and actions
}

func newExt(c peer, data string) *ext {
	return &ext{
		c: c,
		kubectl: func() (cluster, error) {
			k, err := kube.New() // looked up on each use: kubectl may be installed meanwhile
			if err != nil {
				return nil, err
			}
			return k, nil
		},
		profiles: func() ([]awsprof.Profile, error) {
			files, err := awsprof.DefaultFiles()
			if err != nil {
				return nil, err
			}
			return awsprof.Load(files, time.Now())
		},
		aws:      awsprof.NewRefresher(),
		data:     data,
		settings: settings{RefreshSeconds: defaultRefreshSeconds},
	}
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("kubernetes: ") // stderr: Flint's log of the extension
	data, err := dataDir()
	if err != nil {
		log.Fatal(err)
	}
	c := newConn(os.Stdout)
	e := newExt(c, data)
	if err := c.serve(os.Stdin, e.handle, e.notified); err != nil {
		log.Fatal(err)
	}
}

// handle answers Flint's requests.
func (e *ext) handle(method string, params json.RawMessage) (any, error) {
	switch method {
	case "initialize":
		var p struct {
			Settings settings `json:"settings"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		e.mu.Lock()
		e.settings = p.Settings
		e.mu.Unlock()
		return map[string]any{"contract": 2, "capabilities": map[string]any{}}, nil
	case "shutdown":
		e.stopTimer()
		return nil, nil
	case "command/execute":
		var p struct{ ID string }
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		if p.ID != refreshID {
			return nil, &rpcError{Code: -32602, Message: "unknown command " + p.ID}
		}
		e.refreshAll()
		return nil, nil
	case "view/resolve":
		var p struct {
			View   string `json:"view"`
			Parent string `json:"parent"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		if p.View != panelID {
			return nil, &rpcError{Code: -32602, Message: "unknown view " + p.View}
		}
		if p.Parent != "" {
			// Every node's children are inline: Flint never asks; nothing to add.
			return map[string]any{"kind": "tree", "items": []any{}}, nil
		}
		return e.resolve()
	case "view/action":
		var p struct {
			View   string  `json:"view"`
			Item   string  `json:"item"`
			Action string  `json:"action"`
			Value  *string `json:"value"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		if p.View != panelID {
			return nil, &rpcError{Code: -32602, Message: "unknown view " + p.View}
		}
		return nil, e.viewAction(p.Item, p.Action, p.Value)
	case "agentTool/call":
		var p struct {
			Name      string `json:"name"`
			Arguments struct {
				Namespace string `json:"namespace"`
			} `json:"arguments"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		if p.Name != toolName {
			return nil, &rpcError{Code: -32601, Message: "unknown tool " + p.Name}
		}
		k, err := e.kubectl()
		if err != nil {
			return nil, err
		}
		text, err := kubeStatus(context.Background(), k, p.Arguments.Namespace)
		if err != nil {
			return nil, err
		}
		return map[string]string{"text": text}, nil
	}
	return nil, &rpcError{Code: -32601, Message: "method not found: " + method}
}

// notified handles Flint's notifications: a new refresh interval restarts
// the timer; the panel's visibility starts or stops it.
func (e *ext) notified(method string, params json.RawMessage) {
	switch method {
	case "settings/changed":
		var p struct{ Settings settings }
		if json.Unmarshal(params, &p) == nil {
			e.mu.Lock()
			e.settings = p.Settings
			e.mu.Unlock()
			e.restartTimer()
		}
	case "view/visible":
		var p struct {
			View    string `json:"view"`
			Visible bool   `json:"visible"`
		}
		if json.Unmarshal(params, &p) == nil && p.View == panelID {
			e.setVisible(p.Visible)
		}
	}
}

// maxAnswer keeps an answer under Flint's 4 MiB per message, with room for
// the envelope (view.go: boundedView).
const maxAnswer = 4<<20 - 64<<10
