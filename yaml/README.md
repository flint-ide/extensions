# YAML

YAML in Flint's editor: syntax highlighting, comments, and completion, hover and validation through yaml-language-server. A language is data: this extension has no program of its own.

| | |
|---|---|
| Id | `flint.yaml` |
| Version | 0.2.0 |
| Contract | 2; needs a Flint with extension contract 2, not released yet (flint-ide/flint branch `claude/loving-babbage-eahu7y`, commit 5c8a198) |
| Permissions | none |
| Starts | never itself; the language server starts when you open a YAML file in a trusted folder |

## What it adds

- **YAML files** (language `yaml`): `.yaml`, `.yml`.
- **Highlighting**: mapping keys (plain and quoted), `-` entries, anchors, aliases and tags, `---` and `...` document markers and `%` directives, double-quoted strings with escapes, single-quoted strings with `''`, plain scalars, numbers (including hex, octal, `.inf` and `.nan`), `true`, `false`, `null` and `~`, flow sequences and mappings (`[a, b]`, `{k: v}`) and `#` comments (a `#` inside `url#fragment` is not a comment).
- **Toggle Comment** with `#`.
- **Language server**: [yaml-language-server](https://github.com/redhat-developer/yaml-language-server) (`yaml-language-server --stdio`). `brew install yaml-language-server` on macOS; on Debian and Ubuntu `apt install nodejs npm`, then `npm i -g yaml-language-server`. It gives completion, hover, document symbols, formatting and schema validation.

### Not included

- **Block scalars** (`|`, `>`): the indicator is highlighted, but the indented text that follows is tokenized like ordinary YAML, because a grammar can't know the indentation that ends a block scalar.
- **Multi-line quoted scalars**: a quoted string is highlighted up to the end of its line.
- **YAML 1.1 booleans** (`yes`, `no`, `on`, `off`) are plain scalars: they are booleans only in some tools.

## Does Flint already do this?

Yes, in full. Flint highlights YAML with CodeMirror's YAML language and runs yaml-language-server itself, and its own languages win over an extension's. This extension changes nothing today; it follows the repository's convention for language packs and the grammar is a fallback description.

## Settings

None.

## Privacy

The extension reads nothing and sends nothing: it is a description of the language. The language server is your own installed program. Flint starts it only in trusted folders, because yaml-language-server downloads the JSON schemas that the folder's files name (a `# yaml-language-server: $schema=…` comment) and the SchemaStore catalog. That is the server's own network access; the extension has none.

## Install

In Flint, open **Settings ▸ Extensions** and click **Install…** next to YAML under **Repository**. There's nothing to build. Or run **Install Extension from Folder…** and pick this folder.

## Files

| File | What it holds |
|---|---|
| `flint-extension.json` | The language: files, comments, the language server and the highlighting grammar |
