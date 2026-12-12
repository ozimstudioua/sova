-- Archives of a plan with a password are encrypted (age, scrypt); each run
-- keeps the password it was made with, so changing it later breaks nothing.
ALTER TABLE backup_plans ADD COLUMN password TEXT NOT NULL DEFAULT '';
ALTER TABLE backups ADD COLUMN password TEXT NOT NULL DEFAULT '';
