-- What a key never gives, and copies made without some files.
ALTER TABLE backup_keys ADD COLUMN excludes TEXT NOT NULL DEFAULT '';
ALTER TABLE restore_asks ADD COLUMN partial INTEGER NOT NULL DEFAULT 0;
