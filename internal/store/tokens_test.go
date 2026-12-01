package store

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestTokenStores(t *testing.T) {
	for name, st := range stores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			u := &User{Username: "token-owner-" + name, PasswordHash: "h"}
			other := &User{Username: "token-other-" + name, PasswordHash: "h"}
			for _, x := range []*User{u, other} {
				if err := st.Users().Create(ctx, x); err != nil {
					t.Fatal(err)
				}
			}
			var sids []string
			for _, n := range []string{"a", "b"} {
				s := &Session{OwnerID: u.ID, Name: n, Agent: "claude", PVCSize: "1Gi", State: StateRunning}
				if err := st.Sessions().Create(ctx, s); err != nil {
					t.Fatal(err)
				}
				sids = append(sids, s.ID)
			}
			slices.Sort(sids)

			all := &APIToken{UserID: u.ID, Name: "everything", Hash: "hash-all-" + name}
			if err := st.Tokens().Create(ctx, all); err != nil || all.ID == "" || all.CreatedAt.IsZero() {
				t.Fatalf("create = %+v, %v", all, err)
			}
			if err := st.Tokens().Create(ctx, &APIToken{UserID: other.ID, Name: "same secret", Hash: all.Hash}); err != ErrConflict {
				t.Fatalf("a second token with the same hash: %v", err)
			}
			exp := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
			scoped := &APIToken{UserID: u.ID, Name: "dashboard", Hash: "hash-scoped-" + name, Restricted: true, Sessions: []string{sids[1], sids[0]}, ExpiresAt: &exp}
			if err := st.Tokens().Create(ctx, scoped); err != nil {
				t.Fatal(err)
			}

			got, err := st.Tokens().GetByHash(ctx, scoped.Hash)
			if err != nil || got.ID != scoped.ID || got.UserID != u.ID || got.Name != "dashboard" || !got.Restricted || !slices.Equal(got.Sessions, sids) ||
				got.ExpiresAt == nil || !got.ExpiresAt.Equal(exp) || got.LastUsedAt != nil {
				t.Fatalf("GetByHash = %+v, %v", got, err)
			}
			if got, err := st.Tokens().GetByHash(ctx, all.Hash); err != nil || got.Restricted || len(got.Sessions) != 0 || got.ExpiresAt != nil {
				t.Fatalf("unrestricted = %+v, %v", got, err)
			}
			if _, err := st.Tokens().GetByHash(ctx, "hash-nobody"); err != ErrNotFound {
				t.Fatalf("unknown hash err = %v", err)
			}

			list, err := st.Tokens().List(ctx, u.ID)
			if err != nil || len(list) != 2 || list[0].ID != all.ID || list[1].ID != scoped.ID {
				t.Fatalf("list = %+v, %v", list, err)
			}
			if list, _ := st.Tokens().List(ctx, other.ID); len(list) != 0 {
				t.Fatalf("another user's list = %+v", list)
			}

			used := time.Now().UTC().Truncate(time.Second)
			if err := st.Tokens().Touch(ctx, scoped.ID, used); err != nil {
				t.Fatal(err)
			}
			if got, _ := st.Tokens().GetByHash(ctx, scoped.Hash); got.LastUsedAt == nil || !got.LastUsedAt.Equal(used) {
				t.Fatalf("last used = %+v", got.LastUsedAt)
			}

			// A deleted session leaves the token, which stays restricted: with
			// none left it reaches nothing, not everything.
			for i, sid := range sids {
				if err := st.Sessions().Delete(ctx, sid); err != nil {
					t.Fatal(err)
				}
				got, err := st.Tokens().GetByHash(ctx, scoped.Hash)
				if err != nil || !got.Restricted || !slices.Equal(got.Sessions, sids[i+1:]) {
					t.Fatalf("after deleting session %d: %+v, %v", i, got, err)
				}
			}

			// Only the owner revokes a token.
			if err := st.Tokens().Delete(ctx, other.ID, scoped.ID); err != ErrNotFound {
				t.Fatalf("another user's delete err = %v", err)
			}
			if err := st.Tokens().Delete(ctx, u.ID, scoped.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Tokens().GetByHash(ctx, scoped.Hash); err != ErrNotFound {
				t.Fatalf("revoked token err = %v", err)
			}
			if err := st.Tokens().Delete(ctx, u.ID, scoped.ID); err != ErrNotFound {
				t.Fatalf("second delete err = %v", err)
			}
		})
	}
}
