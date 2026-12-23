-- Account security: roles, two-factor login and the audit log.

-- +goose Up
-- Everyone was an admin before roles existed, so existing users stay admins.
ALTER TABLE users ADD COLUMN role TEXT NOT NULL DEFAULT 'admin' CHECK (role IN ('admin', 'member'));
ALTER TABLE users ADD COLUMN password_changed_at INTEGER;
ALTER TABLE users ADD COLUMN totp_secret BLOB;         -- AES-256-GCM sealed; in use once totp_enabled_at is set
ALTER TABLE users ADD COLUMN totp_enabled_at INTEGER;
ALTER TABLE users ADD COLUMN totp_last_step INTEGER NOT NULL DEFAULT 0;  -- codes up to this time step are spent

CREATE TABLE user_recovery_codes (
    user_id   INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    code_hash BLOB    NOT NULL,  -- SHA-256; a used code's row is deleted
    PRIMARY KEY (user_id, code_hash)
) WITHOUT ROWID;

-- Logins that passed the password check and still need a code. Kept apart
-- from sessions so that one can never be used as the other.
CREATE TABLE login_challenges (
    token_hash BLOB    PRIMARY KEY,  -- SHA-256 of the cookie token
    user_id    INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    expires_at INTEGER NOT NULL
) WITHOUT ROWID;
CREATE INDEX idx_login_challenges_user_id ON login_challenges (user_id);
CREATE INDEX idx_login_challenges_expires_at ON login_challenges (expires_at);

-- user_id has no foreign key: entries outlive the user they name.
CREATE TABLE audit_log (
    id         INTEGER PRIMARY KEY,
    created_at INTEGER NOT NULL,
    user_id    INTEGER,
    user_email TEXT    NOT NULL,
    action     TEXT    NOT NULL,
    target     TEXT    NOT NULL,
    detail     TEXT    NOT NULL,
    ip         TEXT    NOT NULL
);
CREATE INDEX idx_audit_log_created_at ON audit_log (created_at);

-- +goose Down
DROP TABLE audit_log;
DROP TABLE login_challenges;
DROP TABLE user_recovery_codes;
ALTER TABLE users DROP COLUMN totp_last_step;
ALTER TABLE users DROP COLUMN totp_enabled_at;
ALTER TABLE users DROP COLUMN totp_secret;
ALTER TABLE users DROP COLUMN password_changed_at;
ALTER TABLE users DROP COLUMN role;
