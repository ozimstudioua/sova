CREATE TABLE databases (
    id         INTEGER PRIMARY KEY,
    engine     TEXT    NOT NULL,              -- mysql | pgsql
    name       TEXT    NOT NULL,
    user_id    INTEGER REFERENCES users(id) ON DELETE SET NULL, -- panel user who manages it; NULL: admins only
    site_id    INTEGER REFERENCES sites(id) ON DELETE SET NULL,
    comment    TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE (engine, name)
);

CREATE TABLE db_users (
    id          INTEGER PRIMARY KEY,
    database_id INTEGER NOT NULL REFERENCES databases(id) ON DELETE CASCADE,
    engine      TEXT    NOT NULL,
    name        TEXT    NOT NULL,
    created_at  INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE (engine, name)
);
CREATE INDEX db_users_db ON db_users(database_id);
