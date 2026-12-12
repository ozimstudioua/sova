-- SQLite hands a deleted row's id out again. A task that waited, or a
-- request that was checking something over the network, must not act on the
-- row that got the id meanwhile: gen tells them apart (see 038).
ALTER TABLE backup_storages ADD COLUMN gen TEXT NOT NULL DEFAULT '';
ALTER TABLE backup_plans ADD COLUMN gen TEXT NOT NULL DEFAULT '';
ALTER TABLE backups ADD COLUMN gen TEXT NOT NULL DEFAULT '';
UPDATE backup_storages SET gen = lower(hex(randomblob(16)));
UPDATE backup_plans SET gen = lower(hex(randomblob(16)));
UPDATE backups SET gen = lower(hex(randomblob(16)));
CREATE TRIGGER backup_storages_gen AFTER INSERT ON backup_storages BEGIN
    UPDATE backup_storages SET gen = lower(hex(randomblob(16))) WHERE id = NEW.id;
END;
CREATE TRIGGER backup_plans_gen AFTER INSERT ON backup_plans BEGIN
    UPDATE backup_plans SET gen = lower(hex(randomblob(16))) WHERE id = NEW.id;
END;
CREATE TRIGGER backups_gen AFTER INSERT ON backups BEGIN
    UPDATE backups SET gen = lower(hex(randomblob(16))) WHERE id = NEW.id;
END;

-- Tasks already waiting: bound to what they were made for, as far as their
-- name and owner still say so. The others get nothing and will refuse.
UPDATE tasks SET params = json_set(params, '$.gen', (
        SELECT p.gen FROM backup_plans p WHERE p.id = json_extract(tasks.params, '$.plan_id') AND p.name = tasks.target AND p.created_at <= tasks.created_at
            AND ((tasks.kind = 'backup.run' AND p.user_id IS NULL) OR (tasks.kind = 'cbackup.run' AND p.user_id = tasks.user_id))))
    WHERE status IN ('queued', 'running') AND kind IN ('backup.run', 'cbackup.run');
UPDATE tasks SET params = json_set(params, '$.gen', (
        SELECT b.gen FROM backups b WHERE b.id = json_extract(tasks.params, '$.backup_id') AND b.run = tasks.target
            AND ((tasks.kind = 'backup.delete' AND b.user_id IS NULL) OR (tasks.kind = 'cbackup.delete' AND b.user_id = tasks.user_id))))
    WHERE status IN ('queued', 'running') AND kind IN ('backup.delete', 'cbackup.delete');
UPDATE tasks SET params = json_set(params, '$.user_id', user_id, '$.user_gen', (SELECT u.gen FROM users u WHERE u.id = tasks.user_id))
    WHERE status IN ('queued', 'running') AND kind = 'cbackup.delete' AND user_id IS NOT NULL;
UPDATE tasks SET params = json_set(params, '$.gen', (
        SELECT b.gen FROM backups b WHERE b.id = json_extract(tasks.params, '$.backup_id') AND b.created_at <= tasks.created_at))
    WHERE status IN ('queued', 'running') AND kind IN ('backup.restore', 'cbackup.restore');

-- What the server still has to be told about an owner account.
-- ssh_held: the mode it had before its user was blocked ('': not blocked);
-- the keys and the password stay on record and come back with the user.
ALTER TABLE sysusers ADD COLUMN ssh_held TEXT NOT NULL DEFAULT '';
-- ssh_revoke: its user is gone or another one has it now; the password and
-- the keys they knew have to go.
ALTER TABLE sysusers ADD COLUMN ssh_revoke INTEGER NOT NULL DEFAULT 0;
-- Why the last try did not work ('': it did). Tried again until it does.
ALTER TABLE sysusers ADD COLUMN ssh_error TEXT NOT NULL DEFAULT '';

-- A deleted user's ways in to the server go with them, whoever deletes them.
-- The hash fits no password: an account turned on again needs a new one.
CREATE TRIGGER users_revoke_access BEFORE DELETE ON users
BEGIN
    UPDATE sysusers SET ssh_revoke = 1, ssh_init = '', ssh_own = '', ssh_held = '' WHERE panel_user_id = OLD.id;
    UPDATE ftp_accounts SET enabled = 0, password_hash = '$6$revoked$......................................................................................'
        WHERE sysuser_id IN (SELECT id FROM sysusers WHERE panel_user_id = OLD.id);
END;

-- Attempts to pay outlive the invoice and the client: the money may still
-- come, and what waits for a person's decision must not vanish. number is
-- never given out twice, unlike the invoice's id.
CREATE TABLE online_payments_new (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    key         TEXT    NOT NULL UNIQUE,
    invoice_id  INTEGER REFERENCES invoices(id) ON DELETE SET NULL,
    number      TEXT    NOT NULL DEFAULT '',           -- the invoice's
    login       TEXT    NOT NULL DEFAULT '',           -- the client's
    provider    TEXT    NOT NULL,
    ref         TEXT    NOT NULL DEFAULT '',
    amount      INTEGER NOT NULL,
    currency    TEXT    NOT NULL,
    url         TEXT    NOT NULL DEFAULT '',
    back        TEXT    NOT NULL DEFAULT '/payment',
    test        INTEGER NOT NULL DEFAULT 0,            -- made with test keys: no real money, pays nothing
    status      TEXT    NOT NULL DEFAULT 'created',    -- created | paid | failed | test | review | unknown | seen
    checked_at  INTEGER NOT NULL DEFAULT 0,            -- asked
    answered_at INTEGER NOT NULL DEFAULT 0,            -- and answered
    created_at  INTEGER NOT NULL DEFAULT (unixepoch())
);
INSERT INTO online_payments_new (id, key, invoice_id, number, login, provider, ref, amount, currency, url, back, test, status, checked_at, created_at)
    SELECT o.id, o.key, o.invoice_id, i.number, COALESCE(u.login, ''), o.provider, o.ref, o.amount, o.currency, o.url, o.back,
        CASE o.provider WHEN 'liqpay' THEN COALESCE((SELECT json_extract(value, '$.liqpay.id') LIKE 'sandbox\_%' ESCAPE '\' FROM settings WHERE key = 'pay_online'), 0)
            WHEN 'paypal' THEN COALESCE((SELECT json_extract(value, '$.paypal.sandbox') FROM settings WHERE key = 'pay_online'), 0) ELSE 0 END,
        o.status, o.checked_at, o.created_at
    FROM online_payments o JOIN invoices i ON i.id = o.invoice_id LEFT JOIN users u ON u.id = i.user_id;
DROP TABLE online_payments;
ALTER TABLE online_payments_new RENAME TO online_payments;
CREATE INDEX online_payments_invoice ON online_payments(invoice_id);
CREATE INDEX online_payments_status ON online_payments(status);
