# Operations

For the parent who runs Blockyard.

## Install

On a Mac, the short way is a released build as a service: see "Run as a service on a Mac"
below. To build from source:

1. Install Go 1.26 or newer on the host.
2. Clone the repository and run `make build`. The result is one file, `bin/blockyard`. It
   contains the pages, styles and scripts; nothing else is needed at run time.
3. Choose a data directory that only your own user account can read. The kid must not have
   an account on the host that can read it.

## Run

```sh
./bin/blockyard serve -addr :8080 -data /path/to/data
```

| Flag | Environment | Default | Meaning |
|---|---|---|---|
| `-addr` | `BLOCKYARD_ADDR` | `:8080` | Address to listen on |
| `-data` | `BLOCKYARD_DATA` | `./data` | Data directory. Created with owner-only permissions |
| `-cookie-secure` | | off | Mark cookies Secure. Set it only when you serve Blockyard over HTTPS |
| `-docker` | `BLOCKYARD_DOCKER` | `/var/run/docker.sock`, else `~/.docker/run/docker.sock` | Path of the Docker Engine socket |

Stop it with Ctrl-C or `SIGTERM`. It finishes open requests first (up to 15 seconds).

## Run as a service on a Mac

`deploy/macos/blockyard-host` installs a released build as a launchd service of your own
user account. It starts when you sign in and starts again if it stops. You do not need Go
or the repository on the host.

1. Install Docker Desktop or OrbStack on the Mac. Set it to start when you sign in.
2. Sign in on the Mac as the account that will own Blockyard. Do not use an account that
   the kid can use: it can read the data.
3. Copy `deploy/macos/blockyard-host` to the Mac.
4. Run `sh blockyard-host install`.
5. Read the setup code: `grep -A3 "setup code" ~/Library/Logs/Blockyard/blockyard.log`.
6. Open `http://<host>:8080/setup` and continue with "First-run setup".

| Command | What it does |
|---|---|
| `blockyard-host install` | Downloads the newest release, checks it, installs the service and starts it |
| `blockyard-host update` | Moves to the newest release. If the new build does not answer in 30 seconds, it puts the old one back and says so |
| `blockyard-host status` | Version, service state, health |
| `blockyard-host uninstall` | Stops and removes the service. The data, the log and the worlds stay |

After the install, the script is at `~/Library/Application Support/Blockyard/bin/blockyard-host`. Run the
later commands from there, with the full path in quotes (it contains a space).

| What | Where |
|---|---|
| Program | `~/Library/Application Support/Blockyard/bin/blockyard` |
| Data directory | `~/Library/Application Support/Blockyard/data` |
| Log | `~/Library/Logs/Blockyard/blockyard.log` |
| Service definition | `~/Library/LaunchAgents/io.github.tysonlabs.blockyard.plist` |

Notes:

- Set `BLOCKYARD_ADDR` before `install` for another address, for example
  `BLOCKYARD_ADDR=:9090 sh blockyard-host install`.
- The service runs only while its user is signed in, as Docker Desktop does. For a host
  without a screen, turn on automatic login for that user (System Settings, Users &
  Groups), so both come back after a restart.
- An update restarts the portal for a few seconds. Minecraft servers keep running, and
  the chat archive reads what it missed.
- An update that changed the database cannot be undone by the old program: an older
  Blockyard refuses a newer database. Back up the data directory before an update that
  the release notes mark with a database change.
- The download is checked against the release's SHA-256 list. That finds a damaged
  download. It does not prove who made the release: that rests on the GitHub repository.
- The log is not rotated. It grows slowly; empty it with `: > blockyard.log` when needed.

### Make a release

1. Merge to `main`.
2. Tag the commit and push the tag: `git tag v0.1.0 && git push origin v0.1.0`.
3. The **Release** workflow runs the tests, builds macOS and Linux programs for arm64 and
   amd64, and publishes them with `SHA256SUMS`. It refuses a tag that is not on `main`.
4. On the host: `"$HOME/Library/Application Support/Blockyard/bin/blockyard-host" update`.

## First-run setup

1. Start Blockyard. With no account in the database it prints a setup code on the host:

   ```
     Blockyard has no account yet.
     Open the portal, go to /setup and enter this setup code:

         RJTGVRPQRR62A3UUYC6WGEXE
   ```

2. Open `http://<host>:8080/setup` in a browser.
3. Enter the code, your name, a username and a password. This creates the first parent
   account and signs you in.

The code proves that you can read the host's console. It works once. A new code is made at
each start until the first account exists. Five wrong codes from one address lock setup
from that address for 15 minutes.

## Docker

Blockyard runs each Minecraft server as a Docker container, through the Docker Engine
socket. Install Docker Desktop, OrbStack or Docker Engine on the host and make sure it
starts at boot.

- Blockyard needs no Docker to start. Without it, accounts and the audit log work, and the
  pages say "Docker is not answering".
- Whoever can use the Docker socket controls the host. Run Blockyard as your own user, and
  give the kid no account on the host. See [security.md](security.md).
- Each server is one container named `blockyard-<install>-<id>` and one volume named
  `blockyard-<install>-<id>-data` that holds its world. `<install>` is a random name made
  once per data directory, so two installs on one host never share a world.
- Containers restart by themselves after a crash or a reboot of the host (`unless-stopped`).
  When Blockyard starts it also makes the containers match its database: it starts what
  should run and stops what should not.
- The first start of the first server downloads the image (about 800 MB).

## Settings (parent)

Open **Settings**. A server manager cannot open or change it. Every change is in the audit
log with the old and the new value.

| Setting | Default | Meaning |
|---|---|---|
| Minecraft license | not accepted | Mojang's EULA must be accepted by whoever runs a server. No server can be made or started without it. Read it at https://aka.ms/MinecraftEULA |
| Servers that may exist | 5 | Deleted servers do not count |
| Servers running at once | 2 | A start past the limit is refused |
| Most memory for one server | 4096 MB | The Java heap. The container may use a quarter more plus 512 MB |
| First port, number of ports | 25565, 10 | Each new server gets the lowest free TCP port of this range |
| Address for friends | empty | Shown on the server pages. Display only |
| Allow Fabric and Vanilla servers | off | Paper logs private messages (`/msg`, `/tell`, `/w`). Fabric and Vanilla do not (tested on 1.21.4) |
| Container image | `itzg/minecraft-server:stable` | The image every server runs |

Lowering a limit never stops or changes an existing server. It applies to the next start,
the next new server, or the next change of that value.

### Size the limits to the host

Each running server can use up to its memory setting × 1.25 + 512 MB. With the defaults
(2 running, 4096 MB) that is up to 11.3 GB. Keep that below the host's memory, or below
Docker's own memory limit when you use Docker Desktop.

### Router

Forward the whole port range (TCP) to the host once. New servers then work without another
router change. Blockyard's own port (`-addr`) must not be forwarded.

## Servers

Any signed-in account can create, change, start, stop, restart and delete servers, inside
the limits.

- **Players who may join** is the allow list. Only these Java Edition names can join; with
  an empty list nobody can. Every operator must also be on it. Each start makes the
  server's own lists match the page exactly.
- Servers always check accounts with Mojang (online mode). There is no switch for it.
- A change to a running server applies at its next restart.
- **Stop** gives Minecraft 60 seconds to save the world, and the container 90.
- **Delete** stops the server and hides it. Its name and port become free. Its world is
  kept.
- **Deleted servers** (parent): **Restore** brings a server back, stopped, possibly on a new
  port. **Delete world** removes the world for good. Nothing can undo that.

### Status

| Status | Meaning |
|---|---|
| Stopped | No container |
| Downloading | Docker is pulling the image |
| Starting | The container runs and Minecraft is still loading |
| Running | Minecraft answers the image's health check |
| Stopping | Saving and shutting down |
| Problem | It should run and does not, it does not answer, or it keeps restarting. The page says which, and the log below shows why |
| Unknown | Docker did not answer. The server may be running |

### First server on a new install

Start, the allow-list sync, stop, delete and purge are tested with Paper 1.21.4 on Docker
Engine 29. Check these once on your own host and network:

1. Start a server and wait for **Running** (a new world takes one to three minutes).
2. Join it with a player on the allow list. Try once with a player who is not on it.
3. Remove a name from the allow list, restart, and check that the player can no longer join.

If a start ends in **Problem** with `SSLHandshakeException` or `unable to find valid
certification path` in the log, the network replaces TLS certificates (some company
networks and security tools do). The image then cannot download Minecraft. On such a
network, build an image that trusts the network's certificate and name it in **Settings**:

```dockerfile
FROM itzg/minecraft-server:stable
COPY network-ca.crt /usr/local/share/ca-certificates/network-ca.crt
RUN update-ca-certificates && keytool -importcert -noprompt -trustcacerts -cacerts \
    -storepass changeit -alias network-ca -file /usr/local/share/ca-certificates/network-ca.crt
```

## Chat archive (parent)

Open **Chat**. It lists what players wrote and did, newest first, for every server,
including deleted ones.

- Filter by server, player, kind of entry and text. **Only entries with a watch word**
  shows the marked ones.
- **Watch words** are words you want pointed out (for example `address`, `phone`,
  `snapchat`). A word also matches inside longer words. Capital letters do not matter for
  a to z.
- A yellow note names a running server whose log is not being read at that moment. That
  happens for a few seconds after a start, and when Docker does not answer. Nothing is
  lost: the reading continues from where it stopped.
- A second note names the servers that do not record private messages (Fabric and
  Vanilla).
- Entries are kept for ever.

What is and is not recorded is in [security.md](security.md).

### Chat review (parent)

Blockyard can send the new chat lines to a language model every few minutes and tell you
when the model points something out. You need a model server with the "chat completions"
interface that the host can reach, for example one that runs on the host itself.

1. Open **Chat review** in the menu.
2. Type the model address (for example `http://127.0.0.1:8080/v1`) and the model's name.
3. Leave "Minutes between reviews" at 5, or change it (1 to 1440).
4. For notifications on your phone: install the ntfy app, subscribe to a long random
   topic, and type the same topic here. Choose from which severity you want to hear
   (medium unless changed).
5. Select "Review new chat" and save.
6. Press "Test the model" and "Send a test notification".

The review starts with chat that is written after you turn it on. The page shows:

- **Status**: the last look for new chat, the next look, the last batch that was sent, and
  how many reviews failed in a row.
- **Last batch**: success or failure, the number of lines, the severity, the model's
  summary, and the lines it pointed out with its reason.
- **Batches**: the newest 50 batches. A look that finds no new chat sends nothing and is
  not listed.

When a review fails, its lines wait and are sent again at the next review. After three
failures in a row you get one notification "chat review is not working", and a red notice
shows on the first page and on this page until a review works again. Common causes: the
model server is not running, the address or the model name is wrong.

"Review now" does not wait for the interval. The log names each failed review with
`chat review failed`.

## Game settings

On a server page, **Game settings** opens every setting of the server's
`server.properties` file.

1. Change the fields. Each shows the name of its line and, for a number, its range.
2. Use **Extra lines** for a line that has no field: one `key=value` a line.
3. Select **Save**.
4. Restart the server. A change is used only from the next start.

Notes:

- The message, difficulty, game mode and player limit are on the server's **Change**
  page.
- World seed, world type and structures are used only when a world is made. To use them,
  make a new server.
- A wrong value can stop the server from starting. The server page then shows a problem.
  Change the value back and start again.
- Deleting an extra line does not take it out of the server's file. Set the line to the
  value you want.
- Command blocks and resource packs are closed until a parent allows them in
  **Settings**.
- Who can join, signed chat, ports, the remote console and operator levels cannot be
  changed here. See [security.md](security.md).

## Texture packs

**Texture packs** in the menu is the family's library of resource packs.

To import a pack:

1. Select the zip file. It must have `pack.mcmeta` at its top, not inside a folder.
2. Give it a name, or leave the name empty to use the file's name.
3. Select **Import**.

A parent's import is in the library at once. A server manager's import waits.

To decide on a waiting pack (parent):

1. Select **Look inside**. The page shows every picture, plays every sound and lists the
   other files.
2. Select **Approve** or **Decline**. A declined pack's file is deleted.

**Take out** removes a pack from the library and deletes its file.

If a pack is refused, the message names the reason. The common ones:

- The zip holds a folder with the pack in it. Zip the contents of that folder.
- The zip holds a file the game does not use (for example `.DS_Store` or a `.psd`).
  Take it out and zip again.

### Publish a join page for friends

A join page tells friends outside the house how to get on one server. It needs the
**Address for friends** and the **File port** (see "Use a pack on a server"), and the
file port forwarded on the router.

One-time setup (parent): in **Settings**, select **Allow join pages**.

Then, on a server page, part **Join page for friends**:

1. Select **Publish a join page**.
2. Send the link to your friends. Anybody who has the link can open the page.

The page shows the server's name, address and Minecraft version. For a Fabric server
with mods it also has a modpack file. A friend opens that file with the Modrinth App or
Prism Launcher, which installs the right Minecraft version, Fabric and the mods.

- Give a Fabric server a fixed Minecraft version (not `LATEST`) to get a modpack file.
- After you change the server's version or mods, select **Update the page**. Until then
  the page shows no mods. The link stays the same.
- **Remove the page** ends the link. A new page gets a new link.
- A parent can end all join pages at once: clear **Allow join pages** in Settings.
- Publishing needs `api.modrinth.com` and `meta.fabricmc.net` from the host.

### Make a pack in the creator

**Pack creator** in the menu makes a texture pack from pictures you paint.

1. Type a name and choose the Minecraft version of the server the pack is for.
2. Select **Start**. The first pack for a version takes up to a minute: Blockyard gets
   that version's pictures from Mojang. The host needs internet access for this step.
3. Select a block or item picture. Use **Find** to search by name.
4. Paint it. **Pencil** paints a square, **Eraser** makes it see-through, **Fill** paints
   an area, **Pick** takes a colour from the picture. **Line** and **Box** draw shapes.
   **Lighter** and **Darker** shade the squares you rub over. **Undo** takes back a step.
   "In the game" shows the picture nine times side by side and on a block.
5. Select **Save**. The picture now has a green border on the pack's page.
6. Select **Build the pack**. The pack goes into the library.
7. Choose the pack on a server page (see below) and restart the server.

To change the pack later, paint more pictures and select **Build the pack** again. The
new build takes the place of the last one on every server that uses it, from that
server's next start. Players get the new pictures when they join again.

**Remove my picture** on a picture's page brings the game's own picture back.
**Delete** removes the pack from the creator. A pack that was built stays in the library.

More in the painter:

- **Mirror left and right** paints both halves at once.
- The arrows move the whole picture; what leaves on one side comes back on the other.
  Use them to bring a block's edges to the middle and paint them to fit.
- **Flip** and **Turn** change the whole picture. **Change every colour** and **Lighter
  or darker** recolour it.
- **How solid the paint is** makes see-through paint, for glass and ice.
- **Squares on a side** makes the picture finer: 32, 64 or 128 squares in place of the
  game's 16. The block stays the same size in the game.
- Keys: B pencil, E eraser, G fill, I pick, L line, R box, U lighter, D darker, Ctrl+Z
  undo, Ctrl+Shift+Z redo, Ctrl+S save, Q grid, M mirror, [ and ] paint less or more
  solid, the arrow keys move the picture, F and V flip, T turn.
- **Keyboard shortcuts** under the tools lists every key. Select a key, then press the
  new one. Backspace sets none; Esc keeps the old one. A key that another action had
  moves to the new action. The choice is kept in that browser (not in the account), so
  another computer starts with the first keys. "Back to the first keys" undoes all.

Moving pictures (water, lava, fire) and large pictures are not offered yet.

#### Paint in GIMP or another program

The page **How texture packs work** (linked on every creator page) explains this to the
person who paints, with the GIMP settings. In short:

1. Get the pictures out. **Download** on a picture's page gives that picture as a PNG.
   **Download all pictures (zip)** on the pack's page gives every block and item picture
   in the folders a pack uses, with your own pictures where you made some.
2. Paint in the program. Keep the picture square and keep its file name. Export as PNG.
3. Bring them back:
   - On a picture's page, choose the PNG and select **Upload**. The file's name does not
     matter there.
   - On the pack's page, choose **Blocks** or **Items**, then choose one or more PNG
     files and select **Upload pictures**. `stone.png` goes to the picture `stone`.
   - Or zip the folder you downloaded and upload the zip. Pictures that were not
     changed are left alone.
4. The page says how many pictures were taken and names each file that was not used,
   with the reason.
5. Select **Build the pack**.

A picture may be the game's size or 2, 4 or 8 times as fine, up to 128 by 128 pixels.
One upload may hold 300 files and 24 MB.

The game files are kept in the `vanilla` folder of the data directory, up to 45 MB a
version. You can delete that folder while Blockyard is stopped. Blockyard fetches a
version again when a pack needs it.

### Use a pack on a server

One-time setup (parent), in **Settings**, part **Network**:

1. Set **Address for friends** to the host name or IP address friends use.
2. Set **File port** to a free TCP port, for example 8123.
3. Forward that one port on the router to the host, like the server ports.

Do not forward the portal's own port. The file port serves pack files only.

Then, on a server page, part **Texture pack**:

1. Select a pack from the library.
2. Select **Players must accept the pack to play** if you want that.
3. Select **Save**, then restart the server.

The page shows the link that players' games use. If it shows a warning instead, the
address or the file port is not set, or the port could not be opened.

If a player at home cannot get the pack but friends outside can, the router does not let
inside devices reach its own outside address. Use a host name that resolves to the host's
inside address at home.

## Add-ons

The **Add-ons** page is the family library of plugins (for Paper servers) and mods (for
Fabric servers). Vanilla servers take none.

For a server manager:

1. Open **Add-ons**, then **Ask for an add-on**.
2. Search. Choose "Paper servers" or "Fabric servers" and, if you like, the Minecraft
   version of your server.
3. Choose a version of the add-on and write why you want it.
4. Wait for a parent. The request shows under "Waiting for a parent".
5. When it is in the library, open your server. Under **Add-ons**, choose it and select
   **Add**.
6. Restart the server. An add-on is added or removed only when the server starts.

For a parent:

1. Open **Add-ons**. Requests are at the top, with the reason, the download count, the
   licence, the file and the Minecraft versions.
2. Read the project page on modrinth.com (the page shows its address).
3. Select **Approve** or **Decline**. Approve downloads the file, checks it and puts it in
   the library.
4. To remove an entry from the library and from every server, select **Take out**. Servers
   drop it at their next start.

Notes:

- A parent can also put a request in the list (**Find an add-on**), then approve it.
- A new version of an add-on is a new request.
- Many mods for Fabric need the Fabric API mod. Ask for it as well.
- An add-on made for another Minecraft version can stop the server from starting. The
  server page then shows a problem; remove the add-on and start again.
- Blockyard needs to reach `api.modrinth.com` and `cdn.modrinth.com` from the host. The
  library that is already there works without them.
- The pack creator needs to reach `piston-meta.mojang.com` and `piston-data.mojang.com`
  the first time a Minecraft version is used. Versions that were used before work
  without them.
- If the server page says a library file is missing on the host, take the add-on out of
  the library and approve a new request for it.

## Accounts

- Add accounts on **People** (parent only). Give the username and password to the person.
- A **parent** manages accounts and reads the audit log. A **server manager** cannot open
  those pages.
- Anyone can change their own password on **Your account**. It asks for the current one.
- A parent sets a new password for another account on that person's page. That ends the
  person's sessions on every device.
- **Disable** stops an account from signing in and ends its sessions at once. Nothing is
  deleted, and **Enable** reverses it. Accounts are never deleted, so the audit log keeps its
  meaning.
- Blockyard refuses to disable your own account or the last active parent.

## Password recovery

On the host:

```sh
./bin/blockyard passwd -data /path/to/data <username>
```

It asks for the new password twice (or reads one line from standard input when piped), ends
that account's sessions, and records `user.password` by `host command` in the audit log.

If a parent account is locked by the sign-in throttle, wait 15 minutes or restart Blockyard:
the throttle is kept in memory.

## Data and backups

Everything is in the data directory:

| File | Contents |
|---|---|
| `blockyard.db` | Accounts (password hashes), sessions, the audit log, the settings, the list of servers and the chat archive |
| `blockyard.db-wal`, `blockyard.db-shm` | SQLite's write-ahead log. They belong to the database |
| `addons/` | The library's files, one per approved add-on, named by their SHA-512. Back it up with the database |

The worlds are **not** in the data directory. Each one is a Docker volume
(`docker volume ls --filter name=blockyard-`). Backups of worlds from the portal are
planned; until then use `docker run --rm -v <volume>:/data -v "$PWD":/out alpine tar czf
/out/world.tgz -C /data .` with the server stopped.

To back up the database, stop Blockyard and copy the directory. Or, while it runs:

```sh
sqlite3 /path/to/data/blockyard.db ".backup /path/to/backup.db"
```

A database written by a newer Blockyard is refused by an older one, with a message that
names both schema versions.

## Health check

`GET /healthz` answers `200 ok` when the database answers and `503` when it does not. It
needs no sign-in and shows nothing else.

## Logs

Blockyard writes JSON lines to standard error. They never contain passwords, session
tokens or text typed into the username box.
