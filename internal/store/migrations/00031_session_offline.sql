-- +goose Up
-- An offline session: its pod reaches nothing but what the chart opens for
-- offline sessions (typically a local model gateway) and what the session
-- itself lists.
ALTER TABLE sessions ADD COLUMN offline boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE sessions DROP COLUMN offline;
