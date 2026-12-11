# Roadmap

**Nothing on this page is built.** It records the plan and the decisions already made, so
later work starts from them. When a part ships, its description moves to the other docs and
leaves this page.

## Goal

A 13-year-old creates, changes and removes the family's Minecraft servers and their mods
from the portal, with no account on the host. A parent sets limits and can review what was
done and what was said.

## Planned layers

### 1. Minecraft servers: what is left

Servers, parent limits and the deleted-servers page are built; see
[operations.md](operations.md). Still planned:

- A console: send a command to a running server, and see the log update live.
- Forge and NeoForge server types.
- A full start, a join and the allow-list sync checked on a home network (the checklist is
  in [operations.md](operations.md)).

### 2. Chat archive

The reason Blockyard exists rather than an off-the-shelf panel.

- Blockyard follows each server's log, stores every line in its own database, and extracts
  the messages: who, which server, when, what.
- The archive is outside the server's folder. The kid cannot read, edit or delete it.
  Deleting a server keeps its history.
- A parent-only page shows the messages with search, filters by player and server, and
  word alerts.
- **Coverage is shown honestly per server.** What a server logs depends on its type:

  | Server type | Public chat | Private messages (`/msg`, `/tell`) |
  |---|---|---|
  | Paper | Logged | Logged: Paper logs every player command by default |
  | Fabric, Forge, NeoForge | Logged | Not logged by Fabric itself (tested on 1.21.4). Only with a command-logging mod that Blockyard adds and locks. To be verified per mod |
  | Vanilla | Logged | Not logged (tested on 1.21.4) |
  | Bedrock dedicated server | Not logged by the server | Not logged |

  A parent setting decides whether the kid may create server types with incomplete
  coverage. The default allows only full coverage.
- Signs, books and renamed items are also ways to pass text. Capturing them is a later
  step and will be listed in the coverage table when it exists.
- Chat in other apps (Discord and similar) never passes through the server and cannot be
  seen.

### 3. Bedrock players

- **Decision:** Bedrock players (consoles, phones, tablets) join a Java server through
  Geyser and Floodgate, which Blockyard installs on a Paper server on request. Their chat
  then lands in the same log as everyone else's.
- Open point: the image fills the allow list from Java Edition profile names. Bedrock
  players need Floodgate's own allow-list command, so this waits for the console.
- A native Bedrock dedicated server does not write chat to its log, and the scripting hook
  that could capture it is still a pre-release API. Blockyard will offer native Bedrock
  servers only when a parent allows server types without chat logging, and will label them
  "chat not logged".

### 4. Mods and backups

- **Decision: a family add-on library that a parent approves.** A server manager installs
  only what is in the library.
  - An entry is one exact file: a plugin (Paper) or a mod (Fabric), its version, its
    checksum, the server types and Minecraft versions it fits, and a short note on what it
    does. Blockyard downloads the file once, checks the checksum, and keeps its own copy.
  - A server manager can search Modrinth and **ask for** an add-on, with a reason. A parent
    sees the request with the facts (what it is, who made it, how many use it, its licence)
    and approves or declines it. Both steps are in the audit log.
  - A new version is a new request. A parent can mark an entry "updates allowed" to skip
    that.
  - Only a parent can upload a file that is not on Modrinth.
  - Add-ons that change chat (private channels, voice, chat formatting) can hide messages
    from the archive. The request page says so, and the server's chat coverage changes
    when one is installed.
- Add and remove library add-ons on a server; the change applies at the next restart.
- A backup before every change that can lose data (delete, version change, mod change),
  scheduled backups, restore, and world upload and download.

### 5. Voice (later)

- Minecraft Java has no voice chat of its own. Voice in a game is either an outside app,
  which the server cannot hear, or the Simple Voice Chat mod, whose audio passes through the
  server.
- **Decision:** when voice is supported, it is only through Simple Voice Chat on a
  Blockyard server.
- Plan: capture each player's audio on the server, transcribe it on the host, classify the
  transcript with a model that runs on the host, and keep the transcript plus a short audio
  clip around anything flagged. Everything else is discarded. No audio leaves the house.
- The archive stores each entry with its source (chat, command, voice transcript), so voice
  adds a source and not a second system.

### Also planned

- Run Blockyard as a service at boot (launchd on macOS), with a documented install.
- A way for friends to connect that does not need port forwarding.

## Before this goes live with other people's children

Tell the friends' parents that chat on these servers is logged and that a parent can read
it. Get their agreement before any voice capture: recording other people's children has
legal weight that differs by place.
