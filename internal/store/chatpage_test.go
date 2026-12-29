package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
)

func TestChatPage(t *testing.T) {
	for name, st := range stores(t) {
		t.Run(name, func(t *testing.T) { exerciseChatPage(t, st) })
	}
}

func exerciseChatPage(t *testing.T, st Store) {
	ctx := context.Background()
	u := &User{Username: "page-owner", PasswordHash: "h"}
	if err := st.Users().Create(ctx, u); err != nil {
		t.Fatal(err)
	}
	s := &Session{OwnerID: u.ID, Name: "busy", Agent: "claude", PVCSize: "1Gi", State: StateCreating, Interface: InterfaceConversation}
	if err := st.Sessions().Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	c := st.Conversations()
	add := func(key, kind, status, parent string) {
		t.Helper()
		data := `{}`
		if parent != "" {
			data = `{"parent":"` + parent + `"}`
		}
		if _, err := c.UpsertItem(ctx, &ConvItem{SessionID: s.ID, Thread: MainThread, Turn: "t", Key: key, Kind: kind, Status: status, Data: json.RawMessage(data)}); err != nil {
			t.Fatal(err)
		}
	}
	keys := func(items []*ConvItem) []string {
		out := []string{}
		for _, it := range items {
			out = append(out, it.Key)
		}
		return out
	}
	page := func(before int64, limit int, wantMore bool, want ...string) []*ConvItem {
		t.Helper()
		items, more, err := c.ChatPage(ctx, s.ID, MainThread, before, limit)
		if err != nil || more != wantMore || !slices.Equal(keys(items), want) {
			t.Fatalf("page(%d, %d) = %v more=%v, %v; want %v more=%v", before, limit, keys(items), more, err, want, wantMore)
		}
		return items
	}

	page(0, 2, false)
	add("u1", "user", "done", "")
	add("think", "thinking", "done", "")
	add("agent", "tool", "running", "")
	for i := range 300 {
		add(fmt.Sprintf("sub%d", i), "tool", "done", "agent")
	}
	add("subtext", "text", "running", "agent")
	add("a1", "text", "done", "")
	add("u2", "user", "done", "")
	add("a2", "text", "done", "")

	// A sub-agent's steps neither show nor count.
	last := page(0, 3, true, "a1", "u2", "a2")
	// The steps before a message come with the page of the message before them.
	page(last[0].ID, 3, false, "u1", "think", "agent")
	page(0, 10, false, "u1", "think", "agent", "a1", "u2", "a2")

	subs, err := c.SubSteps(ctx, s.ID, MainThread, []string{"agent", "think"})
	if err != nil || len(subs) != 1 || subs["agent"].Steps != 300 || subs["agent"].Running != 1 || subs["agent"].UpdatedAt.IsZero() {
		t.Fatalf("sub steps = %+v, %v", subs, err)
	}
	if subs, err := c.SubSteps(ctx, s.ID, MainThread, nil); err != nil || len(subs) != 0 {
		t.Fatalf("no parents = %v, %v", subs, err)
	}
	kids, err := c.ChildItems(ctx, s.ID, MainThread, "agent")
	if err != nil || len(kids) != 301 || kids[0].Key != "sub0" || kids[300].Key != "subtext" {
		t.Fatalf("children = %d, %v", len(kids), err)
	}

	// Many steps of the main agent between two messages end the page early.
	for i := range MaxChatRows {
		add(fmt.Sprintf("step%d", i), "tool", "done", "")
	}
	items, more, err := c.ChatPage(ctx, s.ID, MainThread, 0, 5)
	if err != nil || len(items) != MaxChatRows || !more || items[0].Key != "step0" {
		t.Fatalf("capped page = %d items, more=%v, %v", len(items), more, err)
	}
	page(items[0].ID, 1, true, "a2")
}
