-- Invoice numbers come from a counter per year, never from a count of the
-- invoices there are: a deleted client's invoices go with them, and a count
-- would hand out a number again (and fail on it).
CREATE TABLE invoice_counters (
    year TEXT    PRIMARY KEY,
    last INTEGER NOT NULL
);
INSERT INTO invoice_counters (year, last)
    SELECT substr(number, 1, 4), MAX(CAST(substr(number, 6) AS INTEGER)) FROM invoices GROUP BY substr(number, 1, 4);

-- A deleted client's money records stay: copied here before the account
-- (and with it its invoices and payments) goes.
CREATE TABLE invoices_archive (
    id          INTEGER PRIMARY KEY,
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
CREATE TABLE payments_archive (
    id          INTEGER PRIMARY KEY,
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
CREATE TRIGGER users_archive_billing BEFORE DELETE ON users
BEGIN
    INSERT OR REPLACE INTO invoices_archive (id, number, user_id, login, plan_name, kind, months, amount, currency, status, period_from, period_to, paid_at, payment_id, created_at)
        SELECT id, number, user_id, OLD.login, plan_name, kind, months, amount, currency, status, period_from, period_to, paid_at, payment_id, created_at
        FROM invoices WHERE user_id = OLD.id;
    INSERT OR REPLACE INTO payments_archive (id, user_id, login, months, amount, paid_until, note, created_by, created_at)
        SELECT id, user_id, OLD.login, months, amount, paid_until, note, created_by, created_at
        FROM payments WHERE user_id = OLD.id;
END;
