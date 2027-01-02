-- Whose Machine it is. Empty in rows of the release before, which only had previews of
-- the Manager. These have to be opened again.
ALTER TABLE previews ADD COLUMN member TEXT NOT NULL DEFAULT '';
