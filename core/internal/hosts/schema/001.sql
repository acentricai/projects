-- One row is the enrollment, its pin and the state bound to it. Replacing
-- a route preserves state but fences off late writes from the old handle.
CREATE TABLE hosts (
    id TEXT PRIMARY KEY,
    public_key BLOB NOT NULL UNIQUE CHECK(length(public_key) = 32),
    owner TEXT NOT NULL,
    endpoint TEXT NOT NULL,
    epoch TEXT NOT NULL,
    installing TEXT, -- reserved Machine while a first personal install proves readiness
    state BLOB NOT NULL
) STRICT;

CREATE TABLE install_links (
    id TEXT PRIMARY KEY,
    label TEXT NOT NULL UNIQUE,
    digest BLOB NOT NULL UNIQUE,
    version TEXT NOT NULL,
    expires INTEGER NOT NULL
) STRICT;
