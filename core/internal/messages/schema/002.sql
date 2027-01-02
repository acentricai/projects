-- data: 2
-- Messages count per project, so that a project can move to another Core and keep the
-- references that its people and agents know. Everything else refers to their IDs.
-- Existing messages keep their numbers.

CREATE TABLE message_numbers (
 project TEXT PRIMARY KEY REFERENCES projects (id) ON DELETE CASCADE,
 number INTEGER NOT NULL -- The last one used. It is never used again.
) STRICT, WITHOUT ROWID;
-- An existing project goes on after the highest number of all projects. The newest of
-- its own may be deleted already, and an agent may still remember its reference.
INSERT INTO message_numbers(project, number) SELECT id, (SELECT coalesce(max(seq), 0) FROM sqlite_sequence WHERE name = 'messages') FROM projects;

CREATE TABLE messages_by_project (
 project TEXT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
 number INTEGER NOT NULL, -- The short reference that agents see, such as m42.
 id TEXT NOT NULL UNIQUE,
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
 PRIMARY KEY (project, number),
 UNIQUE (project, sender, key)
) STRICT;
INSERT INTO messages_by_project(project, number, id, member, sender, recipient, delivery, content, reply_to, excerpt, at, key, digest)
 SELECT project, number, id, member, sender, recipient, delivery, content, reply_to, excerpt, at, key, digest FROM messages ORDER BY number;

CREATE TABLE attachments_by_id (
 id TEXT PRIMARY KEY,
 project TEXT REFERENCES projects (id) ON DELETE SET NULL,
 name TEXT NOT NULL,
 kind TEXT NOT NULL CHECK (kind IN ('file', 'directory')),
 size INTEGER NOT NULL,
 message TEXT REFERENCES messages (id) ON DELETE SET NULL,
 position INTEGER NOT NULL DEFAULT 0, -- In the message.
 delivery TEXT REFERENCES deliveries (message) ON DELETE SET NULL,
 expires INTEGER NOT NULL -- 0 once a message has used it.
) STRICT;
INSERT INTO attachments_by_id(id, project, name, kind, size, message, position, delivery, expires)
 SELECT a.id, a.project, a.name, a.kind, a.size, m.id, a.position, a.delivery, a.expires FROM attachments a LEFT JOIN messages m ON m.number = a.message;

DROP TABLE attachments;
DROP TABLE messages;
ALTER TABLE messages_by_project RENAME TO messages;
ALTER TABLE attachments_by_id RENAME TO attachments;

CREATE INDEX messages_member ON messages (member, number);
CREATE INDEX messages_recipient ON messages (project, recipient, number);
CREATE INDEX messages_to_human ON messages (member, number) WHERE recipient = 'human';
CREATE INDEX attachments_project ON attachments (project);
CREATE INDEX attachments_message ON attachments (message, position);
CREATE INDEX attachments_delivery ON attachments (delivery) WHERE delivery IS NOT NULL;
CREATE INDEX attachments_unused ON attachments (expires) WHERE message IS NULL;
