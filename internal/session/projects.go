package session

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dseif0x/agents-operator/internal/store"
)

// Projects: folders for the owner's sessions and chats
// (docs/design/projects.md). A session or chat is in at most one; deleting
// a project leaves them where they are, without one.

// MaxProjectName is the longest project name, in characters (as for chats).
const MaxProjectName = MaxChatName

// ProjectView is the API shape of a project.
type ProjectView struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

func projectView(p *store.Project) *ProjectView {
	return &ProjectView{ID: p.ID, Name: p.Name, CreatedAt: p.CreatedAt}
}

func cleanProjectName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || utf8.RuneCountInString(name) > MaxProjectName {
		return "", &ValidationError{fmt.Sprintf("a project needs a name of up to %d characters", MaxProjectName)}
	}
	return name, nil
}

func projectConflict(err error, name string) error {
	if errors.Is(err, store.ErrConflict) {
		return &ValidationError{"you already have a project called " + name}
	}
	return err
}

// ListProjects lists the owner's projects by name.
func (s *Service) ListProjects(ctx context.Context, owner *store.User) ([]*ProjectView, error) {
	list, err := s.Store.Projects().List(ctx, owner.ID)
	if err != nil {
		return nil, err
	}
	out := make([]*ProjectView, 0, len(list))
	for _, p := range list {
		out = append(out, projectView(p))
	}
	return out, nil
}

// CreateProject creates a project. Names are unique per owner, whatever
// their case.
func (s *Service) CreateProject(ctx context.Context, owner *store.User, name string) (*ProjectView, error) {
	name, err := cleanProjectName(name)
	if err != nil {
		return nil, err
	}
	p := &store.Project{OwnerID: owner.ID, Name: name}
	if err := s.Store.Projects().Create(ctx, p); err != nil {
		return nil, projectConflict(err, name)
	}
	return s.projectChanged(owner, p), nil
}

// RenameProject renames one of the owner's projects.
func (s *Service) RenameProject(ctx context.Context, owner *store.User, id, name string) (*ProjectView, error) {
	name, err := cleanProjectName(name)
	if err != nil {
		return nil, err
	}
	p, err := s.Store.Projects().Rename(ctx, owner.ID, id, name)
	if err != nil {
		return nil, projectConflict(err, name)
	}
	return s.projectChanged(owner, p), nil
}

// DeleteProject dissolves a project. Its sessions and chats stay, without a
// project: the store clears their project_id, and the event tells clients
// to do the same in what they hold (there is no event per session or chat).
func (s *Service) DeleteProject(ctx context.Context, owner *store.User, id string) error {
	p, err := s.Store.Projects().Get(ctx, owner.ID, id)
	if err != nil {
		return err
	}
	if err := s.Store.Projects().Delete(ctx, owner.ID, p.ID); err != nil {
		return err
	}
	if s.Broker != nil {
		s.Broker.Publish(owner.ID, Event{Type: "project", ID: p.ID})
	}
	return nil
}

func (s *Service) projectChanged(owner *store.User, p *store.Project) *ProjectView {
	v := projectView(p)
	if s.Broker != nil {
		s.Broker.Publish(owner.ID, Event{Type: "project", ID: p.ID, Project: v})
	}
	return v
}

// checkProject resolves a project id from a request: "" for none, else the
// id of one of the owner's projects as the store spells it. Anything else
// is a validation error, not a 404: the request names the project in its
// body, and its own path exists.
func (s *Service) checkProject(ctx context.Context, ownerID, id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", nil
	}
	p, err := s.Store.Projects().Get(ctx, ownerID, id)
	if errors.Is(err, store.ErrNotFound) {
		return "", &ValidationError{"no such project: " + id}
	}
	if err != nil {
		return "", err
	}
	return p.ID, nil
}

// projectErr explains a store error from a write that names a project the
// owner had a moment ago: ErrNotFound because the project was dissolved in
// the meantime is a validation error, as if it had never existed. An
// ErrNotFound with the project still there is about the row itself (a
// session or chat deleted in the meantime) and stays one.
func (s *Service) projectErr(ctx context.Context, ownerID, projectID string, err error) error {
	if projectID == "" || !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if _, perr := s.Store.Projects().Get(ctx, ownerID, projectID); errors.Is(perr, store.ErrNotFound) {
		return &ValidationError{"no such project: " + projectID}
	}
	return err
}

// SetSessionProject moves one of the owner's sessions into a project, or
// out of any ("" or nil). Nothing else changes: no restart, no settings
// event, and an open settings form does not undo it (the session PATCH
// ignores project_id). A session being deleted is not moved.
// SetSessionNotifications turns a session's push notifications on or off;
// it holds at once (the hub reads the row with every event).
func (s *Service) SetSessionNotifications(ctx context.Context, owner *store.User, id string, on bool) (*store.Session, error) {
	sess, err := s.Get(ctx, owner.ID, id)
	if err != nil {
		return nil, err
	}
	if sess.NoNotifications == !on {
		return sess, nil
	}
	updated, err := s.Store.Sessions().SetNotifications(ctx, sess.ID, on)
	if err != nil {
		return nil, err
	}
	s.SessionChanged(ctx, updated)
	return updated, nil
}

// UngroupSession dissolves the cosmetic duplicate group a session belongs to.
// Duplicates share an OriginID, which only draws the family bracket in the UI;
// this clears OriginID on every session in that family so each stands alone.
// A session with no OriginID (already standalone) is a no-op. Returns the
// clicked session as it now is.
func (s *Service) UngroupSession(ctx context.Context, owner *store.User, id string) (*store.Session, error) {
	sess, err := s.Get(ctx, owner.ID, id)
	if err != nil {
		return nil, err
	}
	key := cmp.Or(sess.OriginID, sess.ID)
	changed, err := s.Store.Sessions().Ungroup(ctx, owner.ID, key)
	if err != nil {
		return nil, err
	}
	for _, c := range changed {
		s.SessionChanged(ctx, c)
	}
	return s.Get(ctx, owner.ID, id)
}

func (s *Service) SetSessionProject(ctx context.Context, owner *store.User, id, projectID string) (*store.Session, error) {
	sess, err := s.Get(ctx, owner.ID, id)
	if err != nil {
		return nil, err
	}
	if sess.State == store.StateDeleting {
		return nil, ErrInvalidTransition
	}
	if projectID, err = s.checkProject(ctx, owner.ID, projectID); err != nil {
		return nil, err
	}
	if projectID == sess.ProjectID {
		return sess, nil
	}
	updated, err := s.Store.Sessions().SetProject(ctx, sess.ID, projectID)
	if err != nil {
		return nil, s.projectErr(ctx, owner.ID, projectID, err)
	}
	s.SessionChanged(ctx, updated)
	return updated, nil
}
