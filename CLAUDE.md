# CLAUDE.md

Guidance for coding agents and contributors working in this repository. `AGENTS.md` points
here.

## What this is

Blockyard is a self-hosted portal that will let a kid run the family's Minecraft servers
inside limits a parent sets. **Built today:** accounts, sign-in, parent and server-manager
roles, the audit log, parent settings, and Minecraft Java servers in Docker containers
(create, change, start, stop, restart, delete, restore, purge), and the parent-only chat
archive. **Planned, not built:** a console, Bedrock players, mods and backups. One Go
binary, `html/template` pages, Tailwind CSS v4 + Alpine.js (compiled and vendored, no CDN),
SQLite. Read [docs/README.md](docs/README.md) first; [docs/roadmap.md](docs/roadmap.md)
holds what is planned and the decisions already made.

## Build and test

```sh
make vet        # go vet ./...
make test       # go test -race ./...
make build      # bin/blockyard
make css        # recompile web/static/css/tw.css (needs Node); commit the result
make vendor     # re-copy Alpine, Inter and the icon partials; commit the result
make css-check  # fails when the committed tw.css is stale
```

The gate is `make vet && make test && make build && make css-check && make test-js`.
`make test-js` runs the painter's key tests with Node (`tools/creator_keys_test.cjs`).

## Rules

- **The kid is the adversary for parent pages.** Assume a signed-in server manager who
  tries every URL and form. See [docs/security.md](docs/security.md).
- **Routes are declared once**, in `routes()` in `internal/web/server.go`, each with its
  access level. Handlers never check the session, the role or the CSRF token themselves:
  `guard` does. `TestRoutes_AccessMatrix` must keep passing without special cases.
- **A privileged change and its audit row are one transaction** in `internal/store`. Add a
  store method; do not write audit rows from handlers for a change the store makes.
- **Fail closed.** A value that could not be read is not zero, empty or "signed out".
  Answer with an error.
- **Text from a person is data.** Templates escape it. Never put page data inside an Alpine
  expression, never use `x-html`, never add an inline script or style. See
  [docs/ui.md](docs/ui.md).
- **Error text never reaches a page or the audit log** unless it is one of the fixed
  refusal sentences (`refusals` in `internal/web/handlers_auth.go`).
- **Never log or store** a password, a session token, or text typed into the username box
  for an account that does not exist.
- **Product limits belong on a parent settings page**, with a default, not in a constant.
- **Docker is reached only through `internal/runtime`**, and only `internal/servers` calls
  it. A value a person typed reaches a container only after `store` validated it; never
  build a container option from free text.
- **"Docker did not answer" is unknown**, never stopped or absent.
- **A request never waits for Docker.** It stores the wish and wakes the worker. See
  "Servers: desired state" in [docs/architecture.md](docs/architecture.md).
- **Log lines and chat are untrusted text** from other people's children.
- **The chat archive is the reason this exists.** A container's log goes away with the
  container, so every removal goes through `Manager.stopAndRemove` (stop, read the rest of
  the log into the archive, remove). Never remove a server's container another way. The
  parser (`internal/chatlog`) only knows formats captured from real servers
  (`testdata/`); add a capture before you add a pattern.
- **Chat review can fail, but not in silence, and not because of what somebody wrote.** A
  model's answer that cannot be read is a failed run, never "nothing found". A failed run
  keeps its lines for the next run. A chat line must never be able to stop the review:
  see "Chat review" in [docs/architecture.md](docs/architecture.md). Chat leaves the host
  only to the model address a parent typed; a notification holds no chat text.
- **Game settings: everything is open except the parent's controls.** A line of
  `server.properties` is built only by `store.PropertyLines`, which ends with the locked
  keys. Close a key in `lockedProps`; never send a property from another place, and never
  give the image a variable for a key that is also a custom line.
- **A pack is somebody else's file.** Only `internal/pack` reads a pack zip. Never unpack
  one to disk, never serve an entry with a type taken from the pack, and never take a
  kind out of `deniedExt`.
- **A creator pack holds only what Blockyard wrote.** A painted picture is stored after
  `pack.CleanPNG` and only at a path of the chosen version's game file. That is why a
  built pack needs no parent's approval. Never put a browser's bytes, a file name from a
  request or any other kind of file into a build.
- **The game's pictures are Mojang's.** `internal/vanilla` fetches them on the host and
  checks Mojang's checksums. Never commit a game picture, also not as test data, and
  never fetch a game file from another host.
- **The public file listener is the only door to the internet.** It serves approved pack
  files and published join pages, each by a random name, and nothing else. Never put a
  portal route, a script, a form, a cookie or anything that reads a request body on it.
  A request to it never asks another service for anything and never writes: what it
  hands out was made in the portal, by a signed-in person. A new kind of public thing
  needs its own random name and its own "is this allowed" check.
- **A join page names nobody.** It shows a server's name, address, version and mods. Never
  add a person's name, a player list, chat or a link into the portal to it.
- **Upload routes are listed in `uploads`.** A new one needs an entry there; the body is
  read only after the access check.
- **Only a parent's approval puts a file in the add-on library**, and a server takes files
  only from the library. Facts about a file come from the catalogue's answer, never from
  the browser. A file is kept only when its size and SHA-512 match the approved request.
  Catalogue text (titles, descriptions) is untrusted text like chat.
- **Migrations are append-only**: add `internal/store/migrations/NNNN_name.sql`; never edit
  one that has shipped.
- **No new runtime dependency** without a reason stated in the pull request.

## Docs stay current

A change that adds, changes or removes behaviour updates the docs in the same pull request:
start from [docs/README.md](docs/README.md). Delete the docs of a removed feature. When a
planned item ships, move its description out of `docs/roadmap.md`. A pull request that
leaves a doc stale is not done.

## UI

House style: slate and emerald ramps, the sidebar and top bar shell, `btn-*` / `pill` /
`field` classes, no modals, two-step confirm for destructive actions. All of it is in
[docs/ui.md](docs/ui.md). Check a changed page in a browser in light and dark mode and at
phone width.
