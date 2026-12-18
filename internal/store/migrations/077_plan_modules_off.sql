-- Modules a reseller took out of a shop plan, as ",name,name,".
ALTER TABLE hosting_plans ADD COLUMN modules_off TEXT NOT NULL DEFAULT '';
