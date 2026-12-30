CREATE TABLE resources (
 id TEXT PRIMARY KEY,
 project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 name TEXT NOT NULL,
 description TEXT NOT NULL,
 endpoint TEXT NOT NULL,
 bearer TEXT NOT NULL,
 tools TEXT NOT NULL CHECK(json_valid(tools)),
 revision INTEGER NOT NULL DEFAULT 1,
 managed_by TEXT NOT NULL CHECK(managed_by IN ('human','manager')),
 delegate INTEGER NOT NULL,
 UNIQUE(project,name)
) STRICT;

-- A new grant after revocation is never the same permission, even if it is
-- for the same member and resource. The Manager's use right is also a grant.
CREATE TABLE resource_grants (
 resource TEXT NOT NULL REFERENCES resources(id) ON DELETE CASCADE,
 member TEXT NOT NULL REFERENCES members(id) ON DELETE CASCADE,
 grant_id TEXT NOT NULL UNIQUE,
 PRIMARY KEY(resource,member)
) STRICT;
CREATE INDEX resource_members ON resource_grants(member);

CREATE TABLE revocations (
 id TEXT PRIMARY KEY,
 resource TEXT NOT NULL REFERENCES resources(id) ON DELETE CASCADE,
 member TEXT NOT NULL,
 grant_id TEXT NOT NULL,
 attempts INTEGER NOT NULL DEFAULT 0,
 due INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE INDEX revocations_due ON revocations(due);

-- Also enqueue on member deletion, but never on registration deletion.
CREATE TRIGGER resource_revoke AFTER DELETE ON resource_grants
BEGIN
 INSERT INTO revocations(id,resource,member,grant_id)
 SELECT 'rv-'||OLD.grant_id,id,OLD.member,OLD.grant_id FROM resources WHERE id=OLD.resource;
END;
CREATE TRIGGER resource_move AFTER UPDATE OF endpoint ON resources
WHEN NEW.endpoint<>OLD.endpoint
BEGIN
 DELETE FROM revocations WHERE resource=OLD.id;
END;
