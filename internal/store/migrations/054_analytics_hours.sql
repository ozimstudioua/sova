-- Whether the visitors of a day were counted by the hour too. Days kept before
-- that are counted once more while the log still has them.
ALTER TABLE analytics_days ADD COLUMN hours INTEGER NOT NULL DEFAULT 0;
