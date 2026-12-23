// Command argocd-ext is Flint's Argo CD extension: a panel with the
// Applications of a context, what is out of sync, unhealthy or failed, and
// refresh and sync, through kubectl and the Application resource
// (internal/argo). It talks to Flint over stdin and stdout.
//
// Build it next to its manifest and install the folder from Flint
// (Install Extension from Folder…):
//
//	go build -o argocd-ext .
package main

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"sync"

	"github.com/flint-ide/extensions/argocd/internal/argo"
	"github.com/flint-ide/extensions/argocd/internal/kubeconfig"
)

// Ids from flint-extension.json.
const (
	panelID    = "flint.argocd.apps"
	scopeID    = "flint.argocd.scope"
	cmdRefresh = "flint.argocd.refresh"
	cmdScope   = "flint.argocd.chooseScope"
	cmdAsk     = "flint.argocd.askAgent"
)

const (
	panelTitle     = "Argo CD"
	defaultRefresh = 15 // seconds; the setting's default
)

// cluster is what the extension needs of Argo CD (argo.Kubectl, or a fake in
// tests).
type cluster interface {
	List(ctx context.Context, s kubeconfig.Scope) ([]argo.App, error)
	Refresh(ctx context.Context, s kubeconfig.Scope, name string, hard bool) error
	Sync(ctx context.Context, s kubeconfig.Scope, name string) error
	URL(ctx context.Context, s kubeconfig.Scope) (string, error)
}

type ext struct {
	*panel
	argo  cluster
	lists *loader[listing]

	urlMu sync.Mutex
	urls  map[kubeconfig.Scope]string // where an Argo CD is → its address
}

func newExt(fl flint, c cluster, dir string) *ext {
	p := newPanel(fl, dir)
	return &ext{panel: p, argo: c, lists: newLoader[listing](p.ctx, patience, p.refreshView), urls: map[kubeconfig.Scope]string{}}
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("argocd: ") // stderr is Flint's log of the extension
	c := newConn(os.Stdout)
	e := newExt(c, argo.Kubectl{}, os.Getenv("FLINT_EXTENSION_DATA"))
	if err := c.serve(os.Stdin, e.handle, e.notified); err != nil {
		log.Fatal(err)
	}
	e.stop()
}

type settings struct {
	RefreshSeconds int `json:"refreshSeconds"`
}

// handle answers Flint's requests.
func (e *ext) handle(method string, params json.RawMessage) (any, error) {
	var p struct {
		Settings     settings // initialize
		View, Parent string   // view/*, form/submit
		Item, Action string   // view/action
		Values       json.RawMessage
		ID, Name     string // command/execute, agentTool/call
		Args         []json.RawMessage
		Arguments    json.RawMessage
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &rpcError{Code: -32602, Message: err.Error()}
		}
	}
	switch method {
	case "initialize":
		e.setRefresh(p.Settings.RefreshSeconds)
		return map[string]any{"contract": 1, "capabilities": map[string]any{}}, nil
	case "shutdown":
		e.stop()
		return nil, nil
	case "view/resolve":
		switch p.View {
		case panelID:
			return e.view(p.Parent), nil
		case scopeID:
			return e.scopeForm(), nil
		}
		return nil, &rpcError{Code: -32602, Message: "unknown view " + p.View}
	case "view/action":
		if p.View != panelID {
			return nil, &rpcError{Code: -32602, Message: "unknown view " + p.View}
		}
		return nil, e.action(p.Item, p.Action)
	case "form/submit":
		if p.View != scopeID {
			return nil, &rpcError{Code: -32602, Message: "unknown view " + p.View}
		}
		return e.chooseScope(p.Values)
	case "command/execute":
		return nil, e.command(p.ID, p.Args)
	case "agentTool/call":
		if p.Name != "status" {
			return nil, &rpcError{Code: -32602, Message: "unknown tool " + p.Name}
		}
		return e.status(p.Arguments)
	}
	return nil, &rpcError{Code: -32601, Message: "method not found: " + method}
}

// notified handles Flint's notifications.
func (e *ext) notified(method string, params json.RawMessage) {
	var p struct {
		Settings settings
		View     string
		Visible  bool
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	switch {
	case method == "settings/changed":
		e.setRefresh(p.Settings.RefreshSeconds)
	case method == "view/visible" && p.View == panelID:
		e.setPolling(p.Visible)
	}
}
