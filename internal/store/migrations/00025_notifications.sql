-- +goose Up
-- Push notifications can be turned off for a session and for a chat. The
-- columns say "no", like no_git_credentials: false is the default and what
-- every existing row gets, so notifications stay on unless turned off.
ALTER TABLE sessions ADD COLUMN no_notifications boolean NOT NULL DEFAULT false;
ALTER TABLE chats ADD COLUMN no_notifications boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE chats DROP COLUMN no_notifications;
ALTER TABLE sessions DROP COLUMN no_notifications;
