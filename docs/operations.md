# Operations

For the parent who runs Blockyard.

## Install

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

Stop it with Ctrl-C or `SIGTERM`. It finishes open requests first (up to 15 seconds).

Running it as a service at boot (launchd on macOS) is not documented yet. See
[roadmap.md](roadmap.md).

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
| `blockyard.db` | Accounts (password hashes), sessions, the audit log |
| `blockyard.db-wal`, `blockyard.db-shm` | SQLite's write-ahead log. They belong to the database |

To back up, stop Blockyard and copy the directory. Or, while it runs:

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
