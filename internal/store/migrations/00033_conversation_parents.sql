-- +goose Up
-- The chat view pages over what the main agent did and folds a sub-agent's
-- steps under its tool call (data.parent). Both reads stay on an index, so
-- neither has to open the items' data (tool outputs) to tell them apart.
CREATE INDEX conversation_items_main ON conversation_items (session_id, thread, id) WHERE data->>'parent' IS NULL;
CREATE INDEX conversation_items_parent ON conversation_items (session_id, thread, (data->>'parent'), id) WHERE data->>'parent' IS NOT NULL;

-- +goose Down
DROP INDEX conversation_items_parent;
DROP INDEX conversation_items_main;
