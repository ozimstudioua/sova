-- SOVA Shield looks at a copy of the site's requests.
ALTER TABLE sites ADD COLUMN shield INTEGER NOT NULL DEFAULT 0;
