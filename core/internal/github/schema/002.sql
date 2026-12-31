-- Existing connections use the login until the next successful account check.
ALTER TABLE github ADD COLUMN display_name TEXT NOT NULL DEFAULT '';
