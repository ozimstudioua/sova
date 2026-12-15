-- What the last check of each owner's files for viruses gave.
CREATE TABLE virus_scans (
    sysuser_id  INTEGER PRIMARY KEY REFERENCES sysusers(id) ON DELETE CASCADE,
    files       INTEGER NOT NULL DEFAULT 0,
    error       TEXT    NOT NULL DEFAULT '',
    finished_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE virus_hits (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    sysuser_id INTEGER NOT NULL REFERENCES sysusers(id) ON DELETE CASCADE,
    path       TEXT    NOT NULL,
    signature  TEXT    NOT NULL,
    ignored    INTEGER NOT NULL DEFAULT 0, -- a person says it is a false alarm
    found_at   INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE (sysuser_id, path)
);
