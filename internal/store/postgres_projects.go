package store

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Projects returns the project aggregate.
func (p *Postgres) Projects() Projects { return pgProjects{p.pool} }

type pgProjects struct{ pool *pgxpool.Pool }

const projectCols = `id, owner_id, COALESCE(parent_id::text, ''), name, created_at`

func scanProject(row pgx.Row) (*Project, error) {
	var p Project
	if err := row.Scan(&p.ID, &p.OwnerID, &p.ParentID, &p.Name, &p.CreatedAt); err != nil {
		return nil, mapErr(err)
	}
	return &p, nil
}

// change runs fn in a transaction with the owner's projects, locked: whether
// a project can go somewhere depends on the others staying where they are.
func (r pgProjects) change(ctx context.Context, ownerID string, fn func(tx pgx.Tx, all []*Project) error) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// The owner's row, not the projects': it also keeps new ones out.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM users WHERE id=$1 FOR NO KEY UPDATE`, ownerID); err != nil {
		return mapErr(err)
	}
	rows, err := tx.Query(ctx, `SELECT `+projectCols+` FROM projects WHERE owner_id=$1`, ownerID)
	if err != nil {
		return mapErr(err)
	}
	all, err := scanProjects(rows)
	if err != nil {
		return err
	}
	if err := fn(tx, all); err != nil {
		return err
	}
	return mapErr(tx.Commit(ctx))
}

func (r pgProjects) Create(ctx context.Context, p *Project) error {
	if p.ID == "" {
		p.ID = NewID()
	}
	return r.change(ctx, p.OwnerID, func(tx pgx.Tx, all []*Project) error {
		if err := checkProjectParent(all, "", p.ParentID); err != nil {
			return err
		}
		return mapErr(tx.QueryRow(ctx, `INSERT INTO projects (id, owner_id, parent_id, name) VALUES ($1,$2,$3,$4) RETURNING created_at`,
			p.ID, p.OwnerID, nullable(p.ParentID), p.Name).Scan(&p.CreatedAt))
	})
}

func (r pgProjects) Move(ctx context.Context, ownerID, id, parentID string) (*Project, error) {
	var moved *Project
	err := r.change(ctx, ownerID, func(tx pgx.Tx, all []*Project) error {
		err := checkProjectParent(all, id, parentID)
		if err != nil {
			return err
		}
		moved, err = scanProject(tx.QueryRow(ctx, `UPDATE projects SET parent_id=$3 WHERE owner_id=$1 AND id::text=$2 RETURNING `+projectCols, ownerID, id, nullable(parentID)))
		return err
	})
	if err != nil {
		return nil, err
	}
	return moved, nil
}

func (r pgProjects) Get(ctx context.Context, ownerID, id string) (*Project, error) {
	return scanProject(r.pool.QueryRow(ctx, `SELECT `+projectCols+` FROM projects WHERE owner_id=$1 AND id::text=$2`, ownerID, id))
}

func (r pgProjects) List(ctx context.Context, ownerID string) ([]*Project, error) {
	rows, err := r.pool.Query(ctx, `SELECT `+projectCols+` FROM projects WHERE owner_id=$1 ORDER BY lower(name), id`, ownerID)
	if err != nil {
		return nil, mapErr(err)
	}
	return scanProjects(rows)
}

func scanProjects(rows pgx.Rows) ([]*Project, error) {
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
	return r.change(ctx, ownerID, func(tx pgx.Tx, all []*Project) error {
		i := slices.IndexFunc(all, func(p *Project) bool { return p.ID == id })
		if i < 0 {
			return ErrNotFound
		}
		// All that is in it moves up; at the top level that is out of any.
		up := nullable(all[i].ParentID)
		for _, q := range []string{
			`UPDATE projects SET parent_id=$2 WHERE parent_id=$1`,
			`UPDATE sessions SET project_id=$2 WHERE project_id=$1`,
			`UPDATE chats SET project_id=$2 WHERE project_id=$1`,
		} {
			if _, err := tx.Exec(ctx, q, id, up); err != nil {
				return mapErr(err)
			}
		}
		_, err := tx.Exec(ctx, `DELETE FROM projects WHERE id=$1`, id)
		return mapErr(err)
	})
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

// SetUnread marks a session unread or read.
func (r pgSessions) SetUnread(ctx context.Context, id string, unread bool) (*Session, error) {
	s, err := scanSession(r.pool.QueryRow(ctx, `UPDATE sessions SET unread=$2 WHERE id::text=$1 RETURNING `+sessionCols, id, unread))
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
