package store

import (
	"context"
	"slices"
	"testing"
)

func TestProjectStores(t *testing.T) {
	for name, st := range stores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			u := &User{Username: "project-owner-" + name, PasswordHash: "h"}
			other := &User{Username: "project-other-" + name, PasswordHash: "h"}
			for _, x := range []*User{u, other} {
				if err := st.Users().Create(ctx, x); err != nil {
					t.Fatal(err)
				}
			}

			web := &Project{OwnerID: u.ID, Name: "Website"}
			if err := st.Projects().Create(ctx, web); err != nil || web.ID == "" || web.CreatedAt.IsZero() {
				t.Fatalf("create = %+v, %v", web, err)
			}
			home := &Project{OwnerID: u.ID, Name: "home"}
			if err := st.Projects().Create(ctx, home); err != nil {
				t.Fatal(err)
			}
			// Names are unique per owner, whatever the case; another owner
			// may use one.
			if err := st.Projects().Create(ctx, &Project{OwnerID: u.ID, Name: "WEBSITE"}); err != ErrConflict {
				t.Fatalf("a second Website: %v", err)
			}
			theirs := &Project{OwnerID: other.ID, Name: "Website"}
			if err := st.Projects().Create(ctx, theirs); err != nil {
				t.Fatal(err)
			}
			list, err := st.Projects().List(ctx, u.ID)
			if err != nil || len(list) != 2 || list[0].ID != home.ID || list[1].ID != web.ID {
				t.Fatalf("list (by name) = %+v, %v", list, err)
			}
			if _, err := st.Projects().Get(ctx, other.ID, web.ID); err != ErrNotFound {
				t.Fatalf("someone else's project: %v", err)
			}
			if p, err := st.Projects().Rename(ctx, u.ID, home.ID, "Home"); err != nil || p.Name != "Home" || p.ID != home.ID {
				t.Fatalf("rename = %+v, %v", p, err)
			}
			if _, err := st.Projects().Rename(ctx, u.ID, home.ID, "website"); err != ErrConflict {
				t.Fatalf("rename onto a taken name: %v", err)
			}
			if _, err := st.Projects().Rename(ctx, other.ID, home.ID, "mine now"); err != ErrNotFound {
				t.Fatalf("rename someone else's: %v", err)
			}

			// Sessions and chats: created in a project, moved, never into
			// another owner's project, and not by Update.
			s := &Session{OwnerID: u.ID, Name: "a", Agent: "claude", PVCSize: "1Gi", State: StateRunning, ProjectID: web.ID}
			if err := st.Sessions().Create(ctx, s); err != nil {
				t.Fatal(err)
			}
			if got, _ := st.Sessions().Get(ctx, s.ID); got.ProjectID != web.ID {
				t.Fatalf("project after create = %q", got.ProjectID)
			}
			if err := st.Sessions().Create(ctx, &Session{OwnerID: u.ID, Name: "b", Agent: "claude", PVCSize: "1Gi", State: StateRunning, ProjectID: theirs.ID}); err != ErrNotFound {
				t.Fatalf("create in someone else's project: %v", err)
			}
			moved, err := st.Sessions().SetProject(ctx, s.ID, home.ID)
			if err != nil || moved.ProjectID != home.ID || moved.Name != "a" {
				t.Fatalf("move = %+v, %v", moved, err)
			}
			if _, err := st.Sessions().SetProject(ctx, s.ID, theirs.ID); err != ErrNotFound {
				t.Fatalf("move into someone else's project: %v", err)
			}
			if _, err := st.Sessions().SetProject(ctx, NewID(), home.ID); err != ErrNotFound {
				t.Fatalf("move a missing session: %v", err)
			}
			if off, err := st.Sessions().SetNotifications(ctx, s.ID, false); err != nil || !off.NoNotifications || off.ProjectID != home.ID || off.Name != "a" {
				t.Fatalf("notifications off = %+v, %v", off, err)
			}
			if on, err := st.Sessions().SetNotifications(ctx, s.ID, true); err != nil || on.NoNotifications {
				t.Fatalf("notifications on = %+v, %v", on, err)
			}
			if _, err := st.Sessions().SetNotifications(ctx, NewID(), true); err != ErrNotFound {
				t.Fatalf("notifications of a missing session: %v", err)
			}
			if un, err := st.Sessions().SetUnread(ctx, s.ID, true); err != nil || !un.Unread || un.Name != "a" || !un.UpdatedAt.Equal(moved.UpdatedAt) {
				t.Fatalf("unread = %+v, %v", un, err)
			}
			if _, err := st.Sessions().SetUnread(ctx, NewID(), true); err != ErrNotFound {
				t.Fatalf("unread of a missing session: %v", err)
			}
			// moved was read before: saving it does not mark the session read.
			if ed, err := st.Sessions().Update(ctx, moved); err != nil || !ed.Unread {
				t.Fatalf("Update changed unread: %+v, %v", ed, err)
			}
			if list, err := st.Sessions().List(ctx, u.ID); err != nil || len(list) == 0 || !slices.ContainsFunc(list, func(x *Session) bool { return x.ID == s.ID && x.Unread }) {
				t.Fatalf("unread in the list: %v", err)
			}
			if rd, err := st.Sessions().SetUnread(ctx, s.ID, false); err != nil || rd.Unread {
				t.Fatalf("read = %+v, %v", rd, err)
			}
			edited := *moved
			edited.ProjectID = web.ID // ignored
			if ed, err := st.Sessions().Update(ctx, &edited); err != nil || ed.ProjectID != home.ID {
				t.Fatalf("Update changed the project: %+v, %v", ed, err)
			}

			c := &Chat{OwnerID: u.ID, Name: "standup", ProjectID: home.ID}
			if err := st.Chats().Create(ctx, c); err != nil {
				t.Fatal(err)
			}
			if err := st.Chats().Create(ctx, &Chat{OwnerID: u.ID, Name: "x", ProjectID: theirs.ID}); err != ErrNotFound {
				t.Fatalf("chat in someone else's project: %v", err)
			}
			if err := st.Chats().SetProject(ctx, c.ID, web.ID); err != nil {
				t.Fatal(err)
			}
			if err := st.Chats().SetProject(ctx, c.ID, theirs.ID); err != ErrNotFound {
				t.Fatalf("chat into someone else's project: %v", err)
			}
			c.Name = "renamed"
			c.ProjectID = home.ID // ignored
			if err := st.Chats().Update(ctx, c); err != nil || c.ProjectID != web.ID || c.Name != "renamed" {
				t.Fatalf("chat Update = %+v, %v", c, err)
			}
			if err := st.Chats().SetProject(ctx, c.ID, ""); err != nil {
				t.Fatal(err)
			}
			if got, _ := st.Chats().Get(ctx, c.ID); got.ProjectID != "" {
				t.Fatalf("chat out of its project: %q", got.ProjectID)
			}
			if err := st.Chats().SetProject(ctx, c.ID, web.ID); err != nil {
				t.Fatal(err)
			}

			// Dissolving a project keeps its agents and chats, without it.
			if err := st.Projects().Delete(ctx, other.ID, home.ID); err != ErrNotFound {
				t.Fatalf("delete someone else's: %v", err)
			}
			if err := st.Projects().Delete(ctx, u.ID, home.ID); err != nil {
				t.Fatal(err)
			}
			if err := st.Projects().Delete(ctx, u.ID, home.ID); err != ErrNotFound {
				t.Fatalf("delete twice: %v", err)
			}
			if got, err := st.Sessions().Get(ctx, s.ID); err != nil || got.ProjectID != "" || got.OwnerID != u.ID {
				t.Fatalf("session after its project went = %+v, %v", got, err)
			}
			if err := st.Projects().Delete(ctx, u.ID, web.ID); err != nil {
				t.Fatal(err)
			}
			if got, err := st.Chats().Get(ctx, c.ID); err != nil || got.ProjectID != "" || got.OwnerID != u.ID {
				t.Fatalf("chat after its project went = %+v, %v", got, err)
			}
			if list, _ := st.Projects().List(ctx, u.ID); len(list) != 0 {
				t.Fatalf("projects left = %+v", list)
			}
			if list, _ := st.Projects().List(ctx, other.ID); len(list) != 1 {
				t.Fatalf("the other owner's projects = %+v", list)
			}
		})
	}
}

func TestNestedProjectStores(t *testing.T) {
	for name, st := range stores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			u := &User{Username: "nest-owner-" + name, PasswordHash: "h"}
			other := &User{Username: "nest-other-" + name, PasswordHash: "h"}
			for _, x := range []*User{u, other} {
				if err := st.Users().Create(ctx, x); err != nil {
					t.Fatal(err)
				}
			}
			ps := st.Projects()
			add := func(name, parent string) string {
				t.Helper()
				p := &Project{OwnerID: u.ID, Name: name, ParentID: parent}
				if err := ps.Create(ctx, p); err != nil {
					t.Fatalf("create %s: %v", name, err)
				}
				return p.ID
			}
			parent := func(id, want string) {
				t.Helper()
				if p, err := ps.Get(ctx, u.ID, id); err != nil || p.ParentID != want {
					t.Fatalf("parent of %s = %+v, %v; want %q", id, p, err, want)
				}
			}
			a, b := add("A", ""), add("B", "")
			// The same name in two places, not twice in one.
			aBack, bBack := add("Backend", a), add("backend", b)
			parent(aBack, a)
			if err := ps.Create(ctx, &Project{OwnerID: u.ID, Name: "BACKEND", ParentID: a}); err != ErrConflict {
				t.Fatalf("a second Backend in A: %v", err)
			}
			if _, err := ps.Move(ctx, u.ID, bBack, a); err != ErrConflict {
				t.Fatalf("move next to the same name: %v", err)
			}
			// Only the owner's projects, and never into itself.
			if err := ps.Create(ctx, &Project{OwnerID: other.ID, Name: "x", ParentID: a}); err != ErrNotFound {
				t.Fatalf("create in someone else's: %v", err)
			}
			if _, err := ps.Move(ctx, other.ID, aBack, ""); err != ErrNotFound {
				t.Fatalf("move someone else's: %v", err)
			}
			for _, to := range []string{a, aBack} {
				if _, err := ps.Move(ctx, u.ID, a, to); err != ErrProjectCycle {
					t.Fatalf("move A into %s: %v", to, err)
				}
			}
			// Depth: A > Backend > l3 > l4 > l5 is the most.
			l3 := add("l3", aBack)
			l4 := add("l4", l3)
			l5 := add("l5", l4)
			if err := ps.Create(ctx, &Project{OwnerID: u.ID, Name: "l6", ParentID: l5}); err != ErrProjectDepth {
				t.Fatalf("a sixth level: %v", err)
			}
			if _, err := ps.Move(ctx, u.ID, a, b); err != ErrProjectDepth {
				t.Fatalf("move a full tree a level down: %v", err)
			}
			if p, err := ps.Move(ctx, u.ID, l3, ""); err != nil || p.ParentID != "" {
				t.Fatalf("move to the top = %+v, %v", p, err)
			}
			parent(l4, l3)

			// Dissolving moves all that is in it up a level.
			s := &Session{OwnerID: u.ID, Name: "s", Agent: "claude", PVCSize: "1Gi", State: StateRunning, ProjectID: l4}
			if err := st.Sessions().Create(ctx, s); err != nil {
				t.Fatal(err)
			}
			c := &Chat{OwnerID: u.ID, Name: "c", ProjectID: l4}
			if err := st.Chats().Create(ctx, c); err != nil {
				t.Fatal(err)
			}
			if err := ps.Delete(ctx, u.ID, l4); err != nil {
				t.Fatal(err)
			}
			parent(l5, l3)
			gs, _ := st.Sessions().Get(ctx, s.ID)
			gc, _ := st.Chats().Get(ctx, c.ID)
			if gs.ProjectID != l3 || gc.ProjectID != l3 {
				t.Fatalf("moved up to %q and %q, want %q", gs.ProjectID, gc.ProjectID, l3)
			}
			// Not onto a taken name, and then nothing has changed.
			add("Backend", "")
			if err := ps.Delete(ctx, u.ID, a); err != ErrConflict {
				t.Fatalf("dissolve onto a taken name: %v", err)
			}
			parent(aBack, a)
		})
	}
}
