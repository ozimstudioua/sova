ALTER TABLE sysusers ADD COLUMN ssh_mode TEXT NOT NULL DEFAULT 'none'; -- none | sftp | shell
ALTER TABLE sysusers ADD COLUMN ssh_keys TEXT NOT NULL DEFAULT '';     -- authorized keys, one per line

CREATE TABLE cron_jobs (
    id          INTEGER PRIMARY KEY,
    sysuser_id  INTEGER NOT NULL REFERENCES sysusers(id) ON DELETE CASCADE,
    schedule    TEXT    NOT NULL,
    command     TEXT    NOT NULL,
    comment     TEXT    NOT NULL DEFAULT '',
    enabled     INTEGER NOT NULL DEFAULT 1,
    last_run_at INTEGER,
    last_exit   INTEGER,
    created_at  INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX cron_jobs_owner ON cron_jobs(sysuser_id);
