-- Counters that are already on keep the tag their owner put in by hand.
ALTER TABLE sites ADD COLUMN analytics_insert INTEGER NOT NULL DEFAULT 0;
