-- Telegram chats linked to panel users, and the one-time codes that link them.
CREATE TABLE telegram_links (
    user_id   INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    chat_id   INTEGER NOT NULL UNIQUE,
    tg_name   TEXT    NOT NULL DEFAULT '',
    muted     TEXT    NOT NULL DEFAULT '', -- comma-separated notification categories
    linked_at INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE TABLE telegram_codes (
    code       TEXT    PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at INTEGER NOT NULL
);
