-- One row per ticket. Exchanging it replaces the ticket by the secret of a cookie.
CREATE TABLE previews (
  secret  BLOB PRIMARY KEY,
  device  TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
  label   TEXT NOT NULL, -- The first part of the hostname.
  project TEXT NOT NULL,
  machine TEXT NOT NULL,
  port    INTEGER NOT NULL,
  pending INTEGER NOT NULL, -- 1 until the ticket is exchanged.
  expires INTEGER NOT NULL
) STRICT;
CREATE INDEX previews_label ON previews(label, expires);
CREATE INDEX previews_device ON previews(device);
