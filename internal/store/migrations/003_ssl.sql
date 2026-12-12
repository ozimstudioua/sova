ALTER TABLE sites ADD COLUMN force_https INTEGER NOT NULL DEFAULT 1;
ALTER TABLE sites ADD COLUMN hsts INTEGER NOT NULL DEFAULT 0;

-- One certificate per site. The private key never leaves the agent.
CREATE TABLE certificates (
    site_id       INTEGER PRIMARY KEY REFERENCES sites(id) ON DELETE CASCADE,
    kind          TEXT    NOT NULL,                    -- letsencrypt | custom
    challenge     TEXT    NOT NULL DEFAULT 'http',     -- http | dns
    names         TEXT    NOT NULL DEFAULT '[]',       -- names requested, JSON
    status        TEXT    NOT NULL DEFAULT 'pending',  -- pending | awaiting_dns | active | error | removing
    error         TEXT    NOT NULL DEFAULT '',
    issuer        TEXT    NOT NULL DEFAULT '',
    cert_names    TEXT    NOT NULL DEFAULT '[]',       -- names in the installed certificate, JSON
    not_before    INTEGER NOT NULL DEFAULT 0,
    not_after     INTEGER NOT NULL DEFAULT 0,          -- 0: nothing installed yet
    auto_renew    INTEGER NOT NULL DEFAULT 1,
    order_url     TEXT    NOT NULL DEFAULT '',
    dns_records   TEXT    NOT NULL DEFAULT '[]',       -- [{name, value}] waiting to be added, JSON
    last_attempt  INTEGER NOT NULL DEFAULT 0,
    failures      INTEGER NOT NULL DEFAULT 0,
    created_at    INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at    INTEGER NOT NULL DEFAULT (unixepoch())
);
