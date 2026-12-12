-- A payment keeps the currency it was made in, as an invoice does: the
-- administrator may change the one prices are in.
ALTER TABLE payments ADD COLUMN currency TEXT NOT NULL DEFAULT '';
ALTER TABLE payments_archive ADD COLUMN currency TEXT NOT NULL DEFAULT '';
UPDATE payments SET currency = COALESCE(
    (SELECT i.currency FROM invoices i WHERE i.payment_id = payments.id),
    (SELECT json_extract(value, '$.currency') FROM settings WHERE key = 'billing'), 'грн');
UPDATE payments_archive SET currency = COALESCE(
    (SELECT i.currency FROM invoices_archive i WHERE i.payment_id = payments_archive.id AND i.user_id = payments_archive.user_id AND i.login = payments_archive.login LIMIT 1),
    (SELECT json_extract(value, '$.currency') FROM settings WHERE key = 'billing'), 'грн');

DROP TRIGGER users_archive_billing;
CREATE TRIGGER users_archive_billing BEFORE DELETE ON users
BEGIN
    INSERT INTO invoices_archive (id, number, user_id, login, plan_name, kind, months, amount, currency, status, period_from, period_to, paid_at, payment_id, created_at)
        SELECT id, number, user_id, OLD.login, plan_name, kind, months, amount, currency, status, period_from, period_to, paid_at, payment_id, created_at
        FROM invoices WHERE user_id = OLD.id;
    INSERT INTO payments_archive (id, user_id, login, months, amount, currency, paid_until, note, created_by, created_at)
        SELECT id, user_id, OLD.login, months, amount, currency, paid_until, note, created_by, created_at
        FROM payments WHERE user_id = OLD.id;
    DELETE FROM settings WHERE key = 'setup.user.' || OLD.id;
END;
