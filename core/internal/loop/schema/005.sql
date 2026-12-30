-- 1 if the wait is there because the provider did not take the login. Then attempts
-- counts only that.
ALTER TABLE waits ADD COLUMN login INTEGER NOT NULL DEFAULT 0;
