-- Provider accounts of the owner. The provider keeps the login in the home
-- directory. Core never reads it.
CREATE TABLE accounts (
 id TEXT PRIMARY KEY,
 provider TEXT NOT NULL,
 name TEXT NOT NULL,
 home TEXT NOT NULL UNIQUE,
 revision INTEGER NOT NULL DEFAULT 1,
 compaction INTEGER NOT NULL DEFAULT 0,
 signed_in INTEGER NOT NULL DEFAULT 0 CHECK (signed_in IN (0,1)),
 lifecycle TEXT NOT NULL DEFAULT 'ready' CHECK (lifecycle IN ('creating','ready','removed')),
 created_at INTEGER NOT NULL
) STRICT;

-- Who a session works for, from its first turn on. The row stays when that turn is
-- rolled back, because the provider still has the session.
CREATE TABLE sessions (
 account TEXT NOT NULL,
 session TEXT NOT NULL,
 project TEXT NOT NULL,
 member TEXT NOT NULL,
 agent TEXT NOT NULL,
 model TEXT NOT NULL,
 PRIMARY KEY (account, session)
) STRICT;

-- One row per turn. It is written with the first record of the turn and has no
-- completed_at until the turn is settled. A turn that is rolled back leaves no
-- row here. Rows stay when the account, the member or its access is gone. A counter
-- that the provider did not report is NULL, which is not zero.
CREATE TABLE usage (
 account TEXT NOT NULL,
 session TEXT NOT NULL,
 run TEXT NOT NULL,
 project TEXT NOT NULL,
 member TEXT NOT NULL,
 agent TEXT NOT NULL,
 provider TEXT NOT NULL,
 model TEXT NOT NULL,
 reasoning TEXT NOT NULL,
 completed_at INTEGER,
 input_tokens INTEGER CHECK (input_tokens >= 0),
 cached_input_tokens INTEGER CHECK (cached_input_tokens >= 0),
 cache_write_tokens INTEGER CHECK (cache_write_tokens >= 0),
 output_tokens INTEGER CHECK (output_tokens >= 0),
 PRIMARY KEY (account, session, run)
) STRICT;
CREATE INDEX usage_member ON usage (member);
-- A session cannot start another turn before the last one is settled.
CREATE UNIQUE INDEX usage_pending ON usage (account, session) WHERE completed_at IS NULL;
