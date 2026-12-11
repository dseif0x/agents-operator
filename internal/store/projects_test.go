package store

import (
	"context"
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
