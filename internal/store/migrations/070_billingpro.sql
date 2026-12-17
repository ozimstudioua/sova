-- Reseller is an additional capability of an ordinary panel account.
CREATE TABLE billing_shops (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    reseller INTEGER UNIQUE REFERENCES users(id) ON DELETE SET NULL,
    site INTEGER UNIQUE REFERENCES sites(id) ON DELETE SET NULL,
    template INTEGER REFERENCES hosting_plans(id) ON DELETE SET NULL,
    capacity INTEGER NOT NULL CHECK(capacity BETWEEN 1 AND 100000),
    enabled INTEGER NOT NULL DEFAULT 1,
    title TEXT NOT NULL,
    intro TEXT NOT NULL DEFAULT '',
    color TEXT NOT NULL DEFAULT '#4056ba'
);
ALTER TABLE users ADD COLUMN shop INTEGER REFERENCES billing_shops(id) ON DELETE RESTRICT;
CREATE INDEX shop_clients ON users(shop);
ALTER TABLE hosting_plans ADD COLUMN shop INTEGER REFERENCES billing_shops(id) ON DELETE RESTRICT;
ALTER TABLE billing_orders ADD COLUMN shop INTEGER REFERENCES billing_shops(id) ON DELETE RESTRICT;
ALTER TABLE billing_orders ADD COLUMN discount INTEGER NOT NULL DEFAULT 0;
ALTER TABLE billing_orders ADD COLUMN registration TEXT NOT NULL DEFAULT '';
ALTER TABLE billing_orders ADD COLUMN pw_hash TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX shop_registration ON billing_orders(shop,email COLLATE NOCASE) WHERE shop IS NOT NULL AND status='new';
CREATE TABLE billing_posts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    shop INTEGER NOT NULL REFERENCES billing_shops(id),
    kind TEXT NOT NULL CHECK(kind IN ('page','news')),
    title TEXT NOT NULL, body TEXT NOT NULL, published INTEGER NOT NULL,
    created INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE TABLE billing_promos (
    shop INTEGER NOT NULL REFERENCES billing_shops(id),
    code TEXT NOT NULL, discount INTEGER NOT NULL CHECK(discount BETWEEN 1 AND 99),
    remaining INTEGER NOT NULL CHECK(remaining >= 0),
    PRIMARY KEY(shop,code)
);
ALTER TABLE billing_orders ADD COLUMN quoted INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN shop_blocked INTEGER NOT NULL DEFAULT 0;
-- User ids may be reused. Keep historical invoices and clients tied to
-- the old shop, which becomes inaccessible when the reseller is purged.
CREATE TRIGGER billing_retire AFTER UPDATE OF reseller ON billing_shops WHEN NEW.reseller IS NULL
BEGIN
    UPDATE billing_shops SET enabled=0 WHERE id=NEW.id;
    UPDATE billing_orders SET status='rejected',pw_hash='' WHERE shop=NEW.id AND status='new';
END;
