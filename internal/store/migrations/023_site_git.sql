-- Deploys from Git: a site's folder follows a branch of a repository.
CREATE TABLE site_git (
    site_id      INTEGER PRIMARY KEY REFERENCES sites(id) ON DELETE CASCADE,
    repo         TEXT    NOT NULL,
    branch       TEXT    NOT NULL DEFAULT 'main',
    dir          TEXT    NOT NULL,              -- under the owner's data/
    commands     TEXT    NOT NULL DEFAULT '',   -- run as the owner after each deploy
    auto         INTEGER NOT NULL DEFAULT 0,    -- deploy on the webhook
    hook_secret  TEXT    NOT NULL,
    last_commit  TEXT    NOT NULL DEFAULT '',
    last_subject TEXT    NOT NULL DEFAULT '',
    last_status  TEXT    NOT NULL DEFAULT '',   -- done | failed
    last_at      INTEGER NOT NULL DEFAULT 0
);
