-- A paused shop stays in the reseller list. Removing the role hides it,
-- retaining the shop for a later grant to the same account.
ALTER TABLE billing_shops ADD COLUMN removed INTEGER NOT NULL DEFAULT 0;
