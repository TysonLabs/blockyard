-- Accounts, sessions and the audit log.

CREATE TABLE users (
  id            INTEGER PRIMARY KEY,
  -- Lowercase, [a-z0-9_-]{3,32}: normalised and checked in Go before every
  -- write and lookup, so byte equality is the only equality.
  username      TEXT    NOT NULL UNIQUE,
  display_name  TEXT    NOT NULL,
  role          TEXT    NOT NULL CHECK (role IN ('parent', 'manager')),
  password_hash TEXT    NOT NULL,
  disabled      INTEGER NOT NULL DEFAULT 0 CHECK (disabled IN (0, 1)),
  created_at    INTEGER NOT NULL, -- unix milliseconds, UTC
  updated_at    INTEGER NOT NULL
) STRICT;

CREATE TABLE sessions (
  token_hash   BLOB    NOT NULL PRIMARY KEY, -- SHA-256 of the cookie value
  user_id      INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  csrf_token   TEXT    NOT NULL,
  created_at   INTEGER NOT NULL,
  last_seen_at INTEGER NOT NULL,
  expires_at   INTEGER NOT NULL -- absolute end, never extended
) STRICT, WITHOUT ROWID;

CREATE INDEX sessions_user ON sessions (user_id);

-- Append-only. A row is written in the same transaction as the change it
-- records. actor_id is NULL for actions with no signed-in user (setup, a
-- failed sign-in, the host command line).
CREATE TABLE audit_log (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  at         INTEGER NOT NULL,
  actor_id   INTEGER REFERENCES users (id),
  actor_name TEXT    NOT NULL,
  action     TEXT    NOT NULL,
  target     TEXT    NOT NULL DEFAULT '',
  detail     TEXT    NOT NULL DEFAULT ''
) STRICT;

CREATE TRIGGER audit_log_no_update BEFORE UPDATE ON audit_log
BEGIN
  SELECT RAISE(ABORT, 'audit_log is append-only');
END;

CREATE TRIGGER audit_log_no_delete BEFORE DELETE ON audit_log
BEGIN
  SELECT RAISE(ABORT, 'audit_log is append-only');
END;
