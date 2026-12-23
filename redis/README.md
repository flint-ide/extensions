# Redis

The keys of your Redis servers in Flint, grouped by prefix with their type, size and expiry, and their values in tabs. It works with everything that speaks the Redis protocol, such as Valkey.

| | |
|---|---|
| Id | `flint.redis` |
| Version | 0.1.0 |
| Contract | 1 |
| Permissions | `secrets` |
| Sandbox | declared: network; no files but its own data folder, no other programs |
| Starts | when its panel is shown, one of its commands runs or an agent calls its tool |

## What it adds

- **Panel "Redis"**: your connections, and under each one the keys of its database.
  - **Add Connection** asks for the host, port, database, user, password and TLS, and connects once before it saves. With TLS the server's certificate and name are verified against the certificates your system trusts. A connection that sends its password unencrypted to another machine says "no TLS".
  - Keys are grouped at `:`, so `user:42:profile` is under `user:`, then `42:`. A key shows its type, its size (bytes of a string, elements of the others) and when it expires.
  - **Filter Keys…** shows the keys that match a pattern such as `user:*:profile`. **Load more keys** goes on where the listing stopped. **Refresh Keys**, or the panel's Refresh button, reads them again; nothing is polled.
  - **Server Info** shows what `INFO` says in a tab.
- **Value tabs**: click a key.
  - A string shows its lines, JSON laid out, or its bytes in hex when it isn't text; the first 64 KB.
  - A hash, list, set or sorted set shows its first 1,000 elements, a stream its latest 200 entries. A last row says how much isn't shown.
  - Control characters, invisible characters and bytes that aren't UTF-8 are shown as escapes (`\x00`, `\u202e`), in keys as well.
- **Changes**, only for a connection with **Allow changes**: **Set Expiry…** and **Delete Key…** in a key's menu. Each asks first and names the key and the server.
- **Commands**: **Redis: Add Connection…**, **Redis: Refresh Keys** and **Redis: Open Last Key Again**.
- **Agent tool** `redis_keyspace` (read-only): what kinds of keys a database holds, as patterns such as `user:*:profile` with their type, number, average size and how many expire, from up to 2,000 keys. It never reads a value. Numbers, ids, addresses and long random parts of key names, and places where more than 20 different names stand, are shown as `*`.

Without **Allow changes** a connection is read-only, and not only in the menus: the extension's Redis client has a list of the commands it sends, and refuses every other one before a byte leaves. The list is at the top of `internal/redis/client.go`. Keys are listed with `SCAN`; `KEYS`, which blocks a server, isn't on the list, and neither is anything that runs scripts or changes the server's configuration.

A connection is to one server and one database. In a cluster it shows the keys of that node. Unix sockets, and TLS with a certificate authority your system doesn't trust or with client certificates, aren't supported.

## Settings

In **Settings ▸ Redis**, stored in `settings.json` under `extensions.flint.redis`:

| Setting | Default | Meaning |
|---|---|---|
| `separator` | `":"` | What separates the parts of a key; empty shows a flat list |
| `maxKeys` | `10000` | Keys listed at once, 100 to 100,000. The listing also stops after a few seconds |

## Privacy

It connects only to the servers you add, when you open their keys, and closes the connection after a minute without use. Passwords are kept in the system keyring (`secrets`), one for each connection, and go nowhere but to that server. The connections without their passwords are in `connections.json` in the extension's data folder. Keys and values are never written to a file or a log, and an agent sees only the patterns of the tool above. There is no telemetry.

## Build and install

Needs Go 1.27 or newer; only the standard library is used.

```bash
go build -o redis-ext .
```

In Flint, run **Install Extension from Folder…** and pick this folder.

`go test ./...` uses a small Redis in memory, and runs the same browsing against a real `redis-server` on a free local port when one is on your `PATH`.

## Files

| File | What it holds |
|---|---|
| `flint-extension.json` | The manifest: panel, tab views, commands, settings schema, agent tool, permission, sandbox |
| `main.go` | Requests from Flint, and the connections that are open |
| `connections.go` | The saved connections |
| `keys.go` | Listing keys with `SCAN` and grouping them |
| `value.go` | The tables of the value and info tabs |
| `view.go` | The panel's tree, and what errors mean |
| `forms.go` | The connection, filter and expiry forms |
| `actions.go` | Menus, tabs, and the changes with their questions |
| `keyspace.go` | The agent tool |
| `text.go` | Showing untrusted bytes as text |
| `rpc.go` | JSON-RPC over stdin and stdout |
| `internal/redis/` | The Redis client: protocol, sign-in and the list of commands |
