CREATE TABLE users (
    id                  INTEGER PRIMARY KEY,
    login               TEXT    NOT NULL UNIQUE COLLATE NOCASE,
    password_hash       TEXT    NOT NULL,
    role                TEXT    NOT NULL DEFAULT 'user' CHECK (role IN ('admin', 'user')),
    status              TEXT    NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    email               TEXT    NOT NULL DEFAULT '',
    lang                TEXT    NOT NULL DEFAULT 'uk',
    totp_secret         TEXT    NOT NULL DEFAULT '',
    totp_pending        TEXT    NOT NULL DEFAULT '',
    totp_enabled        INTEGER NOT NULL DEFAULT 0,
    totp_last_step      INTEGER NOT NULL DEFAULT 0,
    created_at          INTEGER NOT NULL DEFAULT (unixepoch()),
    password_changed_at INTEGER NOT NULL DEFAULT (unixepoch()),
    last_login_at       INTEGER
);

-- Only a hash of the session token is stored: a leaked database does not
-- leak live sessions.
CREATE TABLE sessions (
    token_hash   TEXT    PRIMARY KEY,
    user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    mfa_pending  INTEGER NOT NULL DEFAULT 0,
    created_at   INTEGER NOT NULL DEFAULT (unixepoch()),
    last_seen_at INTEGER NOT NULL DEFAULT (unixepoch()),
    expires_at   INTEGER NOT NULL,
    ip           TEXT    NOT NULL DEFAULT '',
    user_agent   TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX sessions_user ON sessions(user_id);

CREATE TABLE audit (
    id      INTEGER PRIMARY KEY,
    ts      INTEGER NOT NULL DEFAULT (unixepoch()),
    user_id INTEGER,
    login   TEXT    NOT NULL DEFAULT '',
    ip      TEXT    NOT NULL DEFAULT '',
    action  TEXT    NOT NULL,
    target  TEXT    NOT NULL DEFAULT '',
    ok      INTEGER NOT NULL DEFAULT 1,
    details TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX audit_ts ON audit(ts);
CREATE INDEX audit_user ON audit(user_id, ts);

-- One row per minute: averages of the 10-second samples.
CREATE TABLE metrics (
    ts          INTEGER PRIMARY KEY,
    cpu         REAL NOT NULL,
    mem_used    INTEGER NOT NULL,
    mem_cache   INTEGER NOT NULL,
    mem_total   INTEGER NOT NULL,
    swap_used   INTEGER NOT NULL,
    load1       REAL NOT NULL,
    net_rx      REAL NOT NULL,
    net_tx      REAL NOT NULL,
    disk_read   REAL NOT NULL,
    disk_write  REAL NOT NULL
) WITHOUT ROWID;

CREATE TABLE settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
) WITHOUT ROWID;
