-- Where each run was stored (no secrets): editing a storage's address must
-- not lose the archives at the old one.
ALTER TABLE backups ADD COLUMN target TEXT NOT NULL DEFAULT '';
