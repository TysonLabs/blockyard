-- The family add-on library. A server manager installs only what is in
-- it, and only a parent puts something in.

-- One exact file that a parent approved.
CREATE TABLE addons (
  id             INTEGER PRIMARY KEY,
  project_id     TEXT NOT NULL,   -- Modrinth project
  version_id     TEXT NOT NULL,   -- Modrinth version
  slug           TEXT NOT NULL,
  title          TEXT NOT NULL,
  author         TEXT NOT NULL,
  license        TEXT NOT NULL,
  version_number TEXT NOT NULL,
  loader         TEXT NOT NULL CHECK (loader IN ('paper','fabric')),
  game_versions  TEXT NOT NULL,   -- comma-separated Minecraft versions
  filename       TEXT NOT NULL,
  sha512         TEXT NOT NULL CHECK (length(sha512) = 128),
  size           INTEGER NOT NULL CHECK (size > 0),
  approved_by    TEXT NOT NULL,
  created_at     INTEGER NOT NULL,
  retired_at     INTEGER          -- set when a parent takes it out of the library
) STRICT;

CREATE UNIQUE INDEX addons_live_version ON addons(version_id, loader) WHERE retired_at IS NULL;

-- What a server manager asked for, with the facts as they were then.
CREATE TABLE addon_requests (
  id             INTEGER PRIMARY KEY,
  project_id     TEXT NOT NULL,
  version_id     TEXT NOT NULL,
  slug           TEXT NOT NULL,
  title          TEXT NOT NULL,
  author         TEXT NOT NULL,
  license        TEXT NOT NULL,
  summary        TEXT NOT NULL,
  downloads      INTEGER NOT NULL,
  version_number TEXT NOT NULL,
  loader         TEXT NOT NULL CHECK (loader IN ('paper','fabric')),
  game_versions  TEXT NOT NULL,
  filename       TEXT NOT NULL,
  sha512         TEXT NOT NULL CHECK (length(sha512) = 128),
  size           INTEGER NOT NULL CHECK (size > 0),
  url            TEXT NOT NULL,
  reason         TEXT NOT NULL,
  requested_by   INTEGER REFERENCES users(id),
  requested_name TEXT NOT NULL,
  status         TEXT NOT NULL CHECK (status IN ('pending','approved','declined')),
  decided_name   TEXT NOT NULL DEFAULT '',
  decided_at     INTEGER,
  addon_id       INTEGER REFERENCES addons(id),
  created_at     INTEGER NOT NULL,
  CHECK ((status = 'pending') = (decided_at IS NULL)),
  CHECK ((status = 'approved') = (addon_id IS NOT NULL))
) STRICT;

CREATE UNIQUE INDEX addon_requests_pending ON addon_requests(version_id, loader) WHERE status = 'pending';

-- Which library add-ons a server uses.
CREATE TABLE server_addons (
  server_id INTEGER NOT NULL REFERENCES servers(id),
  addon_id  INTEGER NOT NULL REFERENCES addons(id),
  added_at  INTEGER NOT NULL,
  PRIMARY KEY (server_id, addon_id)
) STRICT;
