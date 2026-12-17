ALTER TABLE hosting_plans ADD COLUMN cloudflare INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN cloudflare TEXT NOT NULL DEFAULT '';

CREATE TRIGGER users_cloudflare_forget AFTER DELETE ON users BEGIN
    INSERT INTO module_forget (module, user_id, since) VALUES ('cloudflare', OLD.id, OLD.created_at);
END;
