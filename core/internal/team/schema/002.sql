-- Since when a member is one of the owner's topics: the members that the owner works
-- with directly. Null if it is none.
ALTER TABLE members ADD COLUMN topic_since INTEGER;
-- When it was last taken off, archived or reopened. What the owner and the member wrote
-- to each other before that does not make it a topic again. A release without topics
-- changes neither column, so Core compares them with the messages when it starts.
ALTER TABLE members ADD COLUMN topic_dropped INTEGER NOT NULL DEFAULT 0;
