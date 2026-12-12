-- Moving sites from another SOVA server. The export token of this server
-- lives in settings ("migrate_export").
CREATE TABLE migrations (
    id          INTEGER PRIMARY KEY,
    source      TEXT    NOT NULL,              -- https://host:port of the old server
    token       TEXT    NOT NULL,
    fingerprint TEXT    NOT NULL,              -- SHA-256 of its TLS certificate
    manifest    TEXT    NOT NULL,              -- what the old server offered, JSON
    status      TEXT    NOT NULL DEFAULT 'ready', -- ready | running | done | partial | failed
    items       TEXT    NOT NULL DEFAULT '[]', -- per-item progress, JSON
    replace_ips INTEGER NOT NULL DEFAULT 1,
    created_at  INTEGER NOT NULL DEFAULT (unixepoch()),
    finished_at INTEGER
);
