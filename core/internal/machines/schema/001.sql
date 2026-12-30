CREATE TABLE machines (
    id TEXT PRIMARY KEY,
    host TEXT NOT NULL UNIQUE,
    generation INTEGER NOT NULL DEFAULT 1,
    command_holds INTEGER NOT NULL DEFAULT 0 CHECK(command_holds >= 0)
) STRICT;
