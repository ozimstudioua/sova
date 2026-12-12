-- Firewall rules; on/off and the default policy live in settings ("firewall").
CREATE TABLE firewall_rules (
    id         INTEGER PRIMARY KEY,
    position   INTEGER NOT NULL DEFAULT 0,
    action     TEXT    NOT NULL,            -- allow | deny
    proto      TEXT    NOT NULL,            -- tcp | udp | both | icmp | any
    ports      TEXT    NOT NULL DEFAULT '',
    source     TEXT    NOT NULL DEFAULT '',
    comment    TEXT    NOT NULL DEFAULT '',
    enabled    INTEGER NOT NULL DEFAULT 1,
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);
