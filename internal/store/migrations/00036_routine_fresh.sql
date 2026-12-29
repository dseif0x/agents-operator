-- +goose Up
-- A routine whose runs each start a new conversation of the agent's CLI,
-- and the queued inputs of such runs.
ALTER TABLE routines ADD COLUMN fresh boolean NOT NULL DEFAULT false;
ALTER TABLE conversation_inputs ADD COLUMN fresh boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE conversation_inputs DROP COLUMN fresh;
ALTER TABLE routines DROP COLUMN fresh;
