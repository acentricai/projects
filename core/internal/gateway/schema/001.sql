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

-- Devices that are gone, but what was pending for them elsewhere in Core has not yet
-- been dropped.
CREATE TABLE removed_devices (id TEXT PRIMARY KEY) STRICT;

-- One row per ticket. Exchanging it replaces the ticket by the secret of a cookie.
CREATE TABLE previews (
  secret  BLOB PRIMARY KEY,
  device  TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
  label   TEXT NOT NULL, -- The first part of the hostname.
  project TEXT NOT NULL,
  member  TEXT NOT NULL, -- Whose Machine it is.
  machine TEXT NOT NULL,
  port    INTEGER NOT NULL,
  pending INTEGER NOT NULL, -- 1 until the ticket is exchanged.
  expires INTEGER NOT NULL
) STRICT;
CREATE INDEX previews_label ON previews(label, expires);
CREATE INDEX previews_device ON previews(device);
