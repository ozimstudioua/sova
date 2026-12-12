-- Who a panel user is: shown to the administrator and used to address mail.
ALTER TABLE users ADD COLUMN first_name TEXT NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN last_name  TEXT NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN phone      TEXT NOT NULL DEFAULT '';
