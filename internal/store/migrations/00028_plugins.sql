-- +goose Up
-- Plugins: programs that send events from other services (mail, chat apps,
-- ...) to the hub, where routines with the trigger "plugin" turn them into
-- work (docs/PLUGINS.md). A plugin signs in with its token; only the
-- SHA-256 of it is kept.
CREATE TABLE plugins (
    id             uuid PRIMARY KEY,
    owner_id       uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name           text NOT NULL,
    token_hash     text NOT NULL UNIQUE,
    -- Declared in the hub's configuration (AGENTS_OPERATOR_PLUGINS): made
    -- or updated at start, not deletable in the UI.
    managed        boolean NOT NULL DEFAULT false,
    -- The plugin's last manifest (PUT /api/v1/plugin/manifest).
    manifest       jsonb NOT NULL DEFAULT '{}',
    -- The MCP server account the hub keeps for the manifest's mcp.url.
    mcp_account_id text NOT NULL DEFAULT '',
    last_seen_at   timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX plugins_owner ON plugins (owner_id);

-- Events a plugin sent, kept 30 days so a resent event (same dedupe key) is
-- dropped, and so the UI can show the last ones.
CREATE TABLE plugin_events (
    id          bigserial PRIMARY KEY,
    plugin_id   uuid NOT NULL REFERENCES plugins(id) ON DELETE CASCADE,
    type        text NOT NULL,
    dedupe_key  text NOT NULL,
    subject     text NOT NULL DEFAULT '',
    body        text NOT NULL DEFAULT '',
    data        jsonb NOT NULL DEFAULT '{}',
    occurred_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (plugin_id, dedupe_key)
);
CREATE INDEX plugin_events_received ON plugin_events (received_at);

-- Routines with the trigger "plugin": which plugin they listen to and how
-- long matching events are collected into one run (0 = every event a run).
ALTER TABLE routines ADD COLUMN plugin_id uuid REFERENCES plugins(id) ON DELETE CASCADE;
ALTER TABLE routines ADD COLUMN batch_seconds integer NOT NULL DEFAULT 0;
CREATE INDEX routines_plugin ON routines (plugin_id) WHERE plugin_id IS NOT NULL;

-- Events waiting for a routine's batch window to close.
CREATE TABLE routine_pending_events (
    routine_id uuid NOT NULL REFERENCES routines(id) ON DELETE CASCADE,
    event_id   bigint NOT NULL REFERENCES plugin_events(id) ON DELETE CASCADE,
    due_at     timestamptz NOT NULL,
    PRIMARY KEY (routine_id, event_id)
);
CREATE INDEX routine_pending_due ON routine_pending_events (due_at);

-- +goose Down
DROP TABLE routine_pending_events;
DROP INDEX routines_plugin;
ALTER TABLE routines DROP COLUMN batch_seconds;
ALTER TABLE routines DROP COLUMN plugin_id;
DROP TABLE plugin_events;
DROP TABLE plugins;
