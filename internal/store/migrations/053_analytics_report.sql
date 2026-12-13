-- Who gets the monthly report of a site by mail: '' nobody, 'owner' the client
-- the site belongs to, otherwise an address. And the last month dealt with.
ALTER TABLE sites ADD COLUMN analytics_report TEXT NOT NULL DEFAULT '';
ALTER TABLE sites ADD COLUMN analytics_reported TEXT NOT NULL DEFAULT '';
