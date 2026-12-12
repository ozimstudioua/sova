-- Payments through LiqPay, monopay and PayPal. A row is one attempt to pay
-- one invoice; the provider is asked whether the money came, and only then
-- the invoice is paid.
CREATE TABLE online_payments (
    id         INTEGER PRIMARY KEY,
    key        TEXT    NOT NULL UNIQUE,                 -- our order id there; random, it is also in the hook's address
    invoice_id INTEGER NOT NULL REFERENCES invoices(id) ON DELETE CASCADE,
    provider   TEXT    NOT NULL,                        -- liqpay | mono | paypal
    ref        TEXT    NOT NULL DEFAULT '',             -- the provider's own id
    amount     INTEGER NOT NULL,                        -- hundredths, as charged
    currency   TEXT    NOT NULL,                        -- ISO code, as charged
    url        TEXT    NOT NULL DEFAULT '',
    back       TEXT    NOT NULL DEFAULT '/payment',     -- where the client returns
    status     TEXT    NOT NULL DEFAULT 'created',      -- created | paid | failed | review | seen
    checked_at INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX online_payments_invoice ON online_payments(invoice_id);
CREATE INDEX online_payments_status ON online_payments(status);
