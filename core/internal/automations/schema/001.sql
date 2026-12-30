-- The member primary is the immutable execution principal. Removing a
-- member removes definitions, their action snapshots and their receipts.
CREATE TABLE automations (
 id TEXT PRIMARY KEY,
 project TEXT NOT NULL,
 member TEXT NOT NULL REFERENCES members(id) ON DELETE CASCADE,
 name TEXT NOT NULL,
 revision INTEGER NOT NULL,
 enabled INTEGER NOT NULL,
 overlap TEXT NOT NULL CHECK(overlap IN ('allow','skip')),
 action BLOB NOT NULL,
 created INTEGER NOT NULL, updated INTEGER NOT NULL
) STRICT;
CREATE INDEX automations_owner ON automations(project,member,created);

CREATE TABLE firings (
 position INTEGER PRIMARY KEY AUTOINCREMENT,
 id TEXT UNIQUE NOT NULL,
 automation TEXT NOT NULL REFERENCES automations(id) ON DELETE CASCADE,
 revision INTEGER NOT NULL,
 trigger TEXT NOT NULL,
 kind TEXT NOT NULL,
 actor TEXT NOT NULL,
 request_key TEXT,
 data BLOB NOT NULL,
 action BLOB,
 status TEXT NOT NULL CHECK(status IN ('pending','dispatching','running','succeeded','failed','skipped')),
 reason TEXT NOT NULL DEFAULT '',
 machine TEXT,
 message_id TEXT NOT NULL DEFAULT '',
 exit_code INTEGER,
 created INTEGER NOT NULL, started INTEGER, finished INTEGER,
 UNIQUE(automation,trigger,actor,request_key)
) STRICT;
CREATE INDEX automation_history ON firings(automation,position);
CREATE INDEX automation_active ON firings(automation,status)
 WHERE status IN ('pending','dispatching','running');

-- An automatic source has a deadline, an event cursor or a webhook binding.
-- A consumed one-shot has no deadline. Credentials never enter the public spec.
CREATE TABLE triggers (
 automation TEXT PRIMARY KEY REFERENCES automations(id) ON DELETE CASCADE,
 spec BLOB NOT NULL,
 next_at INTEGER,
 cursor INTEGER,
 path TEXT UNIQUE,
 credential BLOB
) STRICT;
CREATE INDEX automation_due ON triggers(next_at) WHERE next_at IS NOT NULL;
