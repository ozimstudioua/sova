-- Plans for resellers are kept apart from the plans clients are on. "clients"
-- is the client limit a new reseller of the plan starts with; 0: no limit.
ALTER TABLE hosting_plans ADD COLUMN reseller INTEGER NOT NULL DEFAULT 0;
ALTER TABLE hosting_plans ADD COLUMN clients INTEGER NOT NULL DEFAULT 0;
-- A shop without a plan has no limits, so a plan in use must not vanish.
CREATE TRIGGER billing_ceiling BEFORE DELETE ON hosting_plans
WHEN EXISTS(SELECT 1 FROM billing_shops WHERE template=OLD.id AND removed=0)
BEGIN
    SELECT RAISE(ABORT, 'reseller plan in use');
END;
