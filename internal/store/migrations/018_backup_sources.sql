-- Other servers backups are pulled from over SSH.
CREATE TABLE backup_sources (
    id         INTEGER PRIMARY KEY,
    name       TEXT    NOT NULL UNIQUE,
    config     TEXT    NOT NULL, -- JSON: host, port, user, password/key, host_key, sudo
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);
-- A plan with a source backs up that server instead of this one.
ALTER TABLE backup_plans ADD COLUMN source_id INTEGER REFERENCES backup_sources(id) ON DELETE CASCADE;
ALTER TABLE backup_plans ADD COLUMN remote_paths TEXT NOT NULL DEFAULT '';    -- one folder per line
ALTER TABLE backup_plans ADD COLUMN remote_excludes TEXT NOT NULL DEFAULT ''; -- one tar pattern per line
ALTER TABLE backup_plans ADD COLUMN remote_dbs TEXT NOT NULL DEFAULT '';      -- "all" or engine:name per line
