CREATE TABLE billing_domains (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    shop INTEGER REFERENCES billing_shops(id) ON DELETE CASCADE
);
ALTER TABLE billing_posts ADD COLUMN rich INTEGER NOT NULL DEFAULT 0;
-- Existing attempts were opened with the panel's merchant keys.
ALTER TABLE online_payments ADD COLUMN merchant INTEGER NOT NULL DEFAULT 0;
