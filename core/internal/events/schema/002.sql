-- Scope member changes to their project so browsers ignore other projects.
ALTER TABLE changes ADD COLUMN project TEXT NOT NULL DEFAULT '';
