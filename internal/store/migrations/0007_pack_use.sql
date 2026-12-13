-- Using a library pack on a server, and handing the pack file to players.

-- The name a pack file has on the public file listener: long and random,
-- so nobody finds a pack who was not given its link.
ALTER TABLE packs ADD COLUMN public_id TEXT NOT NULL DEFAULT '';
UPDATE packs SET public_id = lower(hex(randomblob(16))) WHERE public_id = '';
CREATE UNIQUE INDEX packs_public_id ON packs(public_id);

-- The pack a server offers to its players. At most one.
CREATE TABLE server_packs (
  server_id INTEGER PRIMARY KEY REFERENCES servers(id),
  pack_id   INTEGER NOT NULL REFERENCES packs(id),
  required  INTEGER NOT NULL DEFAULT 0 CHECK (required IN (0, 1))
) STRICT;
