-- SOVA Shield may stop the addresses that attack this site.
ALTER TABLE sites ADD COLUMN shield_block INTEGER NOT NULL DEFAULT 0;
