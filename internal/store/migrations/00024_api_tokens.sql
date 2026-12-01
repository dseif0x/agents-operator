-- +goose Up
-- Personal API tokens: a program signs in with one instead of the owner's
-- password. Only the SHA-256 of a token is kept, never the token.
CREATE TABLE api_tokens (
    id           uuid PRIMARY KEY,
    user_id      uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name         text NOT NULL,
    token_hash   text NOT NULL UNIQUE,
    -- A restricted token reaches only the sessions listed for it below. The
    -- flag is its own column, so a token whose last session was deleted
    -- reaches nothing instead of everything.
    restricted   boolean NOT NULL DEFAULT false,
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    expires_at   timestamptz
);
CREATE INDEX api_tokens_user ON api_tokens (user_id);

-- The sessions of a restricted token. A row goes with its session.
CREATE TABLE api_token_sessions (
    token_id   uuid NOT NULL REFERENCES api_tokens(id) ON DELETE CASCADE,
    session_id uuid NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    PRIMARY KEY (token_id, session_id)
);
CREATE INDEX api_token_sessions_session ON api_token_sessions (session_id);

-- +goose Down
DROP TABLE api_token_sessions;
DROP TABLE api_tokens;
