# Terraform

Terraform and OpenTofu in Flint: highlighting, completion and diagnostics for `.tf`, `.tofu` and `.tfvars` files, and a panel with the root modules of your folders to initialize, validate, plan and apply them.

| | |
|---|---|
| Id | `flint.terraform` |
| Version | 0.1.0 |
| Contract | 1 |
| Permissions | `workspace.read`, `terminal`, `agent.ask` |
| Sandbox | declared: reads the trusted folders and provider caches, no network, may start other programs and use local sockets |
| Starts | when its panel is shown or one of its commands runs; the language server when you open a file in a trusted folder |

## What it adds

- **Languages**: Terraform (`.tf`), Terraform Variables (`.tfvars`) and OpenTofu (`.tofu`).
  - **Highlighting**: blocks with their labels, arguments, strings with escapes, `${…}` and `%{…}` templates, heredocs, functions, types, `for` and `if` expressions, `var.`, `local.`, `module.` and the other references, numbers, and `#`, `//` and `/* */` comments. A heredoc ends at the first line that is only a name: of capital letters when it was opened with one (`<<EOT`), of any letters otherwise. A grammar as data can't compare it with the opening one.
  - **Toggle Comment** with `#`.
  - **Language server**: [terraform-ls](https://github.com/hashicorp/terraform-ls), else [tofu-ls](https://github.com/opentofu/tofu-ls), for `.tf` and `.tfvars`; tofu-ls for `.tofu`, which terraform-ls doesn't read. Completion, hover, go to definition and diagnostics as you type. `brew install hashicorp/tap/terraform-ls`, or `go install github.com/hashicorp/terraform-ls@latest`.
- **Panel "Terraform"**: the root modules of the trusted folders. A root module is a folder with `.tf` or `.tofu` files that no other folder calls as a module (`source = "../…"`), or one where `init` ran. Hidden folders, `node_modules` and `vendor` are skipped. The panel says which modules are not initialized, and after a validation "valid" or "2 errors, 1 warning", with "changed since" when a file was saved later.
  - **Module menu**: Init, Plan, Apply…, Destroy…, Format and Validate in Terminal run `terraform init`, `plan`, `apply`, `destroy`, `fmt` and `validate` in a terminal tab in the module's folder, so you see the command and can stop it. Apply and Destroy show their plan and **ask you to type `yes`** themselves; the extension never passes `-auto-approve`.
  - **Validate** runs `terraform validate -json` in the background. Expand the module for its errors and warnings; hover for the details, click one to open its place.
  - **Ask the Agent to Fix Problems** (or **to Fix This** on one problem) puts the problems in the agent chat's draft, with credentials and your home folder's path redacted. You send it.
- **Commands**: **Terraform: Refresh Modules**, **Terraform: Validate All Modules** (the initialized ones, one after the other) and **Terraform: Open First Problem**.

Nothing is validated, planned or initialized unless you ask for it. In a folder in Restricted Mode nothing runs and nothing is listed, because Terraform starts the providers a folder names; the language server doesn't start there either.

## Settings

In **Settings ▸ Terraform**, stored in `settings.json` under `extensions.flint.terraform`:

| Setting | Default | Meaning |
|---|---|---|
| `program` | `auto` | `auto` runs OpenTofu in folders with `.tofu` files and Terraform in the others, and the one that is installed when only one is; `terraform` or `tofu` always runs that one |

## Privacy

It reads the names of the files in your trusted folders, and the `.tf` and `.tofu` files for their module calls. `.tfvars` files and state are never read. The extension has no network access and stores nothing.

`validate` starts the providers that `init` installed, to ask them for their schemas. They run in the extension's sandbox: no network, no home folder except the provider and version manager folders below, and nothing they can change but a temporary folder. Your `~/.terraformrc` and its registry tokens aren't read. The terminal tabs are ordinary terminals: what you run there has your permissions and your network.

The sandbox may read `~/.terraform.d/plugins`, `~/.terraform.d/plugin-cache` and `TF_PLUGIN_CACHE_DIR` (provider caches), and `~/.tfenv`, `~/.tenv`, `~/.asdf` and `~/.local/share/mise` (version managers that install Terraform there). Flint lists the ones you don't have as "not granted". The manifest asks for `TF_DATA_DIR` and `TF_PLUGIN_CACHE_DIR` from your environment (`run.env`). If Terraform is a link to a folder that isn't on your `PATH`, the sandbox can't start it for **Validate**, and the panel says so; the terminal commands work.

## Build and install

Needs Go 1.27 or newer; only the standard library is used.

```bash
go build -o terraform-ext .
```

In Flint, run **Install Extension from Folder…** and pick this folder.

## Why one extension

The other languages here are data without a program. The contract allows both in one manifest, and Flint starts the program only for the panel and its commands, never because a `.tf` file is open. So this is one extension: one install and one version for everything about Terraform.

## Files

| File | What it holds |
|---|---|
| `flint-extension.json` | The manifest: languages with their servers and grammars, commands, panel, settings schema, permissions, sandbox |
| `main.go` | Requests and notifications from Flint |
| `modules.go` | Finding the root modules |
| `validate.go` | Running `validate -json` and reading its report |
| `view.go` | The panel's tree |
| `actions.go` | Terminal tabs, validations, opening a problem, the prompt for the agent |
| `rpc.go` | JSON-RPC over stdin and stdout |
| `internal/redact/` | Taking credentials out of the prompt (from Flint) |
