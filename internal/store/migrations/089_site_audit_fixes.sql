-- The latest applied Site Audit fix of a site, with the files before and
-- after, so it can be undone.
CREATE TABLE site_audit_fixes (
    site_id INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    applied INTEGER NOT NULL,
    undone INTEGER NOT NULL DEFAULT 0,
    files BLOB NOT NULL,
    PRIMARY KEY (site_id, user_id)
);
