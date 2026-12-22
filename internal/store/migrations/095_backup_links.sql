-- Copies of another server that runs SOVA too. There: keys that let a backup
-- server take copies, and what it asks to put back. Here: what a plan takes,
-- and what was offered back.
CREATE TABLE backup_keys (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    name         TEXT    NOT NULL,
    secret       TEXT    NOT NULL,                -- sha256 of what the key holds
    created_at   INTEGER NOT NULL DEFAULT (unixepoch()),
    last_used_at INTEGER NOT NULL DEFAULT 0,
    last_copy_at INTEGER NOT NULL DEFAULT 0,
    last_ip      TEXT    NOT NULL DEFAULT ''
);
CREATE TABLE restore_asks (                       -- on the server that gets the data
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    ref        TEXT    NOT NULL UNIQUE,
    key_id     INTEGER NOT NULL REFERENCES backup_keys(id) ON DELETE CASCADE,
    kind       TEXT    NOT NULL,                  -- site | db | mail
    engine     TEXT    NOT NULL DEFAULT '',
    name       TEXT    NOT NULL,
    made_at    INTEGER NOT NULL,
    size       INTEGER NOT NULL DEFAULT 0,
    status     TEXT    NOT NULL DEFAULT 'waiting', -- waiting | approved | declined | running | done | failed
    error      TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE TABLE restore_offers (                     -- on the backup server
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    ref        TEXT    NOT NULL UNIQUE,
    source_id  INTEGER NOT NULL REFERENCES backup_sources(id) ON DELETE CASCADE,
    backup_id  INTEGER NOT NULL,
    backup_gen TEXT    NOT NULL,
    file       TEXT    NOT NULL,
    name       TEXT    NOT NULL,
    status     TEXT    NOT NULL DEFAULT 'waiting', -- as above, and expired
    error      TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);
ALTER TABLE backup_sources ADD COLUMN max_gb INTEGER NOT NULL DEFAULT 0;
ALTER TABLE backup_plans ADD COLUMN remote_items TEXT NOT NULL DEFAULT '';
