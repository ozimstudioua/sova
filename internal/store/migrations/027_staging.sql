-- A password on a whole site (HTTP basic auth), and test copies of sites.
ALTER TABLE sites ADD COLUMN auth_user TEXT NOT NULL DEFAULT '';
ALTER TABLE sites ADD COLUMN auth_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE sites ADD COLUMN staging_of INTEGER REFERENCES sites(id) ON DELETE SET NULL;
