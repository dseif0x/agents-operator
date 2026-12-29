-- +goose Up
-- Projects inside projects. The keys mirror those of sessions.project_id
-- (migration 00027): the parent is a project of the same owner. Dissolving
-- a project moves what is in it up first; SET NULL is the fallback.
ALTER TABLE projects ADD COLUMN parent_id uuid;
ALTER TABLE projects ADD CONSTRAINT projects_parent_fk FOREIGN KEY (parent_id)
    REFERENCES projects (id) ON DELETE SET NULL;
ALTER TABLE projects ADD CONSTRAINT projects_parent_owner_fk FOREIGN KEY (parent_id, owner_id)
    REFERENCES projects (id, owner_id) DEFERRABLE INITIALLY DEFERRED;
CREATE INDEX projects_parent ON projects (parent_id) WHERE parent_id IS NOT NULL;

-- A name is taken among the projects next to it, not everywhere: two
-- clients can both have a "Backend".
DROP INDEX projects_owner_name;
CREATE UNIQUE INDEX projects_owner_name ON projects
    (owner_id, COALESCE(parent_id, '00000000-0000-0000-0000-000000000000'::uuid), lower(name));

-- +goose Down
-- Fails when two projects share a name by now: rename one first.
DROP INDEX projects_owner_name;
CREATE UNIQUE INDEX projects_owner_name ON projects (owner_id, lower(name));
DROP INDEX projects_parent;
ALTER TABLE projects DROP CONSTRAINT projects_parent_owner_fk;
ALTER TABLE projects DROP CONSTRAINT projects_parent_fk;
ALTER TABLE projects DROP COLUMN parent_id;
