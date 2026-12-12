-- Billing with invoices: the panel bills each period, a plan change or a
-- new client; the client says "paid" for one invoice, the administrator
-- confirms it. Plans can be offered on the billing site; visitors order.
CREATE TABLE invoices (
    id          INTEGER PRIMARY KEY,
    number      TEXT    NOT NULL UNIQUE,                    -- 2026-0001
    user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    plan_id     INTEGER REFERENCES hosting_plans(id) ON DELETE SET NULL,
    plan_name   TEXT    NOT NULL DEFAULT '',
    kind        TEXT    NOT NULL,                           -- renew | change | new
    months      INTEGER NOT NULL DEFAULT 0,
    amount      INTEGER NOT NULL,                           -- hundredths
    currency    TEXT    NOT NULL DEFAULT '',
    status      TEXT    NOT NULL DEFAULT 'unpaid',          -- unpaid | claimed | paid | cancelled
    period_from INTEGER NOT NULL DEFAULT 0,
    period_to   INTEGER NOT NULL DEFAULT 0,
    claim_note  TEXT    NOT NULL DEFAULT '',
    claimed_at  INTEGER,
    paid_at     INTEGER,
    payment_id  INTEGER REFERENCES payments(id) ON DELETE SET NULL,
    created_at  INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX invoices_user ON invoices(user_id, id);
CREATE INDEX invoices_status ON invoices(status);

CREATE TABLE billing_orders (
    id         INTEGER PRIMARY KEY,
    name       TEXT    NOT NULL,
    email      TEXT    NOT NULL,
    phone      TEXT    NOT NULL DEFAULT '',
    plan_id    INTEGER REFERENCES hosting_plans(id) ON DELETE SET NULL,
    plan_name  TEXT    NOT NULL DEFAULT '',
    comment    TEXT    NOT NULL DEFAULT '',
    status     TEXT    NOT NULL DEFAULT 'new',               -- new | done | rejected
    user_id    INTEGER REFERENCES users(id) ON DELETE SET NULL,
    ip         TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);

ALTER TABLE users ADD COLUMN plan_next INTEGER REFERENCES hosting_plans(id) ON DELETE SET NULL; -- a cheaper plan from the next period
ALTER TABLE hosting_plans ADD COLUMN public INTEGER NOT NULL DEFAULT 1;      -- offered on the billing site
ALTER TABLE hosting_plans ADD COLUMN description TEXT NOT NULL DEFAULT '';
