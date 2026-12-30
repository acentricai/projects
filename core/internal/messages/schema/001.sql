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
CREATE INDEX messages_recipient ON messages (project, recipient, number);
CREATE INDEX messages_to_human ON messages (member, number) WHERE recipient = 'human';

-- The latest message to the owner that was seen, on any device.
CREATE TABLE reads (
 member TEXT PRIMARY KEY REFERENCES members (id) ON DELETE CASCADE,
 number INTEGER NOT NULL
) STRICT;

-- Attachments that still have to be copied to the Machine of their recipient.
-- The message may be gone by then, but not the recipient.
CREATE TABLE deliveries (
 message TEXT PRIMARY KEY, -- An ID. It also names the directory on the Machine.
 number INTEGER NOT NULL,
 agent TEXT NOT NULL REFERENCES agents (id) ON DELETE CASCADE
) STRICT;
CREATE INDEX deliveries_agent ON deliveries (agent);

-- Files and directories. The content is in the directory attachments, in a file
-- named after the ID. A row that neither a message nor a delivery needs, or that no
-- message has used in time, is removed together with its file.
CREATE TABLE attachments (
 id TEXT PRIMARY KEY,
 project TEXT REFERENCES projects (id) ON DELETE SET NULL,
 name TEXT NOT NULL,
 kind TEXT NOT NULL CHECK (kind IN ('file', 'directory')),
 size INTEGER NOT NULL,
 message INTEGER REFERENCES messages (number) ON DELETE SET NULL,
 position INTEGER NOT NULL DEFAULT 0, -- In the message.
 delivery TEXT REFERENCES deliveries (message) ON DELETE SET NULL,
 expires INTEGER NOT NULL -- 0 once a message has used it.
) STRICT;
CREATE INDEX attachments_project ON attachments (project);
CREATE INDEX attachments_message ON attachments (message, position);
CREATE INDEX attachments_delivery ON attachments (delivery) WHERE delivery IS NOT NULL;
CREATE INDEX attachments_unused ON attachments (expires) WHERE message IS NULL;
