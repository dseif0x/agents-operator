-- +goose Up
-- The family a session belongs to: a duplicate gets the origin of the
-- session it was copied from, or that session's id when it has none, so
-- copies of copies share one origin. Not a foreign key: the origin stays a
-- grouping key when the session it names is deleted. NULL for every
-- session that is not a copy.
ALTER TABLE sessions ADD COLUMN origin_id uuid;

-- +goose Down
ALTER TABLE sessions DROP COLUMN origin_id;
