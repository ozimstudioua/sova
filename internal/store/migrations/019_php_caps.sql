-- PHP limits of a hosting plan, for sites of users on it. 0: the server's
-- default cap (users cannot raise their sites past it either way).
ALTER TABLE hosting_plans ADD COLUMN php_memory_mb INTEGER NOT NULL DEFAULT 0;
ALTER TABLE hosting_plans ADD COLUMN php_workers INTEGER NOT NULL DEFAULT 0;
ALTER TABLE hosting_plans ADD COLUMN php_time INTEGER NOT NULL DEFAULT 0;
ALTER TABLE hosting_plans ADD COLUMN upload_mb INTEGER NOT NULL DEFAULT 0;
