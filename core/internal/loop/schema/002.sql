-- A refused batch is retried one input at a time ('single'). An input
-- refused on its own is represented by a delivery failure notice ('notice').
-- Keep the original body intact for deduplication and inspection.
ALTER TABLE inputs ADD COLUMN retry TEXT NOT NULL DEFAULT '';
