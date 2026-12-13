package session

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"k8s.io/utils/ptr"

	"github.com/dseif0x/agents-operator/internal/config"
	"github.com/dseif0x/agents-operator/internal/store"
)

// A duplicate is a new session with the source's settings: its own handle,
// volume and conversation, everything else as the source has it.
func TestDuplicate(t *testing.T) {
	svc, orch, u := newService(t)
	ctx := context.Background()
	sub, err := svc.Creds.CreateAccount(ctx, u.ID, AccountInput{Kind: store.AcctClaudeOAuthToken, Name: "Sub", Value: "sk-ant-oat01-test"})
	if err != nil {
		t.Fatal(err)
	}
	ha, err := svc.Creds.CreateAccount(ctx, u.ID, AccountInput{Kind: store.AcctMCPServer, Name: "HA", BaseURL: "http://ha/mcp", Value: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	sk, err := svc.CreateSkill(ctx, u, SkillInput{Name: "report", Description: "d", Instructions: "i"})
	if err != nil {
		t.Fatal(err)
	}
	src, err := svc.Create(ctx, u, CreateRequest{
		Name: "reviewer", Agent: "claude", PVCSize: "5Gi", ImageTag: "1.2.3",
		Repos:        []store.Repo{{URL: "https://x/app.git", Branch: "dev"}, {URL: "https://x/lib.git"}},
		Resources:    config.Resources{Limits: config.ResourceList{CPU: "2", Memory: "4Gi", Extended: map[string]string{"nvidia.com/gpu": "1"}}},
		NodeSelector: map[string]string{"gpu": "yes"}, Tolerations: []config.Toleration{{Key: "gpu", Operator: "Exists"}},
		Env: map[string]string{"API_KEY": "secret"}, Autonomous: ptr.To(false), GitCredentials: ptr.To(false),
		Notifications: ptr.To(false), Persona: "Reviews pull requests.",
		AIAccount: &sub.ID, MCPServers: &[]string{ha.ID}, Skills: &[]string{sk.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"first", "second"} {
		if _, err := svc.AddMemory(ctx, u, src.ID, text); err != nil {
			t.Fatal(err)
		}
	}

	notified := len(orch.notified)
	dup, err := svc.Duplicate(ctx, u, src.ID, DuplicateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if dup.ID == src.ID || dup.Handle == src.Handle || dup.State != store.StateCreating || len(orch.notified) != notified+1 {
		t.Fatalf("duplicate is not a new session: %+v", dup)
	}
	if dup.Name != "reviewer 2" {
		t.Fatalf("name = %q", dup.Name)
	}
	// The copy joins the source's family; the source itself is no copy.
	if dup.OriginID != src.ID || src.OriginID != "" {
		t.Fatalf("origin = %q (source %q), want %q", dup.OriginID, src.OriginID, src.ID)
	}
	if v := svc.View(dup); v.OriginID == nil || *v.OriginID != src.ID {
		t.Fatalf("view origin = %v", v.OriginID)
	}
	if v := svc.View(src); v.OriginID != nil {
		t.Fatalf("source view origin = %v", *v.OriginID)
	}
	if dup.Agent != "claude" || dup.PVCSize != "5Gi" || dup.StorageClass != "nfs-fast" || dup.ImageTag != "1.2.3" ||
		len(dup.Repos) != 2 || dup.Repos[0].Branch != "dev" || dup.Repos[1].Path != "lib" || dup.WorkDir != "" ||
		dup.Resources.Limits.Memory != "4Gi" || dup.Resources.Limits.Extended["nvidia.com/gpu"] != "1" ||
		dup.NodeSelector["gpu"] != "yes" || len(dup.Tolerations) != 1 || dup.Env["API_KEY"] != "secret" ||
		dup.Autonomous || !dup.NoGitCredentials || !dup.NoNotifications || dup.Persona != src.Persona ||
		dup.Interface != store.InterfaceConversation || dup.AIAccount != sub.ID ||
		!slices.Equal(dup.MCPServers, []string{ha.ID}) || !slices.Equal(dup.Skills, []string{sk.ID}) {
		t.Fatalf("settings not copied:\n src %+v\n dup %+v", src, dup)
	}
	// Memories only when asked for.
	if ms, _ := svc.Store.Memories().List(ctx, dup.ID); len(ms) != 0 {
		t.Fatalf("memories copied unasked: %+v", ms)
	}
	withMem, err := svc.Duplicate(ctx, u, src.ID, DuplicateRequest{Name: " with memories ", Memories: true})
	if err != nil {
		t.Fatal(err)
	}
	ms, _ := svc.Store.Memories().List(ctx, withMem.ID)
	if withMem.Name != "with memories" || len(ms) != 2 || ms[0].Text != "first" || ms[1].Text != "second" {
		t.Fatalf("with memories = %q, %+v", withMem.Name, ms)
	}
	if ms, _ := svc.Store.Memories().List(ctx, src.ID); len(ms) != 2 {
		t.Fatalf("source memories = %+v", ms)
	}
	// The next number is counted on from a numbered name, and a copy of a
	// copy stays in the first one's family.
	if d, err := svc.Duplicate(ctx, u, dup.ID, DuplicateRequest{}); err != nil || d.Name != "reviewer 3" || d.OriginID != src.ID {
		t.Fatalf("duplicate of the duplicate = %+v, %v", d, err)
	}
	// An edit never moves a session to another family.
	edited, err := svc.Update(ctx, u, dup.ID, CreateRequest{Name: "renamed copy"})
	if err != nil || edited.OriginID != src.ID {
		t.Fatalf("origin after an edit = %+v, %v", edited, err)
	}

	// References the owner deleted since are dropped, as a start ignores them.
	if err := svc.Creds.DeleteAccount(ctx, u.ID, sub.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.Creds.DeleteAccount(ctx, u.ID, ha.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteSkill(ctx, u, sk.ID); err != nil {
		t.Fatal(err)
	}
	stale, err := svc.Duplicate(ctx, u, src.ID, DuplicateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if stale.AIAccount != "" || len(stale.MCPServers) != 0 || len(stale.Skills) != 0 {
		t.Fatalf("stale references kept: %+v", stale)
	}

	// The name is validated as on create.
	var ve *ValidationError
	if _, err := svc.Duplicate(ctx, u, src.ID, DuplicateRequest{Name: "bad/name"}); !errors.As(err, &ve) {
		t.Fatalf("bad name = %v", err)
	}
	// Someone else's session does not exist for the caller.
	other := &store.User{Username: "bob", PasswordHash: "x"}
	_ = svc.Store.Users().Create(ctx, other)
	if _, err := svc.Duplicate(ctx, other, src.ID, DuplicateRequest{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("other user's duplicate = %v", err)
	}
	// Nor does a session on its way out.
	if _, err := svc.Store.Sessions().SetState(ctx, src.ID, store.StateDeleting, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Duplicate(ctx, u, src.ID, DuplicateRequest{}); err != ErrInvalidTransition {
		t.Fatalf("duplicate while deleting = %v", err)
	}
	// Once the first one is gone, its id still holds the family together.
	if err := svc.Store.Sessions().Delete(ctx, src.ID); err != nil {
		t.Fatal(err)
	}
	if d, err := svc.Duplicate(ctx, u, dup.ID, DuplicateRequest{}); err != nil || d.OriginID != src.ID {
		t.Fatalf("duplicate after the original was deleted = %+v, %v", d, err)
	}
}

// A session created with one repository starts in it; so does its copy.
func TestDuplicateWorkDir(t *testing.T) {
	svc, _, u := newService(t)
	ctx := context.Background()
	src, err := svc.Create(ctx, u, CreateRequest{Name: "one", Agent: "codex", RepoURL: "https://x/app.git"})
	if err != nil {
		t.Fatal(err)
	}
	dup, err := svc.Duplicate(ctx, u, src.ID, DuplicateRequest{})
	if err != nil || dup.WorkDir != "app" || dup.Agent != "codex" {
		t.Fatalf("duplicate = %+v, %v", dup, err)
	}
}

func TestCopyName(t *testing.T) {
	svc, _, u := newService(t)
	ctx := context.Background()
	for _, n := range []string{"bot", "bot 2", "bot 4", "x 9"} {
		if _, err := svc.Create(ctx, u, CreateRequest{Name: n, Agent: "shell"}); err != nil {
			t.Fatal(err)
		}
	}
	long := strings.Repeat("ä", 63)
	for name, want := range map[string]string{
		"bot":    "bot 3", // 2 is taken
		"bot 2":  "bot 3",
		"bot 4":  "bot 5",
		"x 9":    "x 10",
		"solo":   "solo 2",
		"2":      "2 2", // a name that is only a number is not split
		long:     strings.Repeat("ä", 61) + " 2",
		"a b 2c": "a b 2c 2",
	} {
		got, err := svc.copyName(ctx, u.ID, name)
		if err != nil || got != want {
			t.Errorf("copyName(%q) = %q, %v; want %q", name, got, err, want)
		}
		if !nameRE.MatchString(got) {
			t.Errorf("copyName(%q) = %q, which is not a valid name", name, got)
		}
	}
}

// Ungroup dissolves the cosmetic duplicate family: it clears OriginID on the
// source and all its copies, so each session stands on its own. It can be
// triggered from any member of the family and is a no-op on a lone session.
func TestUngroupSession(t *testing.T) {
	svc, _, u := newService(t)
	ctx := context.Background()
	src, err := svc.Create(ctx, u, CreateRequest{Name: "reviewer", Agent: "claude", PVCSize: "5Gi"})
	if err != nil {
		t.Fatal(err)
	}
	dup1, err := svc.Duplicate(ctx, u, src.ID, DuplicateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	dup2, err := svc.Duplicate(ctx, u, src.ID, DuplicateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if dup1.OriginID != src.ID || dup2.OriginID != src.ID {
		t.Fatalf("copies not grouped: %q %q (want %q)", dup1.OriginID, dup2.OriginID, src.ID)
	}

	// Ungroup from a copy, not the source: the whole family is dissolved.
	if _, err := svc.UngroupSession(ctx, u, dup1.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{src.ID, dup1.ID, dup2.ID} {
		got, err := svc.Get(ctx, u.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.OriginID != "" {
			t.Fatalf("session %s still grouped: origin %q", id, got.OriginID)
		}
	}

	// Ungrouping an already-standalone session changes nothing and does not error.
	again, err := svc.UngroupSession(ctx, u, src.ID)
	if err != nil || again.OriginID != "" {
		t.Fatalf("no-op ungroup: origin %q, err %v", again.OriginID, err)
	}
}
