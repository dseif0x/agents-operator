-- +goose Up
-- Files can expire (the hub's ATTACHMENT_MAX_AGE): the row stays, so a
-- message still shows the file's name, but its data is gone. expired_at is
-- when that happened.
ALTER TABLE conversation_files ADD COLUMN expired_at timestamptz;
ALTER TABLE chat_attachments ADD COLUMN expired_at timestamptz;

-- +goose Down
ALTER TABLE chat_attachments DROP COLUMN expired_at;
ALTER TABLE conversation_files DROP COLUMN expired_at;
