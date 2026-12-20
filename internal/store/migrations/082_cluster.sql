-- Dedicated, revocable node credentials. Existing API tokens keep their scope.
ALTER TABLE api_tokens ADD COLUMN cluster INTEGER NOT NULL DEFAULT 0;
CREATE TABLE cluster_exports (
    hash TEXT PRIMARY KEY,
    token_id INTEGER NOT NULL REFERENCES api_tokens(id) ON DELETE CASCADE,
    site_id INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    domain TEXT NOT NULL,
    expires_at INTEGER NOT NULL
);
