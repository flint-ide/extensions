# Argo CD

The Argo CD applications of a Kubernetes context: what is out of sync, unhealthy or failed and why, with refresh and sync. It reads and patches the `Application` resources through your `kubectl` and kubeconfig, so it needs no `argocd` CLI, no Argo CD login and no API token.

| | |
|---|---|
| Id | `flint.argocd` |
| Version | 0.1.0 |
| Contract | 1, with tab views and terminal tabs (Flint with `window/openTerminal`) |
| Permissions | `terminal`, `agent.ask` |
| Starts | when its panel is shown, a command runs, or an agent uses its tool |

## What it adds

- **Panel "Argo CD"**: a tree of the applications: broken ones first (degraded, a failed sync, or an error condition), then those out of sync or still rolling out, then the rest. An application shows what is notable about it, the revision last compared and when it was last synced; hover for its project, source and destination.
  - **The first row is the context and the namespace** the `Application` objects are in, usually `argocd`. Click it (or run **Argo CD: Choose Context and Namespace…**) to choose them in a tab. By default the panel follows the kubeconfig's current context and shows all namespaces. The choice is remembered, and your kubeconfig is not changed.
  - **Expand an application** for its conditions, the error of the last sync, and the resources that are out of sync, unhealthy or failed to sync, with the reason (at most 200).
  - **Application menu** (right-click):
    - **Sync…** asks first, naming the source and the destination, then sets the `operation` field as Argo CD documents for `kubectl`. It uses the application's own sync options, never prunes, and is refused while another operation runs.
    - **Refresh** and **Hard Refresh** set the annotation `argocd.argoproj.io/refresh`: Argo CD compares the application with its source again; a hard refresh also drops cached manifests.
    - **Open in Argo CD**, when `url` is set in the ConfigMap `argocd-cm` of the Argo CD that manages the application and your account may read it. Otherwise the action isn't there.
    - **Describe** runs `kubectl describe` in a terminal tab.
  - **Ask the Agent**, on a broken application: a row under it, its menu, or the command. Its state, source, errors and troubled resources go into the agent chat's draft, with credentials removed. You read and send it.
  - The panel is read again on its interval while it is visible, after every action, and by its refresh button. A slow cluster doesn't block it: the last list stays until the new one is there.
- **Commands**: **Argo CD: Refresh Applications**, **Argo CD: Choose Context and Namespace…**, **Argo CD: Ask the Agent about the Failed Application** (the first one in the list).
- **Agent tool `argocd_status`** (read-only): the applications that need attention in the context chosen in the panel, or the one asked for. It returns no manifests or secrets.

`kubectl` must be on your login shell's `PATH`. Your account needs `list` on `applications.argoproj.io`, plus `get` and `patch` for refresh and sync. Kubernetes checks these rights, not Argo CD: its own roles (`argocd-rbac-cm`) don't apply to `kubectl`.

## Settings

In **Settings ▸ Argo CD**, stored in `settings.json` under `extensions.flint.argocd`:

| Setting | Default | Meaning |
|---|---|---|
| `refreshSeconds` | `15` | How often the panel re-reads the applications while it is visible (5–600) |

## Privacy

- **What it reads.** The names of your kubeconfig's contexts (`kubectl config view`), the `Application` objects, and `url` of the ConfigMap `argocd-cm`. An `Application` can hold Helm parameters, which may be secrets: `kubectl` prints them to the extension with the object, and it drops them while reading. They are never shown, logged or sent.
- **Agents.** What goes to an agent (the draft and the tool's answer) is redacted first, since an error can quote a manifest. Nothing is sent without you.
- **Network.** Only `kubectl` talks to the network: to your cluster, and through the login programs your kubeconfig names. Open in Argo CD opens your browser.
- **Storage.** The chosen context and namespace, in `scope.json` in the extension's data folder.
- **Permissions.** `terminal` opens the tab for Describe; `agent.ask` fills the chat draft.
- **Environment.** The manifest asks Flint for `KUBECONFIG` and the variables that locate AWS, Google Cloud and Azure logins (`run.env`).
- **Sandbox.** The manifest declares `"sandbox": { "mode": "none" }`: a kubeconfig may name any login program and any certificate file, and those programs read and write their own files (`~/.aws`, `~/.azure`, `~/.config/gcloud`, `~/.kube/cache` and others). A sandbox that let all of that through would confine nothing, and a tighter one would break logins.

## Build and install

Needs Go 1.27 or newer; only the standard library is used.

```bash
go build -o argocd-ext .
```

In Flint, run **Install Extension from Folder…** and pick this folder.

## Files

| File | What it holds |
|---|---|
| `flint-extension.json` | The manifest: panel, tab view, commands, setting, agent tool, permissions |
| `main.go` | Requests and notifications from Flint |
| `view.go` | The panel's tree: applications and what is wrong with them |
| `actions.go` | The menu and commands, the agent's prompt and tool |
| `panel.go` | The context and namespace and their form, refreshing while visible, background actions, toasts and terminal tabs (also in `helm/`) |
| `loader.go` | Reads in the background, so a slow cluster doesn't hold up the panel (also in `helm/`) |
| `rpc.go` | JSON-RPC 2.0 over stdin and stdout |
| `internal/argo` | Applications through `kubectl`: list, refresh, sync, the UI's address |
| `internal/kubeconfig` | Context names through `kubectl`, and the rules for names |
| `internal/redact` | Removes credentials from what goes to an agent |
