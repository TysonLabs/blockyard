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
| `internal/review` | Chat review: sends the new chat lines to the parent's language model in batches, stores the verdicts, notifies through ntfy |
| `internal/modrinth` | Client for the public Modrinth catalogue: search, versions, and a download that keeps a file only when its size and SHA-512 match |
| `internal/pack` | Checks a resource pack zip without unpacking it, reads one entry for the preview, and builds a pack from painted pictures |
| `internal/vanilla` | Gets the game's own block and item pictures: the official game file of one Minecraft version from Mojang, checked against Mojang's checksums |
| `internal/mrpack` | Writes a Modrinth modpack file (`.mrpack`): one index with the Minecraft version, the loader and each mod's link and checksums |
| `internal/fabricmeta` | Asks Fabric for the current loader version, for the modpack file |
| `internal/web` | HTTP server: routes, the guard, handlers, rendering, static files |
| `web` (package `webassets`) | Embeds `web/templates` and `web/static` into the binary |
| `deploy/macos` | `blockyard-host`: installs a released build as a launchd service on a Mac and updates it. Not part of the binary |
| `tools/css` | Node toolchain that compiles the CSS and vendors Alpine, Inter and the icons. Build time only |

`internal/web` depends on `internal/store`, `internal/auth`, `internal/servers`,
`internal/modrinth`, `internal/pack`, `internal/vanilla`, `internal/mrpack` and
`internal/fabricmeta`.
`internal/archive` depends on `internal/store`, `internal/runtime` and `internal/chatlog`.
`internal/review` depends on `internal/store`.
`internal/servers` depends on `internal/store` and `internal/runtime`. `internal/store`,
`internal/auth`, `internal/runtime`, `internal/modrinth`, `internal/pack`,
`internal/vanilla`, `internal/mrpack` and `internal/fabricmeta` depend on nothing of
Blockyard's.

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

### Chat review

`internal/review` reads the archive; it never changes it. One worker (`review.Worker`,
started in `main`) looks every 20 seconds whether a review is due by the parent's interval
(5 minutes by default), and runs at once when a parent presses "Review now". One run:

1. Read the chat, private messages and actions with an id above the position
   (`chat_review_config.watermark`), oldest first: at most 150 lines and 12 000
   characters. What does not fit waits for the next run. No new lines: only the time of
   the look is stored, and nothing is sent.
2. Send them as one numbered list to the model (`POST <address>/chat/completions`, the
   interface that local model servers offer). The model answers with a severity (none,
   low, medium, high), a summary and the numbers of the lines it points out.
3. If the severity reaches the parent's level, send the notification first.
4. Store the run in `chat_reviews` and move the position, in one transaction.

A run **fails** when the model does not answer, answers with an error status, or when a
finding cannot be delivered to the notification server. A failed run is stored with its
error, leaves the position where it was, and adds one to `failures`. The next run sends
the same lines again. At three failures in a row (`store.FailuresBeforeAlarm`) the worker
sends one "chat review is not working" notification; `failure_notified` keeps it at one
until a run works again. The parent's pages show the same state.

A model that answers in a form that cannot be read (`review.ErrBadAnswer`) is handled
apart, because whoever writes chat could cause it on purpose and stop the review for good:

- `ParseVerdict` first reads the JSON that was asked for. If that is not valid JSON
  (small models get brackets wrong), it reads the three fields one by one; when the text
  then names more than one severity, the highest counts.
- If there is still no severity, the worker halves the batch and asks again, until the
  model answers. A single line that still gets no usable answer becomes a finding of its
  own ("the model could not judge this line", severity medium).

The newest 2000 runs are kept. `web.Reviewer` is the worker as the pages use it; the page
is `/chat/review`, for a parent only.

## Game settings

`internal/store/properties.go` holds the rules; table `server_properties` (migration
`0005`) holds what a server manager chose.

- **Known settings** (`PropCatalog`) have a type, a range or a list of values, and
  Minecraft's default. The page shows a field for each.
- **Extra lines** are any other `key=value`, for keys the catalogue does not know.
- **Locked keys** (`lockedProps`, `lockedPrefixes`) carry the parent's controls. They are
  refused as extra lines and have no field.
- **Managed keys** (message, difficulty, game mode, player limit) keep their fields on the
  server's Change page.
- **Gated keys** (command blocks, resource packs) need a parent's switch in the settings.

At a start, `store.PropertyLines` builds one line per key and `Manager.Spec` sends them
in the image's `CUSTOM_SERVER_PROPERTIES` variable. Two facts about the image decide the
design; both were measured on a real server:

1. A custom line wins over the image's own variable for the same key
   (`online-mode=false` as a custom line beat `ONLINE_MODE=TRUE`). So validation in
   `store` is the guard, and no handler or template may build a line.
2. When a key is there twice, the last line wins. So `PropertyLines` ends with the locked
   keys and their fixed values. A line that slipped past validation still loses.

Every known setting is sent at every start, with its value or its default. The file in
the world folder keeps old lines, so a setting that is not sent would keep its last
value. For the same reason a deleted extra line stays in the server's file; the page
says so.

To add a known setting, add a `Prop` to `PropCatalog`. To close a key, add it to
`lockedProps`. A stored extra line that is closed later is left out at the next start.

## Texture packs

A resource pack is a zip that players' games download. There is a library of packs, a
server can offer one of them, and a public file listener hands the file out.

- `internal/pack` checks a zip without unpacking it to disk: `pack.mcmeta` at the top
  with a pack format, clean entry names, no file twice, no file of a kind that a computer
  runs (`deniedExt`), and limits on size and file count. It reads
  single entries with a size limit for the pack page.
- `internal/store/packs.go` and table `packs` (migration `0006`) hold the library. A pack
  is `pending`, `approved`, `declined` or `retired`. `ImportPack` reads the sender's role
  inside its transaction: a parent's import is approved at once, any other waits.
- The file is `<data>/packs/<sha256>.zip`. The SHA-1 is stored for the game, which
  uses it to know a pack it already has. A declined or retired pack's file is deleted.
- `POST /packs` is the only upload route (`uploads` in `internal/web/server.go`). Its
  body is read after the access check, so a request without an account stores nothing.
- `GET /packs/{id}/file` serves one picture or sound of a pack with a fixed content type,
  `nosniff` and a sandboxing policy. Other files of a pack are listed, never served.

### A pack on a server

- Table `server_packs` (migration `0007`) holds at most one library pack per server and
  whether players must accept it. `store.SetServerPack` is the only writer.
- `store.PackLinkFor` builds the link `http://<address for friends>:<file port>/p/<public
  id>.zip`. It returns nothing when the address or the file port is not set.
- `store.PropertyLines` takes that link and sets `resource-pack`, `resource-pack-sha1`
  and `require-resource-pack` from it, in place of anything typed on the game settings
  page. A library pack needs no parent's switch: a parent approved the pack itself.
- Taking a pack out of the library takes it off every server.

### The pack creator

A project (table `pack_projects`, migration `0008`) is a pack in the making for one
Minecraft version. Table `pack_textures` holds its painted pictures, one PNG per path of
the game.

- **The game's pictures.** `internal/vanilla` reads Mojang's version list, then the
  version's file, then the game file itself, and checks each against the SHA-1 that the
  step before named. It talks only to `piston-meta.mojang.com` and
  `piston-data.mojang.com` over HTTPS and follows no redirect. The game file is kept as
  `<data>/vanilla/<version>.jar`, so a version is fetched once. The pictures
  (`assets/minecraft/textures/block|item/*.png`) are held in memory; nothing else of the
  file is read. The pack format comes from the file's `version.json`.
- **Keyboard shortcuts.** The painter has one table of actions, each with a first key.
  The "Keyboard shortcuts" window (a `<dialog>`) changes a key; the choice is kept in
  the browser's `localStorage` under `blockyard-painter-keys`, as the theme is. What is
  read back is used only as a key text for a known action. The server has no part in it.
  Tab, and Enter and Space without Ctrl or Alt, cannot be shortcuts. The key rules are
  plain functions at the top of the script, tested by `make test-js`.
- **The painter** (`web/static/js/creator.js`) is a canvas. It opens the game's square
  pictures up to 64 by 64; moving pictures and larger ones are not offered. It sends a
  picture as a PNG data URL in a form post.
- **Sizes.** A person's picture for a texture may have the game's side or 2, 4 or 8
  times that, up to 128 (`sizesFor`). The painter can change the side; the page opens a
  stored picture at the side it has.
- **Saving.** Every picture, from the painter or from a file, goes through
  `Server.takePicture`: `pack.PNGSize` reads the size, `pack.CleanPNG` decodes the
  bytes and writes a new PNG. The bytes that came in are not kept. A picture that equals
  the game's own is not stored, and one that equals the stored one is not written again.
  The path must be a picture of that version's game file.
- **Pictures from another program** (`handlers_creator_files.go`).
  `GET /creator/{id}/texture?dl=1` sends one picture as a download.
  `GET /creator/{id}/export` sends every picture the creator handles as a zip, in a
  pack's folders, with a read-me. `POST /creator/{id}/upload` takes PNG files and zips.
  A loose PNG goes to the picture of the chosen kind with the file's name; from a
  picture's page it goes to that picture. In a zip, an entry's path is matched from
  `assets/minecraft/textures/` on, so a folder name in front does not matter; files
  that match no picture are named on the page as not used.
- **The guide** (`GET /creator/guide`, `pages/guide.html`) is fixed text for the person
  who paints: why a pack works, the steps, and the GIMP settings.
- **Building.** `pack.Build` writes a zip with `pack.mcmeta` and the painted pictures.
  The same pictures give the same bytes. The zip goes through `pack.Check` like an
  import, then `store.RecordBuild` puts it in the library as `approved` with source
  `creator`. It takes the place of the project's last build: servers that used the old
  build use the new one from their next start, and the old build is retired and its file
  deleted. A build a parent took out is not replaced on any server.
- Creating, deleting and building are in the audit log. Painting one picture is not.

### The public file listener

`internal/web/files.go`. It is a second `http.Server` with its own handler, on the port of
the **File port** setting. It is the only part of Blockyard that is meant to be reached
from the internet.

- It answers `GET` or `HEAD /p/<32 hex>.zip` for a pack that is in the library, and
  `/j/<32 hex>`, `/j/<32 hex>.mrpack` and `/j/join.css` for join pages (below).
  Everything else is 404. It has no cookies, forms, scripts or sign-in, and it does not
  share the portal's mux.
- The name in the link is `packs.public_id`: 16 random bytes, made at import.
- It follows the setting while Blockyard runs (`FileServer.Apply`): saving the settings
  opens, moves or closes it. A port that cannot be opened is shown on the settings page;
  the portal runs without it.
- At most 16 downloads run at one time, each for at most 30 minutes.
- The link is plain `http`. The game accepts that, and the pack's SHA-1 goes to the game
  over the game's own connection, so a changed file is refused by the game.

## Add-on library

Tables (migration `0004`): `addons` (one approved file), `addon_requests` (what was asked,
with the facts as they were then) and `server_addons` (which server uses which entry).

1. **Find.** `GET /addons/find` and `/addons/find/{project}` ask the catalogue through the
   `Catalogue` interface in `internal/web` (`*modrinth.Client` in the program, a stand-in
   in tests). One gate limits all catalogue calls to 40 a minute, whoever clicks; every remote call
   counts.
2. **Ask.** `POST /addons/requests` takes a version id, a loader and a reason. The handler
   fetches the version and its project from the catalogue again and stores **those** facts:
   file name, size, SHA-512 and download address. Nothing else from the browser is used.
3. **Approve (parent).** The handler downloads the file of the request into
   `<data>/addons/<sha512>.jar`. `modrinth.Download` accepts only an `https` address on
   `cdn.modrinth.com`, follows no redirect, reads at most the announced size plus one byte,
   and keeps the file only when size and SHA-512 are the ones in the request. The handler
   then measures the stored file again and passes the result to
   `store.ApproveAddonRequest`, which compares it with the request inside the transaction
   that creates the library entry and the audit row.
4. **Use.** `store.AddServerAddon` checks that the entry is in the library and fits the
   server type (Paper takes plugins, Fabric takes mods, Vanilla takes none).
5. **Start.** The worker reads the server's add-ons and checks that each file is on disk.
   `Manager.Spec` puts them in `runtime.Spec.Files`; `Docker.Run` creates the container,
   copies the files into `/blockyard-addons/` with `PUT /containers/{name}/archive`, then
   starts it. The files are in the container, not in the world volume. `PLUGINS` (Paper)
   or `MODS` (Fabric) names them, and the image makes the server's folder match that list
   exactly. The variable is always sent, also empty, so a removed add-on is deleted from
   the folder at the next start.

The file name inside the container is `by<id>-<file name>`. `store` accepts a file name
only when it is letters, digits and `._+-` and ends in `.jar`, because the name becomes
part of a comma-separated list.

A server's type can change on its edit page. `store.ServerAddons` returns only entries
whose loader fits the server's type now, so a plugin never reaches a Fabric server. The
entries come back if the type is changed back.

A retired entry leaves the library and every server in one transaction. Its file stays on
disk: a running server still uses it until its next start.

### Join pages

Table `server_joins` (migration `0009`) holds at most one join page per server: a random
`public_id`, the mods as they were when the page was published (`doc`), the modpack file
(`mrpack`) and a `mark`.

- `POST /servers/{id}/join` (`handlers_join.go`) makes or renews the page. For a Fabric
  server with mods it asks the catalogue for each mod's project (does a player's game
  need it?) and version (the link and SHA-1), and refuses when the catalogue's file is
  not the approved one. With a fixed Minecraft version it asks `internal/fabricmeta` for
  the loader version and builds the file with `mrpack.Build`. A server on `LATEST` gets
  a page that lists the mods, without a file.
- `store.JoinMark` names what the page was made from: the kind, the version and the
  add-on ids. `store.JoinByPublicID` compares it with the server's present mark. A page
  that is out of date shows no mods, and its modpack file answers 404.
- The public side (`join_public.go`) renders one template from the stored row, the
  server row and the settings. It makes no outbound request and writes nothing. The
  parent's switch `allow_join_pages`, a deleted server or a removed page give 404.
- A renewed page keeps its `public_id`. A removed and new page gets a new one.

## Static files

`web/static` is embedded. Each file is served under `/static/` with a content hash in its
URL (`?v=…`, template func `asset`) and cached forever by the browser; a new build changes
the hash. Only known files are served: there are no directory listings.

## Tests

`make test` runs everything with the race detector. The HTTP tests start a real server on a
temporary database and drive it with a cookie-holding client. Password hashing uses a cheap
cost in tests (`web.Config.HashParams`).
