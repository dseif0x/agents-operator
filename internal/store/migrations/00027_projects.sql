-- +goose Up
-- Projects: folders for an owner's agents and chats. A session or a chat
-- is in at most one project.
--
-- Two foreign keys per table, so this runs on PostgreSQL 14 too (SET NULL
-- with a column list needs 15):
--   *_project_fk: project_id → projects(id) ON DELETE SET NULL. Deleting a
--     project only clears the column; the agents and chats stay.
--   *_project_owner_fk: (project_id, owner_id) → projects(id, owner_id), so
--     a row only points at a project of its own owner. Checked at the end
--     of the transaction, after the SET NULL above has run on a delete.
CREATE TABLE projects (
    id         uuid PRIMARY KEY,
    owner_id   uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name       text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, owner_id)
);
CREATE UNIQUE INDEX projects_owner_name ON projects (owner_id, lower(name));

ALTER TABLE sessions ADD COLUMN project_id uuid;
ALTER TABLE sessions ADD CONSTRAINT sessions_project_fk FOREIGN KEY (project_id)
    REFERENCES projects (id) ON DELETE SET NULL;
ALTER TABLE sessions ADD CONSTRAINT sessions_project_owner_fk FOREIGN KEY (project_id, owner_id)
    REFERENCES projects (id, owner_id) DEFERRABLE INITIALLY DEFERRED;
CREATE INDEX sessions_project ON sessions (project_id) WHERE project_id IS NOT NULL;

ALTER TABLE chats ADD COLUMN project_id uuid;
ALTER TABLE chats ADD CONSTRAINT chats_project_fk FOREIGN KEY (project_id)
    REFERENCES projects (id) ON DELETE SET NULL;
ALTER TABLE chats ADD CONSTRAINT chats_project_owner_fk FOREIGN KEY (project_id, owner_id)
    REFERENCES projects (id, owner_id) DEFERRABLE INITIALLY DEFERRED;
CREATE INDEX chats_project ON chats (project_id) WHERE project_id IS NOT NULL;

-- +goose Down
DROP INDEX chats_project;
ALTER TABLE chats DROP CONSTRAINT chats_project_owner_fk;
ALTER TABLE chats DROP CONSTRAINT chats_project_fk;
ALTER TABLE chats DROP COLUMN project_id;
DROP INDEX sessions_project;
ALTER TABLE sessions DROP CONSTRAINT sessions_project_owner_fk;
ALTER TABLE sessions DROP CONSTRAINT sessions_project_fk;
ALTER TABLE sessions DROP COLUMN project_id;
DROP TABLE projects;
