-- Folders a backup server may copy by a key, and how much space copies take.
ALTER TABLE backup_keys ADD COLUMN paths TEXT NOT NULL DEFAULT '';
ALTER TABLE restore_asks ADD COLUMN placed TEXT NOT NULL DEFAULT ''; -- where a folder was put
CREATE TABLE backup_repos (                       -- incremental copies: what they really take
    repo TEXT    PRIMARY KEY,
    size INTEGER NOT NULL,
    at   INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE TABLE backup_space (                       -- one line a day
    storage_id INTEGER NOT NULL REFERENCES backup_storages(id) ON DELETE CASCADE,
    day        INTEGER NOT NULL,                  -- days since 1970
    used       INTEGER NOT NULL,                  -- by copies
    total      INTEGER NOT NULL,                  -- 0: unknown
    free       INTEGER NOT NULL,
    at         INTEGER NOT NULL DEFAULT (unixepoch()),
    PRIMARY KEY (storage_id, day)
);
