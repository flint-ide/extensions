# Zig

Zig in Flint's editor: syntax highlighting, comments, and completion, go to definition and diagnostics through zls. A language is data: this extension has no program of its own.

| | |
|---|---|
| Id | `flint.zig` |
| Version | 0.2.0 |
| Contract | 2; needs a Flint with extension contract 2, not released yet (flint-ide/flint branch `claude/loving-babbage-eahu7y`, commit 5c8a198) |
| Permissions | none |
| Starts | never itself; the language server starts when you open a Zig file in a trusted folder |

## What it adds

- **Zig files** (language `zig`): `.zig`, and `.zon` (Zig Object Notation, the build manifest).
- **Highlighting**: keywords, the name after `fn`, built-in functions (`@import`, `@as`), primitive types (`u8`, `i32`, `usize`, `f64`, `c_int`, `anyerror`, `comptime_int`), `true`, `false`, `null` and `undefined`, strings with `\n`, `\xNN` and `\u{…}` escapes, character literals, multi-line `\\` strings, `@"…"` identifiers, numbers with underscores and hex, octal and binary forms, `.field` and enum-literal names, capitalized type names, and `//` comments (doc comments `///` and `//!` too).
- **Toggle Comment** with `//`. Zig has no block comments.
- **Language server**: [zls](https://zigtools.org/zls/) (`zls`). `brew install zls` on macOS. There is no apt package for Debian and Ubuntu: download the zls that matches your Zig version from [zigtools.org/zls/install](https://zigtools.org/zls/install). zls runs the folder's `build.zig` to learn the project, which is why Flint starts it only in trusted folders.

### Not included

- **Test runner**: `zig test` runs one file but needs the module paths of the build graph, and `zig build test` runs the whole build, so **Run Tests in File** has nothing honest to run.

## Does Flint already do this?

The server, yes: Flint runs zls itself, and its own server entry wins over this one. Highlighting, no: Flint's own Zig support is comment toggling only, and its code gives way to an extension's grammar for `.zig` and `.zon`. This is the one pack here that adds visible highlighting today.

## Settings

None.

## Privacy

The extension reads nothing and sends nothing: it is a description of the language. The language server is your own installed program. Flint starts it only in trusted folders, because zls runs the folder's `build.zig`.

## Install

In Flint, open **Settings ▸ Extensions** and click **Install…** next to Zig under **Repository**. There's nothing to build. Or run **Install Extension from Folder…** and pick this folder.

## Files

| File | What it holds |
|---|---|
| `flint-extension.json` | The language: files, comments, the language server and the highlighting grammar |
