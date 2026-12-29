package store

import (
	"context"
	"sort"
	"strings"
	"time"
)

// Projects returns the project aggregate.
func (m *Memory) Projects() Projects { return memProjects{m} }

type memProjects struct{ m *Memory }

// ownProject mirrors the composite foreign keys: "" or a project of the
// owner's. The caller holds m.mu.
func (m *Memory) ownProject(ownerID, projectID string) bool {
	if projectID == "" {
		return true
	}
	p, ok := m.projects[projectID]
	return ok && p.OwnerID == ownerID
}

// nameTaken mirrors the unique index on (owner_id, parent_id, lower(name)).
func (r memProjects) nameTaken(ownerID, parentID, id, name string) bool {
	for _, p := range r.m.projects {
		if p.OwnerID == ownerID && p.ParentID == parentID && p.ID != id && strings.EqualFold(p.Name, name) {
			return true
		}
	}
	return false
}

// all returns the owner's projects themselves. The caller holds m.mu.
func (r memProjects) all(ownerID string) []*Project {
	var out []*Project
	for _, p := range r.m.projects {
		if p.OwnerID == ownerID {
			out = append(out, p)
		}
	}
	return out
}

func (r memProjects) Move(_ context.Context, ownerID, id, parentID string) (*Project, error) {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	p, ok := r.m.projects[id]
	if !ok || p.OwnerID != ownerID {
		return nil, ErrNotFound
	}
	if err := checkProjectParent(r.all(ownerID), id, parentID); err != nil {
		return nil, err
	}
	if r.nameTaken(ownerID, parentID, id, p.Name) {
		return nil, ErrConflict
	}
	p.ParentID = parentID
	c := *p
	return &c, nil
}

func (r memProjects) Create(_ context.Context, p *Project) error {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	if p.ID == "" {
		p.ID = NewID()
	}
	if err := checkProjectParent(r.all(p.OwnerID), "", p.ParentID); err != nil {
		return err
	}
	if r.nameTaken(p.OwnerID, p.ParentID, p.ID, p.Name) {
		return ErrConflict
	}
	p.CreatedAt = time.Now()
	c := *p
	r.m.projects[p.ID] = &c
	return nil
}

func (r memProjects) Get(_ context.Context, ownerID, id string) (*Project, error) {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	p, ok := r.m.projects[id]
	if !ok || p.OwnerID != ownerID {
		return nil, ErrNotFound
	}
	c := *p
	return &c, nil
}

func (r memProjects) List(_ context.Context, ownerID string) ([]*Project, error) {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	var out []*Project
	for _, p := range r.m.projects {
		if p.OwnerID == ownerID {
			c := *p
			out = append(out, &c)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if a != b {
			return a < b
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (r memProjects) Rename(_ context.Context, ownerID, id, name string) (*Project, error) {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	p, ok := r.m.projects[id]
	if !ok || p.OwnerID != ownerID {
		return nil, ErrNotFound
	}
	if r.nameTaken(ownerID, p.ParentID, id, name) {
		return nil, ErrConflict
	}
	p.Name = name
	c := *p
	return &c, nil
}

func (r memProjects) Delete(_ context.Context, ownerID, id string) error {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	p, ok := r.m.projects[id]
	if !ok || p.OwnerID != ownerID {
		return ErrNotFound
	}
	for _, c := range r.m.projects {
		if c.ParentID == id && r.nameTaken(ownerID, p.ParentID, id, c.Name) {
			return ErrConflict
		}
	}
	for _, c := range r.m.projects {
		if c.ParentID == id {
			c.ParentID = p.ParentID
		}
	}
	delete(r.m.projects, id)
	for _, s := range r.m.sessions {
		if s.ProjectID == id {
			s.ProjectID = p.ParentID
		}
	}
	r.m.chat.mu.Lock()
	defer r.m.chat.mu.Unlock()
	for _, c := range r.m.chat.chats {
		if c.ProjectID == id {
			c.ProjectID = p.ParentID
		}
	}
	return nil
}

func (r memSessions) SetProject(_ context.Context, id, projectID string) (*Session, error) {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	s, ok := r.m.sessions[id]
	if !ok || !r.m.ownProject(s.OwnerID, projectID) {
		return nil, ErrNotFound
	}
	s.ProjectID = projectID
	return copySession(s), nil
}

func (r memSessions) SetNotifications(_ context.Context, id string, on bool) (*Session, error) {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	s, ok := r.m.sessions[id]
	if !ok {
		return nil, ErrNotFound
	}
	s.NoNotifications = !on
	return copySession(s), nil
}

func (r memSessions) SetUnread(_ context.Context, id string, unread bool) (*Session, error) {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	s, ok := r.m.sessions[id]
	if !ok {
		return nil, ErrNotFound
	}
	s.Unread = unread
	return copySession(s), nil
}

func (r memSessions) Ungroup(_ context.Context, ownerID, originKey string) ([]*Session, error) {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	var out []*Session
	for _, s := range r.m.sessions {
		if s.OwnerID == ownerID && s.OriginID == originKey {
			s.OriginID = ""
			out = append(out, copySession(s))
		}
	}
	return out, nil
}

func (r memChats) SetProject(_ context.Context, id, projectID string) error {
	// Memory's lock before the chats' one, as in memProjects.Delete.
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	c, ok := r.d.chats[id]
	if !ok || !r.m.ownProject(c.OwnerID, projectID) {
		return ErrNotFound
	}
	c.ProjectID = projectID
	return nil
}
