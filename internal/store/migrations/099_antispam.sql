-- SOVA Antispam: who may use it, by the plan or one by one.
ALTER TABLE hosting_plans ADD COLUMN antispam INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN antispam TEXT NOT NULL DEFAULT '';
