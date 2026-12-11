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
| `internal/web` | HTTP server: routes, the guard, handlers, rendering, static files |
| `web` (package `webassets`) | Embeds `web/templates` and `web/static` into the binary |
| `tools/css` | Node toolchain that compiles the CSS and vendors Alpine, Inter and the icons. Build time only |

`internal/web` depends on `internal/store` and `internal/auth`. `internal/store` and
`internal/auth` depend on nothing of Blockyard's.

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

## Static files

`web/static` is embedded. Each file is served under `/static/` with a content hash in its
URL (`?v=…`, template func `asset`) and cached forever by the browser; a new build changes
the hash. Only known files are served: there are no directory listings.

## Tests

`make test` runs everything with the race detector. The HTTP tests start a real server on a
temporary database and drive it with a cookie-holding client. Password hashing uses a cheap
cost in tests (`web.Config.HashParams`).
