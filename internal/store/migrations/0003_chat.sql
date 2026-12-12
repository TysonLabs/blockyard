-- The chat archive: what players said and did on every server, read from
-- the servers' console logs. It lives here, outside every server's own
-- files, so nobody who manages a server can change it.

CREATE TABLE chat_events (
  id        INTEGER PRIMARY KEY,
  server_id INTEGER NOT NULL REFERENCES servers(id),
  -- Unix nanoseconds: the time the container runtime recorded for the line.
  at_ns     INTEGER NOT NULL,
  kind      TEXT NOT NULL CHECK (kind IN ('chat','private','action','command','join','leave','refused','console')),
  player    TEXT NOT NULL,
  target    TEXT NOT NULL,
  body      TEXT NOT NULL
) STRICT;

-- Reading the same log line twice (after a restart, for example) stores it once.
CREATE UNIQUE INDEX chat_events_once ON chat_events(server_id, at_ns, kind, player, target, body);
CREATE INDEX chat_events_newest ON chat_events(at_ns DESC, id DESC);

CREATE TRIGGER chat_events_no_update BEFORE UPDATE ON chat_events
BEGIN
  SELECT RAISE(ABORT, 'chat_events is append-only');
END;

CREATE TRIGGER chat_events_no_delete BEFORE DELETE ON chat_events
BEGIN
  SELECT RAISE(ABORT, 'chat_events is append-only');
END;

-- How far each server's log has been read.
CREATE TABLE chat_cursors (
  server_id  INTEGER PRIMARY KEY REFERENCES servers(id),
  at_ns      INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
) STRICT;

-- Words a parent wants pointed out.
CREATE TABLE watch_words (
  word       TEXT PRIMARY KEY COLLATE NOCASE,
  created_at INTEGER NOT NULL
) STRICT;
