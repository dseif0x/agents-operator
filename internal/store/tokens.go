package store

import (
	"context"
	"crypto/subtle"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// APIToken is a personal API token: what a program signs in with instead of
// the user's password (Authorization: Bearer).
type APIToken struct {
	ID     string
	UserID string
	Name   string
	// Hash is the hex SHA-256 of the token. The token itself is shown once,
	// when it is made, and never stored.
	Hash string
	// Restricted tokens reach only Sessions. The list shrinks as sessions
	// are deleted; a restricted token with none left reaches nothing.
	Restricted bool
	Sessions   []string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	// ExpiresAt is when the token stops working; nil = never.
	ExpiresAt *time.Time
}

// APITokens is the api_tokens aggregate.
type APITokens interface {
	// Create stores t with its sessions, filling ID and CreatedAt.
	Create(ctx context.Context, t *APIToken) error
	// List returns the user's tokens, oldest first.
	List(ctx context.Context, userID string) ([]*APIToken, error)
	// GetByHash finds the token with that hash, whoever owns it.
	GetByHash(ctx context.Context, hash string) (*APIToken, error)
	// Touch records that the token was used.
	Touch(ctx context.Context, id string, at time.Time) error
	// Delete revokes a token (ErrNotFound when the user has none with that id).
	Delete(ctx context.Context, userID, id string) error
}

// ---- Postgres ----

// Tokens returns the API token aggregate.
func (p *Postgres) Tokens() APITokens { return pgTokens{p.pool} }

type pgTokens struct{ pool *pgxpool.Pool }

const tokenCols = `t.id, t.user_id, t.name, t.token_hash, t.restricted, t.created_at, t.last_used_at, t.expires_at,
	COALESCE((SELECT array_agg(s.session_id::text ORDER BY s.session_id) FROM api_token_sessions s WHERE s.token_id=t.id), '{}'::text[])`

func scanToken(row pgx.Row) (*APIToken, error) {
	var t APIToken
	if err := row.Scan(&t.ID, &t.UserID, &t.Name, &t.Hash, &t.Restricted, &t.CreatedAt, &t.LastUsedAt, &t.ExpiresAt, &t.Sessions); err != nil {
		return nil, mapErr(err)
	}
	return &t, nil
}

func (r pgTokens) Create(ctx context.Context, t *APIToken) error {
	if t.ID == "" {
		t.ID = NewID()
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return mapErr(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tx.QueryRow(ctx, `INSERT INTO api_tokens (id, user_id, name, token_hash, restricted, expires_at) VALUES ($1,$2,$3,$4,$5,$6) RETURNING created_at`,
		t.ID, t.UserID, t.Name, t.Hash, t.Restricted, t.ExpiresAt).Scan(&t.CreatedAt); err != nil {
		return mapErr(err)
	}
	for _, sid := range t.Sessions {
		if _, err := tx.Exec(ctx, `INSERT INTO api_token_sessions (token_id, session_id) VALUES ($1,$2)`, t.ID, sid); err != nil {
			return mapErr(err)
		}
	}
	return mapErr(tx.Commit(ctx))
}

func (r pgTokens) List(ctx context.Context, userID string) ([]*APIToken, error) {
	rows, err := r.pool.Query(ctx, `SELECT `+tokenCols+` FROM api_tokens t WHERE t.user_id=$1 ORDER BY t.created_at, t.id`, userID)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	var out []*APIToken
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, mapErr(rows.Err())
}

func (r pgTokens) GetByHash(ctx context.Context, hash string) (*APIToken, error) {
	return scanToken(r.pool.QueryRow(ctx, `SELECT `+tokenCols+` FROM api_tokens t WHERE t.token_hash=$1`, hash))
}

func (r pgTokens) Touch(ctx context.Context, id string, at time.Time) error {
	_, err := r.pool.Exec(ctx, `UPDATE api_tokens SET last_used_at=$2 WHERE id=$1`, id, at)
	return mapErr(err)
}

func (r pgTokens) Delete(ctx context.Context, userID, id string) error {
	tag, err := r.pool.Exec(ctx, `DELETE FROM api_tokens WHERE user_id=$1 AND id::text=$2`, userID, id)
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ---- memory ----

type memTokenData struct {
	mu   sync.Mutex
	list []*APIToken
}

// Tokens returns the API token aggregate.
func (m *Memory) Tokens() APITokens { return memTokens{m.tokens} }

type memTokens struct{ d *memTokenData }

func copyToken(t *APIToken) *APIToken {
	c := *t
	c.Sessions = slices.Clone(t.Sessions)
	if c.Sessions == nil {
		c.Sessions = []string{}
	}
	return &c
}

func (r memTokens) Create(_ context.Context, t *APIToken) error {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	for _, o := range r.d.list {
		if o.Hash == t.Hash {
			return ErrConflict
		}
	}
	if t.ID == "" {
		t.ID = NewID()
	}
	t.CreatedAt = time.Now()
	c := copyToken(t)
	sort.Strings(c.Sessions)
	r.d.list = append(r.d.list, c)
	return nil
}

func (r memTokens) List(_ context.Context, userID string) ([]*APIToken, error) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	var out []*APIToken
	for _, t := range r.d.list {
		if t.UserID == userID {
			out = append(out, copyToken(t))
		}
	}
	return out, nil
}

func (r memTokens) GetByHash(_ context.Context, hash string) (*APIToken, error) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	for _, t := range r.d.list {
		if subtle.ConstantTimeCompare([]byte(t.Hash), []byte(hash)) == 1 {
			return copyToken(t), nil
		}
	}
	return nil, ErrNotFound
}

func (r memTokens) Touch(_ context.Context, id string, at time.Time) error {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	for _, t := range r.d.list {
		if t.ID == id {
			t.LastUsedAt = &at
		}
	}
	return nil
}

func (r memTokens) Delete(_ context.Context, userID, id string) error {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	for i, t := range r.d.list {
		if t.UserID == userID && t.ID == id {
			r.d.list = append(r.d.list[:i], r.d.list[i+1:]...)
			return nil
		}
	}
	return ErrNotFound
}

// forgetSession takes a deleted session out of every token, as the foreign
// key does in Postgres.
func (d *memTokenData) forgetSession(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, t := range d.list {
		t.Sessions = slices.DeleteFunc(t.Sessions, func(s string) bool { return s == id })
	}
}
