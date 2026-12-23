-- Browsers that skip the 2FA code for a while; the password is still asked.
CREATE TABLE trusted_devices (
    token_hash TEXT PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    used_at    INTEGER NOT NULL DEFAULT (unixepoch()),
    expires_at INTEGER NOT NULL,
    ip         TEXT NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT ''
);
CREATE INDEX trusted_devices_user ON trusted_devices(user_id);
-- A new password, a change of 2FA or a disabled account ends the trust,
-- whichever part of the panel or the console made the change.
CREATE TRIGGER trusted_devices_reset AFTER UPDATE OF password_hash, totp_secret, totp_enabled, status ON users
WHEN NEW.password_hash <> OLD.password_hash OR NEW.totp_secret <> OLD.totp_secret
  OR NEW.totp_enabled <> OLD.totp_enabled OR NEW.status <> 'active'
BEGIN
    DELETE FROM trusted_devices WHERE user_id = NEW.id;
END;
