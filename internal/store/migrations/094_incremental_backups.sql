-- Incremental copies: a plan's copies lie in one restic repository, and only
-- what it does not have yet is sent there.
ALTER TABLE backup_plans ADD COLUMN incremental INTEGER NOT NULL DEFAULT 0;
ALTER TABLE backup_plans ADD COLUMN every INTEGER NOT NULL DEFAULT 1;      -- hours, for frequency "hourly"
ALTER TABLE backup_plans ADD COLUMN repo TEXT NOT NULL DEFAULT '';         -- where new copies go
ALTER TABLE backup_plans ADD COLUMN pruned_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE backup_plans ADD COLUMN checked_at INTEGER NOT NULL DEFAULT 0; -- the storage was read
ALTER TABLE backup_plans ADD COLUMN check_part INTEGER NOT NULL DEFAULT 0;
ALTER TABLE backup_plans ADD COLUMN tried_at INTEGER NOT NULL DEFAULT 0;   -- a copy was restored aside
ALTER TABLE backup_plans ADD COLUMN check_error TEXT NOT NULL DEFAULT '';
ALTER TABLE backups ADD COLUMN repo TEXT NOT NULL DEFAULT '';
