-- Since when a member is one of the owner's topics: the members that the owner works
-- with directly. 0 if it is none. Null only for members from a release that did not
-- know topics, until Core starts again and decides, see Undecided.
ALTER TABLE members ADD COLUMN topic_since INTEGER;
