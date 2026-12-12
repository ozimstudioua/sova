-- The file watch: files that appeared or changed in owners' data and could
-- run code, until their owner says they are theirs.
CREATE TABLE file_events (
    id         INTEGER PRIMARY KEY,
    sysuser_id INTEGER NOT NULL REFERENCES sysusers(id) ON DELETE CASCADE,
    path       TEXT    NOT NULL,              -- under the owner's data/
    kind       TEXT    NOT NULL,              -- php | binary | script | webconf | phpconf | php_in_image | other
    change     TEXT    NOT NULL DEFAULT 'new', -- new | modified
    size       INTEGER NOT NULL DEFAULT 0,
    ctime      INTEGER NOT NULL DEFAULT 0,
    found_at   INTEGER NOT NULL DEFAULT (unixepoch()),
    seen       INTEGER NOT NULL DEFAULT 0,
    seen_by    TEXT    NOT NULL DEFAULT '',
    seen_at    INTEGER
);
CREATE INDEX file_events_owner ON file_events(sysuser_id, seen);
ALTER TABLE sysusers ADD COLUMN files_scan_at INTEGER NOT NULL DEFAULT 0;
-- A user's own paths the watch skips, one per line.
ALTER TABLE users ADD COLUMN files_exclude TEXT NOT NULL DEFAULT '';
