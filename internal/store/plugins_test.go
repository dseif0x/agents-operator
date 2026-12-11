package store

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestPluginStores(t *testing.T) {
	for name, st := range stores(t) {
		t.Run(name, func(t *testing.T) { exercisePlugins(t, st) })
	}
}

func exercisePlugins(t *testing.T, st Store) {
	ctx := context.Background()
	u := &User{Username: "plugin-owner", PasswordHash: "h"}
	if err := st.Users().Create(ctx, u); err != nil {
		t.Fatal(err)
	}
	p := &Plugin{OwnerID: u.ID, Name: "Mail", Hash: "hash-1"}
	if err := st.Plugins().Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := st.Plugins().Create(ctx, &Plugin{OwnerID: u.ID, Name: "Dup", Hash: "hash-1"}); err != ErrConflict {
		t.Fatalf("duplicate hash err = %v", err)
	}
	got, err := st.Plugins().GetByHash(ctx, "hash-1")
	if err != nil || got.ID != p.ID || string(got.Manifest) != "{}" || got.Managed {
		t.Fatalf("by hash = %+v err=%v", got, err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	got.Manifest, got.MCPAccountID, got.LastSeenAt = json.RawMessage(`{"name":"mail"}`), "acct-1", &now
	if err := st.Plugins().Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	got, _ = st.Plugins().Get(ctx, p.ID)
	var m map[string]any
	_ = json.Unmarshal(got.Manifest, &m)
	if m["name"] != "mail" || got.MCPAccountID != "acct-1" || got.LastSeenAt == nil {
		t.Fatalf("updated = %+v", got)
	}
	managed := &Plugin{OwnerID: u.ID, Name: "Declared", Hash: "hash-2", Managed: true}
	_ = st.Plugins().Create(ctx, managed)
	if l, _ := st.Plugins().List(ctx, u.ID); len(l) != 2 {
		t.Fatalf("list = %d", len(l))
	}
	if l, _ := st.Plugins().ListManaged(ctx); len(l) != 1 || l[0].ID != managed.ID {
		t.Fatalf("managed = %+v", l)
	}

	// Events: a dedupe key once per plugin.
	e1 := &PluginEvent{PluginID: p.ID, Type: "mail.received", DedupeKey: "k1", Subject: "s", Text: "t", Data: json.RawMessage(`{"a":1}`), OccurredAt: now}
	if added, err := st.Plugins().AddEvent(ctx, e1); err != nil || !added || e1.ID == 0 {
		t.Fatalf("add = %v %v %+v", added, err, e1)
	}
	if added, err := st.Plugins().AddEvent(ctx, &PluginEvent{PluginID: p.ID, Type: "mail.received", DedupeKey: "k1", OccurredAt: now}); err != nil || added {
		t.Fatalf("duplicate add = %v %v", added, err)
	}
	e2 := &PluginEvent{PluginID: p.ID, Type: "mail.received", DedupeKey: "k2", OccurredAt: now}
	_, _ = st.Plugins().AddEvent(ctx, e2)
	if evs, _ := st.Plugins().Events(ctx, p.ID, 10); len(evs) != 2 || evs[0].ID != e2.ID {
		t.Fatalf("events = %+v", evs)
	}
	if evs, _ := st.Plugins().EventsByID(ctx, []int64{e2.ID, e1.ID}); len(evs) != 2 || evs[0].ID != e1.ID || string(evs[0].Data) == "" {
		t.Fatalf("by id = %+v", evs)
	}

	// Batches: the first event's due time is the batch's.
	s := &Session{OwnerID: u.ID, Name: "s", Agent: "claude", PVCSize: "1Gi", State: StateRunning, Interface: InterfaceConversation}
	_ = st.Sessions().Create(ctx, s)
	r := &Routine{OwnerID: u.ID, SessionID: s.ID, Name: "r", Instruction: "x", Trigger: TriggerPlugin, Enabled: true, PluginID: p.ID, BatchSeconds: 60}
	if err := st.Routines().Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	if rr, _ := st.Routines().Get(ctx, r.ID); rr.PluginID != p.ID || rr.BatchSeconds != 60 {
		t.Fatalf("routine = %+v", rr)
	}
	due1, _ := st.Plugins().AddPending(ctx, r.ID, e1.ID, now.Add(time.Minute))
	due2, _ := st.Plugins().AddPending(ctx, r.ID, e2.ID, now.Add(2*time.Minute))
	if !due1.Equal(now.Add(time.Minute)) || !due2.Equal(due1) {
		t.Fatalf("due = %v %v", due1, due2)
	}
	if d, _ := st.Plugins().DuePending(ctx, now); len(d) != 0 {
		t.Fatalf("due too early: %v", d)
	}
	d, _ := st.Plugins().DuePending(ctx, now.Add(time.Minute))
	if len(d[r.ID]) != 2 || d[r.ID][0] != e1.ID {
		t.Fatalf("due = %v", d)
	}
	// Pending events survive pruning; others go.
	if n, _ := st.Plugins().PruneEvents(ctx, time.Now().Add(time.Hour)); n != 0 {
		t.Fatalf("pruned %d pending events", n)
	}
	_ = st.Plugins().ClearPending(ctx, r.ID, d[r.ID])
	if d, _ := st.Plugins().DuePending(ctx, now.Add(time.Hour)); len(d) != 0 {
		t.Fatalf("cleared batch still due: %v", d)
	}
	if n, _ := st.Plugins().PruneEvents(ctx, time.Now().Add(time.Hour)); n != 2 {
		t.Fatalf("pruned %d, want 2", n)
	}
	if err := st.Plugins().Delete(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Plugins().Get(ctx, p.ID); err != ErrNotFound {
		t.Fatalf("deleted plugin err = %v", err)
	}
}
