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
-- Ids are used again: a later site must not begin with this one's history.
-- Its client keeps the sum, under a number no site can have.
CREATE TRIGGER traffic_site_gone AFTER DELETE ON sites BEGIN
    INSERT INTO traffic (site_id, day, user_id, bytes_out, bytes_in, hits)
        SELECT -user_id, day, user_id, bytes_out, bytes_in, hits FROM traffic WHERE site_id = OLD.id AND user_id IS NOT NULL
        ON CONFLICT(site_id, day) DO UPDATE SET bytes_out = bytes_out + excluded.bytes_out, bytes_in = bytes_in + excluded.bytes_in, hits = hits + excluded.hits;
    DELETE FROM traffic WHERE site_id = OLD.id;
    DELETE FROM traffic_pos WHERE site_id = OLD.id;
END;
CREATE TRIGGER traffic_user_gone AFTER DELETE ON users BEGIN
    DELETE FROM traffic WHERE site_id = -OLD.id;
    UPDATE traffic SET user_id = NULL WHERE user_id = OLD.id;
END;
