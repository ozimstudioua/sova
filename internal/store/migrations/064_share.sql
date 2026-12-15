-- People let in to single sites. A guest is an account made by an invitation:
-- it has nothing of its own and may use only what is shared with it.
ALTER TABLE users ADD COLUMN guest INTEGER NOT NULL DEFAULT 0;

CREATE TABLE site_access (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    site_id    INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    user_id    INTEGER REFERENCES users(id) ON DELETE CASCADE, -- NULL: invited, not here yet
    note       TEXT    NOT NULL DEFAULT '',
    files      INTEGER NOT NULL DEFAULT 0,
    databases  INTEGER NOT NULL DEFAULT 0,
    token_hash TEXT    NOT NULL DEFAULT '',
    expires_at INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE (site_id, user_id)
);
CREATE INDEX site_access_user ON site_access(user_id);

-- Another client's site now: those the former one let in are not theirs.
CREATE TRIGGER site_access_moved AFTER UPDATE OF sysuser_id ON sites WHEN new.sysuser_id IS NOT old.sysuser_id BEGIN
    DELETE FROM site_access WHERE site_id = new.id;
END;
CREATE TRIGGER site_access_client AFTER UPDATE OF panel_user_id ON sysusers WHEN new.panel_user_id IS NOT old.panel_user_id BEGIN
    DELETE FROM site_access WHERE site_id IN (SELECT id FROM sites WHERE sysuser_id = new.id);
    UPDATE users SET guest = 0 WHERE id = new.panel_user_id;
END;
-- An administrator who gives a guest sites, a plan or a role makes a client.
CREATE TRIGGER guest_owner AFTER INSERT ON sysusers WHEN new.panel_user_id IS NOT NULL BEGIN
    UPDATE users SET guest = 0 WHERE id = new.panel_user_id;
END;
CREATE TRIGGER guest_client AFTER UPDATE OF role, plan_id ON users WHEN new.guest = 1 AND (new.role = 'admin' OR new.plan_id IS NOT NULL) BEGIN
    UPDATE users SET guest = 0 WHERE id = new.id;
END;
