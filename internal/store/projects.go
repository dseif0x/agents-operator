package store

import (
	"context"
	"errors"
	"time"
)

// Project is a folder for an owner's sessions and chats
// (docs/design/projects.md). Session.ProjectID and Chat.ProjectID point at
// it; deleting it moves them to its parent.
type Project struct {
	ID      string
	OwnerID string
	// ParentID is the project this one is in; empty at the top level.
	ParentID  string
	Name      string
	CreatedAt time.Time
}

// MaxProjectDepth is how many levels of projects there can be: the sidebar
// indents each.
const MaxProjectDepth = 5

var (
	// ErrProjectCycle: a project would end up inside itself.
	ErrProjectCycle = errors.New("project cycle")
	// ErrProjectDepth: more than MaxProjectDepth levels.
	ErrProjectDepth = errors.New("project depth")
)

// checkProjectParent tells whether the project id (empty for a new one) can
// go into parent, given all of the owner's projects.
func checkProjectParent(all []*Project, id, parent string) error {
	if parent == "" {
		return nil
	}
	byID := make(map[string]*Project, len(all))
	children := map[string][]string{}
	for _, p := range all {
		byID[p.ID] = p
		children[p.ParentID] = append(children[p.ParentID], p.ID)
	}
	if byID[parent] == nil {
		return ErrNotFound
	}
	above := 0
	for cur := parent; cur != ""; cur = byID[cur].ParentID {
		if cur == id {
			return ErrProjectCycle
		}
		if above++; above >= MaxProjectDepth || byID[cur] == nil {
			return ErrProjectDepth
		}
	}
	// The levels the project brings along, itself included.
	levels := 1
	if id != "" {
		for next := children[id]; len(next) > 0; levels++ {
			var below []string
			for _, c := range next {
				below = append(below, children[c]...)
			}
			next = below
		}
	}
	if above+levels > MaxProjectDepth {
		return ErrProjectDepth
	}
	return nil
}

// Projects is the project aggregate.
type Projects interface {
	// Create inserts p, filling ID and CreatedAt. ErrConflict when its parent
	// has a project of that name (case-insensitive), ErrNotFound when the
	// owner has no such parent, ErrProjectDepth when it is too deep.
	Create(ctx context.Context, p *Project) error
	// Get returns one of the owner's projects (ErrNotFound for anyone else's).
	Get(ctx context.Context, ownerID, id string) (*Project, error)
	// List returns the owner's projects by name.
	List(ctx context.Context, ownerID string) ([]*Project, error)
	// Rename changes the name (ErrConflict as for Create).
	Rename(ctx context.Context, ownerID, id, name string) (*Project, error)
	// Move puts the project, with all that is in it, into another one ("" is
	// the top level). Errors as for Create, and ErrProjectCycle.
	Move(ctx context.Context, ownerID, id, parentID string) (*Project, error)
	// Delete removes the project; its sessions, chats and projects move to
	// its parent (none at the top level). ErrNotFound when the owner has no
	// such project, ErrConflict when the parent already has a project named
	// like one that would move up.
	Delete(ctx context.Context, ownerID, id string) error
}
