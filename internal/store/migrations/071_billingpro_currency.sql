-- Keep the currency quoted at checkout even when approval comes later.
ALTER TABLE billing_orders ADD COLUMN quoted_currency TEXT NOT NULL DEFAULT '';
