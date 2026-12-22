-- What an API token may do: only read, only some sections ('' = all).
ALTER TABLE api_tokens ADD COLUMN read_only INTEGER NOT NULL DEFAULT 0;
ALTER TABLE api_tokens ADD COLUMN sections TEXT NOT NULL DEFAULT '';
