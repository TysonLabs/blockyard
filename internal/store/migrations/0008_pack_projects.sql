-- The pack creator: packs that are painted in the portal. A project is the
-- work; "build" turns it into a pack of the library.
CREATE TABLE pack_projects (
  id           INTEGER PRIMARY KEY,
  name         TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 60),
  description  TEXT NOT NULL,
  version      TEXT NOT NULL,     -- the Minecraft version it is painted for
  format       INTEGER NOT NULL CHECK (format > 0),  -- that version's pack format
  pack_id      INTEGER REFERENCES packs(id),         -- the last build, if any
  created_by   INTEGER REFERENCES users(id),
  created_name TEXT NOT NULL,
  created_at   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL,
  deleted_at   INTEGER
) STRICT;

-- One painted picture: a PNG that Blockyard wrote itself, in place of the
-- game's picture at that path.
CREATE TABLE pack_textures (
  project_id INTEGER NOT NULL REFERENCES pack_projects(id),
  path       TEXT NOT NULL CHECK (length(path) BETWEEN 1 AND 200),
  png        BLOB NOT NULL CHECK (length(png) BETWEEN 1 AND 262144),
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (project_id, path)
) STRICT;
