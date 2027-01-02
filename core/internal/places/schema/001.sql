-- A credential belongs only to a sandbox account. A computer that connects
-- by itself is identified by its existing enrollment, not by a secret here.
CREATE TABLE places (
    id TEXT PRIMARY KEY,
    provider TEXT NOT NULL,
    name TEXT NOT NULL,
    owner TEXT NOT NULL DEFAULT '',
    credential TEXT NOT NULL DEFAULT '',
    machine TEXT UNIQUE,
    host TEXT UNIQUE,
    revision TEXT NOT NULL DEFAULT (lower(hex(randomblob(16)))),
    CHECK ((machine IS NULL) = (host IS NULL)),
    CHECK (machine IS NULL OR credential='')
) STRICT;
CREATE UNIQUE INDEX places_accounts ON places(provider,owner COLLATE NOCASE) WHERE machine IS NULL AND owner!='';
