-- Times are in milliseconds since 1970. Only digests of secrets are stored.
CREATE TABLE devices (
  id        TEXT PRIMARY KEY,
  name      TEXT NOT NULL,
  token     BLOB NOT NULL UNIQUE,
  created   INTEGER NOT NULL,
  last_used INTEGER NOT NULL
) STRICT;

CREATE TABLE pairing_keys (
  id      TEXT PRIMARY KEY,
  issuer  TEXT UNIQUE REFERENCES devices(id) ON DELETE CASCADE, -- NULL: made on the server.
  key     BLOB NOT NULL UNIQUE,
  expires INTEGER NOT NULL
) STRICT;

-- Devices that are gone, but Core has not yet confirmed that it dropped what was
-- pending for them.
CREATE TABLE removed_devices (id TEXT PRIMARY KEY) STRICT;
