CREATE TABLE machines (
    id TEXT PRIMARY KEY,
    host TEXT UNIQUE,
    generation INTEGER NOT NULL DEFAULT 1,
    command_holds INTEGER NOT NULL DEFAULT 0 CHECK(command_holds >= 0),
    created INTEGER NOT NULL DEFAULT (CAST(unixepoch('subsec')*1000 AS INTEGER)),
    state TEXT NOT NULL DEFAULT 'attached' CHECK(state IN ('reserved','provisioning','setting_up','attached','restarting','removing')),
    restart_step TEXT NOT NULL DEFAULT '',
    stop_id TEXT NOT NULL DEFAULT '',
    resume_after INTEGER NOT NULL DEFAULT 0,
    restart_issue TEXT NOT NULL DEFAULT '',
    problem TEXT NOT NULL DEFAULT '',
    project TEXT NOT NULL DEFAULT '',
    network TEXT NOT NULL DEFAULT '',
    hostname TEXT UNIQUE,
    -- Only Boat reservations have a token. It is also the create key.
    token TEXT UNIQUE,
    size TEXT NOT NULL DEFAULT '',
    version TEXT NOT NULL DEFAULT '',
    -- Upgrade intent, distinct from setup failures and the installed version.
    updating INTEGER NOT NULL DEFAULT 0 CHECK(updating=0 OR token IS NOT NULL AND update_target!=''),
    update_target TEXT NOT NULL DEFAULT '',
    update_attempts INTEGER NOT NULL DEFAULT 0,
    update_after INTEGER NOT NULL DEFAULT 0,
    update_issue TEXT NOT NULL DEFAULT '',
    started INTEGER NOT NULL DEFAULT 0,
    snapshot TEXT NOT NULL DEFAULT '',
    environment TEXT UNIQUE,
    preexisting INTEGER NOT NULL DEFAULT 0,
    script TEXT NOT NULL DEFAULT '',
    timeout_ms INTEGER NOT NULL DEFAULT 0,
    attempt INTEGER NOT NULL DEFAULT 0,
    setup_key TEXT UNIQUE,
    setup_command TEXT UNIQUE,
    setup_state TEXT NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT '',
    exit_code INTEGER,
    CHECK (token IS NOT NULL OR host IS NOT NULL),
    CHECK (state!='attached' OR host IS NOT NULL),
    CHECK ((network='') = (hostname IS NULL))
) STRICT;
CREATE INDEX machines_work ON machines(state,problem);

-- Authenticated server-side requests need the original credential, never a
-- digest. No API projection of a Machine or account includes this column.
CREATE TABLE machine_defaults (
    id INTEGER PRIMARY KEY CHECK(id=1),
    boat_name TEXT NOT NULL DEFAULT '',
    boat_key TEXT NOT NULL DEFAULT ''
) STRICT;
INSERT INTO machine_defaults(id) VALUES(1);

-- The immutable build inputs, work checkpoints and active snapshot receipt
-- move as one record. Only pending work needs a secondary index.
CREATE TABLE templates (
    project TEXT PRIMARY KEY,
    pending INTEGER NOT NULL,
    body TEXT NOT NULL CHECK(json_valid(body))
) STRICT;
CREATE INDEX template_work ON templates(project) WHERE pending=1;
-- machines.snapshot *is* the allocation lease: set before the first create
-- request, cleared on environment checkpoint or confirmed removal.
CREATE INDEX template_leases ON machines(snapshot) WHERE snapshot!='';
