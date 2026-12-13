-- Deleted accounts whose data a module still has to erase (SOVA AI keeps each
-- client's API key and conversations). Written with the deletion itself and kept
-- until the module says it is done, also while it is stopped or removed: its data
-- stays on the disk then. Ids are given out again, so since (users.created_at)
-- says which account is meant.
CREATE TABLE module_forget (
    id      INTEGER PRIMARY KEY AUTOINCREMENT,
    module  TEXT NOT NULL,
    user_id INTEGER NOT NULL,
    since   INTEGER NOT NULL
);
CREATE TRIGGER users_module_forget AFTER DELETE ON users BEGIN
    INSERT INTO module_forget (module, user_id, since) VALUES ('ai', OLD.id, OLD.created_at);
END;
