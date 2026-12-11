# Architecture

Blockyard is one Go binary. It serves server-rendered pages (`html/template`) styled with
Tailwind CSS and made interactive with Alpine.js, and stores its data in one SQLite file.
There is no separate front-end build at run time and no external service.

## Packages

| Path | Role |
|---|---|
| `cmd/blockyard` | The command line: `serve`, `passwd`, `version` |
| `internal/store` | SQLite storage: accounts, sessions, audit log, migrations |
| `internal/auth` | Password hashing (Argon2id) and the sign-in throttle |
| `internal/runtime` | The container operations Blockyard needs, as an interface. `Docker` speaks the Engine API over the unix socket; `Fake` is the in-memory one for tests |
| `internal/servers` | The manager: turns the desired state in the database into containers |
| `internal/chatlog` | Reads player events (chat, private messages, joins, commands) out of console lines. Pure functions; `testdata/` holds real captures |
| `internal/archive` | The archiver: follows each running server's log and stores the events |
| `internal/web` | HTTP server: routes, the guard, handlers, rendering, static files |
| `web` (package `webassets`) | Embeds `web/templates` and `web/static` into the binary |
| `tools/css` | Node toolchain that compiles the CSS and vendors Alpine, Inter and the icons. Build time only |

`internal/web` depends on `internal/store`, `internal/auth` and `internal/servers`.
`internal/archive` depends on `internal/store`, `internal/runtime` and `internal/chatlog`.
`internal/servers` depends on `internal/store` and `internal/runtime`. `internal/store`,
`internal/auth` and `internal/runtime` depend on nothing of Blockyard's.

## A request

1. `recoverPanics`, then `securityHeaders` (CSP and the other response headers).
2. `http.CrossOriginProtection` refuses an unsafe cross-site request.
3. `http.ServeMux` picks the route.
4. `guard` (one function for every route):
   - resolves the session cookie to a session and an account, from the database;
   - caps and parses a posted form;
   - enforces the route's access level: public, signed-in, or parent;
   - checks the CSRF token of a signed-in form.
5. The handler runs. It reads the account from the request (`stateOf`) and never repeats the
   guard's checks.

### Adding a route

Add one line to `routes()` in `internal/web/server.go` with its access level. That is the
only place routes are declared. `TestRoutes_AccessMatrix` walks the list and fails when a
route is reachable without the session, role or CSRF token its level needs. A route that
needs no session must also be added to that test's `public` list, on purpose. The test also
states the policy on its own: every `/people` and `/audit` route is parent-only. A new
parent-only area must be added to that rule.

### Adding a page

1. Add `web/templates/pages/<name>.html` that defines `content`.
2. Render it with `s.render(w, r, status, "app", "<name>", pageData{...})` (`"auth"` is the
   layout of the sign-in and setup pages).
3. Follow [ui.md](ui.md). Run `make css` when you used a class that is not compiled yet.

## Storage

`internal/store` owns the database. Rules it keeps:

- **Migrations** are numbered SQL files in `internal/store/migrations`, embedded and applied
  in order at start, each in one transaction. Never edit an applied migration: add a new
  file. A database with a migration this build does not know is refused.
- **Every write that matters is one transaction that also writes its audit row.** The
  package-private `audit` function takes the caller's transaction for this reason.
- **Write transactions take the write lock when they begin** (`_txlock=immediate`), so a
  check and the write that depends on it cannot interleave with another writer. The setup
  race (`CreateFirstParent`) and the last-parent rule (`SetDisabled`) rely on it.
- **A decision made outside a transaction is checked again inside it.** `CreateSession`
  takes the password hash the caller verified and refuses when the stored one differs;
  `SetPassword` refuses when the session it should keep is gone.
- **Times** are unix milliseconds, UTC. Pages show them in the host's time zone.
- **Usernames** pass through `NormalizeUsername` before every write and every lookup.
- **Accounts are never deleted**, only disabled.

Refusals a person should read (`store.ErrLastParent`, `auth.ErrWeakPassword` and the rest
of the `refusals` list in `internal/web/handlers_auth.go`) are fixed sentences. Any other
error is logged and shown as a generic failure; an error's own text never reaches a page.

## Servers: desired state

The database says what a person asked for: each server is `desired = running` or
`stopped`. Containers are made to match it.

1. A request (start, stop, restart, delete) writes the wish in one transaction with its
   limit checks and its audit row (`store.SetDesired` and friends), wakes the server's
   worker, and returns. It never waits for Docker. The one exception is a parent's purge of a deleted
   server, which removes the volume before it answers.
2. One worker per server (`servers.Manager`) reads the server fresh and converges: it
   pulls the image, replaces and starts the container, or stops and removes it. A request
   that arrives while it works makes it go round again, so the last wish wins. After a long
   image pull it reads the wish again before it starts anything.
3. Workers run on their own context, not the request's: the wish is already stored, so the
   work must finish even if the browser goes away.
4. A page asks `Manager.Status`, which combines the worker's phase, the stored wish and the
   container's state. A failed round leaves a fixed sentence; the error's own text goes to
   the log only.
5. At start-up `Manager.Reconcile` wakes every worker.

A container is never edited. Start always replaces it from the stored choices
(`Manager.Spec`), and stop removes it. The world lives in a named volume that only a
parent's purge removes. The purge removes the volume first and records it second: a
failure between the two leaves a repeatable purge, never a world reported gone that still
exists.

Restore, purge and the worker's stop or start of one server never run at the same time
(one lock per server in the manager), so a restore cannot bring back a server whose world a
purge is removing. Just before it starts a container, the worker reads the wish and the
settings again: a stop, a delete, a changed image or a withdrawn EULA that arrived during
the image pull wins.

`runtime.ErrUnavailable` means Docker did not answer. Callers treat that as "unknown",
never as "stopped" or "absent".

To add a choice to a server: a column in a new migration, the field in `store.Server` and
`store.ServerInput` with its validation in `normalize`, the environment variable in
`Manager.Spec`, the form field, the docs table in [security.md](security.md).

## Chat archive

1. `archive.Archiver.Run` keeps one follower per server that should run. A follower reads
   the container's log with the runtime's own timestamp for each line
   (`runtime.LogsSince`), passes each line to `chatlog.Parse`, and stores the events.
2. The events and the position read to (`chat_cursors`) are written in one transaction
   (`store.AppendChat`). A unique index makes a line that is read twice count once, and the
   position only moves forward. So a follower can always start again from the stored
   position: after a restart of Blockyard, of Docker or of the server.
3. A player event is stored as soon as its line arrives. Lines that are not events only
   move the position, at most every two seconds.
4. **A container's log goes away with the container.** The manager therefore removes a
   container only through `stopAndRemove`: stop, `Archiver.Drain` (read to the end of the
   log), remove. If the drain fails, the stopped container is kept and the page says that
   the chat log could not be saved yet.
5. The time of an event is the runtime's timestamp, not the clock text in the line: the
   line has no date.
6. `chat_events` is append-only (triggers refuse UPDATE and DELETE), like the audit log.

To support another log format: capture a real log into `internal/chatlog/testdata`, add
the expected events to the tests, then add the pattern. Every pattern is anchored at the
start of the line, after the server's own prefix.

## Static files

`web/static` is embedded. Each file is served under `/static/` with a content hash in its
URL (`?v=…`, template func `asset`) and cached forever by the browser; a new build changes
the hash. Only known files are served: there are no directory listings.

## Tests

`make test` runs everything with the race detector. The HTTP tests start a real server on a
temporary database and drive it with a cookie-holding client. Password hashing uses a cheap
cost in tests (`web.Config.HashParams`).
