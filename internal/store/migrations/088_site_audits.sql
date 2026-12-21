CREATE TABLE site_audits (
    site_id INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    options TEXT NOT NULL,
    report BLOB NOT NULL,
    revision TEXT NOT NULL,
    analysis BLOB,
    checked INTEGER NOT NULL,
    next_check INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (site_id, user_id)
);
CREATE INDEX due_site_audits ON site_audits(next_check) WHERE next_check > 0;

CREATE TRIGGER users_siteaudit_forget AFTER DELETE ON users BEGIN
    INSERT INTO module_forget (module, user_id, since) VALUES ('siteaudit', OLD.id, OLD.created_at);
END;
