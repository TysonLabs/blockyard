# Blockyard

Blockyard is a self-hosted web portal that lets a kid run the family's Minecraft servers
without an account on the machine that hosts them. A parent sets the limits. The kid works
inside them. Everything the kid does in the portal is written to an audit log that only a
parent can read.

It is built for one house: a Mac mini (or any always-on machine) on the home network, one or
two parents, one or more kids who want new servers and mods all the time.

## Status

Early. This build has:

- First-run setup with a one-time code printed on the host.
- Accounts with two roles: **parent** and **server manager**.
- Sign-in with a throttle on wrong passwords, sessions, sign-out.
- A parent-only People page (add an account, set a password, disable, enable).
- A parent-only, append-only audit log.
- **Minecraft Java servers in Docker containers**: create, change, start, stop, restart and
  delete, with the newest log lines on the page.
- **Parent settings**: how many servers may exist and run, memory per server, the network
  port range, and which server types are allowed.
- **Deletes keep the world.** Only a parent can restore a deleted server or remove its
  world for good.
- **A chat archive for the parent.** What players write on each server (public chat, and
  on Paper servers private messages too), who joined and left, and the commands players
  ran. Search, filters and watch words. Nobody can edit or delete it.
- **Chat review by a model in your home.** Every few minutes Blockyard sends the new chat
  lines to a language model that the parent chose, normally one on the host itself. The
  parent's page shows each batch: when it was sent, whether it worked, and what the model
  said. A finding, and a review that failed three times in a row, go to the parent's phone
  through ntfy.
- **A family add-on library.** A server manager searches Modrinth and asks for a plugin
  (Paper) or a mod (Fabric). A parent approves or declines. Servers can use only what is
  in the library, and Blockyard keeps its own checked copy of every file.
- **Game settings.** A server manager can change every line of a server's
  `server.properties`, except the lines that carry the parent's controls (who can join,
  signed chat, network doors). Command blocks and typed resource pack links need a parent's switch.
- **Texture packs.** Import a resource pack as a zip. Blockyard checks it and shows its
  pictures and sounds. A pack that a server manager imports waits for a parent. A server
  offers a library pack to its players; their games fetch it from a small public file
  listener.
- **Join pages.** With a parent's switch, a server manager publishes a page for a server
  that friends open from the internet: the address, the Minecraft version and, for a
  Fabric server, a modpack file that installs the mods a player's game needs. The page
  is on the public file listener, under a random link.
- **Pack creator.** Paint the game's block and item pictures in the browser and build a
  texture pack from them. Blockyard gets the game's own pictures from Mojang for the
  Minecraft version you choose. A pack built there is in the library at once. The painter
  shows the picture side by side and on a block while you paint. Pictures also go out to
  GIMP or another program and come back as PNG files or a zip, and a short guide in the
  portal explains how a pack works.

A console, Bedrock players and backups are **not built yet**. The
plan is in [docs/roadmap.md](docs/roadmap.md).

The server features are tested against a real Docker Engine with Paper 1.21.4: a full
start, the allow list and operator sync, stop, delete and purge. The add-on library is
tested against the real Modrinth catalogue with a plugin on Paper and a mod on Fabric:
request, approve, add, start with the add-on loaded, remove, start without it. A short checklist for a
new install is in [docs/operations.md](docs/operations.md).

## Quick start

You need Go 1.26 or newer, and Docker (Docker Desktop, OrbStack or Docker Engine) on the
host to run servers. Node is needed only to change styles.

```sh
make build
./bin/blockyard serve            # listens on :8080, data in ./data
```

Blockyard prints a setup code on its first start. Open `http://<host>:8080/setup`, enter the
code, and create the first parent account. Then:

1. Open **Settings**, accept the Minecraft EULA, and check the limits.
2. Add an account for your kid on **People**.
3. Your kid signs in and makes the first server.

On a Mac you can skip the build: `deploy/macos/blockyard-host install` downloads a
released build and runs it as a service. See [docs/operations.md](docs/operations.md).

Locked out? On the host: `./bin/blockyard passwd <username>`.

## Keep it on your home network

Blockyard is made for a LAN. Do not forward its port from your router and do not put it on
the public internet. The reasons, and what Blockyard does and does not protect against, are
in [docs/security.md](docs/security.md).

## Documentation

Start at [docs/README.md](docs/README.md).

## License

MIT. See [LICENSE](LICENSE). Third-party files: [docs/third-party.md](docs/third-party.md).
