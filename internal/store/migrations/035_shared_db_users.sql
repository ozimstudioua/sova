-- One database user may have several databases (as other panels allow):
-- a row per user and database.
CREATE TABLE db_users_new (
    id          INTEGER PRIMARY KEY,
    database_id INTEGER NOT NULL REFERENCES databases(id) ON DELETE CASCADE,
    engine      TEXT    NOT NULL,
    name        TEXT    NOT NULL,
    created_at  INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE (engine, name, database_id)
);
INSERT INTO db_users_new (id, database_id, engine, name, created_at) SELECT id, database_id, engine, name, created_at FROM db_users;
DROP TABLE db_users;
ALTER TABLE db_users_new RENAME TO db_users;
CREATE INDEX db_users_db ON db_users(database_id);
CREATE INDEX db_users_name ON db_users(engine, name);
