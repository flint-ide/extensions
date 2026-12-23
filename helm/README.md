# Helm

The Helm releases of a Kubernetes context: what is deployed in one namespace or all of them, what failed and why, and rolling back or uninstalling. It runs your `helm` (3 or 4) with your kubeconfig, so every login that works in your terminal works here.

| | |
|---|---|
| Id | `flint.helm` |
| Version | 0.1.0 |
| Contract | 1, with tab views and terminal tabs (Flint with `window/openTerminal`) |
| Permissions | `terminal`, `agent.ask` |
| Starts | when its panel is shown, a command runs, or an agent uses its tool |

## What it adds

- **Panel "Helm"**: a tree of the releases, those that failed or are stuck in a pending operation first. A release shows its status (unless it is simply deployed), its namespace (when all are shown), chart and version, revision and last update.
  - **The first row is the context and the namespace.** Click it (or run **Helm: Choose Context and Namespace…**) to choose them in a tab. By default the panel follows the kubeconfig's current context and shows all namespaces. The choice is remembered, and your kubeconfig is not changed.
  - **Expand a release** for its last 20 revisions, each with its status, chart and Helm's description, which says why a failed one failed.
  - **Release menu** (right-click): Show Values, Show Manifest and Show Notes (`helm get …` in a terminal tab), Roll Back… (to the last revision that was in use before the latest), Uninstall…. An earlier revision's menu has Roll Back to This Revision…. Both ask first and name the release, namespace and context.
  - **Ask the Agent**, on a failed or stuck release: a row under it, its menu, or the command. The release, its status and the descriptions of its history go into the agent chat's draft, with credentials removed. You read and send it.
  - The panel is read again on its interval while it is visible, after every action, and by its refresh button. A slow cluster doesn't block it: the last list stays until the new one is there.
- **Commands**: **Helm: Refresh Releases**, **Helm: Choose Context and Namespace…**, **Helm: Ask the Agent about the Failed Release** (the first one in the list).
- **Agent tool `helm_status`** (read-only): the releases of the context chosen in the panel, with the history of those that failed (at most 5) or of the one asked for. It returns no values, manifests or secrets.

`helm` must be on your login shell's `PATH`. `kubectl` is optional: it lists the contexts for the menu and pins the current one, so without it you type the context's name.

Helm keeps its releases in Secrets of the release's namespace. An account that may not list Secrets sees no releases, and the panel says so.

## Settings

In **Settings ▸ Helm**, stored in `settings.json` under `extensions.flint.helm`:

| Setting | Default | Meaning |
|---|---|---|
| `refreshSeconds` | `30` | How often the panel re-reads the releases while it is visible (5–600) |

## Privacy

- **What it reads.** The names of your kubeconfig's contexts (`kubectl config view`), and what `helm list` and `helm history` print: names, statuses, charts, versions, times and descriptions. Values and manifests, which may hold secrets, are only shown in terminal tabs: `helm` prints them there and the extension never sees them.
- **Agents.** What goes to an agent (the draft and the tool's answer) is redacted first, since the description of a failed upgrade can quote a value. Nothing is sent without you.
- **Network.** Only `helm` and `kubectl` talk to the network: to your cluster, and through the login programs your kubeconfig names.
- **Storage.** The chosen context and namespace, in `scope.json` in the extension's data folder.
- **Permissions.** `terminal` opens the tabs for values, manifest and notes; `agent.ask` fills the chat draft.
- **Environment.** The manifest asks Flint for `KUBECONFIG`, `HELM_DRIVER` and the variables that locate AWS, Google Cloud and Azure logins (`run.env`). Helm's SQL storage needs a connection string with a password in the environment (`HELM_DRIVER_SQL_CONNECTION_STRING`); it is not asked for, so that storage doesn't work.
- **Sandbox.** The manifest declares `"sandbox": { "mode": "none" }`: a kubeconfig may name any login program and any certificate file, and those programs read and write their own files (`~/.aws`, `~/.azure`, `~/.config/gcloud`, `~/.kube/cache` and others). A sandbox that let all of that through would confine nothing, and a tighter one would break logins.

## Build and install

Needs Go 1.27 or newer; only the standard library is used.

```bash
go build -o helm-ext .
```

In Flint, run **Install Extension from Folder…** and pick this folder.

## Files

| File | What it holds |
|---|---|
| `flint-extension.json` | The manifest: panel, tab view, commands, setting, agent tool, permissions |
| `main.go` | Requests and notifications from Flint |
| `view.go` | The panel's tree: releases and their history |
| `actions.go` | The menus and commands, the agent's prompt and tool |
| `panel.go` | The context and namespace and their form, refreshing while visible, background actions, toasts and terminal tabs (also in `argocd/`) |
| `loader.go` | Reads in the background, so a slow cluster doesn't hold up the panel (also in `argocd/`) |
| `rpc.go` | JSON-RPC 2.0 over stdin and stdout |
| `internal/helmcli` | The helm CLI: list, history, rollback, uninstall |
| `internal/kubeconfig` | Context names through `kubectl`, and the rules for names |
| `internal/redact` | Removes credentials from what goes to an agent |
