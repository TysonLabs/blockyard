# Roadmap

**Nothing on this page is built.** It records the plan and the decisions already made, so
later work starts from them. When a part ships, its description moves to the other docs and
leaves this page.

## Goal

A 13-year-old creates, changes and removes the family's Minecraft servers and their mods
from the portal, with no account on the host. A parent sets limits and can review what was
done and what was said.

## Planned layers

### 1. Minecraft servers

- Each server runs as a Docker container, so the kid never touches the host and a server
  cannot use more than its share. Java servers use the `itzg/minecraft-server` image.
- The kid can create, start, stop, restart and delete servers; choose the Minecraft version
  and the server type (Paper, Fabric, Forge, NeoForge, vanilla); edit common settings; use
  the console; manage the allow list and operators.
- **Parent limits**, set on a settings page, not in code: memory per server, how many
  servers may run at once, how many may exist, and the range of network ports servers may
  use. A new server gets a port from that range; the parent forwards the range on the
  router once.
- Every action is written to the audit log.
- Stopping a server gives it time to save the world before the container is removed.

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
  | Fabric, Forge, NeoForge | Logged | Only with a command-logging mod that Blockyard adds and locks. To be verified per mod |
  | Vanilla | Logged | Not verified. Treated as not logged until tested |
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
- A native Bedrock dedicated server does not write chat to its log, and the scripting hook
  that could capture it is still a pre-release API. Blockyard will offer native Bedrock
  servers only when a parent allows server types without chat logging, and will label them
  "chat not logged".

### 4. Mods and backups

- Search Modrinth, add and remove mods, plugins and modpacks that match the server's type
  and version.
- An optional parent setting: new mods need a parent's approval.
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
