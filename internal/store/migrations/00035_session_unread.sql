-- +goose Up
-- The agent finished a turn its owner has not looked at yet. Existing
-- sessions start as read.
ALTER TABLE sessions ADD COLUMN unread boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE sessions DROP COLUMN unread;
