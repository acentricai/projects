CREATE TABLE github (
    id              TEXT    PRIMARY KEY,
    user_id         INTEGER NOT NULL UNIQUE, -- GitHub's own; logins can change
    login           TEXT    NOT NULL,
    connected_at    INTEGER NOT NULL,        -- Unix milliseconds
    repo_access     INTEGER NOT NULL DEFAULT 0,
    access_token    TEXT    NOT NULL,        -- empty when a reconnect is needed
    expires_at      INTEGER,                 -- NULL for tokens without expiry
    refresh_token   TEXT    NOT NULL,
    refreshing      INTEGER NOT NULL DEFAULT 0, -- a crash in flight requires reconnect
    picture         BLOB,
    picture_version TEXT    NOT NULL DEFAULT ''
) STRICT;
