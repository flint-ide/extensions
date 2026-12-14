# Swift

Swift in Flint's editor: syntax highlighting, comments, and completion, hover, go to definition, references and diagnostics through sourcekit-lsp. A language is data: this extension has no program of its own.

| | |
|---|---|
| Id | `flint.swift` |
| Version | 0.2.0 |
| Contract | 2; needs a Flint with extension contract 2, not released yet (flint-ide/flint branch `claude/loving-babbage-eahu7y`, commit 5c8a198) |
| Permissions | none |
| Starts | never itself; the language server starts when you open a Swift file in a trusted folder |

## What it adds

- **Swift files** (language `swift`): `.swift`. `Package.swift` is a Swift file by extension, so it needs no `filenames` entry.
- **Highlighting**: keywords and the names after `class`, `struct`, `enum`, `protocol`, `actor`, `typealias` and `func`, attributes (`@main`, `@MainActor`) and `#` directives, standard library types, strings with escapes and `\(…)` interpolation, multi-line `"""` strings, raw `#"…"#` strings, numbers with underscores and hex, binary and octal forms, `$0` closure arguments, nested `/* … */` comments and operators.
- **Toggle Comment** with `//`, and `/*` `*/` for blocks.
- **Language server**: [sourcekit-lsp](https://github.com/swiftlang/sourcekit-lsp) (`sourcekit-lsp`). It comes with Xcode and the Command Line Tools on macOS (`xcode-select --install`). On Debian and Ubuntu there is no apt package: install the Swift toolchain from [swift.org/install/linux](https://www.swift.org/install/linux/), which includes it. For a SwiftPM project it builds the package, so open the folder at the `Package.swift`.

### Not included

- **Test runner and debugger**: `swift test` runs a whole package or a filter, not a source file, and lldb-dap needs a built binary, so there is nothing true to run per file.

## Does Flint already do this?

Yes, in full. Flint highlights Swift with its own mode and runs sourcekit-lsp itself, and its own languages always win over an extension's (see section 12 of Flint's *Write an extension*). This extension therefore changes nothing today; it follows the repository's convention for the other language packs (C and C++, Ruby, Lua, …) and keeps a Swift description that does not depend on Flint's built-in table. Flint skips a language whose id is its own, so the id stays `swift`.

## Settings

None.

## Privacy

The extension reads nothing and sends nothing: it is a description of the language. The language server is your own installed program. Flint starts it only in trusted folders, because sourcekit-lsp builds the package, which runs its `Package.swift`.

## Install

In Flint, open **Settings ▸ Extensions** and click **Install…** next to Swift under **Repository**. There's nothing to build. Or run **Install Extension from Folder…** and pick this folder.

## Files

| File | What it holds |
|---|---|
| `flint-extension.json` | The language: files, comments, the language server and the highlighting grammar |
