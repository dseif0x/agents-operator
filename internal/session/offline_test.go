package session

import (
	"context"
	"strings"
	"testing"

	"github.com/dseif0x/agents-operator/internal/runner"
	"github.com/dseif0x/agents-operator/internal/store"
)

func TestOfflineSessions(t *testing.T) {
	svc, _, u := newService(t)
	ctx := context.Background()
	yes, no := true, false

	// Only where the hub offers it.
	if _, err := svc.Create(ctx, u, CreateRequest{Name: "a", Agent: "opencode", Offline: &yes}); err == nil || !strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("offline on a hub without it = %v", err)
	}
	svc.Defaults.Offline = true
	svc.Defaults.K8sSandbox = true

	// Never with Kubernetes access.
	if _, err := svc.Create(ctx, u, CreateRequest{Name: "a", Agent: "opencode", Offline: &yes, K8sAccess: store.K8sAccessSandbox}); err == nil || !strings.Contains(err.Error(), "Kubernetes") {
		t.Fatalf("offline with a sandbox = %v", err)
	}

	local := &store.Account{UserID: u.ID, Kind: store.AcctOpenAICompatible, Name: "Local", BaseURL: "http://gateway/v1"}
	if err := svc.Store.Accounts().Create(ctx, local); err != nil {
		t.Fatal(err)
	}
	git := &store.Account{UserID: u.ID, Kind: store.AcctGitHTTPS, Name: "github.com", Host: "github.com"}
	if err := svc.Store.Accounts().Create(ctx, git); err != nil {
		t.Fatal(err)
	}

	// An online OpenCode session gets every account and names none.
	if _, err := svc.Create(ctx, u, CreateRequest{Name: "b", Agent: "opencode", AIAccount: &local.ID}); err == nil {
		t.Fatal("an online OpenCode session named an account")
	}
	// An offline one may, but only a provider account.
	if _, err := svc.Create(ctx, u, CreateRequest{Name: "b", Agent: "opencode", Offline: &yes, AIAccount: &git.ID}); err == nil {
		t.Fatal("a git account accepted as the AI account")
	}
	sess, err := svc.Create(ctx, u, CreateRequest{Name: "b", Agent: "opencode", Offline: &yes, AIAccount: &local.ID})
	if err != nil || !sess.Offline || sess.AIAccount != local.ID {
		t.Fatalf("offline session = %+v, %v", sess, err)
	}
	if v := svc.View(sess); !v.Offline {
		t.Fatal("the view does not say offline")
	}

	// An edit that does not mention it keeps it; Kubernetes access is refused.
	edit := CreateRequest{Name: "b", Agent: "opencode"}
	got, err := svc.Update(ctx, u, sess.ID, edit)
	if err != nil || !got.Offline || got.AIAccount != local.ID {
		t.Fatalf("edit = %+v, %v", got, err)
	}
	edit.K8sAccess = store.K8sAccessSandbox
	if _, err := svc.Update(ctx, u, sess.ID, edit); err == nil {
		t.Fatal("an offline session got Kubernetes access by an edit")
	}
	// Going online with the account still named is refused; without it, fine.
	edit.K8sAccess = ""
	edit.Offline = &no
	if _, err := svc.Update(ctx, u, sess.ID, edit); err == nil {
		t.Fatal("an online OpenCode session kept its named account")
	}
	none := ""
	edit.AIAccount = &none
	if got, err = svc.Update(ctx, u, sess.ID, edit); err != nil || got.Offline || got.AIAccount != "" {
		t.Fatalf("back online = %+v, %v", got, err)
	}

	// A copy of an offline session is offline.
	edit.Offline, edit.AIAccount = &yes, &local.ID
	if got, err = svc.Update(ctx, u, sess.ID, edit); err != nil {
		t.Fatal(err)
	}
	req, err := svc.requestFrom(ctx, u.ID, got)
	if err != nil || req.Offline == nil || !*req.Offline || *req.AIAccount != local.ID {
		t.Fatalf("copy = %+v, %v", req, err)
	}

	// It cannot post in chats: the other agents there are online.
	up := &Uplinks{Svc: svc}
	_, err = up.do(ctx, got.ID, runner.UplinkFrame{Op: runner.OpChatSend, Args: []byte(`{"chat":"x","text":"hi"}`)})
	if err == nil || !strings.Contains(err.Error(), "offline") {
		t.Fatalf("chat_send from an offline session = %v", err)
	}
	if _, err = up.do(ctx, got.ID, runner.UplinkFrame{Op: runner.OpChatsList}); err != nil {
		t.Fatalf("chats_list from an offline session = %v", err)
	}
}
