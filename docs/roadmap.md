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
- Game rules (keep inventory, daylight cycle and the like) on the game settings page.
  They are commands, not lines of the settings file, so they need the same path as the
  console.
- An editor for the config files of plugins and mods.
- Forge and NeoForge server types.
- A full start, a join and the allow-list sync checked on a home network (the checklist is
  in [operations.md](operations.md)).

### 2. Chat archive: what is left

The archive, the parent page, filters and watch words are built; see
[operations.md](operations.md) and [security.md](security.md). Still planned:

- A count of new marked entries on the parent's first page, and "seen" marks.
- A notice to the parent (email or push) when a watch word appears.
- Private messages on Fabric servers, with a command-logging mod that Blockyard adds and
  locks. To be verified per mod.
- Signs, books and renamed items.
- A retention setting, and an export.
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

- **Built: the family add-on library.** A server manager searches Modrinth and asks; a
  parent approves one exact file; servers use only library entries. See
  [operations.md](operations.md) and [security.md](security.md).
- What is left for add-ons:
  - Parent upload of a file that is not on Modrinth.
  - "Updates allowed" on an entry, so that a new version needs no new request.
  - Dependencies: show what an add-on needs (for example the Fabric API) and ask for it in
    the same request.
  - A "chat coverage" mark on a server that runs an add-on known to add chat channels or
    voice.
  - Config files of plugins and mods.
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

### 6. Texture packs and files for friends

The pack library (import, checks, a parent's approval) is built.

- A public file listener: a second, small listener that serves only pack files and join
  pages under long random names, never the portal. It needs one port forward.
- Use a library pack on a server: Blockyard sets the pack's link and SHA-1 itself.
- A join page per server for friends: the address, the Minecraft version and, for a
  Fabric server, a modpack file (`.mrpack`) that installs the server's mods from Modrinth.
- A pack creator: paint block and item textures in the browser over the game's own, which
  Blockyard fetches from Mojang on the host. A pack made there needs no approval.

### Also planned

- Done: run as a launchd service on a Mac from a released build, with an update
  command. See [operations.md](operations.md). Still open: the same for Linux (systemd).
- A way for friends to connect that does not need port forwarding.

## Before this goes live with other people's children

Tell the friends' parents that chat on these servers is logged and that a parent can read
it. Get their agreement before any voice capture: recording other people's children has
legal weight that differs by place.
