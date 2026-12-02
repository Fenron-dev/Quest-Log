-- Users, sessions and the audit log.

CREATE TABLE users (
    id            uuid PRIMARY KEY,
    username      text NOT NULL,
    password_hash text NOT NULL,
    disabled_at   timestamptz,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX users_username_key ON users (lower(username));

-- Tokens are stored as SHA-256 hashes only. An access token is short lived;
-- the refresh token is replaced on every use, and the one it replaced is kept
-- to notice when a stolen copy comes back.
CREATE TABLE sessions (
    id                    uuid PRIMARY KEY,
    user_id               uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    device                text NOT NULL,
    access_hash           bytea NOT NULL UNIQUE,
    access_expires_at     timestamptz NOT NULL,
    refresh_hash          bytea NOT NULL UNIQUE,
    refresh_expires_at    timestamptz NOT NULL,
    previous_refresh_hash bytea,
    created_at            timestamptz NOT NULL DEFAULT now(),
    last_used_at          timestamptz NOT NULL DEFAULT now(),
    revoked_at            timestamptz
);

CREATE INDEX sessions_user_id_idx ON sessions (user_id);
CREATE INDEX sessions_previous_refresh_hash_idx ON sessions (previous_refresh_hash);

-- What happened, without personal content: no names, addresses or tokens.
CREATE TABLE audit_log (
    id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    at      timestamptz NOT NULL DEFAULT now(),
    user_id uuid REFERENCES users (id) ON DELETE SET NULL,
    action  text NOT NULL,
    success boolean NOT NULL
);

CREATE INDEX audit_log_at_idx ON audit_log (at);
