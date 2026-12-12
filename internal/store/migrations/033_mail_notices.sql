-- Notifications by e-mail as well as Telegram: the categories a user wants
-- by mail (comma-separated).
ALTER TABLE users ADD COLUMN mail_cats TEXT NOT NULL DEFAULT '';
