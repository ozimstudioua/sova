-- Linux accounts that own sites (site users).
CREATE TABLE sysusers (
    id            INTEGER PRIMARY KEY,
    name          TEXT    NOT NULL UNIQUE,
    panel_user_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
    created_at    INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE sites (
    id            INTEGER PRIMARY KEY,
    domain        TEXT    NOT NULL UNIQUE,
    sysuser_id    INTEGER NOT NULL REFERENCES sysusers(id),
    doc_root      TEXT    NOT NULL,
    www           TEXT    NOT NULL DEFAULT 'redirect',
    mode          TEXT    NOT NULL DEFAULT 'php_fpm',
    php_version   TEXT    NOT NULL DEFAULT '',
    proxy_port    INTEGER NOT NULL DEFAULT 0,
    enabled       INTEGER NOT NULL DEFAULT 1,
    max_body_mb   INTEGER NOT NULL DEFAULT 128,
    memory_limit  TEXT    NOT NULL DEFAULT '256M',
    upload_max    TEXT    NOT NULL DEFAULT '128M',
    max_exec_time INTEGER NOT NULL DEFAULT 60,
    max_children  INTEGER NOT NULL DEFAULT 10,
    show_errors   INTEGER NOT NULL DEFAULT 0,
    status        TEXT    NOT NULL DEFAULT 'pending', -- pending | active | error | deleting
    error         TEXT    NOT NULL DEFAULT '',
    created_by    INTEGER REFERENCES users(id) ON DELETE SET NULL,
    created_at    INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at    INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX sites_owner ON sites(sysuser_id);

CREATE TABLE site_aliases (
    site_id INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    name    TEXT    NOT NULL UNIQUE,
    PRIMARY KEY (site_id, name)
);

-- Background jobs: the panel runs them one at a time through the agent.
CREATE TABLE tasks (
    id          INTEGER PRIMARY KEY,
    kind        TEXT    NOT NULL,
    site_id     INTEGER,
    user_id     INTEGER,
    login       TEXT    NOT NULL DEFAULT '',
    target      TEXT    NOT NULL DEFAULT '',
    params      TEXT    NOT NULL DEFAULT '{}',
    status      TEXT    NOT NULL DEFAULT 'queued', -- queued | running | done | failed
    log         TEXT    NOT NULL DEFAULT '',
    error       TEXT    NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL DEFAULT (unixepoch()),
    started_at  INTEGER,
    finished_at INTEGER
);
CREATE INDEX tasks_site ON tasks(site_id, id);
CREATE INDEX tasks_status ON tasks(status, id);
