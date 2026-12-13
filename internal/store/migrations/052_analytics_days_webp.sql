-- What SOVA Analytics counted on one finished day of a site, gzipped JSON.
-- Only sums: no address, browser or visitor is in it.
CREATE TABLE analytics_days (
    site_id INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    day     TEXT NOT NULL,
    meter   INTEGER NOT NULL DEFAULT 0,
    report  BLOB NOT NULL,
    PRIMARY KEY (site_id, day, meter)
) WITHOUT ROWID;

ALTER TABLE sites ADD COLUMN speed_webp INTEGER NOT NULL DEFAULT 0;

-- The WebP copies of a site's images: the last run.
CREATE TABLE site_webp (
    site_id INTEGER PRIMARY KEY REFERENCES sites(id) ON DELETE CASCADE,
    files   INTEGER NOT NULL DEFAULT 0,
    saved   INTEGER NOT NULL DEFAULT 0,
    waiting INTEGER NOT NULL DEFAULT 0,
    error   TEXT NOT NULL DEFAULT '',
    at      INTEGER NOT NULL DEFAULT 0
);
