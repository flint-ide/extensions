# Shell

Shell in Flint's editor: syntax highlighting, comments, and completion, hover, go to definition and diagnostics through bash-language-server. A language is data: this extension has no program of its own.

| | |
|---|---|
| Id | `flint.shell` |
| Version | 0.2.0 |
| Contract | 2; needs a Flint with extension contract 2, not released yet (flint-ide/flint branch `claude/loving-babbage-eahu7y`, commit 5c8a198) |
| Permissions | none |
| Starts | never itself; the language server starts when you open a shell script in a trusted folder |

## What it adds

- **Shell files** (language `shell`, sent to the server as LSP language id `shellscript`): `.sh`, `.bash`, and the file names `.bashrc`, `.bash_profile` and `.profile`. `.zsh` is left out on purpose: bash-language-server parses Bash and POSIX sh, not zsh syntax, and would report errors on valid zsh.
- **Highlighting**: keywords (`if`, `then`, `fi`, `case`, `for`, `done`, `[[`), the Bash builtins, function names (`name()` and `function name`), assignments, `$VAR`, `${…}` and `$(` expansions, single-quoted, double-quoted and `$'…'` strings with escapes, here-documents with an upper-case delimiter (`<<EOF`, `<<-'END'`), option flags (`-f`, `--help`), numbers, redirections and operators, and `#` comments (a `#` inside a word is not a comment).
- **Toggle Comment** with `#`.
- **Language server**: [bash-language-server](https://github.com/bash-lsp/bash-language-server), started as `bash-language-server start`. `brew install bash-language-server` on macOS; on Debian and Ubuntu `apt install nodejs npm`, then `npm i -g bash-language-server`. **shellcheck**: when it is installed, the server runs it and reports its findings as diagnostics, so install it too (`brew install shellcheck`, `apt install shellcheck`). Without shellcheck you still get completion, hover, symbols and go to definition.

### Not included

- **Test runner and debugger**: shell scripts have no common per-file test runner (bats, shunit2 and others are per project), and bashdb is not a DAP adapter.
- **Highlighting inside here-documents** that use a lower-case delimiter, and of text after `<<EOF` on the same line (it is shown as part of the here-document).

## Does Flint already do this?

Mostly. Flint highlights `.sh`, `.bash`, `.zsh`, `.bashrc`, `.bash_profile` and `.bash_aliases` with its own shell mode and runs bash-language-server for `.sh`, `.bash`, `.bashrc`, `.bash_profile` and `.bash_aliases` (its language `bash`, which wins over this extension's). What it does not cover is **`.profile`**: this extension adds the server and the grammar for it. The language is named `shell` rather than `bash` or `shellscript` because Flint skips a language whose id is its own; the LSP id still goes out as `shellscript`.

## Settings

None.

## Privacy

The extension reads nothing and sends nothing: it is a description of the language. The language server is your own installed program. A language server that comes from an extension starts only in trusted folders (Flint's own Bash support also runs without that prompt, but this extension's server does not). bash-language-server may run your own `shellcheck` on the files you open. The server doesn't use the network.

## Install

In Flint, open **Settings ▸ Extensions** and click **Install…** next to Shell under **Repository**. There's nothing to build. Or run **Install Extension from Folder…** and pick this folder.

## Files

| File | What it holds |
|---|---|
| `flint-extension.json` | The language: files, comments, the language server and the highlighting grammar |
