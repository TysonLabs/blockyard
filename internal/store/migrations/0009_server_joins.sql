-- A server's join page for friends, on the public file listener. The page
-- has a random name. "doc" is what was known when it was published (the
-- mods a player's game needs); "mark" names the server state it was made
-- from, so an older page does not hand out a modpack that no longer fits.
CREATE TABLE server_joins (
  server_id      INTEGER PRIMARY KEY REFERENCES servers(id),
  public_id      TEXT NOT NULL UNIQUE CHECK (length(public_id) = 32),
  doc            TEXT NOT NULL CHECK (length(doc) <= 262144),
  mrpack         BLOB CHECK (mrpack IS NULL OR length(mrpack) BETWEEN 1 AND 1048576),
  mark           TEXT NOT NULL,
  published_name TEXT NOT NULL,
  published_at   INTEGER NOT NULL
) STRICT;
