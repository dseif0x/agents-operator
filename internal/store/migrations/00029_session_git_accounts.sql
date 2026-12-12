-- +goose Up
-- A session can be limited to some of its owner's git accounts (accounts of
-- kind git_https and git_ssh), by id. pick_git_accounts false is the default
-- and what every session had before: all of them, also ones added later.
ALTER TABLE sessions ADD COLUMN pick_git_accounts boolean NOT NULL DEFAULT false;
ALTER TABLE sessions ADD COLUMN git_accounts jsonb NOT NULL DEFAULT '[]'::jsonb;

-- +goose Down
ALTER TABLE sessions DROP COLUMN git_accounts;
ALTER TABLE sessions DROP COLUMN pick_git_accounts;
