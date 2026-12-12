-- Hosting plans: limits an administrator gives panel users. 0 means no limit.
CREATE TABLE hosting_plans (
    id           INTEGER PRIMARY KEY,
    name         TEXT    NOT NULL UNIQUE,
    sites        INTEGER NOT NULL DEFAULT 0,
    databases    INTEGER NOT NULL DEFAULT 0,
    ftp          INTEGER NOT NULL DEFAULT 0,
    mail_domains INTEGER NOT NULL DEFAULT 0,
    mailboxes    INTEGER NOT NULL DEFAULT 0,
    dns_zones    INTEGER NOT NULL DEFAULT 0,
    cron         INTEGER NOT NULL DEFAULT 0,
    disk_mb      INTEGER NOT NULL DEFAULT 0,
    created_at   INTEGER NOT NULL DEFAULT (unixepoch())
);
ALTER TABLE users ADD COLUMN plan_id INTEGER REFERENCES hosting_plans(id) ON DELETE SET NULL;
-- Disk use, measured in the background.
ALTER TABLE sysusers ADD COLUMN disk_bytes INTEGER NOT NULL DEFAULT 0;
ALTER TABLE mail_domains ADD COLUMN disk_bytes INTEGER NOT NULL DEFAULT 0;
