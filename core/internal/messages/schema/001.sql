-- What people and agents wrote to each other. The number is the short reference
-- that agents see, such as m42. It is never used again.
CREATE TABLE messages (
 number INTEGER PRIMARY KEY AUTOINCREMENT,
 id TEXT NOT NULL UNIQUE,
 project TEXT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
 member TEXT NOT NULL REFERENCES members (id) ON DELETE CASCADE, -- Whose conversation it is part of.
 sender TEXT NOT NULL,
 recipient TEXT NOT NULL,
 delivery TEXT NOT NULL CHECK (delivery IN ('direct', 'notice', 'human')),
 content TEXT NOT NULL,
 reply_to INTEGER, -- A number. The message may be gone.
 excerpt TEXT NOT NULL DEFAULT '', -- Of the message it replies to.
 at INTEGER NOT NULL,
 key TEXT NOT NULL, -- The request key of the sender, with a digest of the request.
 digest BLOB NOT NULL,
 UNIQUE (project, sender, key)
) STRICT;
CREATE INDEX messages_member ON messages (member, number);
