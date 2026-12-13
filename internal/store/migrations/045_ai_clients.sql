-- Whether clients may use SOVA AI, each with their own key: the plan says it,
-- or the user where an administrator chose otherwise ('': as in the plan).
ALTER TABLE hosting_plans ADD COLUMN ai INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN ai TEXT NOT NULL DEFAULT ''; -- '' | on | off
