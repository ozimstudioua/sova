-- The site graph follows the site. The plan keeps only the bytes sent for that client.
CREATE TABLE traffic_usage (
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    day TEXT NOT NULL,
    bytes_out INTEGER NOT NULL,
    PRIMARY KEY (user_id, day)
) WITHOUT ROWID;
INSERT INTO traffic_usage SELECT user_id, day, SUM(bytes_out) FROM traffic
    WHERE user_id IN (SELECT id FROM users) GROUP BY user_id, day;

DROP TRIGGER traffic_site_gone;
DROP TRIGGER traffic_user_gone;
DELETE FROM traffic WHERE site_id < 0;
DROP INDEX traffic_user;
ALTER TABLE traffic DROP COLUMN user_id;
CREATE TRIGGER traffic_site_gone AFTER DELETE ON sites BEGIN
    DELETE FROM traffic WHERE site_id = OLD.id;
    DELETE FROM traffic_pos WHERE site_id = OLD.id;
END;
