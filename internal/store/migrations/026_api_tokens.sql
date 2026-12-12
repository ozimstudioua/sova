-- Tokens for programs (a billing system, scripts): they act as the admin
-- who made them, without a session or a second factor.
CREATE TABLE api_tokens (
    id           INTEGER PRIMARY KEY,
    user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name         TEXT    NOT NULL,
    token_hash   TEXT    NOT NULL UNIQUE,
    prefix       TEXT    NOT NULL,          -- the first characters, to tell tokens apart
    allowed_ips  TEXT    NOT NULL DEFAULT '', -- space-separated addresses or networks; '' = any
    created_at   INTEGER NOT NULL DEFAULT (unixepoch()),
    last_used_at INTEGER,
    last_ip      TEXT    NOT NULL DEFAULT ''
);
