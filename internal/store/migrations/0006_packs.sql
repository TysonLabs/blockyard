-- The family's resource packs ("texture packs"). A pack is a zip file
-- that players' games download, so an imported one waits for a parent.
CREATE TABLE packs (
  id           INTEGER PRIMARY KEY,
  name         TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 60),
  description  TEXT NOT NULL,
  format       INTEGER NOT NULL,   -- pack format of pack.mcmeta, 0 = a range only
  min_format   INTEGER NOT NULL,
  max_format   INTEGER NOT NULL,
  source       TEXT NOT NULL CHECK (source IN ('import','creator')),
  sha1         TEXT NOT NULL CHECK (length(sha1) = 40),    -- what the game checks
  sha256       TEXT NOT NULL CHECK (length(sha256) = 64),  -- the stored file's name
  size         INTEGER NOT NULL CHECK (size > 0),
  files        INTEGER NOT NULL CHECK (files > 0),
  status       TEXT NOT NULL CHECK (status IN ('pending','approved','declined','retired')),
  created_by   INTEGER REFERENCES users(id),
  created_name TEXT NOT NULL,
  decided_name TEXT NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL,
  decided_at   INTEGER,
  CHECK ((status = 'pending') = (decided_at IS NULL))
) STRICT;

-- One live entry for one file.
CREATE UNIQUE INDEX packs_live_file ON packs(sha256) WHERE status IN ('pending','approved');
