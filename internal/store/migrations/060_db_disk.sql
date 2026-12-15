-- The size of a database counts towards its owner's plan, like files and mail.
ALTER TABLE databases ADD COLUMN disk_bytes INTEGER NOT NULL DEFAULT 0;
