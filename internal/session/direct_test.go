package session

import (
	"context"
	"strings"
	"testing"

	"github.com/dseif0x/agents-operator/internal/store"
)

func TestDirectMessages(t *testing.T) {
	svc, u, ss, _ := chatFixture(t)
	ctx := context.Background()
	impl, review, tst := ss[0], ss[1], ss[2]

	peers, err := svc.AgentPeers(ctx, impl)
	if err != nil || len(peers) != 2 || peers[0].Unavailable != "" || peers[0].Persona == "" {
		t.Fatalf("peers = %+v, %v", peers, err)
	}

	// The first message makes the chat of the two and reaches only the other.
	res, err := svc.AgentDirect(ctx, impl, "@"+review.Handle, "Can you review fix/login?", nil, "")
	if err != nil || res.Queued || res.To.Handle != review.Handle {
		t.Fatalf("send = %+v, %v", res, err)
	}
	ds := queuedFor(t, svc, review)
	if len(ds) != 1 || !ds[0].Direct || ds[0].Address != AddressDirect || ds[0].Text != "Can you review fix/login?" {
		t.Fatalf("review got %+v", ds)
	}
	if ds := queuedFor(t, svc, tst); len(ds) != 0 {
		t.Fatalf("a third session got %+v", ds)
	}
	c, err := svc.Store.Chats().Direct(ctx, u.ID, store.DirectKey(review.ID, impl.ID))
	if err != nil || !strings.Contains(c.Name, "↔") {
		t.Fatalf("direct chat = %+v, %v", c, err)
	}
	chats, _ := svc.ListChats(ctx, u)
	found := false
	for _, v := range chats {
		if v.ID == c.ID && v.Direct && len(v.Members) == 2 {
			found = true
		}
	}
	if !found {
		t.Fatalf("the owner does not see the direct chat: %+v", chats)
	}

	// The answer goes back in the same chat, by name as well as by handle.
	if _, err := svc.AgentDirect(ctx, review, impl.Name, "LGTM", nil, ""); err != nil {
		t.Fatal(err)
	}
	if c2, _ := svc.Store.Chats().Direct(ctx, u.ID, store.DirectKey(impl.ID, review.ID)); c2.ID != c.ID {
		t.Fatal("a second direct chat was made")
	}
	if ds := queuedFor(t, svc, impl); len(ds) != 1 || ds[0].Text != "LGTM" {
		t.Fatalf("impl got %+v", ds)
	}

	// A stopped session: queued, and it stays stopped.
	if _, err := svc.Store.Sessions().SetState(ctx, tst.ID, store.StateStopped, ""); err != nil {
		t.Fatal(err)
	}
	res, err = svc.AgentDirect(ctx, impl, tst.Handle, "Run the suite when you are up.", nil, "")
	if err != nil || !res.Queued {
		t.Fatalf("to a stopped session = %+v, %v", res, err)
	}
	if got, _ := svc.Store.Sessions().Get(ctx, tst.ID); got.State != store.StateStopped {
		t.Fatalf("the message changed the state to %s", got.State)
	}
	tst, _ = svc.Store.Sessions().Get(ctx, tst.ID)
	if ds := queuedFor(t, svc, tst); len(ds) != 1 {
		t.Fatalf("queue of the stopped session = %+v", ds)
	}

	// Refusals.
	for to, want := range map[string]string{"@" + impl.Handle: "that is you", "nobody": "no session called", "": "@handle"} {
		if _, err := svc.AgentDirect(ctx, impl, to, "x", nil, ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("to %q: %v", to, err)
		}
	}
	off := *review
	off.NoDirect = true
	if _, err := svc.Store.Sessions().Update(ctx, &off); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AgentDirect(ctx, impl, review.Handle, "x", nil, ""); err == nil || !strings.Contains(err.Error(), "direct messages are off") {
		t.Fatalf("to a session with direct messages off: %v", err)
	}
	if _, err := svc.AgentDirect(ctx, &off, impl.Handle, "x", nil, ""); err == nil || !strings.Contains(err.Error(), "turned direct messages off") {
		t.Fatalf("from a session with direct messages off: %v", err)
	}
	if _, err := svc.AgentPeers(ctx, &off); err == nil {
		t.Fatal("agents_list with direct messages off")
	}
	offline := *impl
	offline.Offline = true
	if _, err := svc.AgentDirect(ctx, &offline, tst.Handle, "x", nil, ""); err == nil || !strings.Contains(err.Error(), "offline") {
		t.Fatalf("from an offline session: %v", err)
	}
}

func TestDirectRunLimit(t *testing.T) {
	svc, u, ss, _ := chatFixture(t)
	ctx := context.Background()
	a, b := ss[0], ss[1]
	for i := 0; i < DirectRunLimit; i++ {
		from, to := a, b
		if i%2 == 1 {
			from, to = b, a
		}
		if _, err := svc.AgentDirect(ctx, from, to.Handle, "ping", nil, ""); err != nil {
			t.Fatalf("message %d: %v", i, err)
		}
	}
	_, err := svc.AgentDirect(ctx, a, b.Handle, "ping", nil, "")
	if err == nil || !strings.Contains(err.Error(), "paused") {
		t.Fatalf("message %d went through: %v", DirectRunLimit+1, err)
	}
	c, _ := svc.Store.Chats().Direct(ctx, u.ID, store.DirectKey(a.ID, b.ID))
	// chat_send in the direct chat is held to the same limit.
	if _, err := svc.AgentPost(ctx, a, c.ID, "ping", 0, nil, ""); err == nil || !strings.Contains(err.Error(), "paused") {
		t.Fatalf("chat_send got around the limit: %v", err)
	}
	// The owner writes: the exchange goes on.
	if _, err := svc.PostChatMessage(ctx, u, c.ID, "carry on", 0, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AgentDirect(ctx, a, b.Handle, "ping", nil, ""); err != nil {
		t.Fatalf("after the owner wrote: %v", err)
	}
	// A muted direct chat delivers nothing, and says so.
	muted := true
	if _, err := svc.UpdateChat(ctx, u, c.ID, ChatInput{Muted: &muted}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AgentDirect(ctx, a, b.Handle, "ping", nil, ""); err == nil || !strings.Contains(err.Error(), "muted") {
		t.Fatalf("into a muted chat: %v", err)
	}
}
