-- An administrator can leave an owner's files out of the file watch.
ALTER TABLE sysusers ADD COLUMN files_watch INTEGER NOT NULL DEFAULT 1;
