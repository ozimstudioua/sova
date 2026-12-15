-- What each site sent and received, by day. The rows outlive the site: a
-- deleted one does not give its client the month's traffic back.
CREATE TABLE traffic (
    site_id   INTEGER NOT NULL,
    day       TEXT NOT NULL,
    user_id   INTEGER,
    bytes_out INTEGER NOT NULL DEFAULT 0,
    bytes_in  INTEGER NOT NULL DEFAULT 0,
    hits      INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (site_id, day)
) WITHOUT ROWID;
CREATE INDEX traffic_user ON traffic(user_id, day);
-- How far each site's counting log was read.
CREATE TABLE traffic_pos (
    site_id INTEGER PRIMARY KEY,
    inode   INTEGER NOT NULL,
    pos     INTEGER NOT NULL
);
ALTER TABLE hosting_plans ADD COLUMN traffic_gb INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN traffic_told TEXT NOT NULL DEFAULT '';
