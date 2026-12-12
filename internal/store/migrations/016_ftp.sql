CREATE TABLE ftp_accounts (
    id            INTEGER PRIMARY KEY,
    login         TEXT    NOT NULL UNIQUE,
    sysuser_id    INTEGER NOT NULL REFERENCES sysusers(id) ON DELETE CASCADE,
    dir           TEXT    NOT NULL DEFAULT '', -- relative to /var/www/<owner>/data
    password_hash TEXT    NOT NULL,            -- SHA512-CRYPT
    enabled       INTEGER NOT NULL DEFAULT 1,
    comment       TEXT    NOT NULL DEFAULT '',
    created_at    INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX ftp_accounts_owner ON ftp_accounts(sysuser_id);
