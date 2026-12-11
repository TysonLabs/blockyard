# Blockyard

Blockyard is a self-hosted web portal that lets a kid run the family's Minecraft servers
without an account on the machine that hosts them. A parent sets the limits. The kid works
inside them. Everything the kid does in the portal is written to an audit log that only a
parent can read.

It is built for one house: a Mac mini (or any always-on machine) on the home network, one or
two parents, one or more kids who want new servers and mods all the time.

## Status

Early. This build has the foundation only:

- First-run setup with a one-time code printed on the host.
- Accounts with two roles: **parent** and **server manager**.
- Sign-in with a throttle on wrong passwords, sessions, sign-out.
- A parent-only People page (add an account, set a password, disable, enable).
- A parent-only, append-only audit log.

Minecraft server management, the chat archive and mod installs are **not built yet**. The
plan is in [docs/roadmap.md](docs/roadmap.md).

## Quick start

You need Go 1.26 or newer. Node is needed only to change styles.

```sh
make build
./bin/blockyard serve            # listens on :8080, data in ./data
```

Blockyard prints a setup code on its first start. Open `http://<host>:8080/setup`, enter the
code, and create the first parent account. Then add an account for your kid on the People
page.

Locked out? On the host: `./bin/blockyard passwd <username>`.

## Keep it on your home network

Blockyard is made for a LAN. Do not forward its port from your router and do not put it on
the public internet. The reasons, and what Blockyard does and does not protect against, are
in [docs/security.md](docs/security.md).

## Documentation

Start at [docs/README.md](docs/README.md).

## License

MIT. See [LICENSE](LICENSE). Third-party files: [docs/third-party.md](docs/third-party.md).
