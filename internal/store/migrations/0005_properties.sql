-- Game settings: lines of a server's server.properties file that a server
-- manager chose. Known settings are stored only when they differ from the
-- default. The keys that carry the parent's controls are never stored.
CREATE TABLE server_properties (
  server_id INTEGER NOT NULL REFERENCES servers(id),
  key       TEXT NOT NULL CHECK (length(key) BETWEEN 1 AND 64),
  value     TEXT NOT NULL CHECK (length(value) <= 300),
  PRIMARY KEY (server_id, key)
) STRICT;
