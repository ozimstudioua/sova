-- CPU and memory of a hosting plan's owners: their PHP, and their SSH, SFTP
-- and cron each get this much. 100 = one core. 0 means no limit.
ALTER TABLE hosting_plans ADD COLUMN cpu_percent INTEGER NOT NULL DEFAULT 0;
ALTER TABLE hosting_plans ADD COLUMN memory_mb INTEGER NOT NULL DEFAULT 0;
