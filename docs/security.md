# Security

## Who Blockyard defends against

Blockyard is made for one house. The design assumes:

- **The kid is curious and has time.** They hold a real account, sit on the same network as
  the host, and may try to open parent pages, guess a parent's password, or hide what they
  did. Most controls here exist for this case.
- **Friends type text.** Later builds show chat from the kid's friends to a parent. Any text
  that comes from a player or a person is shown as text and never run as code.
- **The host is the parent's.** Whoever can run commands on the host, or read the data
  directory, controls Blockyard. The kid must have no such account.
- **The internet is out of scope.** Blockyard is not hardened for exposure to the public
  internet. Do not forward its port. It has no TLS of its own; on a LAN it runs over plain
  HTTP, so someone who can capture traffic on your network could read a session cookie.

## Accounts and passwords

- Two roles. A **parent** manages accounts and reads the audit log. A **server manager**
  cannot open those pages. The role is checked on every request, from the database.
- Passwords are 10 to 128 characters and are stored as Argon2id hashes (64 MiB, 3 passes).
  At most two hashes run at once, so sign-in cannot be used to exhaust the host's memory.
- Usernames are lowercase letters, digits, `-` and `_`, 3 to 32 characters. Sign-in
  lowercases what you type.
- The first account is created at `/setup` with a one-time code printed on the host. See
  [operations.md](operations.md).

## Sign-in

- Every failed sign-in gives the same page: an unknown username, a wrong password and a
  disabled account cannot be told apart, and each costs the server the same work.
- Wrong passwords are limited in a 15-minute window:

  | Limit | Count | Purpose |
  |---|---|---|
  | Per account and address | 5 | Stops quick guessing. A parent on another device is not locked out |
  | Per account, all addresses | 30 | Guessing from many addresses still stops |
  | Per address, all accounts | 60 | One device cannot try every account |

  While a limit is reached, attempts are refused without checking the password. A correct
  password does not reset the per-account or per-address counts.
- An attempt counts from the moment its check starts, not when it fails. Many guesses sent
  at the same time therefore cannot pass the limits together.
- The limits are kept in memory. A restart clears them.
- Changing your own password asks for the current one, under the same limits. A browser
  left signed in is not enough to take over an account.

## Sessions

- A session is a random 256-bit token in an `HttpOnly`, `SameSite=Lax` cookie. The database
  stores only its SHA-256 hash.
- A session ends 30 days after sign-in, or after 7 days without use.
- Disabling an account, or setting its password, ends its sessions at once. When you change
  your own password, your other sessions end and the one you are using stays.
- A password change wins over requests that were already running. A sign-in that was
  checked against the old password gets no session, and an own-password change sent from a
  session that has just been ended is refused.
- A session whose row cannot be read (a database error) is refused with an error page. It
  is never treated as "signed in" or silently as "signed out".

## Forms

- Every signed-in form carries a per-session CSRF token, checked in one place for every
  route (`guard` in `internal/web/server.go`).
- The forms with no session yet (sign-in, setup) rely on the browser's `Sec-Fetch-Site` and
  `Origin` headers: a cross-site post is refused.
- A posted form is capped at 64 KiB.

## Pages

- Content Security Policy: scripts, styles, fonts and images load only from Blockyard
  itself. Inline scripts and styles are blocked. Nothing loads from a CDN.
- The policy allows `'unsafe-eval'` because Alpine.js needs it. For that reason no template
  puts page data inside an Alpine expression: data goes into `data-*` attributes, which the
  template engine escapes, and the expression reads `$el.dataset`. See [ui.md](ui.md).
- Pages cannot be framed, and are sent with `Cache-Control: no-store`.

## Servers

- **The Docker socket is the host.** Blockyard holds it; the portal's pages never pass
  anything from a person to Docker except the fields below. A server manager gets no shell,
  no file access and no container options.
- What a server manager chooses, and how it is bounded before it reaches a container:

  | Field | Bound |
  |---|---|
  | Name | 3 to 40 characters from a fixed set. Never reaches the container |
  | Type | One of three fixed values, and only the types a parent allows |
  | Version | `LATEST` or digits and dots |
  | Memory | From the floor (1024 MB) to the parent's limit |
  | Message in the server list | One line, at most 59 characters, no `$`, `\` or control characters |
  | Players, operators | Java Edition name grammar, at most 100 each |
  | Game mode, difficulty, player count | Fixed values and a range |

  They are passed as environment variables through the Engine API. No shell reads them.
- The container image, the port range and every limit are parent settings.
- **Limits are checked where the change is written**, in one database transaction: two
  starts sent together cannot both pass "servers running at once".
- Servers always run in online mode with the allow list enforced. A server manager cannot
  turn either off from the portal.
- **A server manager cannot destroy a world.** Delete only stops and hides a server. Only a
  parent can remove the world.
- **Log lines are untrusted text.** They contain what players type. Pages show them as
  text; terminal escape codes and control characters are removed first.
- When Docker does not answer, a server's state is shown as Unknown, never as Stopped.
- Not covered yet: an operator can change the allow list from inside the game with
  `/whitelist`. The next start puts the lists back to what the page says. On a Paper server
  the command is in the chat archive.

## Chat archive

- **Only a parent can read it.** The page, the filters and the watch words are parent
  routes. The server page tells the server manager that chat is recorded.
- **Nobody can change it.** The database refuses every UPDATE and DELETE on the archive.
  It is not inside any server's files, and it stays when a server or its world is deleted.
- **What is recorded** depends on what the server writes to its log:

  | Server type | Public chat, `/me`, joins, leaves, refused joins | Private messages (`/msg`, `/tell`, `/w`, `/teammsg`) and other commands |
  |---|---|---|
  | Paper | Yes | Yes |
  | Fabric, Vanilla | Yes | **No** |

  The Chat page names every server that does not record private messages. A parent
  decides in Settings whether such servers may exist; the default is no.
- **A player cannot forge another player's line.** Chat is one line, the server writes the
  real name first, and the reader only accepts the patterns at the start of a line.
- **Chat text is untrusted.** Pages show it as text.
- **Network addresses of players are not stored**, although the log contains them.
- **Not recorded:** signs, books, renamed items; chat in a plugin's own channels or in a
  format a plugin changes; voice; anything in other apps (Discord and similar).
- **A server operator can write to the log** (for example with `/say`), but only as the
  console or as themselves.
- **Gaps.** Lines are read from the container's log, which exists as long as the
  container. Blockyard reads the rest of the log before it removes a container. A line can
  be lost only if the container is removed outside Blockyard (`docker rm`) or its log
  passes 60 MB while Blockyard is not running.
- Watch words are a help for reading, not a filter: they match plain text only, and a
  child who wants to avoid one can.
- Tell the other children's parents. See [roadmap.md](roadmap.md).

### Chat review

- **Where chat goes.** The new chat lines (server name, player name, text) go to the model
  address that a parent typed, over plain `http` or `https`, and nowhere else. Use a model
  on the host or in your home. Blockyard sends no key with the request, so a paid service
  on the internet does not work by accident.
- **Notifications leave the home.** They go to the ntfy server the parent chose
  (`ntfy.sh` unless changed). A notification holds the severity and a count of lines. It
  holds the model's summary only when a parent turned that on. It never holds a chat line
  or a player's name, unless the model put one in its summary.
- **The topic is a password.** Anybody who knows the ntfy topic can read its
  notifications and send false ones. Use a long random topic. The audit log records that
  the settings changed, not the topic.
- **Only a parent** can read the page, change the settings, start a review or run a test.
  The settings change is in the audit log.
- **Chat text is an attack on the model.** A player can write a line that tells the model
  to answer "nothing found". The question tells the model to treat chat as data, and a
  line that breaks the model's answer is shown to the parent instead of stopping the
  review. A model can still be talked round, and it also makes plain mistakes in both
  directions. Chat review is a help, not a guarantee: the archive and the watch words do
  not depend on it.
- **A review that does not work is said out loud.** A model that is down or an answer
  that cannot be read is a failed run, never a clean one. Three failed runs in a row
  send a notification and put a red notice on the parent's first page.
- **Limits.** While nobody writes chat, nothing is sent, so a model that is down is
  noticed with the next chat, and the notification comes after three tries (15 minutes at
  the default interval). Without a topic there is no notification at all, only the page.
- The model's words are shown as plain text. The pages do not run them.

## Game settings

The rule: a server manager may change anything about the game, also in ways that break
the server, but not the parent's controls.

Closed to everybody on this page, and sent with a fixed value at every start:

| Key | Fixed value | Why |
|---|---|---|
| `online-mode` | `true` | A player is who the name says. Without it the allow list and the chat archive's names mean nothing |
| `white-list`, `enforce-whitelist` | `true` | Only listed players join |
| `enforce-secure-profile` | `true` | Chat is signed by its writer |
| `accepts-transfers` | `false` | No other server sends players here |
| `enable-query`, `enable-jmx-monitoring` | `false` | No extra network doors |

Closed without a fixed value (the image or Blockyard owns them): `server-port`,
`server-ip`, `enable-rcon`, `broadcast-rcon-to-ops`, every `rcon.*`, `query.*`,
`management-server-*` and `text-filtering-*` key, `op-permission-level`,
`function-permission-level`, `prevent-proxy-connections`, `level-name`.

Behind a parent's switch, off by default:

- **Command blocks.** A command block runs any command. It can print a line that looks
  like chat from another player, and the chat archive would record it as chat.
- **Resource pack links.** A typed download link that the server offers to every
  player's game. A pack from the family library needs no switch; see Texture packs.
  Only `https` addresses are accepted.

How it is enforced:

- Values are checked by type: a switch, a whole number in a range, one of a list, or text
  that matches a pattern. An extra line is plain printable text without line breaks.
- The lines reach the server in a fixed order with the closed keys last, and the last
  line wins. See architecture.md.
- Every change is in the audit log with the old and the new value.
- Closing a switch later sends the default again at the next start. The stored value is
  kept for when the switch opens again.

Limits:

- This covers `server.properties`. Plugins and mods have their own files, which the
  portal does not edit. An approved add-on can still change the game, including chat.
- An operator can run `/whitelist off` or `/op` inside the game. On Paper that command is
  in the chat archive. The allow list is set again from the page at the next start.

## Texture packs

A pack is somebody else's file, and later every player's game will show its pictures and
play its sounds.

- **Who decides.** A pack that a server manager imports waits for a parent. The pack page
  shows the pictures, plays the sounds and lists every file, so a parent can look before
  approving. A parent's own import needs no second step.
- **What a pack may not hold.** Programs, scripts, installers, web pages (also `.svg`)
  and other archives. A zip with one is refused, with the file's name. Other files that
  the game does not read are accepted, because real packs are full of them (licence
  files, model files of mods, a Mac's `.DS_Store`). All of a sample of 60 popular packs
  pass the check.
  Blockyard never serves such a file by itself.
- **Handling.** Blockyard never unpacks a pack to disk and never runs anything from it.
  Names with `..`, a leading `/`, a backslash or control characters are refused. Entries
  are read with a size limit, so a zip that unpacks to a huge size costs nothing.
- **Showing.** A picture or sound goes to the browser with a fixed type and a policy that
  lets it run nothing. Names and descriptions from a pack are escaped like all text.
- **Limits.** 250 MB a pack (the game's own limit), 20,000 files, 100 packs, 10 waiting.

### The pack creator

- **No approval step.** A pack built in the creator is in the library at once. Every
  file in it is a picture that Blockyard decoded and wrote again itself, at a path the
  game has, plus a `pack.mcmeta` that Blockyard wrote. No byte in it comes from a file
  that somebody uploaded: an uploaded picture is decoded and written again, like a
  painted one. A parent can look at it on the pack page and take it out.
  A new build of the same pack is a new library pack; it does not return to a server
  that a parent took it off.
- **What comes in** is a PNG, from the painter or from a file. It is refused unless it
  decodes as a square PNG of a size its texture takes: the game's, or 2, 4 or 8 times
  as fine, at most 128 by 128. The size is read before the picture is decoded. Only the
  pixels are kept.
- **What a picture shows is not checked.** A person can paint anything, and with an
  upload can put any small picture on a block. Players of a server see it. A parent
  sees every picture on the pack's page in the library.
- **Uploads.** One upload: at most 300 files and 24 MB. A zip: at most 6,000 entries
  are looked at, an entry over 256 KB is skipped, and at most 96 MB are read out of the
  zips of one upload. A zip is never unpacked to the disk; an entry's name is used only
  to find the game's picture it is meant for. File names are shown as plain text.
- **Where a picture can go.** Only to a block or item picture that the chosen version's
  game file has. The path is checked against a fixed pattern and then against the file.
- **Outbound.** Blockyard fetches the game file from Mojang (`piston-meta.mojang.com`,
  `piston-data.mojang.com`), over HTTPS, without redirects, with size limits, and keeps
  it only when its SHA-1 is the one Mojang's version list leads to. The version a person
  names must be a release in that list. The game file is never run and never served;
  only single pictures go to signed-in users.
- **Mojang's pictures stay Mojang's.** They are not part of Blockyard and not in this
  repository. Each host fetches them from Mojang for its own use.
- **Limits.** 30 packs in the creator, 2,500 painted pictures a pack, 256 KB a picture.

### The public file listener

Players' games fetch a pack from the **File port**. A parent forwards that one port on the
router, so this listener is reachable from the internet. The portal is not, and must not
be.

- It serves one thing: a pack that is in the library, to whoever asks for it by its
  link. The link holds 16 random bytes. Nobody can list packs or guess a link.
- A pack that waits for a parent, was declined or was taken out is not served.
- It has no sign-in, no cookie, no form and no script. Besides packs it serves join
  pages (below). A request for any other path, also a path of the portal, gets "not
  found".
- Anybody who has a link can download that pack for as long as it is in the library.
  A link is not a secret that protects anything else: treat an approved pack as public.
- The link is plain `http`. Somebody on the network path can see which pack is fetched
  and can change it in transit. The game checks the pack's SHA-1, which it gets over the
  game's connection, and refuses a changed file.
- It is off until a parent sets a file port. Port 0 turns it off again at once.

### Join pages

A join page tells friends how to get on one server. It is on the public file listener.

- **A parent's switch.** "Allow join pages" in Settings is off on a new install. With the
  switch off, no page can be made and every existing link answers "not found" at once.
- **Who makes one.** A server manager, for one server, on the server page. Publishing
  and removing are in the audit log.
- **What a page shows:** the server's name, the address for friends with the server's
  port, the Minecraft version, the mods a player's game needs (name, version, a link to
  the mod's Modrinth page), and whether the server offers a texture pack. It shows no
  person's name, no player list, no chat and no link into the portal.
- **Who can see it:** anybody who has the link. The link holds 16 random bytes; pages
  cannot be listed. Treat what a page shows as public. Removing the page ends the link;
  a new page gets a new link.
- **The page itself** is fixed HTML with one fixed stylesheet. It has no script, no form
  and no cookie, and its policy lets the browser load nothing else. Every value on it is
  escaped. It is marked "do not index".
- **The modpack file** (`.mrpack`) holds no mod. It lists, for each mod, the download
  link on `cdn.modrinth.com` and the checksums of the exact file a parent approved. It
  is made when the page is published, only if Modrinth still offers that exact file
  (same size and SHA-512). A launcher downloads the mods from Modrinth and checks them.
  Mods that only the server needs are left out.
- **Out of date.** When the server's version or mods change, the page shows no mods and
  hands out no modpack file until a server manager updates it.
- **Outbound.** Publishing asks Modrinth about each mod and asks Fabric
  (`meta.fabricmc.net`, HTTPS, no redirects) for the current loader version. A request
  to the public listener asks nobody anything.
- The page is plain `http`, like a pack link. Somebody on the network path could change
  what a friend sees, also the modpack file. A launcher checks each mod against the
  checksums in the file, not the file itself. Send the link to people you know.

Not checked: what the pictures show and what the sounds say. That is the parent's look.
A `.png` is not decoded, so a file that is not a real picture shows as a broken picture.

## Add-on library

A plugin or mod is a program. It runs inside the server's container with full access to
that server's world, its console and its network connections. The library exists so that
a parent decides which programs those are.

- A server manager cannot install a file. They can ask; only a parent's approval puts a
  file in the library, and a server takes files only from the library.
- A request holds the catalogue's own facts, fetched by Blockyard. The browser names a
  version id and nothing more.
- The parent approves **one exact file**. Blockyard keeps the file only when its size and
  SHA-512 are the ones shown in the request. A new version is a new request.
- Blockyard downloads only from `https://cdn.modrinth.com`, follows no redirect, and
  refuses a file over 64 MB.
- Blockyard serves its own stored copy to the servers. A later change on the catalogue
  does not change what runs.
- File names are restricted (see architecture.md), so a name cannot leave the add-on
  directory or add a second entry to the list.
- Request, approve, decline, retire, and add to or remove from a server are in the audit
  log.

What approval does **not** tell you:

- Blockyard does not inspect what a plugin or mod does. The download count and the licence
  are hints. Read the project page before you approve.
- **An add-on can hide chat.** Some add private channels, party chat or voice, or change
  the chat format. The chat archive reads the server's console; what an add-on keeps out
  of the console is not recorded. The request page says so.
- A container limits the damage to that server. It does not protect the server's own
  world or the players on it.

The limits (64 MB a file, 500 library entries, 50 waiting requests, 40 add-ons a server,
40 catalogue calls a minute) are safety bounds in the code, not settings.

## Audit log

- Append-only. The database refuses an update or a delete of a row (triggers), so not even a
  bug in Blockyard edits history.
- A row is written in the same transaction as the change it records. A change that fails
  leaves no row; a change that succeeds always has one.
- Recorded today: setup, sign-in, sign-out, failed sign-in, the moment a sign-in limit is
  reached, account create, disable, enable and password change (including from the host
  command line); server create, change, start, stop, restart, delete, restore and world
  removal; every settings change with the old and the new value; watch words added and
  removed; game settings with the old and the new value; pack import, approval, decline and removal; the pack a server offers; add-on request, approve, decline and retire; add-on added to or removed from a
  server.
- A failed sign-in records the account name only when that account exists, plus the
  address. Text typed into the username box for an unknown account is never stored, because
  people sometimes type a password there.
- Only a parent can open the audit log.

## What is not protected

- **No TLS.** See above. Put a TLS proxy in front and pass `-cookie-secure` if you need it.
  The proxy must pass the original `Host` header, or every form is refused as cross-site.
  Behind a proxy Blockyard sees one address for everyone, so the per-address sign-in limits
  apply to the whole house: five wrong guesses at an account lock it for every device.
- **Parents are equal.** Any parent can set another parent's password.
- **A parent's password is the whole defence** for parent pages. Use one the kid does not
  know and cannot see typed.
- **No two-factor sign-in.**

## Reporting a problem

Open an issue on GitHub. For a vulnerability, say only that you found one and ask for a
private way to send the details.
