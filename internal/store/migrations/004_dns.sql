CREATE TABLE dns_zones (
    id         INTEGER PRIMARY KEY,
    name       TEXT    NOT NULL UNIQUE,
    user_id    INTEGER REFERENCES users(id) ON DELETE SET NULL, -- a non-admin who manages it; NULL: admins only
    serial     INTEGER NOT NULL DEFAULT 0,
    status     TEXT    NOT NULL DEFAULT 'pending', -- pending | active | error | deleting
    error      TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE dns_records (
    id         INTEGER PRIMARY KEY,
    zone_id    INTEGER NOT NULL REFERENCES dns_zones(id) ON DELETE CASCADE,
    name       TEXT    NOT NULL,
    type       TEXT    NOT NULL,
    ttl        INTEGER NOT NULL DEFAULT 3600,
    priority   INTEGER NOT NULL DEFAULT 0,
    weight     INTEGER NOT NULL DEFAULT 0,
    port       INTEGER NOT NULL DEFAULT 0,
    value      TEXT    NOT NULL,
    acme       INTEGER NOT NULL DEFAULT 0, -- temporary _acme-challenge record made by the panel
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX dns_records_zone ON dns_records(zone_id);
