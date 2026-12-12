-- What a client may use over SSH comes from the plan, or from the user where
-- an administrator chose otherwise ('': as in the plan).
ALTER TABLE hosting_plans ADD COLUMN ssh TEXT NOT NULL DEFAULT 'sftp'; -- none | sftp | shell
ALTER TABLE users ADD COLUMN ssh TEXT NOT NULL DEFAULT '';

-- Less than allowed, by the client's own choice ('': all that is allowed).
ALTER TABLE sysusers ADD COLUMN ssh_own TEXT NOT NULL DEFAULT '';
-- Whether a password was set.
ALTER TABLE sysusers ADD COLUMN ssh_pass INTEGER NOT NULL DEFAULT 0;
-- Crypt hash of a new owner's first password, until the account exists.
ALTER TABLE sysusers ADD COLUMN ssh_init TEXT NOT NULL DEFAULT '';

UPDATE sysusers SET ssh_pass = 1 WHERE ssh_mode <> 'none';
-- Those who have a shell keep it, and only where they had it.
UPDATE users SET ssh = 'shell' WHERE role = 'user' AND id IN (SELECT panel_user_id FROM sysusers WHERE ssh_mode = 'shell');
UPDATE sysusers SET ssh_own = ssh_mode WHERE ssh_mode <> 'shell' AND panel_user_id IN (SELECT id FROM users WHERE ssh = 'shell');
