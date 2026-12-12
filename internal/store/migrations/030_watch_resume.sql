-- The file watch resumes a walk that stopped at a limit: where it stopped,
-- and when that pass began (the mark it sets once the pass is whole).
ALTER TABLE sysusers ADD COLUMN files_scan_next TEXT NOT NULL DEFAULT '';
ALTER TABLE sysusers ADD COLUMN files_scan_pass INTEGER NOT NULL DEFAULT 0;
