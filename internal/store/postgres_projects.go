package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Projects returns the project aggregate.
func (p *Postgres) Projects() Projects { return pgProjects{p.pool} }

type pgProjects struct{ pool *pgxpool.Pool }

const projectCols = `id, owner_id, name, created_at`

func scanProject(row pgx.Row) (*Project, error) {
	var p Project
	if err := row.Scan(&p.ID, &p.OwnerID, &p.Name, &p.CreatedAt); err != nil {
		return nil, mapErr(err)
	}
	return &p, nil
}

func (r pgProjects) Create(ctx context.Context, p *Project) error {
	if p.ID == "" {
		p.ID = NewID()
	}
	return mapErr(r.pool.QueryRow(ctx, `INSERT INTO projects (id, owner_id, name) VALUES ($1,$2,$3) RETURNING created_at`,
		p.ID, p.OwnerID, p.Name).Scan(&p.CreatedAt))
}

func (r pgProjects) Get(ctx context.Context, ownerID, id string) (*Project, error) {
	return scanProject(r.pool.QueryRow(ctx, `SELECT `+projectCols+` FROM projects WHERE owner_id=$1 AND id::text=$2`, ownerID, id))
}

func (r pgProjects) List(ctx context.Context, ownerID string) ([]*Project, error) {
	rows, err := r.pool.Query(ctx, `SELECT `+projectCols+` FROM projects WHERE owner_id=$1 ORDER BY lower(name), id`, ownerID)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	var out []*Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, mapErr(rows.Err())
}

func (r pgProjects) Rename(ctx context.Context, ownerID, id, name string) (*Project, error) {
	return scanProject(r.pool.QueryRow(ctx, `UPDATE projects SET name=$3 WHERE owner_id=$1 AND id::text=$2 RETURNING `+projectCols, ownerID, id, name))
}

func (r pgProjects) Delete(ctx context.Context, ownerID, id string) error {
	// The foreign keys clear project_id on the project's sessions and chats.
	tag, err := r.pool.Exec(ctx, `DELETE FROM projects WHERE owner_id=$1 AND id::text=$2`, ownerID, id)
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// projectKeys are the foreign keys on project_id (migration 00027): to the
// project, and with owner_id to a project of the row's own owner.
var projectKeys = map[string]bool{
	"sessions_project_fk": true, "sessions_project_owner_fk": true,
	"chats_project_fk": true, "chats_project_owner_fk": true,
}

// mapProjectErr is mapErr for statements that write a project_id: a
// project that is gone or not the row owner's violates one of projectKeys,
// and is ErrNotFound like any project the caller cannot see.
func mapProjectErr(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" && projectKeys[pgErr.ConstraintName] {
		return ErrNotFound
	}
	return mapErr(err)
}

// SetProject moves a session into a project ("" takes it out).
func (r pgSessions) SetProject(ctx context.Context, id, projectID string) (*Session, error) {
	s, err := scanSession(r.pool.QueryRow(ctx, `UPDATE sessions SET project_id=$2 WHERE id::text=$1 RETURNING `+sessionCols, id, nullable(projectID)))
	if err != nil {
		return nil, mapProjectErr(err)
	}
	return s, nil
}

// SetNotifications turns a session's push notifications on or off.
func (r pgSessions) SetNotifications(ctx context.Context, id string, on bool) (*Session, error) {
	s, err := scanSession(r.pool.QueryRow(ctx, `UPDATE sessions SET no_notifications=$2 WHERE id::text=$1 RETURNING `+sessionCols, id, !on))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return s, err
}

// Ungroup clears origin_id on the owner's sessions whose origin_id is
// originKey (the duplicates of that family), returning those it changed.
func (r pgSessions) Ungroup(ctx context.Context, ownerID, originKey string) ([]*Session, error) {
	rows, err := r.pool.Query(ctx, `UPDATE sessions SET origin_id=NULL WHERE owner_id::text=$1 AND origin_id::text=$2 RETURNING `+sessionCols, ownerID, originKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Session
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

// SetProject moves a chat into a project ("" takes it out).
func (r pgChats) SetProject(ctx context.Context, id, projectID string) error {
	tag, err := r.pool.Exec(ctx, `UPDATE chats SET project_id=$2 WHERE id::text=$1`, id, nullable(projectID))
	if err != nil {
		return mapProjectErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
