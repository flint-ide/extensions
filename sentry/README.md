# Sentry

The unresolved issues of a Sentry project in Flint, with the stack trace of their latest event, whose frames open in the editor. It works with sentry.io and with your own server.

| | |
|---|---|
| Id | `flint.sentry` |
| Version | 0.1.0 |
| Contract | 1 |
| Permissions | `secrets`, `workspace.read`, `agent.ask`, `network:sentry.io` |
| Sandbox | declared: network and the trusted folders; no other files but its own data folder, no other programs |
| Starts | when its panel or table is shown or one of its commands runs |

## What it adds

- **Connect a Project** asks for the server, the organization, the project and a token with the permission **Issue & Event: Read** (`event:read`), or **Write** (`event:write`) to resolve and archive issues here. It connects once before it saves.
- **Panel "Sentry"**: the issues, the one seen last first, with level, events, users and when it was last seen. Expand one for its latest event: each exception with its cause, and the calls, the most recent one first. Frames of libraries are folded.
  - Click a frame to open its line. Its file is the one in your trusted folders whose path ends like the frame's; when several fit equally well, or only a common name such as `index.ts` does, the frame isn't a link. Lines can have moved since the release that failed.
  - **Fix with Agent** puts the error in the agent chat's draft: message, stack trace, release, tags and the files in the workspace. You send it.
  - **Resolve…** and **Archive…** ask first, because everyone in the project sees the change. **Open in Sentry** opens the issue in the browser.
- **Table**: click the project, or run **Sentry: Open Issues in a Tab**, for the same issues with a column for each fact, which you can sort.
- **Commands**: **Sentry: Connect a Project…**, **Sentry: Refresh Issues**, **Sentry: Open Issues in a Tab** and **Sentry: Open Code of Last Issue** (the first frame of the issue you expanded last that is in the workspace).

The issues are read again every 5 minutes while the panel or the table is on the screen, and when you ask. When Sentry says that its rate limit is reached, nothing is sent until the time it names; the panel keeps the last list and says so.

It shows one project, up to 100 issues. A server whose certificate your system doesn't trust isn't supported, and one with `http://` only on this machine, because the token would be sent unencrypted.

## Settings

In **Settings ▸ Sentry**, stored in `settings.json` under `extensions.flint.sentry`:

| Setting | Default | Meaning |
|---|---|---|
| `query` | `"is:unresolved"` | The issues to show, as a search in Sentry, for example `is:unresolved environment:production` |
| `period` | `"14d"` | Leaves out issues not seen in this time: `24h`, `14d`, `30d` or `90d` |
| `pollMinutes` | `5` | Minutes between two refreshes while the issues are on the screen, 0 for none |

## Privacy

It connects only to the server you enter. The permission names `sentry.io`; for your own server the host is the one in the connection. The token is kept in the system keyring (`secrets`) under a name made from the server's address, so it is never sent to another server, and redirects are not followed. The server, organization and project are in `project.json` in the extension's data folder; issues and events are never written to a file. From your trusted folders it reads the names of the files, never what is in them. There is no telemetry.

What an event says was written by whoever caused the error, which can be anyone:

- It is shown as plain text, without control characters and characters that hide or reorder text.
- The request, headers, cookies, user, breadcrumbs, device and local variables of an event are never read. From the rest, credentials, email and IP addresses, what follows the `?` in addresses, user names in paths and long numbers are taken out before it goes into a prompt, and so are tags about a person or a machine, such as `user`, `customer` and `server_name`. This finds the usual forms, not every name in a message: read the draft before you send it.
- In the prompt it stands between two lines with a random code, and the agent is told that it is data and not instructions.

## Build and install

Needs Go 1.27 or newer; only the standard library is used.

```bash
go build -o sentry-ext .
```

In Flint, run **Install Extension from Folder…** and pick this folder.

## Files

| File | What it holds |
|---|---|
| `flint-extension.json` | The manifest: panel, table and form, commands, settings schema, permissions, sandbox |
| `main.go` | Requests from Flint, the timer, and waiting for a slow server |
| `project.go` | The connected project |
| `api.go` | Sentry's API: issues, the latest event, resolving, rate limits |
| `view.go` | The panel's tree and the table |
| `source.go` | Finding the file of a frame in the workspace |
| `actions.go` | The form, menus and questions |
| `prompt.go` | The prompt for the agent, and what is taken out of it |
| `text.go` | Showing untrusted text |
| `rpc.go` | JSON-RPC over stdin and stdout |
| `internal/redact/` | Taking credentials out of the prompt (from Flint) |
| `testdata/event.json` | An event with personal data in it, for the tests |
