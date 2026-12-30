CREATE TABLE machines (
    id TEXT PRIMARY KEY,
    host TEXT NOT NULL UNIQUE,
    generation INTEGER NOT NULL DEFAULT 1,
    command_holds INTEGER NOT NULL DEFAULT 0 CHECK(command_holds >= 0)
) STRICT;

-- Authenticated server-side requests need the original credential, never a
-- digest. No API projection of a Machine or account includes this column.
CREATE TABLE machine_defaults (
    id INTEGER PRIMARY KEY CHECK(id=1),
    boat_name TEXT NOT NULL DEFAULT '',
    boat_key TEXT NOT NULL DEFAULT ''
) STRICT;
INSERT INTO machine_defaults(id) VALUES(1);
