-- "Sign in as": an administrator's session for another user.
ALTER TABLE sessions ADD COLUMN impersonator_id INTEGER REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE sessions ADD COLUMN parent_hash TEXT NOT NULL DEFAULT ''; -- the administrator's own session
