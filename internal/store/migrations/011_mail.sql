-- Mail domains: a non-admin owner (user_id) manages its mailboxes.
CREATE TABLE mail_domains (
    id         INTEGER PRIMARY KEY,
    name       TEXT    NOT NULL UNIQUE,
    user_id    INTEGER REFERENCES users(id) ON DELETE SET NULL,
    catch_all  TEXT    NOT NULL DEFAULT '',
    dkim       TEXT    NOT NULL DEFAULT '', -- TXT value of sova._domainkey
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE mail_boxes (
    id            INTEGER PRIMARY KEY,
    domain_id     INTEGER NOT NULL REFERENCES mail_domains(id) ON DELETE CASCADE,
    local         TEXT    NOT NULL,
    password_hash TEXT    NOT NULL,
    quota_mb      INTEGER NOT NULL DEFAULT 0,  -- 0: no limit
    enabled       INTEGER NOT NULL DEFAULT 1,
    forward       TEXT    NOT NULL DEFAULT '', -- comma-separated addresses
    keep_copy     INTEGER NOT NULL DEFAULT 1,
    auto_subject  TEXT    NOT NULL DEFAULT '',
    auto_body     TEXT    NOT NULL DEFAULT '',
    note          TEXT    NOT NULL DEFAULT '',
    created_at    INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE (domain_id, local)
);

CREATE TABLE mail_aliases (
    id         INTEGER PRIMARY KEY,
    domain_id  INTEGER NOT NULL REFERENCES mail_domains(id) ON DELETE CASCADE,
    local      TEXT    NOT NULL,
    targets    TEXT    NOT NULL, -- comma-separated addresses
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE (domain_id, local)
);
