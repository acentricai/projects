-- One row per request that must have its effect only once. The row is written in
-- the transaction of the effect and stays when the object is deleted.
CREATE TABLE receipts (
 scope TEXT NOT NULL,
 actor TEXT NOT NULL,
 operation TEXT NOT NULL,
 key TEXT NOT NULL,
 digest BLOB NOT NULL,
 result TEXT NOT NULL,
 at INTEGER NOT NULL,
 PRIMARY KEY (scope, actor, operation, key)
) STRICT, WITHOUT ROWID;
