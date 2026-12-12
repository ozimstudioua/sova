-- System files join the file watch: their events have no owner.
CREATE TABLE file_events_new (
    id         INTEGER PRIMARY KEY,
    sysuser_id INTEGER REFERENCES sysusers(id) ON DELETE CASCADE, -- NULL: the server's own files
    path       TEXT    NOT NULL,
    kind       TEXT    NOT NULL,
    change     TEXT    NOT NULL DEFAULT 'new',
    size       INTEGER NOT NULL DEFAULT 0,
    ctime      INTEGER NOT NULL DEFAULT 0,
    found_at   INTEGER NOT NULL DEFAULT (unixepoch()),
    seen       INTEGER NOT NULL DEFAULT 0,
    seen_by    TEXT    NOT NULL DEFAULT '',
    seen_at    INTEGER
);
INSERT INTO file_events_new SELECT * FROM file_events;
DROP TABLE file_events;
ALTER TABLE file_events_new RENAME TO file_events;
CREATE INDEX file_events_owner ON file_events(sysuser_id, seen);
