-- Delegation belongs to the reseller, not to the lifetime of the shop.
ALTER TABLE billing_shops ADD COLUMN cluster_plans INTEGER NOT NULL DEFAULT 0;
ALTER TABLE billing_shops ADD COLUMN cluster_payments INTEGER NOT NULL DEFAULT 0;
CREATE TRIGGER billing_shop_reset_delegation AFTER UPDATE OF reseller,removed ON billing_shops
WHEN NEW.reseller != OLD.reseller OR NEW.removed = 1
BEGIN
  UPDATE billing_shops SET cluster_plans=0,cluster_payments=0 WHERE id=NEW.id;
END;
