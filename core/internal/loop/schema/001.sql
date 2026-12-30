-- What stops an agent, and what its next turn must know. No row means nothing.
CREATE TABLE loops (
 agent TEXT PRIMARY KEY REFERENCES agents (id) ON DELETE CASCADE,
 paused INTEGER NOT NULL DEFAULT 0,
 problem TEXT NOT NULL DEFAULT '', -- Needs a person, a direct message or a new choice.
 progress TEXT NOT NULL DEFAULT '' -- What interrupted turns did, until a turn commits.
) STRICT;

-- One run of a model. The choice is the one it runs with, whatever is chosen for
-- the next turn meanwhile. Uncertain means that nobody knows yet how it ended.
CREATE TABLE turns (
 number INTEGER PRIMARY KEY AUTOINCREMENT,
 run TEXT NOT NULL UNIQUE,
 agent TEXT NOT NULL REFERENCES agents (id) ON DELETE CASCADE,
 session TEXT NOT NULL,
 provider TEXT NOT NULL,
 account TEXT NOT NULL,
 model TEXT NOT NULL,
 reasoning TEXT NOT NULL,
 persistent INTEGER NOT NULL,
 state TEXT NOT NULL CHECK (state IN ('active', 'uncertain', 'committed', 'adopted', 'rolled_back')),
 final INTEGER, -- The sequence of the last message of a finished turn.
 abandoned INTEGER NOT NULL DEFAULT 0 -- Rolled back only here. Its session may contain it, and is not used again.
) STRICT;
-- A query uses this index only if it has the same words: state IN (…).
CREATE UNIQUE INDEX turns_unfinished ON turns (agent) WHERE state IN ('active', 'uncertain');
CREATE INDEX turns_agent ON turns (agent, number);
CREATE INDEX turns_abandoned ON turns (session) WHERE abandoned=1;

-- What was delivered to an agent, in the order of arrival. Several inputs can go
-- to the provider as one message, which has the key of the first one: the head.
-- An input without a run is waiting. It keeps its run after the turn commits.
CREATE TABLE inputs (
 arrival INTEGER PRIMARY KEY AUTOINCREMENT,
 agent TEXT NOT NULL REFERENCES agents (id) ON DELETE CASCADE,
 key TEXT NOT NULL,
 body TEXT NOT NULL CHECK (json_valid(body)),
 images BLOB, -- Deleted when a turn with them commits.
 at INTEGER NOT NULL,
 run TEXT REFERENCES turns (run),
 head TEXT,
 attempt TEXT, -- Set if it is steered into a running turn: the attempt it was bound to.
 rejected INTEGER NOT NULL DEFAULT 0, -- The provider refused the steer. It waits again after this turn.
 UNIQUE (agent, key)
) STRICT;
CREATE INDEX inputs_waiting ON inputs (agent, arrival) WHERE run IS NULL;
CREATE INDEX inputs_run ON inputs (run) WHERE run IS NOT NULL;

-- What the model saw and did, in that order, which differs from the order of
-- arrival. Sequence zero is the message that started the turn.
CREATE TABLE transcript (
 position INTEGER PRIMARY KEY AUTOINCREMENT,
 agent TEXT NOT NULL REFERENCES agents (id) ON DELETE CASCADE,
 run TEXT NOT NULL REFERENCES turns (run) ON DELETE CASCADE,
 sequence INTEGER NOT NULL,
 at INTEGER NOT NULL,
 event TEXT NOT NULL CHECK (json_valid(event)),
 head TEXT, -- Of the inputs in it.
 origins TEXT CHECK (json_valid(origins)), -- Where those came from. Stays after a rollback.
 UNIQUE (run, sequence)
) STRICT;
CREATE INDEX transcript_agent ON transcript (agent, position);
CREATE UNIQUE INDEX transcript_head ON transcript (run, head) WHERE head IS NOT NULL;

-- An agent that must not start a turn yet. At the due time it tries again, or at a
-- limit first asks the provider. Due -1 waits for a person or a direct message. The
-- row stays until a turn commits, because attempts make waits longer.
CREATE TABLE waits (
 agent TEXT PRIMARY KEY REFERENCES agents (id) ON DELETE CASCADE,
 reason TEXT NOT NULL CHECK (reason IN ('failure', 'limit')),
 due INTEGER NOT NULL, -- 0 when the wait is over.
 attempts INTEGER NOT NULL,
 -- What was refused, only of a limit.
 account TEXT NOT NULL,
 model TEXT NOT NULL,
 kind TEXT NOT NULL,
 window TEXT NOT NULL,
 reset INTEGER NOT NULL -- When the provider said it renews, or 0.
) STRICT;

-- The next look at an uncertain turn. Rollback is set before the provider is asked
-- to roll back, so that a crash in between can be told from an unexplained loss.
CREATE TABLE repairs (
 run TEXT PRIMARY KEY REFERENCES turns (run) ON DELETE CASCADE,
 rollback INTEGER NOT NULL DEFAULT 0,
 due INTEGER NOT NULL DEFAULT 0,
 attempts INTEGER NOT NULL DEFAULT 0
) STRICT;

-- The last event before the provider summarized the conversation. It counts only if
-- its turn commits.
CREATE TABLE boundaries (
 position INTEGER PRIMARY KEY REFERENCES transcript (position) ON DELETE CASCADE
) STRICT;

-- The file with the conversation on the Machine of an agent. It is due while it is
-- not written up to the position that somebody asked for.
CREATE TABLE archives (
 agent TEXT PRIMARY KEY REFERENCES agents (id) ON DELETE CASCADE,
 through INTEGER NOT NULL,
 written INTEGER NOT NULL DEFAULT 0
) STRICT;
