-- The archive keeps its own keys: SQLite hands a deleted client's highest
-- invoice and payment ids out again, and an archive keyed by them lost the
-- first client's records when the second one went.
DROP TRIGGER users_archive_billing;

CREATE TABLE invoices_archive_new (
    archive_id  INTEGER PRIMARY KEY AUTOINCREMENT,
    id          INTEGER NOT NULL, -- what it was in invoices
    number      TEXT    NOT NULL,
    user_id     INTEGER NOT NULL,
    login       TEXT    NOT NULL,
    plan_name   TEXT    NOT NULL,
    kind        TEXT    NOT NULL,
    months      INTEGER NOT NULL,
    amount      INTEGER NOT NULL,
    currency    TEXT    NOT NULL,
    status      TEXT    NOT NULL,
    period_from INTEGER NOT NULL,
    period_to   INTEGER NOT NULL,
    paid_at     INTEGER,
    payment_id  INTEGER,
    created_at  INTEGER NOT NULL,
    archived_at INTEGER NOT NULL DEFAULT (unixepoch())
);
INSERT INTO invoices_archive_new (id, number, user_id, login, plan_name, kind, months, amount, currency, status, period_from, period_to, paid_at, payment_id, created_at, archived_at)
    SELECT id, number, user_id, login, plan_name, kind, months, amount, currency, status, period_from, period_to, paid_at, payment_id, created_at, archived_at
    FROM invoices_archive ORDER BY archived_at, id;
DROP TABLE invoices_archive;
ALTER TABLE invoices_archive_new RENAME TO invoices_archive;

CREATE TABLE payments_archive_new (
    archive_id  INTEGER PRIMARY KEY AUTOINCREMENT,
    id          INTEGER NOT NULL, -- what it was in payments
    user_id     INTEGER NOT NULL,
    login       TEXT    NOT NULL,
    months      INTEGER NOT NULL,
    amount      INTEGER NOT NULL,
    paid_until  INTEGER NOT NULL,
    note        TEXT    NOT NULL,
    created_by  TEXT    NOT NULL,
    created_at  INTEGER NOT NULL,
    archived_at INTEGER NOT NULL DEFAULT (unixepoch())
);
INSERT INTO payments_archive_new (id, user_id, login, months, amount, paid_until, note, created_by, created_at, archived_at)
    SELECT id, user_id, login, months, amount, paid_until, note, created_by, created_at, archived_at
    FROM payments_archive ORDER BY archived_at, id;
DROP TABLE payments_archive;
ALTER TABLE payments_archive_new RENAME TO payments_archive;

-- What a deleted account leaves under its id goes too: the next account
-- may get that id.
CREATE TRIGGER users_archive_billing BEFORE DELETE ON users
BEGIN
    INSERT INTO invoices_archive (id, number, user_id, login, plan_name, kind, months, amount, currency, status, period_from, period_to, paid_at, payment_id, created_at)
        SELECT id, number, user_id, OLD.login, plan_name, kind, months, amount, currency, status, period_from, period_to, paid_at, payment_id, created_at
        FROM invoices WHERE user_id = OLD.id;
    INSERT INTO payments_archive (id, user_id, login, months, amount, paid_until, note, created_by, created_at)
        SELECT id, user_id, OLD.login, months, amount, paid_until, note, created_by, created_at
        FROM payments WHERE user_id = OLD.id;
    DELETE FROM settings WHERE key = 'setup.user.' || OLD.id;
END;

-- gen tells one row from a later one that got the same id and name: a move
-- remembers it for what it made, and never touches anything else.
ALTER TABLE users ADD COLUMN gen TEXT NOT NULL DEFAULT '';
ALTER TABLE sites ADD COLUMN gen TEXT NOT NULL DEFAULT '';
ALTER TABLE databases ADD COLUMN gen TEXT NOT NULL DEFAULT '';
ALTER TABLE mail_domains ADD COLUMN gen TEXT NOT NULL DEFAULT '';
UPDATE users SET gen = lower(hex(randomblob(16)));
UPDATE sites SET gen = lower(hex(randomblob(16)));
UPDATE databases SET gen = lower(hex(randomblob(16)));
UPDATE mail_domains SET gen = lower(hex(randomblob(16)));
CREATE TRIGGER users_gen AFTER INSERT ON users BEGIN
    UPDATE users SET gen = lower(hex(randomblob(16))) WHERE id = NEW.id;
END;
CREATE TRIGGER sites_gen AFTER INSERT ON sites BEGIN
    UPDATE sites SET gen = lower(hex(randomblob(16))) WHERE id = NEW.id;
END;
CREATE TRIGGER databases_gen AFTER INSERT ON databases BEGIN
    UPDATE databases SET gen = lower(hex(randomblob(16))) WHERE id = NEW.id;
END;
CREATE TRIGGER mail_domains_gen AFTER INSERT ON mail_domains BEGIN
    UPDATE mail_domains SET gen = lower(hex(randomblob(16))) WHERE id = NEW.id;
END;
