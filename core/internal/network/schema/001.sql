-- Never reuse an exposure generation, even for an immediate remove/re-add.
CREATE TABLE exposures (
    generation INTEGER PRIMARY KEY AUTOINCREMENT,
    machine TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
    port INTEGER NOT NULL CHECK(port BETWEEN 1 AND 65535),
    ensure TEXT NOT NULL,
    startup_key TEXT NOT NULL DEFAULT '',
    UNIQUE(machine, port)
) STRICT;
