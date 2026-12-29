package store

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"
)

type memConvData struct {
	mu     sync.Mutex
	nextID int64
	items  []*ConvItem
	inputs []*ConvInput
	files  map[string]*ConvFile
	fileAt map[string]time.Time // when a file was stored
}

// Conversations returns the conversation aggregate.
func (m *Memory) Conversations() Conversations { return memConversations{m.conv} }

type memConversations struct{ d *memConvData }

func copyItem(it *ConvItem) *ConvItem {
	c := *it
	c.Data = append([]byte(nil), it.Data...)
	return &c
}

func (r memConversations) UpsertItem(_ context.Context, it *ConvItem) (*ConvItem, error) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	now := time.Now()
	data := append([]byte(nil), it.Data...)
	if len(data) == 0 {
		data = []byte(`{}`)
	}
	for _, cur := range r.d.items {
		if cur.SessionID == it.SessionID && cur.Thread == it.Thread && cur.Key == it.Key {
			cur.Turn, cur.Kind, cur.Status, cur.Data, cur.UpdatedAt = it.Turn, it.Kind, it.Status, data, now
			return copyItem(cur), nil
		}
	}
	r.d.nextID++
	n := &ConvItem{ID: r.d.nextID, SessionID: it.SessionID, Thread: it.Thread, Turn: it.Turn, Key: it.Key, Kind: it.Kind, Status: it.Status, Data: data, CreatedAt: now, UpdatedAt: now}
	r.d.items = append(r.d.items, n)
	return copyItem(n), nil
}

func (r memConversations) GetItem(_ context.Context, sessionID, thread, key string) (*ConvItem, error) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	for _, cur := range r.d.items {
		if cur.SessionID == sessionID && cur.Thread == thread && cur.Key == key {
			return copyItem(cur), nil
		}
	}
	return nil, ErrNotFound
}

func (r memConversations) DeleteItem(_ context.Context, sessionID, thread, key string) error {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	r.d.items = slices.DeleteFunc(r.d.items, func(cur *ConvItem) bool {
		return cur.SessionID == sessionID && cur.Thread == thread && cur.Key == key
	})
	return nil
}

func (r memConversations) ListItems(_ context.Context, sessionID, thread string, before int64, limit int) ([]*ConvItem, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	var out []*ConvItem
	for i := len(r.d.items) - 1; i >= 0 && len(out) < limit; i-- {
		cur := r.d.items[i]
		if cur.SessionID == sessionID && cur.Thread == thread && (before == 0 || cur.ID < before) {
			out = append(out, copyItem(cur))
		}
	}
	slices.Reverse(out)
	return out, nil
}

// itemParent is the tool call a sub-agent's item belongs to, else "".
func itemParent(it *ConvItem) string {
	var d struct {
		Parent string `json:"parent"`
	}
	_ = json.Unmarshal(it.Data, &d)
	return d.Parent
}

func (r memConversations) ChatPage(_ context.Context, sessionID, thread string, before int64, limit int) ([]*ConvItem, bool, error) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	var out []*ConvItem
	messages, more := 0, false
	for i := len(r.d.items) - 1; i >= 0; i-- {
		cur := r.d.items[i]
		if cur.SessionID != sessionID || cur.Thread != thread || before != 0 && cur.ID >= before || itemParent(cur) != "" {
			continue
		}
		if messages >= limit || len(out) == MaxChatRows {
			more = true
			break
		}
		out = append(out, copyItem(cur))
		if cur.Kind != "tool" && cur.Kind != "thinking" {
			messages++
		}
	}
	slices.Reverse(out)
	return out, more, nil
}

func (r memConversations) ChildItems(_ context.Context, sessionID, thread, parent string) ([]*ConvItem, error) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	var out []*ConvItem
	for _, cur := range r.d.items {
		if cur.SessionID == sessionID && cur.Thread == thread && parent != "" && itemParent(cur) == parent {
			out = append(out, copyItem(cur))
		}
	}
	return out, nil
}

func (r memConversations) SubSteps(_ context.Context, sessionID, thread string, parents []string) (map[string]*SubSteps, error) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	out := map[string]*SubSteps{}
	for _, cur := range r.d.items {
		if cur.SessionID != sessionID || cur.Thread != thread {
			continue
		}
		p := itemParent(cur)
		if p == "" || !slices.Contains(parents, p) {
			continue
		}
		s := out[p]
		if s == nil {
			s = &SubSteps{}
			out[p] = s
		}
		if cur.Kind == "tool" {
			s.Steps++
		}
		if cur.Status == "running" {
			s.Running++
		}
		if cur.UpdatedAt.After(s.UpdatedAt) {
			s.UpdatedAt = cur.UpdatedAt
		}
	}
	return out, nil
}

func (r memConversations) TurnItems(_ context.Context, sessionID, thread, turn string) ([]*ConvItem, error) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	var out []*ConvItem
	for _, cur := range r.d.items {
		if cur.SessionID == sessionID && cur.Thread == thread && cur.Turn == turn && turn != "" {
			out = append(out, copyItem(cur))
		}
	}
	return out, nil
}

func (r memConversations) RunningItems(_ context.Context, sessionID, thread, turn string) ([]*ConvItem, error) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	var out []*ConvItem
	for _, cur := range r.d.items {
		if cur.SessionID == sessionID && cur.Thread == thread && cur.Turn == turn && cur.Status == "running" {
			out = append(out, copyItem(cur))
		}
	}
	return out, nil
}

func copyInput(in *ConvInput) *ConvInput {
	c := *in
	c.Files = nil
	for _, f := range in.Files {
		f.Data = nil
		c.Files = append(c.Files, f)
	}
	return &c
}

func (r memConversations) AddInput(_ context.Context, in *ConvInput) error {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	if in.ID == "" {
		in.ID = NewID()
	}
	if in.Thread == "" {
		in.Thread = MainThread
	}
	if in.State == "" {
		in.State = InputQueued
	}
	in.CreatedAt = time.Now()
	for i := range in.Files {
		f := &in.Files[i]
		if f.ID == "" {
			f.ID = NewID()
		}
		f.InputID, f.SessionID = in.ID, in.SessionID
		cp := *f
		r.d.files[f.ID] = &cp
		r.d.stamp(f.ID)
	}
	stored := *in
	stored.Files = append([]ConvFile(nil), in.Files...)
	r.d.inputs = append(r.d.inputs, &stored)
	return nil
}

func (r memConversations) AddFile(_ context.Context, f *ConvFile) error {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	if f.ID == "" {
		f.ID = NewID()
	}
	cp := *f
	r.d.files[f.ID] = &cp
	r.d.stamp(f.ID)
	return nil
}

func (d *memConvData) stamp(id string) {
	if d.fileAt == nil {
		d.fileAt = map[string]time.Time{}
	}
	d.fileAt[id] = time.Now()
}

func (r memConversations) ExpireFiles(_ context.Context, before time.Time) (int, int64, error) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	gone := map[string]bool{}
	var bytes int64
	for id, f := range r.d.files {
		if f.Expired || !r.d.fileAt[id].Before(before) {
			continue
		}
		bytes += int64(f.Size)
		f.Expired, f.Data = true, nil
		gone[id] = true
	}
	if len(gone) == 0 {
		return 0, 0, nil
	}
	for _, it := range r.d.items {
		var data map[string]any
		if json.Unmarshal(it.Data, &data) != nil {
			continue
		}
		files, _ := data["files"].([]any)
		changed := false
		for _, f := range files {
			if m, ok := f.(map[string]any); ok {
				if id, _ := m["id"].(string); gone[id] {
					m["expired"], changed = true, true
				}
			}
		}
		if changed {
			it.Data, _ = json.Marshal(data)
		}
	}
	return len(gone), bytes, nil
}

func (r memConversations) find(sessionID, id string) *ConvInput {
	for _, in := range r.d.inputs {
		if in.SessionID == sessionID && in.ID == id {
			return in
		}
	}
	return nil
}

func (r memConversations) GetInput(_ context.Context, sessionID, id string) (*ConvInput, error) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	if in := r.find(sessionID, id); in != nil {
		return copyInput(in), nil
	}
	return nil, ErrNotFound
}

func (r memConversations) QueuedInputs(_ context.Context, sessionID string) ([]*ConvInput, error) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	var out []*ConvInput
	for _, in := range r.d.inputs {
		if in.SessionID == sessionID && in.State == InputQueued {
			out = append(out, copyInput(in))
		}
	}
	return out, nil
}

func (r memConversations) UpdateInput(_ context.Context, sessionID, id, text string) (*ConvInput, error) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	in := r.find(sessionID, id)
	if in == nil {
		return nil, ErrNotFound
	}
	if in.State != InputQueued {
		return nil, ErrConflict
	}
	in.Text = text
	return copyInput(in), nil
}

func (r memConversations) SetInputState(_ context.Context, sessionID, id, state string) (bool, error) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	in := r.find(sessionID, id)
	if in == nil || in.State != InputQueued {
		return false, nil
	}
	in.State = state
	if state == InputSent {
		now := time.Now()
		in.SentAt = &now
	}
	return true, nil
}

func (r memConversations) FileInfo(ctx context.Context, sessionID, id string) (*ConvFile, error) {
	f, err := r.GetFile(ctx, sessionID, id)
	if err != nil {
		return nil, err
	}
	f.Size, f.Data = len(f.Data), nil
	return f, nil
}

func (r memConversations) ReadFile(_ context.Context, id string, off, n int64) ([]byte, error) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	f := r.d.files[id]
	if f == nil || f.Expired {
		return nil, ErrNotFound
	}
	return sliceRange(f.Data, off, n), nil
}

// sliceRange copies up to n bytes of data from off.
func sliceRange(data []byte, off, n int64) []byte {
	size := int64(len(data))
	if off < 0 || off >= size || n <= 0 {
		return []byte{}
	}
	return append([]byte(nil), data[off:min(off+n, size)]...)
}

func (r memConversations) GetFile(_ context.Context, sessionID, id string) (*ConvFile, error) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	f := r.d.files[id]
	if f == nil || f.SessionID != sessionID || f.Expired {
		return nil, ErrNotFound
	}
	cp := *f
	return &cp, nil
}
