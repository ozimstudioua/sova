-- The site monitor opens the site. On for every site until it is switched off.
ALTER TABLE sites ADD COLUMN monitor INTEGER NOT NULL DEFAULT 1;
