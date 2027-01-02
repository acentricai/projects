-- data: 3
-- Move the credential, including erasing its old copy from freed pages.
PRAGMA secure_delete=ON;

-- An account configured by the server can have Machines but no saved key.
INSERT INTO places(id,provider,name,owner,credential)
SELECT 'pl-' || replace(replace(replace(replace(lower(hex(randomblob(13))),'0','g'),'1','h'),'8','i'),'9','j'),
       'boat','Boat',boat_name,boat_key
FROM machine_defaults
WHERE boat_key!='' OR EXISTS(SELECT 1 FROM machines WHERE token IS NOT NULL)
                   OR EXISTS(SELECT 1 FROM templates);
DROP TABLE machine_defaults;

INSERT INTO places(id,provider,name,machine,host)
SELECT 'pl-' || replace(replace(replace(replace(lower(hex(randomblob(13))),'0','g'),'1','h'),'8','i'),'9','j'),
       'personal','Computer',id,host
FROM machines WHERE token IS NULL;

CREATE TABLE machines_next (
    id TEXT PRIMARY KEY,
    place TEXT NOT NULL REFERENCES places(id),
    host TEXT UNIQUE,
    generation INTEGER NOT NULL DEFAULT 1,
    command_holds INTEGER NOT NULL DEFAULT 0 CHECK(command_holds >= 0),
    created INTEGER NOT NULL DEFAULT (CAST(unixepoch('subsec')*1000 AS INTEGER)),
    state TEXT NOT NULL DEFAULT 'attached' CHECK(state IN ('reserved','provisioning','setting_up','attached','restarting','removing')),
    restart_step TEXT NOT NULL DEFAULT '',
    restart_issue TEXT NOT NULL DEFAULT '',
    problem TEXT NOT NULL DEFAULT '',
    project TEXT NOT NULL DEFAULT '',
    hostname TEXT UNIQUE,
    token TEXT UNIQUE,
    size TEXT NOT NULL DEFAULT '',
    folder TEXT NOT NULL DEFAULT '',
    version TEXT NOT NULL DEFAULT '',
    updating INTEGER NOT NULL DEFAULT 0 CHECK(updating=0 OR token IS NOT NULL AND update_target!=''),
    update_target TEXT NOT NULL DEFAULT '',
    update_attempts INTEGER NOT NULL DEFAULT 0,
    update_after INTEGER NOT NULL DEFAULT 0,
    update_issue TEXT NOT NULL DEFAULT '',
    started INTEGER NOT NULL DEFAULT 0,
    snapshot TEXT NOT NULL DEFAULT '',
    environment TEXT,
    preexisting INTEGER NOT NULL DEFAULT 0,
    script TEXT NOT NULL DEFAULT '',
    timeout_ms INTEGER NOT NULL DEFAULT 0,
    attempt INTEGER NOT NULL DEFAULT 0,
    setup_key TEXT UNIQUE,
    setup_command TEXT UNIQUE,
    setup_state TEXT NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT '',
    exit_code INTEGER,
    UNIQUE(place,environment),
    CHECK (token IS NOT NULL OR host IS NOT NULL),
    CHECK (state!='attached' OR host IS NOT NULL),
    CHECK ((project='') = (hostname IS NULL))
) STRICT;

-- The place now owns the restart checkpoint. A stop that was already sent
-- must still be recognized, even if its answer was lost.
INSERT INTO machines_next(
    id,place,host,generation,command_holds,created,state,restart_step,restart_issue,
    problem,project,hostname,token,size,version,updating,update_target,update_attempts,
    update_after,update_issue,started,snapshot,environment,preexisting,script,
    timeout_ms,attempt,setup_key,setup_command,setup_state,reason,exit_code)
SELECT id,
    CASE WHEN token IS NULL THEN (SELECT id FROM places WHERE machine=machines.id)
         ELSE (SELECT id FROM places WHERE provider='boat') END,
    host,generation,command_holds,created,state,
    CASE WHEN restart_step IN ('','inspect') THEN ''
         ELSE json_object('Step',restart_step,'Stop',stop_id,'After',resume_after,
              'Unconfirmed',json(iif(restart_issue='resume_unconfirmed','true','false'))) END,
    restart_issue,problem,project,hostname,token,size,version,updating,update_target,update_attempts,
    update_after,update_issue,started,snapshot,environment,preexisting,script,
    timeout_ms,attempt,setup_key,setup_command,setup_state,reason,exit_code
FROM machines;
DROP TABLE machines;
ALTER TABLE machines_next RENAME TO machines;
CREATE INDEX machines_work ON machines(state,problem);
CREATE INDEX template_leases ON machines(snapshot) WHERE snapshot!='';

CREATE TABLE templates_next (
    project TEXT NOT NULL,
    place TEXT NOT NULL REFERENCES places(id),
    pending INTEGER NOT NULL,
    body TEXT NOT NULL CHECK(json_valid(body)),
    PRIMARY KEY(project,place)
) STRICT;

-- Keep the old snapshot name and builder receipt. Recovery cleans up an
-- interrupted build without running its script under the new protocol.
INSERT INTO templates_next(project,place,pending,body)
SELECT project,(SELECT id FROM places WHERE provider='boat'),pending,
    json_set(json_remove(body,'$.SnapshotID'),
        '$.Name',CASE WHEN body->>'SnapshotID'!='' THEN 'harness-' || project ELSE '' END,
        '$.state',CASE WHEN body->>'state' IN ('queued','building','saving') THEN 'building'
                       ELSE body->>'state' END)
FROM templates;
DROP TABLE templates;
ALTER TABLE templates_next RENAME TO templates;
CREATE INDEX template_work ON templates(project,place) WHERE pending=1;

PRAGMA secure_delete=OFF;
