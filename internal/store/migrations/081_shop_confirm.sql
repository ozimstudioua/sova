-- A registration on a reseller's site waits in status 'unconfirmed' until
-- the link mailed to its address is opened: nobody makes accounts or sends
-- the server's letters in the name of an address that is not theirs.
ALTER TABLE billing_orders ADD COLUMN confirm_hash TEXT NOT NULL DEFAULT '';
CREATE INDEX billing_orders_confirm ON billing_orders(confirm_hash) WHERE confirm_hash != '';
-- The promo code is spent when the address is confirmed, not before.
ALTER TABLE billing_orders ADD COLUMN promo TEXT NOT NULL DEFAULT '';
