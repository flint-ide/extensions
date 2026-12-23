// Command helm-ext is Flint's Helm extension: a panel with the releases of a
// context and a namespace (or all of them), their history, and rollback and
// uninstall, through the helm CLI (internal/helmcli). It talks to Flint over
// stdin and stdout.
//
// Build it next to its manifest and install the folder from Flint
// (Install Extension from Folder…):
//
//	go build -o helm-ext .
package main

import (
	"context"
	"encoding/json"
	"log"
	"os"

	"github.com/flint-ide/extensions/helm/internal/helmcli"
	"github.com/flint-ide/extensions/helm/internal/kubeconfig"
)

// Ids from flint-extension.json.
const (
	panelID    = "flint.helm.releases"
	scopeID    = "flint.helm.scope"
	cmdRefresh = "flint.helm.refresh"
	cmdScope   = "flint.helm.chooseScope"
	cmdAsk     = "flint.helm.askAgent"
)

const (
	panelTitle     = "Helm"
	defaultRefresh = 30 // seconds; the setting's default
)

// helm is what the extension needs of the CLI (helmcli.CLI, or a fake in tests).
type helm interface {
	List(ctx context.Context, s kubeconfig.Scope) ([]helmcli.Release, error)
	History(ctx context.Context, s kubeconfig.Scope, name string) ([]helmcli.Revision, error)
	Rollback(ctx context.Context, s kubeconfig.Scope, name string, revision int) error
	Uninstall(ctx context.Context, s kubeconfig.Scope, name string) error
}

type ext struct {
	*panel
	helm      helm
	lists     *loader[listing]
	histories *loader[[]helmcli.Revision]
}

func newExt(fl flint, h helm, dir string) *ext {
	p := newPanel(fl, dir)
	return &ext{panel: p, helm: h,
		lists:     newLoader[listing](p.ctx, patience, p.refreshView),
		histories: newLoader[[]helmcli.Revision](p.ctx, patience, p.refreshView),
	}
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("helm: ") // stderr is Flint's log of the extension
	c := newConn(os.Stdout)
	e := newExt(c, helmcli.CLI{}, os.Getenv("FLINT_EXTENSION_DATA"))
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
