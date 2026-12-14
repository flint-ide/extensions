# TOML

TOML in Flint's editor: syntax highlighting, comments, and completion, hover and validation through taplo. A language is data: this extension has no program of its own.

| | |
|---|---|
| Id | `flint.toml` |
| Version | 0.2.0 |
| Contract | 2; needs a Flint with extension contract 2, not released yet (flint-ide/flint branch `claude/loving-babbage-eahu7y`, commit 5c8a198) |
| Permissions | none |
| Starts | never itself; the language server starts when you open a TOML file in a trusted folder |

## What it adds

- **TOML files** (language `toml`): `.toml`. `Cargo.lock` is left out: it is generated, not edited.
- **Highlighting**: keys (bare, quoted and dotted), `[table]` and `[[array.of.tables]]` headers, basic strings with escapes, literal strings, multi-line `"""` and `'''` strings, integers (with underscores, hex, octal and binary), floats, `inf` and `nan`, booleans, date-times, arrays (also across lines), inline tables and `#` comments.
- **Toggle Comment** with `#`.
- **Language server**: [taplo](https://taplo.tamasfe.dev) (`taplo lsp stdio`). `brew install taplo` on macOS. There is no apt package for Debian and Ubuntu: `cargo install taplo-cli --locked --features lsp`, or a release binary from [github.com/tamasfe/taplo/releases](https://github.com/tamasfe/taplo/releases) (the `lsp` feature must be in the build). It gives completion, hover, validation, formatting and schema support.

## Does Flint already do this?

Yes, in full. Flint highlights TOML with CodeMirror's TOML mode and runs taplo itself, and its own languages win over an extension's. This extension changes nothing today; it follows the repository's convention for language packs and the grammar is a fallback description.

## Settings

None.

## Privacy

The extension reads nothing and sends nothing: it is a description of the language. The language server is your own installed program. Flint starts it only in trusted folders, because taplo downloads the schemas that the folder's files name and the SchemaStore catalog. That is the server's own network access; the extension has none.

## Install

In Flint, open **Settings ▸ Extensions** and click **Install…** next to TOML under **Repository**. There's nothing to build. Or run **Install Extension from Folder…** and pick this folder.

## Files

| File | What it holds |
|---|---|
| `flint-extension.json` | The language: files, comments, the language server and the highlighting grammar |
