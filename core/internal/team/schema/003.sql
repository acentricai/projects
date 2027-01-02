-- A project from an earlier release has no choice yet. An explicit empty
-- list must stay empty, even when accounts are added later.
ALTER TABLE projects ADD COLUMN places_set INTEGER NOT NULL DEFAULT 0;
CREATE TABLE project_places (
    project TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    place TEXT NOT NULL REFERENCES places(id) ON DELETE CASCADE,
    allowed INTEGER NOT NULL DEFAULT 0,
    size TEXT,
    PRIMARY KEY (project,place)
) STRICT;
CREATE INDEX projects_by_place ON project_places(place);
