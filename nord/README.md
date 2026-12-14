# Nord

Nord, an arctic, north-bluish color palette. A color theme is data: this extension has no program and runs no code.

| | |
|---|---|
| Id | `flint.nord` |
| Version | 0.2.0 |
| Contract | 2; needs a Flint with extension contract 2, not released yet (flint-ide/flint branch `claude/loving-babbage-eahu7y`, commit 5c8a198) |
| Permissions | none |
| Starts | never (no program) |

## What it adds

- **Nord** (dark, `flint.nord.dark`): editor and UI colors, syntax, git and diff colors, and the 16 terminal colors.

Pick one in **Settings ▸ Appearance ▸ Color theme**, or with **Use …** on the extension in **Settings ▸ Extensions**. Flint copies the theme into your custom theme, so it stays when you uninstall the extension.

## Source and license

The [Nord](https://www.nordtheme.com) palette by Arctic Ice Studio and Sven Greb, mapped like the official Nord Visual Studio Code theme.

Nord is MIT-licensed (Copyright (c) 2016-present Sven Greb).

## Privacy

It reads nothing, sends nothing over the network and stores nothing: it is a list of colors.

## Install

Nothing to build. In Flint, run **Install Extension from Folder…** and pick this folder.

## Files

| File | What it holds |
|---|---|
| `flint-extension.json` | The themes: CSS variables and terminal colors |
