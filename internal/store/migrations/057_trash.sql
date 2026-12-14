-- The trash: what is deleted stops working at once and goes for good later.
-- The rows stay where they are, with trashed set; a site in the trash has
-- status 'deleting' too, so whatever leaves those out leaves it out.
ALTER TABLE sites ADD COLUMN trashed INTEGER NOT NULL DEFAULT 0;
ALTER TABLE databases ADD COLUMN trashed INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN trashed INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sysusers ADD COLUMN trashed INTEGER NOT NULL DEFAULT 0;

-- AUTOINCREMENT: a waiting task names its item by id, which must not be
-- handed out again.
CREATE TABLE trash (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    kind       TEXT    NOT NULL,                  -- site | db | user | owner | files
    ref        INTEGER NOT NULL DEFAULT 0,        -- id of the row in its table; 0 for files
    name       TEXT    NOT NULL,                  -- domain, database, login, owner account, path
    parent     INTEGER REFERENCES trash(id) ON DELETE SET NULL, -- deleted together with it
    data       TEXT    NOT NULL DEFAULT '{}',
    state      TEXT    NOT NULL DEFAULT 'closing', -- closing | in | opening | purging
    error      TEXT    NOT NULL DEFAULT '',       -- why the last step failed; tried again
    tried_at   INTEGER NOT NULL DEFAULT 0,
    deleted_by INTEGER REFERENCES users(id) ON DELETE SET NULL,
    login      TEXT    NOT NULL DEFAULT '',       -- of who deleted it
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    purge_at   INTEGER NOT NULL
);
CREATE INDEX trash_ref ON trash(kind, ref);
CREATE INDEX trash_purge ON trash(purge_at);

-- A step that was under way when the row went to the trash must not bring
-- its status back.
CREATE TRIGGER sites_trashed AFTER UPDATE OF status ON sites WHEN NEW.trashed = 1 AND NEW.status <> 'deleting' BEGIN
    UPDATE sites SET status = 'deleting' WHERE id = NEW.id;
END;
CREATE TRIGGER users_trashed AFTER UPDATE OF status ON users WHEN NEW.trashed = 1 AND NEW.status <> 'disabled' BEGIN
    UPDATE users SET status = 'disabled' WHERE id = NEW.id;
END;
