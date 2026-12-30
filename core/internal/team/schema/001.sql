-- The person this Core belongs to. The name is empty until setup is finished.
CREATE TABLE owner (
 id INTEGER PRIMARY KEY CHECK (id = 1),
 name TEXT NOT NULL DEFAULT '',
 timezone TEXT NOT NULL DEFAULT 'UTC',
 gradient INTEGER NOT NULL DEFAULT 0 CHECK(gradient BETWEEN 0 AND 5),
 avatar TEXT NOT NULL DEFAULT '',
 picture BLOB CHECK((avatar='')=(picture IS NULL)),
 revision INTEGER NOT NULL DEFAULT 1 -- Of all settings in this row.
) STRICT;
INSERT INTO owner(id) VALUES(1);

-- Revisions go up when something changes that decides how an agent may run: the
-- grants of its project, its model, its account.
CREATE TABLE projects (
 number INTEGER PRIMARY KEY AUTOINCREMENT, -- The order of creation.
 id TEXT NOT NULL UNIQUE,
 name TEXT NOT NULL,
 timezone TEXT NOT NULL,
 description TEXT NOT NULL DEFAULT '',
 inactive TEXT NOT NULL DEFAULT '{}' CHECK(json_valid(inactive)), -- Saved restrictions, never permission.
 gradient INTEGER NOT NULL DEFAULT 0 CHECK(gradient BETWEEN 0 AND 5),
 avatar TEXT NOT NULL DEFAULT '',
 picture BLOB CHECK((avatar='')=(picture IS NULL)),
 size TEXT NOT NULL DEFAULT 'small', -- Of the sandbox of a new member.
 setup TEXT NOT NULL DEFAULT '',     -- The script that prepares it.
 settings_revision INTEGER NOT NULL DEFAULT 1, -- Independent of the selection below.
 revision INTEGER NOT NULL DEFAULT 1,
 created INTEGER NOT NULL
) STRICT;

-- The account and Machine of a member are also those of its subagents.
CREATE TABLE members (
 id TEXT PRIMARY KEY,
 project TEXT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
 role TEXT NOT NULL CHECK (role IN ('manager', 'member')),
 name TEXT NOT NULL,
 creator TEXT NOT NULL CHECK (creator IN ('human', 'manager')),
 machine TEXT NOT NULL UNIQUE,
 account TEXT NOT NULL,
 archived INTEGER NOT NULL DEFAULT 0,
 created INTEGER NOT NULL,
 revision INTEGER NOT NULL DEFAULT 1, -- Of its name and of the choices of all its agents.
 updated INTEGER NOT NULL DEFAULT 0 -- With anything about it in this module, also a new subagent.
) STRICT;
CREATE INDEX members_project ON members (project);
CREATE UNIQUE INDEX members_manager ON members (project) WHERE role = 'manager';

-- The first agent of a member has no parent.
CREATE TABLE agents (
 id TEXT PRIMARY KEY,
 member TEXT NOT NULL REFERENCES members (id) ON DELETE CASCADE,
 parent TEXT REFERENCES agents (id) ON DELETE CASCADE,
 name TEXT, -- Only of a subagent. Unique among all subagents of the member.
 model TEXT NOT NULL,
 reasoning TEXT NOT NULL,
 persistent INTEGER NOT NULL,
 instructions TEXT NOT NULL,
 cwd TEXT NOT NULL,
 archived INTEGER NOT NULL DEFAULT 0,
 revision INTEGER NOT NULL DEFAULT 1,
 created INTEGER NOT NULL,
 UNIQUE (member, name)
) STRICT;
CREATE UNIQUE INDEX agents_first ON agents (member) WHERE parent IS NULL;
CREATE INDEX agents_parent ON agents (parent);

-- The models that a project may use. Limits holds what is disabled.
CREATE TABLE grants (
 project TEXT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
 account TEXT NOT NULL,
 model TEXT NOT NULL,
 limits TEXT NOT NULL CHECK (json_valid(limits)),
 PRIMARY KEY (project, account, model)
) STRICT, WITHOUT ROWID;
CREATE INDEX grants_account ON grants (account);
