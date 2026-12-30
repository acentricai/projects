-- The project journal. Agents and automations read it. IDs in it keep their
-- meaning after the objects are gone.
CREATE TABLE journal (
 number INTEGER PRIMARY KEY AUTOINCREMENT,
 project TEXT NOT NULL,
 member TEXT NOT NULL,
 type TEXT NOT NULL,
 at INTEGER NOT NULL,
 sender TEXT NOT NULL,
 automation INTEGER NOT NULL,
 data TEXT NOT NULL CHECK (json_valid(data))
) STRICT;
CREATE INDEX journal_project ON journal (project, number);
CREATE INDEX journal_member ON journal (project, member, number);

-- What screens must read again: one row per object with the number of its latest
-- change. Rows of deleted objects stay, so a client that was away learns of it.
CREATE TABLE changes (
 kind TEXT NOT NULL,
 id TEXT NOT NULL,
 number INTEGER NOT NULL UNIQUE,
 PRIMARY KEY (kind, id)
) STRICT, WITHOUT ROWID;

-- What keeps a member working now. It is idle without a row.
CREATE TABLE work (
 project TEXT NOT NULL,
 member TEXT NOT NULL,
 source TEXT NOT NULL,
 PRIMARY KEY (project, member, source)
) STRICT, WITHOUT ROWID;

-- At most one open outage per member, even over a Core restart.
CREATE TABLE outages (
 project TEXT NOT NULL,
 member TEXT NOT NULL,
 PRIMARY KEY (project, member)
) STRICT, WITHOUT ROWID;
