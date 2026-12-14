-- A site taken over in place whose PHP goes on running inside Apache, under
-- its owner's account, as it did before the panel.
ALTER TABLE sites ADD COLUMN php_module INTEGER NOT NULL DEFAULT 0;
