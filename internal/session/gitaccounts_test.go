package session

import (
	"context"
	"errors"
	"slices"
	"testing"

	"k8s.io/utils/ptr"

	"github.com/dseif0x/agents-operator/internal/store"
)

// A session gets every git account of its owner's unless it picks some.
func TestGitAccountPick(t *testing.T) {
	svc, _, u := newService(t)
	ctx := context.Background()
	account := func(in AccountInput) string {
		t.Helper()
		a, err := svc.Creds.CreateAccount(ctx, u.ID, in)
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	gh := account(AccountInput{Kind: store.AcctGitHTTPS, Host: "github.com", Value: "ghp_x"})
	work := account(AccountInput{Kind: store.AcctGitHTTPS, Host: "dev.azure.com", Value: "pat"})
	key := account(AccountInput{Kind: store.AcctGitSSH, Host: "github.com", Value: "-----BEGIN KEY-----\nx\n-----END KEY-----"})
	ai := account(AccountInput{Kind: store.AcctOpenAIAPIKey, Name: "OpenAI", Value: "sk"})

	// The default, and what a client that does not know the field gets.
	all, err := svc.Create(ctx, u, CreateRequest{Name: "all", Agent: "claude"})
	if err != nil || all.PickGitAccounts || len(all.GitAccounts) != 0 {
		t.Fatalf("default = %+v, %v", all, err)
	}
	if v := svc.View(all); v.PickGitAccounts || v.GitAccounts == nil || len(v.GitAccounts) != 0 {
		t.Fatalf("default view = %v %v", v.PickGitAccounts, v.GitAccounts)
	}

	var ve *ValidationError
	refused := func(name string, req CreateRequest) {
		t.Helper()
		req.Name, req.Agent = "refused", "claude"
		if _, err := svc.Create(ctx, u, req); !errors.As(err, &ve) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
	// A list without the pick would look like a limit and be none.
	refused("a list without the pick", CreateRequest{GitAccounts: &[]string{gh}})
	refused("a list with the pick off", CreateRequest{PickGitAccounts: ptr.To(false), GitAccounts: &[]string{gh}})
	refused("an account that is no git account", CreateRequest{PickGitAccounts: ptr.To(true), GitAccounts: &[]string{ai}})
	refused("an unknown account", CreateRequest{PickGitAccounts: ptr.To(true), GitAccounts: &[]string{"nope"}})
	other := &store.User{Username: "bob", PasswordHash: "x"}
	if err := svc.Store.Users().Create(ctx, other); err != nil {
		t.Fatal(err)
	}
	theirs, err := svc.Creds.CreateAccount(ctx, other.ID, AccountInput{Kind: store.AcctGitHTTPS, Host: "github.com", Value: "ghp_y"})
	if err != nil {
		t.Fatal(err)
	}
	refused("someone else's account", CreateRequest{PickGitAccounts: ptr.To(true), GitAccounts: &[]string{theirs.ID}})

	// A pick: HTTPS tokens and SSH keys alike, each once.
	sess, err := svc.Create(ctx, u, CreateRequest{Name: "private", Agent: "claude", PickGitAccounts: ptr.To(true), GitAccounts: &[]string{gh, key, gh}})
	if err != nil || !sess.PickGitAccounts || !slices.Equal(sess.GitAccounts, []string{gh, key}) {
		t.Fatalf("pick = %+v, %v", sess, err)
	}
	if v := svc.View(sess); !v.PickGitAccounts || !slices.Equal(v.GitAccounts, []string{gh, key}) {
		t.Fatalf("view = %v %v", v.PickGitAccounts, v.GitAccounts)
	}
	// Picking nothing is a choice too: no git account at all.
	none, err := svc.Create(ctx, u, CreateRequest{Name: "none", Agent: "claude", PickGitAccounts: ptr.To(true)})
	if err != nil || !none.PickGitAccounts || len(none.GitAccounts) != 0 {
		t.Fatalf("none = %+v, %v", none, err)
	}

	// An edit without the fields keeps the pick; the switch is untouched.
	if sess, err = svc.Update(ctx, u, sess.ID, CreateRequest{Name: "private", GitCredentials: ptr.To(false)}); err != nil || !sess.PickGitAccounts || !slices.Equal(sess.GitAccounts, []string{gh, key}) || !sess.NoGitCredentials {
		t.Fatalf("kept = %+v, %v", sess, err)
	}
	// A new list replaces the old one and is validated.
	if _, err := svc.Update(ctx, u, sess.ID, CreateRequest{Name: "private", GitAccounts: &[]string{ai}}); !errors.As(err, &ve) {
		t.Fatalf("an AI account on an edit = %v", err)
	}
	if sess, err = svc.Update(ctx, u, sess.ID, CreateRequest{Name: "private", GitAccounts: &[]string{work}}); err != nil || !sess.PickGitAccounts || !slices.Equal(sess.GitAccounts, []string{work}) {
		t.Fatalf("replaced = %+v, %v", sess, err)
	}
	// An account deleted since stays in a list the edit does not send (a
	// start skips it), so an edit by a client that does not know the field
	// still works. An edit that sends the list back, as the form does, drops
	// it; an id the session never had is still refused.
	if err := svc.Creds.DeleteAccount(ctx, u.ID, work); err != nil {
		t.Fatal(err)
	}
	if sess, err = svc.Update(ctx, u, sess.ID, CreateRequest{Name: "renamed"}); err != nil || !sess.PickGitAccounts || !slices.Equal(sess.GitAccounts, []string{work}) {
		t.Fatalf("stale list on an edit = %+v, %v", sess, err)
	}
	if _, err := svc.Update(ctx, u, sess.ID, CreateRequest{Name: "renamed", GitAccounts: &[]string{work, "nope"}}); !errors.As(err, &ve) {
		t.Fatalf("an unknown account next to a stale one = %v", err)
	}
	if sess, err = svc.Update(ctx, u, sess.ID, CreateRequest{Name: "renamed", GitAccounts: &[]string{work, key}}); err != nil || !sess.PickGitAccounts || !slices.Equal(sess.GitAccounts, []string{key}) {
		t.Fatalf("stale id sent back = %+v, %v", sess, err)
	}
	// Turning the pick off is back to every account, and empties the list,
	// so turning it on again starts from none rather than from an old list.
	if sess, err = svc.Update(ctx, u, sess.ID, CreateRequest{Name: "renamed", PickGitAccounts: ptr.To(false)}); err != nil || sess.PickGitAccounts || len(sess.GitAccounts) != 0 {
		t.Fatalf("off = %+v, %v", sess, err)
	}
	if _, err := svc.Update(ctx, u, sess.ID, CreateRequest{Name: "renamed", GitAccounts: &[]string{gh}}); !errors.As(err, &ve) {
		t.Fatalf("a list while the pick is off = %v", err)
	}
	if sess, err = svc.Update(ctx, u, sess.ID, CreateRequest{Name: "renamed", PickGitAccounts: ptr.To(true)}); err != nil || !sess.PickGitAccounts || len(sess.GitAccounts) != 0 {
		t.Fatalf("on again = %+v, %v", sess, err)
	}
}

// A duplicate keeps the source's pick. Accounts deleted since are dropped,
// and the copy still picks: it never falls back to every account.
func TestDuplicateGitAccountPick(t *testing.T) {
	svc, _, u := newService(t)
	ctx := context.Background()
	gh, err := svc.Creds.CreateAccount(ctx, u.ID, AccountInput{Kind: store.AcctGitHTTPS, Host: "github.com", Value: "ghp_x"})
	if err != nil {
		t.Fatal(err)
	}
	key, err := svc.Creds.CreateAccount(ctx, u.ID, AccountInput{Kind: store.AcctGitSSH, Host: "github.com", Value: "-----BEGIN KEY-----\nx\n-----END KEY-----"})
	if err != nil {
		t.Fatal(err)
	}
	src, err := svc.Create(ctx, u, CreateRequest{Name: "private", Agent: "claude", PickGitAccounts: ptr.To(true), GitAccounts: &[]string{gh.ID, key.ID}})
	if err != nil {
		t.Fatal(err)
	}
	dup, err := svc.Duplicate(ctx, u, src.ID, DuplicateRequest{})
	if err != nil || !dup.PickGitAccounts || !slices.Equal(dup.GitAccounts, []string{gh.ID, key.ID}) {
		t.Fatalf("duplicate = %+v, %v", dup, err)
	}
	if err := svc.Creds.DeleteAccount(ctx, u.ID, gh.ID); err != nil {
		t.Fatal(err)
	}
	if dup, err = svc.Duplicate(ctx, u, src.ID, DuplicateRequest{}); err != nil || !dup.PickGitAccounts || !slices.Equal(dup.GitAccounts, []string{key.ID}) {
		t.Fatalf("after one account went = %+v, %v", dup, err)
	}
	if err := svc.Creds.DeleteAccount(ctx, u.ID, key.ID); err != nil {
		t.Fatal(err)
	}
	if dup, err = svc.Duplicate(ctx, u, src.ID, DuplicateRequest{}); err != nil || !dup.PickGitAccounts || len(dup.GitAccounts) != 0 {
		t.Fatalf("after every account went = %+v, %v", dup, err)
	}
	// A source without a pick: the copy gets every account too.
	all, err := svc.Create(ctx, u, CreateRequest{Name: "all", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if dup, err = svc.Duplicate(ctx, u, all.ID, DuplicateRequest{}); err != nil || dup.PickGitAccounts || len(dup.GitAccounts) != 0 {
		t.Fatalf("duplicate without a pick = %+v, %v", dup, err)
	}
}
