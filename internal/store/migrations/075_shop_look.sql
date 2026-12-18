-- A reseller's own look of the billing site.
ALTER TABLE billing_shops ADD COLUMN logo TEXT NOT NULL DEFAULT '';
ALTER TABLE billing_shops ADD COLUMN headline TEXT NOT NULL DEFAULT '';
ALTER TABLE billing_shops ADD COLUMN contacts TEXT NOT NULL DEFAULT '';
