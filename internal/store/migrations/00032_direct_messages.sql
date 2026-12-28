-- +goose Up
-- Direct messages between an owner's sessions: a chat of two members that
-- the hub creates when one agent first messages the other. direct_key is
-- the two session ids, sorted and joined with ":"; '' for a chat the owner
-- made.
ALTER TABLE chats ADD COLUMN direct_key text NOT NULL DEFAULT '';
CREATE UNIQUE INDEX chats_direct ON chats (owner_id, direct_key) WHERE direct_key <> '';
-- A session that neither sends nor receives direct messages.
ALTER TABLE sessions ADD COLUMN no_direct boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE sessions DROP COLUMN no_direct;
DROP INDEX chats_direct;
ALTER TABLE chats DROP COLUMN direct_key;
