CREATE TABLE backup_storages (
    id         INTEGER PRIMARY KEY,
    name       TEXT    NOT NULL,
    type       TEXT    NOT NULL,             -- local | sftp | s3
    config     TEXT    NOT NULL DEFAULT '{}', -- agent.BackupTarget as JSON, secrets included
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);
INSERT INTO backup_storages (name, type, config) VALUES ('Local disk', 'local', '{"type":"local"}');

CREATE TABLE backup_plans (
    id          INTEGER PRIMARY KEY,
    name        TEXT    NOT NULL,
    storage_id  INTEGER NOT NULL REFERENCES backup_storages(id),
    frequency   TEXT    NOT NULL DEFAULT 'daily', -- daily | weekly | manual
    hour        INTEGER NOT NULL DEFAULT 3,
    weekday     INTEGER NOT NULL DEFAULT 0,       -- 0 = Sunday
    keep        INTEGER NOT NULL DEFAULT 7,
    sites       TEXT    NOT NULL DEFAULT 'all',   -- all | none | comma-separated ids
    databases   TEXT    NOT NULL DEFAULT 'all',
    enabled     INTEGER NOT NULL DEFAULT 1,
    last_run_at INTEGER,
    created_at  INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE backups (
    id          INTEGER PRIMARY KEY,
    run         TEXT    NOT NULL UNIQUE,
    plan_id     INTEGER REFERENCES backup_plans(id) ON DELETE SET NULL,
    storage_id  INTEGER NOT NULL REFERENCES backup_storages(id),
    status      TEXT    NOT NULL DEFAULT 'running', -- running | done | partial | failed | deleting
    items       TEXT    NOT NULL DEFAULT '[]',      -- [{file,size,kind,site_id,domain,owner,engine,db}]
    size        INTEGER NOT NULL DEFAULT 0,
    error       TEXT    NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL DEFAULT (unixepoch()),
    finished_at INTEGER
);
CREATE INDEX backups_plan ON backups(plan_id);
