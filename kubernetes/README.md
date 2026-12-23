# Kubernetes

Shows Kubernetes clusters through `kubectl`: any context of your kubeconfig, without switching the global one. You see apps with their health and problems, plus workloads, pods, services, jobs, ConfigMaps and Secrets, and you can act on them. Logs and shells open in terminal tabs, YAML in a tab of its own. It replaces the Kubernetes panel that used to be built into Flint and works the same way. Its UI is its own page (a webview), built with Flint's UI kit (`@flint-ide/ui`).

| | |
|---|---|
| Id | `flint.kubernetes` |
| Version | 0.3.0 |
| Contract | 1, with webviews, tab views and terminal tabs (Flint with window/openTerminal) |
| Permissions | `terminal`, `agent.ask` |
| Starts | when its panel or a YAML tab is shown, its command runs, or an agent calls its tool |

## What it adds

- **Panel "Kubernetes"** (webview, `ui/panel.html`):
  - **Context and namespace pickers.** The global current context is left alone. The panel remembers the context you picked, the namespace you picked for each context, and the view. **★** makes the shown context the kubeconfig's current one, for every terminal and tool. The terminal button opens a shell whose `kubectl` works in the shown context and namespace (see Privacy).
  - **All namespaces**, first in the namespace picker (type `*` where namespaces can't be listed): both views show the whole cluster and each row says its namespace. Actions, logs, shells and diagnoses use the row's own namespace, and apps of the same name in two namespaces stay two apps. An account that may read only single namespaces is told so and offered its own.
  - **Apps view.** Apps come from Flux Kustomizations, Argo CD, Helm releases, `app.kubernetes.io` labels, or single workloads, worst first. Each app shows its problems, ingresses, services, workloads with their rollout and pods. **✦ AI** gathers an unhealthy app's state and its failing pods' recent logs, with secrets redacted, into the agent chat's draft for you to review and send.
  - **Resources view.** Workloads, pods, services, jobs, ConfigMaps and Secrets, with a filter. A ConfigMap or Secret lists the **names** of its keys. Secret values are never read (see Privacy). Helm's release records (Secrets of type `helm.sh/release.v1`) are left out.
  - **CPU and memory.** Where the cluster has a metrics-server, each pod shows what it uses now (`kubectl top pods`); hover for its requests and limits. Usage turns to the warning color from 90% of the memory limit.
  - **Row actions.** Right-click a row, or use its **⋯** button (shown on hover), for its menu:
    - Workloads: logs, describe, rollout status and history, rollout restart, undo rollout, scale.
    - Pods: logs, shell (one per container), describe, port forward, delete.
    - Services: port forward, describe.
    - Every row: **View YAML**, read-only in a tab, without `managedFields` and the `last-applied-configuration` copy, at most 1 MiB. A Secret's values and annotations show as `(hidden)`. Double-click a ConfigMap or Secret for the same.
    - Flux Kustomizations: `flux reconcile --with-source`.
    - Restart, undo, delete and scale to 0 ask you first.
  - **Limited access.** A kind you may not list (say, cron jobs) is named under the pickers; the rest is shown. A namespace where nothing runs offers the others.
  - **EKS logins.** For a context whose user runs `aws eks get-token` with a profile, the panel shows that profile's credential status. When the credentials have expired, **Refresh** renews them without a terminal, or **Log In** runs the profile's login command (`aws sso login --profile …`, `saml2aws login …`) in a terminal tab. Flint's AWS panel offers the same. The same choice appears under an authentication error.
  - The panel re-reads the shown namespace on its interval, but only while it is visible. All namespaces together are re-read at most every 15 seconds; ConfigMaps and Secrets (only in the Resources view) and usage every 30 seconds, and usage every 5 minutes where there is no metrics-server.
  - A list draws its first 300 rows and says how many more there are; the filter reaches them.
- **Command Kubernetes: Refresh**: reads the kubeconfig and the namespace again.
- **Agent tool `kubernetes_status`**: lists what is unhealthy in a namespace of the kubeconfig's current context: apps with problems, workloads not rolled out, failing pods and why, failed jobs, and recent warning events. It only reads: no secrets, no logs. Turn it off in **Settings ▸ Extensions**.

## Settings

In **Settings ▸ Kubernetes**, stored in `settings.json` under `extensions.flint.kubernetes`:

| Setting | Default | Meaning |
|---|---|---|
| `refreshSeconds` | `5` | How often the panel re-reads the shown namespace while visible (2–600). All namespaces together: at most every 15 seconds |

## Privacy

- **What it reads.** Everything goes through `kubectl` on your `PATH`, with your kubeconfig and its auth plugins. Logs are read only when you open them in a terminal, or for **✦ AI**. For EKS contexts it also reads `~/.aws/config`, `~/.aws/credentials`, the SSO token cache's expiry times and `~/.saml2aws` (the files `AWS_CONFIG_FILE`, `AWS_SHARED_CREDENTIALS_FILE` and `SAML2AWS_CONFIGFILE` name, when set). From these it learns each profile's kind, expiry and login command. AWS credentials never leave the process.
- **Kubernetes Secrets.** For the list and the YAML tab, `kubectl` prints only what a fixed output template names: name, type, labels and the names of keys. The values never reach the extension's process, so they can't be shown, logged or sent to an agent. **Describe** shows the sizes of the values, as `kubectl describe` does.
- **Environment.** The manifest asks Flint for `KUBECONFIG`, the AWS variables (`AWS_CONFIG_FILE`, `AWS_SHARED_CREDENTIALS_FILE`, `AWS_PROFILE`, `AWS_REGION`, `AWS_DEFAULT_REGION`, `AWS_CA_BUNDLE`, `SAML2AWS_CONFIGFILE`) and those of the GKE and AKS auth plugins (`GOOGLE_APPLICATION_CREDENTIALS`, `CLOUDSDK_CONFIG`, `AZURE_CONFIG_DIR`) from your environment (`run.env`), so `kubectl` and its auth plugins see the same configuration as in your shell.
- **Network.** The extension talks only to your clusters, through `kubectl`. **Refresh** of AWS credentials runs `aws sso login`, `saml2aws` or `aws sts get-caller-identity` for that profile.
- **`terminal`.** Opens terminal tabs. The panel's commands run there (`kubectl … logs/exec/describe/port-forward/rollout`, `flux reconcile`, the AWS login), with `--context` and `--namespace` always given. The context shell gets `KUBECONFIG`, and the AWS login gets `AWS_PROFILE` and `AWS_REGION`.
- **`agent.ask`.** **✦ AI** puts the diagnosis prompt into the agent chat's draft. It is never sent without you. The gathered state is redacted (tokens, keys, passwords, the home folder) and cut to fit.
- **Storage.** Everything is stored in the extension's data folder (`FLINT_EXTENSION_DATA`): the panel's choices (`state.json`) and, for context shells, small kubeconfig files (`kube/*.yaml`, mode 0600). Those files set only `current-context` and the namespace; no credentials are copied. Nothing else is stored, and there is no telemetry.

## Build and install

Needs Go 1.27 or newer; only the standard library is used. `kubectl` must be installed. `flux` is used only to reconcile, and the AWS CLI or `saml2aws` only for EKS logins.

```bash
go build -o kubernetes-ext .
```

In Flint, run **Install Extension from Folder…** and pick this folder.

### The pages

`ui/panel.html` (the panel) and `ui/yaml.html` (a YAML tab) are generated from the TypeScript/React source in `webview/` and committed, because the release packs the folder as it is (without `webview/`). After changing the source, rebuild both from a Flint checkout (`git clone https://github.com/flint-ide/flint ../flint`); once per checkout, install its frontend dependencies with `npm ci --ignore-scripts` in `frontend/`:

```bash
cd ../flint && for page in panel yaml; do
  go run ./cmd/flint-webview -check -title Kubernetes -o "$OLDPWD/ui/$page.html" "$OLDPWD/webview/$page.tsx"
done
```

`flint-webview` type checks the source (`-check`, needs Node.js) and bundles the page, React and the kit's components and styles into one self-contained file. `node --test webview/*.test.mjs` runs the tests of the pages' helpers (Node.js 22.18 or newer). CI rebuilds it from the source on every run to check that it still builds against Flint's kit.

## Files

| File | What it holds |
|---|---|
| `flint-extension.json` | The manifest: the webview panel and tab view, the command, the setting, the agent tool, permissions |
| `main.go` | Requests and notifications from Flint, the agent tool call |
| `requests.go` | The pages' requests (`webview/request`): cluster reads, actions, terminal and YAML tabs, the diagnosis |
| `commands.go` | The kubectl and flux command lines, value checks, the diagnosis prompt |
| `kubeconfig.go` | The context shell's override kubeconfig |
| `aws.go` | EKS logins: the profile's status, its login terminal, refreshes |
| `overview.go` | Keeping an overview under Flint's message limit |
| `state.go` | What the panel remembers |
| `status.go` | The agent tool's summary |
| `rpc.go` | JSON-RPC over stdin and stdout |
| `webview/` | The panel's source (TypeScript/React on `@flint-ide/ui`): `panel.tsx` is the entry, `store.ts` the state and requests, `Pickers.tsx`, `AppsView.tsx`, `ResourcesView.tsx`, `QuietNamespace.tsx`, `Tree.tsx`, `Confirm.tsx` and `Notices.tsx` the parts; `yaml.tsx` is the YAML tab. Not shipped |
| `ui/panel.html`, `ui/yaml.html` | The pages, self-contained, generated from `webview/` with Flint's `go run ./cmd/flint-webview` (see Build and install); do not edit |
| `internal/kube` | kubectl: contexts, namespaces, overview, apps and health, ConfigMaps and Secrets, usage, YAML, actions, diagnosis |
| `internal/redact` | Redaction of what the diagnosis sends |
| `internal/awsprof` | AWS profiles of `~/.aws`, their login command and refresh |
| `*_test.go` | The requests, terminal argv, prompts, agent tool and JSON-RPC, with a fake kubectl |
