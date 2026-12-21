-- A Site Audit fix can be made on the site's test copy first, checked there
-- and then carried to the site. copy_id: the copy it was written to;
-- transferred: when it reached the site; site_files: what the site had
-- before, for undo there.
ALTER TABLE site_audit_fixes ADD COLUMN copy_id INTEGER;
ALTER TABLE site_audit_fixes ADD COLUMN transferred INTEGER NOT NULL DEFAULT 0;
ALTER TABLE site_audit_fixes ADD COLUMN site_files BLOB;
