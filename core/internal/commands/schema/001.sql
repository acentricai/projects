-- No command inputs. The request digest lives in the store receipt, which
-- outlives even an explicit forget. The key permits read-only recovery.
CREATE TABLE commands (
 id TEXT PRIMARY KEY,
 key TEXT NOT NULL UNIQUE,
 kind TEXT NOT NULL,
 machine TEXT NOT NULL,
 agent TEXT NOT NULL,
 number INTEGER NOT NULL,
 submitted INTEGER NOT NULL,
 finished INTEGER NOT NULL DEFAULT 0,
 stopping INTEGER NOT NULL DEFAULT 0,
 problem TEXT NOT NULL DEFAULT '',
 snapshot TEXT NOT NULL CHECK(json_valid(snapshot)),
 delivery TEXT NOT NULL DEFAULT '',
 acked INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE INDEX commands_machine ON commands(machine, submitted, id);
CREATE INDEX commands_finished ON commands(finished);
CREATE INDEX commands_pending ON commands(agent, finished, number)
 WHERE kind='bash' AND delivery NOT IN ('','inline') AND acked=0;

-- Keep bN references unique past forget and expiry.
CREATE TABLE command_numbers (
 machine TEXT NOT NULL,
 agent TEXT NOT NULL,
 number INTEGER NOT NULL,
 PRIMARY KEY(machine, agent)
) STRICT, WITHOUT ROWID;
