-- Parent settings: one row per changed setting. A missing row means the
-- default in store.DefaultSettings.
CREATE TABLE settings (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

-- One row per Minecraft server. A deleted server keeps its row (and its
-- world, until a parent purges it), so the audit log keeps its meaning.
CREATE TABLE servers (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    name         TEXT NOT NULL,
    kind         TEXT NOT NULL CHECK (kind IN ('paper', 'fabric', 'vanilla')),
    version      TEXT NOT NULL,
    memory_mb    INTEGER NOT NULL CHECK (memory_mb > 0),
    port         INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
    motd         TEXT NOT NULL,
    difficulty   TEXT NOT NULL CHECK (difficulty IN ('peaceful', 'easy', 'normal', 'hard')),
    mode         TEXT NOT NULL CHECK (mode IN ('survival', 'creative', 'adventure')),
    max_players  INTEGER NOT NULL CHECK (max_players BETWEEN 1 AND 100),
    allow_list   TEXT NOT NULL DEFAULT '',   -- player names, one per line
    operators    TEXT NOT NULL DEFAULT '',   -- player names, one per line
    desired      TEXT NOT NULL DEFAULT 'stopped' CHECK (desired IN ('stopped', 'running')),
    created_by   INTEGER REFERENCES users(id),
    created_at   INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL,
    deleted_at   INTEGER,                    -- NULL = live
    purged_at    INTEGER,                    -- NULL = the world still exists
    CHECK (deleted_at IS NOT NULL OR purged_at IS NULL),
    CHECK (deleted_at IS NULL OR desired = 'stopped')
) STRICT;

-- Two live servers never share a name or a port. A deleted server frees both.
CREATE UNIQUE INDEX servers_live_name ON servers (name COLLATE NOCASE) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX servers_live_port ON servers (port) WHERE deleted_at IS NULL;
