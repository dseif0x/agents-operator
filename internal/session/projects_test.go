package session

import (
	"context"
	"errors"
	"strings"
	"testing"

	"k8s.io/utils/ptr"

	"github.com/dseif0x/agents-operator/internal/store"
)

func TestProjects(t *testing.T) {
	svc, orch, u := newService(t)
	ctx := context.Background()
	events, stop := svc.Broker.Subscribe(u.ID)
	defer stop()
	next := func() Event {
		t.Helper()
		select {
		case ev := <-events:
			return ev
		default:
			t.Fatal("no event")
			return Event{}
		}
	}
	drain := func() {
		for {
			select {
			case <-events:
			default:
				return
			}
		}
	}

	var ve *ValidationError
	for _, bad := range []string{"", "   ", strings.Repeat("x", MaxProjectName+1)} {
		if _, err := svc.CreateProject(ctx, u, bad); !errors.As(err, &ve) {
			t.Fatalf("CreateProject(%q) = %v", bad, err)
		}
	}
	web, err := svc.CreateProject(ctx, u, "  Website   relaunch ")
	if err != nil || web.Name != "Website relaunch" {
		t.Fatalf("create = %+v, %v", web, err)
	}
	if ev := next(); ev.Type != "project" || ev.ID != web.ID || ev.Project == nil || ev.Project.Name != "Website relaunch" {
		t.Fatalf("create event = %+v", ev)
	}
	if _, err := svc.CreateProject(ctx, u, "website RELAUNCH"); !errors.As(err, &ve) {
		t.Fatalf("a taken name = %v", err)
	}
	home, err := svc.CreateProject(ctx, u, "home")
	if err != nil {
		t.Fatal(err)
	}
	drain()
	if p, err := svc.RenameProject(ctx, u, home.ID, "Home"); err != nil || p.Name != "Home" {
		t.Fatalf("rename = %+v, %v", p, err)
	}
	if ev := next(); ev.Type != "project" || ev.Project == nil || ev.Project.Name != "Home" {
		t.Fatalf("rename event = %+v", ev)
	}
	if _, err := svc.RenameProject(ctx, u, home.ID, "website relaunch"); !errors.As(err, &ve) {
		t.Fatalf("rename onto a taken name = %v", err)
	}
	if list, err := svc.ListProjects(ctx, u); err != nil || len(list) != 2 || list[0].Name != "Home" {
		t.Fatalf("list = %+v, %v", list, err)
	}

	// Someone else's projects do not exist for the owner.
	bob := &store.User{Username: "bob", PasswordHash: "x"}
	_ = svc.Store.Users().Create(ctx, bob)
	theirs, err := svc.CreateProject(ctx, bob, "Website relaunch")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RenameProject(ctx, bob, home.ID, "mine"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("rename someone else's = %v", err)
	}
	if err := svc.DeleteProject(ctx, bob, home.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("delete someone else's = %v", err)
	}

	// Created in a project; a project that is not the owner's is refused.
	sess, err := svc.Create(ctx, u, CreateRequest{Name: "reviewer", Agent: "claude", ProjectID: web.ID})
	if err != nil || sess.ProjectID != web.ID {
		t.Fatalf("create in a project = %+v, %v", sess, err)
	}
	if v := svc.View(sess); v.ProjectID == nil || *v.ProjectID != web.ID {
		t.Fatalf("view project = %v", v.ProjectID)
	}
	for _, p := range []string{theirs.ID, store.NewID(), "nonsense"} {
		if _, err := svc.Create(ctx, u, CreateRequest{Name: "x", Agent: "claude", ProjectID: p}); !errors.As(err, &ve) {
			t.Fatalf("create in project %q = %v", p, err)
		}
	}
	// A copy stays in the project.
	dup, err := svc.Duplicate(ctx, u, sess.ID, DuplicateRequest{})
	if err != nil || dup.ProjectID != web.ID {
		t.Fatalf("duplicate = %+v, %v", dup, err)
	}

	// Moving: its own route, nothing else changes, no restart.
	drain()
	notified := len(orch.notified)
	moved, err := svc.SetSessionProject(ctx, u, sess.ID, home.ID)
	if err != nil || moved.ProjectID != home.ID || moved.Name != "reviewer" || moved.State != sess.State || len(orch.notified) != notified {
		t.Fatalf("move = %+v, %v", moved, err)
	}
	if ev := next(); ev.Type != "session" || ev.Session == nil || ev.Session.ProjectID == nil || *ev.Session.ProjectID != home.ID {
		t.Fatalf("move event = %+v", ev)
	}
	if evs, _ := svc.Events(ctx, u.ID, sess.ID); len(evs) != 1 {
		t.Fatalf("a move logs nothing: %+v", evs)
	}
	if _, err := svc.SetSessionProject(ctx, u, sess.ID, theirs.ID); !errors.As(err, &ve) {
		t.Fatalf("move into someone else's project = %v", err)
	}
	if _, err := svc.SetSessionProject(ctx, bob, sess.ID, ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("someone else moves it = %v", err)
	}
	// The settings form cannot undo a move: an edit ignores project_id.
	edited, err := svc.Update(ctx, u, sess.ID, CreateRequest{Name: "reviewer", ProjectID: web.ID})
	if err != nil || edited.ProjectID != home.ID {
		t.Fatalf("edit = %+v, %v", edited, err)
	}
	if out, err := svc.SetSessionProject(ctx, u, sess.ID, ""); err != nil || out.ProjectID != "" {
		t.Fatalf("out of its project = %+v, %v", out, err)
	}
	if _, err := svc.SetSessionProject(ctx, u, sess.ID, web.ID); err != nil {
		t.Fatal(err)
	}

	// Chats: created in a project, moved with the partial PATCH, members
	// from anywhere.
	loose, err := svc.Create(ctx, u, CreateRequest{Name: "loose", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	chat, err := svc.CreateChat(ctx, u, ChatInput{Name: ptr.To("standup"), ProjectID: ptr.To(web.ID), Members: []string{sess.ID, loose.ID}})
	if err != nil || chat.ProjectID == nil || *chat.ProjectID != web.ID || len(chat.Members) != 2 {
		t.Fatalf("chat in a project = %+v, %v", chat, err)
	}
	if _, err := svc.CreateChat(ctx, u, ChatInput{Name: ptr.To("x"), ProjectID: ptr.To(theirs.ID)}); !errors.As(err, &ve) {
		t.Fatalf("chat in someone else's project = %v", err)
	}
	if c, err := svc.UpdateChat(ctx, u, chat.ID, ChatInput{Muted: ptr.To(true)}); err != nil || c.ProjectID == nil || *c.ProjectID != web.ID {
		t.Fatalf("a change without project_id keeps it: %+v, %v", c, err)
	}
	if c, err := svc.UpdateChat(ctx, u, chat.ID, ChatInput{ProjectID: ptr.To(home.ID)}); err != nil || c.ProjectID == nil || *c.ProjectID != home.ID || !c.Muted {
		t.Fatalf("move the chat = %+v, %v", c, err)
	}
	if _, err := svc.UpdateChat(ctx, u, chat.ID, ChatInput{Name: ptr.To("renamed"), ProjectID: ptr.To(theirs.ID)}); !errors.As(err, &ve) {
		t.Fatalf("move the chat into someone else's project = %v", err)
	}
	if c, _ := svc.GetChat(ctx, u, chat.ID); c.Name != "standup" || *c.ProjectID != home.ID {
		t.Fatalf("a refused change changed the chat: %+v", c)
	}

	// Dissolving: the agents and chats stay, without a project; one event.
	drain()
	if err := svc.DeleteProject(ctx, u, home.ID); err != nil {
		t.Fatal(err)
	}
	if ev := next(); ev.Type != "project" || ev.ID != home.ID || ev.Project != nil {
		t.Fatalf("delete event = %+v", ev)
	}
	if c, err := svc.GetChat(ctx, u, chat.ID); err != nil || c.ProjectID != nil {
		t.Fatalf("chat after its project went = %+v, %v", c, err)
	}
	if s, err := svc.Get(ctx, u.ID, sess.ID); err != nil || s.ProjectID != web.ID {
		t.Fatalf("an agent of another project = %+v, %v", s, err)
	}
	if err := svc.DeleteProject(ctx, u, web.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{sess.ID, dup.ID} {
		if s, err := svc.Get(ctx, u.ID, id); err != nil || s.ProjectID != "" {
			t.Fatalf("agent after its project went = %+v, %v", s, err)
		}
	}

	// A session on its way out is not moved.
	other, _ := svc.CreateProject(ctx, u, "other")
	if _, err := svc.Store.Sessions().SetState(ctx, loose.ID, store.StateDeleting, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetSessionProject(ctx, u, loose.ID, other.ID); err != ErrInvalidTransition {
		t.Fatalf("move while deleting = %v", err)
	}
}

// racyStore answers as if a project, or a session, still existed the first
// time it is asked for: what the store sees when it is dissolved (deleted)
// between the service's check and its write.
type racyStore struct {
	store.Store
	project, session string
	asked            map[string]bool
}

func (r *racyStore) once(id string) bool {
	if r.asked[id] {
		return false
	}
	r.asked[id] = true
	return true
}

func (r *racyStore) Projects() store.Projects { return racyProjects{r.Store.Projects(), r} }
func (r *racyStore) Sessions() store.Sessions { return racySessions{r.Store.Sessions(), r} }

type racyProjects struct {
	store.Projects
	r *racyStore
}

func (p racyProjects) Get(ctx context.Context, ownerID, id string) (*store.Project, error) {
	if id == p.r.project && p.r.once("p"+id) {
		return &store.Project{ID: id, OwnerID: ownerID, Name: "gone"}, nil
	}
	return p.Projects.Get(ctx, ownerID, id)
}

type racySessions struct {
	store.Sessions
	r *racyStore
}

func (s racySessions) Get(ctx context.Context, id string) (*store.Session, error) {
	if id == s.r.session {
		return &store.Session{ID: id, OwnerID: s.r.owner(ctx), Name: "gone", Agent: "claude", State: store.StateStopped}, nil
	}
	return s.Sessions.Get(ctx, id)
}

func (r *racyStore) owner(ctx context.Context) string {
	u, _ := r.Store.Users().GetByUsername(ctx, "alice")
	return u.ID
}

// A project dissolved between the check and the write is a validation
// error, as if it had never been there, and leaves nothing half done.
func TestProjectGoneMeanwhile(t *testing.T) {
	svc, _, u := newService(t)
	ctx := context.Background()
	p, err := svc.CreateProject(ctx, u, "short-lived")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := svc.Create(ctx, u, CreateRequest{Name: "one", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	chat, err := svc.CreateChat(ctx, u, ChatInput{Name: ptr.To("room")})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.Projects().Delete(ctx, u.ID, p.ID); err != nil {
		t.Fatal(err)
	}
	racy := func() {
		svc.Store = &racyStore{Store: svc.Store.(*racyStore).Store, project: p.ID, session: store.NewID(), asked: map[string]bool{}}
	}
	svc.Store = &racyStore{Store: svc.Store, project: p.ID, asked: map[string]bool{}}

	var ve *ValidationError
	if _, err := svc.Create(ctx, u, CreateRequest{Name: "two", Agent: "claude", ProjectID: p.ID}); !errors.As(err, &ve) {
		t.Fatalf("create in a project gone meanwhile = %v", err)
	}
	racy()
	if _, err := svc.CreateChat(ctx, u, ChatInput{Name: ptr.To("x"), ProjectID: ptr.To(p.ID)}); !errors.As(err, &ve) {
		t.Fatalf("chat in a project gone meanwhile = %v", err)
	}
	racy()
	if _, err := svc.SetSessionProject(ctx, u, sess.ID, p.ID); !errors.As(err, &ve) {
		t.Fatalf("move into a project gone meanwhile = %v", err)
	}
	racy()
	if _, err := svc.UpdateChat(ctx, u, chat.ID, ChatInput{Name: ptr.To("renamed"), ProjectID: ptr.To(p.ID)}); !errors.As(err, &ve) {
		t.Fatalf("chat change with a project gone meanwhile = %v", err)
	}
	if c, _ := svc.GetChat(ctx, u, chat.ID); c.Name != "room" || c.ProjectID != nil {
		t.Fatalf("the refused change was half saved: %+v", c)
	}
	if list, _ := svc.List(ctx, u.ID); len(list) != 1 {
		t.Fatalf("sessions after the refused create: %d", len(list))
	}

	// A session deleted between the check and the move is not found; the
	// project is fine.
	other, err := svc.CreateProject(ctx, u, "other")
	if err != nil {
		t.Fatal(err)
	}
	racy()
	gone := svc.Store.(*racyStore).session
	if _, err := svc.SetSessionProject(ctx, u, gone, other.ID); !errors.Is(err, store.ErrNotFound) || errors.As(err, &ve) {
		t.Fatalf("move a session gone meanwhile = %v", err)
	}
}

func TestNestedProjects(t *testing.T) {
	svc, _, u := newService(t)
	ctx := context.Background()
	var ve *ValidationError
	top, err := svc.CreateProject(ctx, u, "Client")
	if err != nil || top.ParentID != nil {
		t.Fatalf("top = %+v, %v", top, err)
	}
	mid, err := svc.CreateProjectIn(ctx, u, top.ID, "Backend")
	if err != nil || mid.ParentID == nil || *mid.ParentID != top.ID {
		t.Fatalf("mid = %+v, %v", mid, err)
	}
	low, err := svc.CreateProjectIn(ctx, u, mid.ID, "API")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateProjectIn(ctx, u, store.NewID(), "x"); !errors.As(err, &ve) {
		t.Fatalf("create in a missing project = %v", err)
	}
	if _, err := svc.MoveProject(ctx, u, top.ID, low.ID); !errors.As(err, &ve) {
		t.Fatalf("move into itself = %v", err)
	}
	if _, err := svc.MoveProject(ctx, u, store.NewID(), ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("move a missing project = %v", err)
	}

	events, stop := svc.Broker.Subscribe(u.ID)
	defer stop()
	if err := svc.DeleteProject(ctx, u, mid.ID); err != nil {
		t.Fatal(err)
	}
	if ev := <-events; ev.ID != low.ID || ev.Project == nil || ev.Project.ParentID == nil || *ev.Project.ParentID != top.ID {
		t.Fatalf("the project inside: %+v", ev)
	}
	if ev := <-events; ev.ID != mid.ID || ev.Project != nil || ev.ParentID != top.ID {
		t.Fatalf("the dissolved one: %+v", ev)
	}
	if p, err := svc.MoveProject(ctx, u, low.ID, ""); err != nil || p.ParentID != nil {
		t.Fatalf("move to the top = %+v, %v", p, err)
	}
}
