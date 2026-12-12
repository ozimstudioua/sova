-- A simple billing: a monthly price per plan, how long each client has paid
-- for, and the payments the administrator recorded.
ALTER TABLE hosting_plans ADD COLUMN price INTEGER NOT NULL DEFAULT 0;      -- a month, in hundredths (kopecks)
ALTER TABLE users ADD COLUMN paid_until INTEGER NOT NULL DEFAULT 0;         -- 0: not billed
ALTER TABLE users ADD COLUMN billing_reminded INTEGER NOT NULL DEFAULT 0;   -- the paid_until last reminded about
ALTER TABLE users ADD COLUMN billing_suspended INTEGER NOT NULL DEFAULT 0;  -- sites switched off for not paying
ALTER TABLE sites ADD COLUMN billing_off INTEGER NOT NULL DEFAULT 0;        -- switched off by billing, to switch back on
CREATE TABLE payments (
    id         INTEGER PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    months     INTEGER NOT NULL,
    amount     INTEGER NOT NULL,                 -- hundredths
    paid_until INTEGER NOT NULL,                 -- what it extended to
    note       TEXT    NOT NULL DEFAULT '',
    created_by TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX payments_user ON payments(user_id, id);
