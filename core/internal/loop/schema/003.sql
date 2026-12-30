-- When somebody continued without the turn, for the conversation. Zero for turns given
-- up by a release that did not know this column.
ALTER TABLE turns ADD COLUMN abandoned_at INTEGER NOT NULL DEFAULT 0;
