-- +goose Up
-- The directory under /workspace a session's agent starts in. Empty is
-- /workspace itself, which is what every existing session keeps; sessions
-- created with exactly one repository get that repository's directory.
ALTER TABLE sessions ADD COLUMN work_dir text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE sessions DROP COLUMN work_dir;
