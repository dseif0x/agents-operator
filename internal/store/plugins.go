package store

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Plugin is a program that sends events from another service to the hub
// (docs/PLUGINS.md). It signs in with its token, of which only the hash is
// kept.
type Plugin struct {
	ID      string
	OwnerID string
	// Name is the name the owner gave it (or the configuration's).
	Name string
	// Hash is the hex SHA-256 of its token.
	Hash string
	// Managed plugins come from the hub's configuration.
	Managed bool
	// Manifest is the plugin's last manifest as JSON ({} before the first).
	Manifest json.RawMessage
	// MCPAccountID is the MCP server account the hub keeps for the
	// manifest's mcp.url ("" = none).
	MCPAccountID string
	LastSeenAt   *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// PluginEvent is one event a plugin sent.
type PluginEvent struct {
	ID         int64
	PluginID   string
	Type       string
	DedupeKey  string
	Subject    string
	Text       string
	Data       json.RawMessage
	OccurredAt time.Time
	ReceivedAt time.Time
}

// Plugins is the plugin aggregate: the plugins, their recent events and the
// events routines collect for a batch.
type Plugins interface {
	// Create stores p, filling ID and timestamps (ErrConflict when the
	// token hash is taken).
	Create(ctx context.Context, p *Plugin) error
	Get(ctx context.Context, id string) (*Plugin, error)
	// GetByHash finds the plugin with that token hash.
	GetByHash(ctx context.Context, hash string) (*Plugin, error)
	// List returns the owner's plugins, oldest first.
	List(ctx context.Context, ownerID string) ([]*Plugin, error)
	// ListManaged returns every plugin from the configuration.
	ListManaged(ctx context.Context) ([]*Plugin, error)
	// Update replaces owner, name, hash, manifest, MCP account and last seen.
	Update(ctx context.Context, p *Plugin) error
	Delete(ctx context.Context, id string) error

	// AddEvent stores e unless the plugin sent its dedupe key before;
	// added reports which (e.ID is set when added).
	AddEvent(ctx context.Context, e *PluginEvent) (added bool, err error)
	// Events returns a plugin's newest events first.
	Events(ctx context.Context, pluginID string, limit int) ([]*PluginEvent, error)
	// EventsByID returns the events with these ids, oldest first.
	EventsByID(ctx context.Context, ids []int64) ([]*PluginEvent, error)
	// PruneEvents drops events received before t that no batch waits for.
	PruneEvents(ctx context.Context, before time.Time) (int64, error)

	// AddPending puts an event into a routine's batch; the window's due
	// time is the one of the batch's first event (dueAt for a new batch).
	// It returns the batch's due time.
	AddPending(ctx context.Context, routineID string, eventID int64, dueAt time.Time) (time.Time, error)
	// DuePending returns, per routine, the ids of the events of batches due
	// at or before now (oldest event first).
	DuePending(ctx context.Context, now time.Time) (map[string][]int64, error)
	// ClearPending removes events from a routine's batch.
	ClearPending(ctx context.Context, routineID string, eventIDs []int64) error
}

// ---- Postgres ----

// Plugins returns the plugin aggregate.
func (p *Postgres) Plugins() Plugins { return pgPlugins{p.pool} }

type pgPlugins struct{ pool *pgxpool.Pool }

const pluginCols = `id, owner_id, name, token_hash, managed, manifest, mcp_account_id, last_seen_at, created_at, updated_at`

func scanPlugin(row pgx.Row) (*Plugin, error) {
	var p Plugin
	if err := row.Scan(&p.ID, &p.OwnerID, &p.Name, &p.Hash, &p.Managed, &p.Manifest, &p.MCPAccountID, &p.LastSeenAt, &p.CreatedAt, &p.UpdatedAt); err != nil {
		return nil, mapErr(err)
	}
	return &p, nil
}

func scanPlugins(rows pgx.Rows, err error) ([]*Plugin, error) {
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	var out []*Plugin
	for rows.Next() {
		p, err := scanPlugin(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, mapErr(rows.Err())
}

func manifestOrEmpty(m json.RawMessage) json.RawMessage {
	if len(m) == 0 {
		return json.RawMessage(`{}`)
	}
	return m
}

func (s pgPlugins) Create(ctx context.Context, p *Plugin) error {
	if p.ID == "" {
		p.ID = NewID()
	}
	p.Manifest = manifestOrEmpty(p.Manifest)
	return mapErr(s.pool.QueryRow(ctx, `INSERT INTO plugins (id, owner_id, name, token_hash, managed, manifest, mcp_account_id, last_seen_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING created_at, updated_at`,
		p.ID, p.OwnerID, p.Name, p.Hash, p.Managed, p.Manifest, p.MCPAccountID, p.LastSeenAt).Scan(&p.CreatedAt, &p.UpdatedAt))
}

func (s pgPlugins) Get(ctx context.Context, id string) (*Plugin, error) {
	return scanPlugin(s.pool.QueryRow(ctx, `SELECT `+pluginCols+` FROM plugins WHERE id::text=$1`, id))
}

func (s pgPlugins) GetByHash(ctx context.Context, hash string) (*Plugin, error) {
	return scanPlugin(s.pool.QueryRow(ctx, `SELECT `+pluginCols+` FROM plugins WHERE token_hash=$1`, hash))
}

func (s pgPlugins) List(ctx context.Context, ownerID string) ([]*Plugin, error) {
	return scanPlugins(s.pool.Query(ctx, `SELECT `+pluginCols+` FROM plugins WHERE owner_id=$1 ORDER BY created_at, id`, ownerID))
}

func (s pgPlugins) ListManaged(ctx context.Context) ([]*Plugin, error) {
	return scanPlugins(s.pool.Query(ctx, `SELECT `+pluginCols+` FROM plugins WHERE managed ORDER BY created_at, id`))
}

func (s pgPlugins) Update(ctx context.Context, p *Plugin) error {
	p.Manifest = manifestOrEmpty(p.Manifest)
	tag, err := s.pool.Exec(ctx, `UPDATE plugins SET owner_id=$2, name=$3, token_hash=$4, manifest=$5, mcp_account_id=$6, last_seen_at=$7, updated_at=now() WHERE id=$1`,
		p.ID, p.OwnerID, p.Name, p.Hash, p.Manifest, p.MCPAccountID, p.LastSeenAt)
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s pgPlugins) Delete(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM plugins WHERE id::text=$1`, id)
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

const pluginEventCols = `id, plugin_id, type, dedupe_key, subject, body, data, occurred_at, received_at`

func scanPluginEvents(rows pgx.Rows, err error) ([]*PluginEvent, error) {
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	var out []*PluginEvent
	for rows.Next() {
		var e PluginEvent
		if err := rows.Scan(&e.ID, &e.PluginID, &e.Type, &e.DedupeKey, &e.Subject, &e.Text, &e.Data, &e.OccurredAt, &e.ReceivedAt); err != nil {
			return nil, mapErr(err)
		}
		out = append(out, &e)
	}
	return out, mapErr(rows.Err())
}

func (s pgPlugins) AddEvent(ctx context.Context, e *PluginEvent) (bool, error) {
	if len(e.Data) == 0 {
		e.Data = json.RawMessage(`{}`)
	}
	err := s.pool.QueryRow(ctx, `INSERT INTO plugin_events (plugin_id, type, dedupe_key, subject, body, data, occurred_at) VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (plugin_id, dedupe_key) DO NOTHING RETURNING id, received_at`,
		e.PluginID, e.Type, e.DedupeKey, e.Subject, e.Text, e.Data, e.OccurredAt).Scan(&e.ID, &e.ReceivedAt)
	if err == pgx.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, mapErr(err)
	}
	return true, nil
}

func (s pgPlugins) Events(ctx context.Context, pluginID string, limit int) ([]*PluginEvent, error) {
	return scanPluginEvents(s.pool.Query(ctx, `SELECT `+pluginEventCols+` FROM plugin_events WHERE plugin_id::text=$1 ORDER BY id DESC LIMIT $2`, pluginID, limit))
}

func (s pgPlugins) EventsByID(ctx context.Context, ids []int64) ([]*PluginEvent, error) {
	return scanPluginEvents(s.pool.Query(ctx, `SELECT `+pluginEventCols+` FROM plugin_events WHERE id = ANY($1) ORDER BY id`, ids))
}

func (s pgPlugins) PruneEvents(ctx context.Context, before time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM plugin_events e WHERE e.received_at < $1 AND NOT EXISTS (SELECT 1 FROM routine_pending_events p WHERE p.event_id = e.id)`, before)
	if err != nil {
		return 0, mapErr(err)
	}
	return tag.RowsAffected(), nil
}

func (s pgPlugins) AddPending(ctx context.Context, routineID string, eventID int64, dueAt time.Time) (time.Time, error) {
	// The batch's due time is the earliest of its events': one window, opened
	// by the first event.
	var due time.Time
	err := s.pool.QueryRow(ctx, `WITH cur AS (SELECT min(due_at) AS d FROM routine_pending_events WHERE routine_id=$1)
		INSERT INTO routine_pending_events (routine_id, event_id, due_at) SELECT $1, $2, COALESCE((SELECT d FROM cur), $3)
		ON CONFLICT (routine_id, event_id) DO UPDATE SET due_at = routine_pending_events.due_at RETURNING due_at`,
		routineID, eventID, dueAt).Scan(&due)
	return due, mapErr(err)
}

func (s pgPlugins) DuePending(ctx context.Context, now time.Time) (map[string][]int64, error) {
	rows, err := s.pool.Query(ctx, `SELECT routine_id::text, event_id FROM routine_pending_events
		WHERE routine_id IN (SELECT routine_id FROM routine_pending_events GROUP BY routine_id HAVING min(due_at) <= $1) ORDER BY routine_id, event_id`, now)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	out := map[string][]int64{}
	for rows.Next() {
		var rid string
		var eid int64
		if err := rows.Scan(&rid, &eid); err != nil {
			return nil, mapErr(err)
		}
		out[rid] = append(out[rid], eid)
	}
	return out, mapErr(rows.Err())
}

func (s pgPlugins) ClearPending(ctx context.Context, routineID string, eventIDs []int64) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM routine_pending_events WHERE routine_id::text=$1 AND event_id = ANY($2)`, routineID, eventIDs)
	return mapErr(err)
}

// ---- Memory ----

type memPluginData struct {
	mu      sync.Mutex
	plugins []*Plugin
	events  []*PluginEvent
	nextEv  int64
	// pending: routine -> event -> due time
	pending map[string]map[int64]time.Time
}

// Plugins returns the plugin aggregate.
func (m *Memory) Plugins() Plugins {
	m.mu.Lock()
	if m.plugins == nil {
		m.plugins = &memPluginData{pending: map[string]map[int64]time.Time{}}
	}
	d := m.plugins
	m.mu.Unlock()
	return memPlugins{d}
}

type memPlugins struct{ d *memPluginData }

func copyPlugin(p *Plugin) *Plugin {
	c := *p
	c.Manifest = append(json.RawMessage(nil), p.Manifest...)
	return &c
}

func (s memPlugins) Create(_ context.Context, p *Plugin) error {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	for _, x := range s.d.plugins {
		if x.Hash == p.Hash {
			return ErrConflict
		}
	}
	if p.ID == "" {
		p.ID = NewID()
	}
	p.Manifest = manifestOrEmpty(p.Manifest)
	p.CreatedAt, p.UpdatedAt = time.Now(), time.Now()
	s.d.plugins = append(s.d.plugins, copyPlugin(p))
	return nil
}

func (s memPlugins) find(match func(*Plugin) bool) (*Plugin, error) {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	for _, p := range s.d.plugins {
		if match(p) {
			return copyPlugin(p), nil
		}
	}
	return nil, ErrNotFound
}

func (s memPlugins) Get(_ context.Context, id string) (*Plugin, error) {
	return s.find(func(p *Plugin) bool { return p.ID == id })
}

func (s memPlugins) GetByHash(_ context.Context, hash string) (*Plugin, error) {
	return s.find(func(p *Plugin) bool { return p.Hash == hash })
}

func (s memPlugins) filter(match func(*Plugin) bool) []*Plugin {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	var out []*Plugin
	for _, p := range s.d.plugins {
		if match(p) {
			out = append(out, copyPlugin(p))
		}
	}
	return out
}

func (s memPlugins) List(_ context.Context, ownerID string) ([]*Plugin, error) {
	return s.filter(func(p *Plugin) bool { return p.OwnerID == ownerID }), nil
}

func (s memPlugins) ListManaged(_ context.Context) ([]*Plugin, error) {
	return s.filter(func(p *Plugin) bool { return p.Managed }), nil
}

func (s memPlugins) Update(_ context.Context, p *Plugin) error {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	for _, cur := range s.d.plugins {
		if cur.ID == p.ID {
			cur.OwnerID, cur.Name, cur.Hash, cur.Manifest = p.OwnerID, p.Name, p.Hash, append(json.RawMessage(nil), manifestOrEmpty(p.Manifest)...)
			cur.MCPAccountID, cur.LastSeenAt, cur.UpdatedAt = p.MCPAccountID, p.LastSeenAt, time.Now()
			return nil
		}
	}
	return ErrNotFound
}

func (s memPlugins) Delete(_ context.Context, id string) error {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	i := slices.IndexFunc(s.d.plugins, func(p *Plugin) bool { return p.ID == id })
	if i < 0 {
		return ErrNotFound
	}
	s.d.plugins = slices.Delete(s.d.plugins, i, i+1)
	s.d.events = slices.DeleteFunc(s.d.events, func(e *PluginEvent) bool { return e.PluginID == id })
	return nil
}

func copyEvent(e *PluginEvent) *PluginEvent {
	c := *e
	c.Data = append(json.RawMessage(nil), e.Data...)
	return &c
}

func (s memPlugins) AddEvent(_ context.Context, e *PluginEvent) (bool, error) {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	for _, x := range s.d.events {
		if x.PluginID == e.PluginID && x.DedupeKey == e.DedupeKey {
			return false, nil
		}
	}
	if len(e.Data) == 0 {
		e.Data = json.RawMessage(`{}`)
	}
	s.d.nextEv++
	e.ID, e.ReceivedAt = s.d.nextEv, time.Now()
	s.d.events = append(s.d.events, copyEvent(e))
	return true, nil
}

func (s memPlugins) Events(_ context.Context, pluginID string, limit int) ([]*PluginEvent, error) {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	var out []*PluginEvent
	for i := len(s.d.events) - 1; i >= 0 && len(out) < limit; i-- {
		if s.d.events[i].PluginID == pluginID {
			out = append(out, copyEvent(s.d.events[i]))
		}
	}
	return out, nil
}

func (s memPlugins) EventsByID(_ context.Context, ids []int64) ([]*PluginEvent, error) {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	var out []*PluginEvent
	for _, e := range s.d.events {
		if slices.Contains(ids, e.ID) {
			out = append(out, copyEvent(e))
		}
	}
	return out, nil
}

func (s memPlugins) PruneEvents(_ context.Context, before time.Time) (int64, error) {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	waiting := map[int64]bool{}
	for _, evs := range s.d.pending {
		for id := range evs {
			waiting[id] = true
		}
	}
	n := len(s.d.events)
	s.d.events = slices.DeleteFunc(s.d.events, func(e *PluginEvent) bool { return e.ReceivedAt.Before(before) && !waiting[e.ID] })
	return int64(n - len(s.d.events)), nil
}

func (s memPlugins) AddPending(_ context.Context, routineID string, eventID int64, dueAt time.Time) (time.Time, error) {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	b := s.d.pending[routineID]
	if b == nil {
		b = map[int64]time.Time{}
		s.d.pending[routineID] = b
	}
	due := dueAt
	for _, t := range b {
		if t.Before(due) {
			due = t
		}
	}
	if _, ok := b[eventID]; !ok {
		b[eventID] = due
	}
	return due, nil
}

func (s memPlugins) DuePending(_ context.Context, now time.Time) (map[string][]int64, error) {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	out := map[string][]int64{}
	for rid, b := range s.d.pending {
		var first time.Time
		var ids []int64
		for id, t := range b {
			if first.IsZero() || t.Before(first) {
				first = t
			}
			ids = append(ids, id)
		}
		if len(ids) > 0 && !first.After(now) {
			sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
			out[rid] = ids
		}
	}
	return out, nil
}

func (s memPlugins) ClearPending(_ context.Context, routineID string, eventIDs []int64) error {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	for _, id := range eventIDs {
		delete(s.d.pending[routineID], id)
	}
	if len(s.d.pending[routineID]) == 0 {
		delete(s.d.pending, routineID)
	}
	return nil
}
