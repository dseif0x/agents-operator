package store

import (
	"context"
	"time"
)

// Project is a folder for an owner's sessions and chats
// (docs/design/projects.md). Session.ProjectID and Chat.ProjectID point at
// it; deleting it only clears those.
type Project struct {
	ID        string
	OwnerID   string
	Name      string
	CreatedAt time.Time
}

// Projects is the project aggregate.
type Projects interface {
	// Create inserts p, filling ID and CreatedAt. ErrConflict when the owner
	// has a project of that name (case-insensitive).
	Create(ctx context.Context, p *Project) error
	// Get returns one of the owner's projects (ErrNotFound for anyone else's).
	Get(ctx context.Context, ownerID, id string) (*Project, error)
	// List returns the owner's projects by name.
	List(ctx context.Context, ownerID string) ([]*Project, error)
	// Rename changes the name (ErrConflict as for Create).
	Rename(ctx context.Context, ownerID, id, name string) (*Project, error)
	// Delete removes the project; its sessions and chats stay, without a
	// project. ErrNotFound when the owner has no such project.
	Delete(ctx context.Context, ownerID, id string) error
}
