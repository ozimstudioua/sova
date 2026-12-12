-- Clients back up too. A storage, a plan and a run belong to a client
-- (user_id) or to the administrators (NULL).
ALTER TABLE backup_storages ADD COLUMN user_id INTEGER REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE backup_plans ADD COLUMN user_id INTEGER REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE backups ADD COLUMN user_id INTEGER REFERENCES users(id) ON DELETE SET NULL;
CREATE INDEX backups_user ON backups(user_id);

-- With a client go their plans and the keys to their storages (the copies
-- there are theirs and stay). Copies on this server's disk stay too and
-- become the administrators'.
CREATE TRIGGER users_backups BEFORE DELETE ON users
BEGIN
    DELETE FROM backups WHERE storage_id IN (SELECT id FROM backup_storages WHERE user_id = OLD.id);
    UPDATE backups SET user_id = NULL WHERE user_id = OLD.id;
    DELETE FROM backup_plans WHERE user_id = OLD.id;
    DELETE FROM backup_storages WHERE user_id = OLD.id;
END;
