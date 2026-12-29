package session

import (
	"context"
	"testing"
	"time"

	"github.com/dseif0x/agents-operator/internal/runner/convo"
	"github.com/dseif0x/agents-operator/internal/store"
)

func TestSessionUnread(t *testing.T) {
	svc, _, u := newService(t)
	ctx := context.Background()
	sess, err := svc.Create(ctx, u, CreateRequest{Name: "impl", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	id := sess.ID
	if svc.View(sess).Unread {
		t.Fatal("a new session is unread")
	}
	// Unread does not depend on notifications.
	if _, err := svc.SetSessionNotifications(ctx, u, id, false); err != nil {
		t.Fatal(err)
	}
	unread := func() bool {
		t.Helper()
		s, err := svc.Store.Sessions().Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return s.Unread
	}
	// turn runs one turn as the uplink does: the row is read per batch.
	turn := func(name, input, status string) {
		t.Helper()
		var inputs []string
		if input != "" {
			inputs = []string{input}
		}
		for _, ev := range []convo.Event{
			{Type: convo.EventTurnStarted, Turn: name, Inputs: inputs},
			{Type: convo.EventTurnEnded, Turn: name, Status: status},
		} {
			before := unread()
			s, _ := svc.Store.Sessions().Get(ctx, id)
			if err := svc.ApplyEvents(ctx, s, []convo.Event{ev}); err != nil {
				t.Fatal(err)
			}
			if ev.Type == convo.EventTurnStarted && unread() != before {
				t.Fatalf("starting turn %s changed unread", name)
			}
		}
	}

	turn("stopped", "", convo.StatusInterrupted)
	if unread() {
		t.Fatal("unread after a turn the owner stopped")
	}
	turn("chat", "chat-msg-7", convo.StatusDone)
	if unread() {
		t.Fatal("unread after a turn that answered a chat")
	}

	events, stop := svc.Broker.Subscribe(u.ID)
	defer stop()
	next := func(want bool) {
		t.Helper()
		for {
			select {
			case ev := <-events:
				if ev.Type == "session" && ev.Session.Unread == want {
					return
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("no session event with unread %v", want)
			}
		}
	}
	for _, status := range []string{convo.StatusDone, convo.StatusFailed} {
		turn("t-"+status, "", status)
		if !unread() {
			t.Fatalf("not unread after a turn that ended %s", status)
		}
		next(true)
		if s, err := svc.MarkSessionRead(ctx, u, id); err != nil || s.Unread || unread() {
			t.Fatalf("mark read = %+v, %v", s, err)
		}
		next(false)
	}
	// Reading what is read tells nobody.
	for len(events) > 0 {
		<-events
	}
	if _, err := svc.MarkSessionRead(ctx, u, id); err != nil || len(events) != 0 {
		t.Fatalf("read twice: %v, %d events", err, len(events))
	}
	if _, err := svc.MarkSessionRead(ctx, &store.User{ID: store.NewID()}, id); err == nil {
		t.Fatal("someone else marked it read")
	}
}

// A routine run that reports no news leaves the session read; one with news
// does not.
func TestSessionUnreadRoutine(t *testing.T) {
	svc, _, u := newService(t)
	ctx := context.Background()
	sess, err := svc.Create(ctx, u, CreateRequest{Name: "impl", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	r := &store.Routine{OwnerID: u.ID, SessionID: sess.ID, Name: "check"}
	if err := svc.Store.Routines().Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	for _, news := range []bool{false, true} {
		input := store.NewID()
		if err := svc.Store.Routines().AddRun(ctx, &store.RoutineRun{RoutineID: r.ID, InputID: input, Status: store.RunQueued, Source: store.RunSchedule}); err != nil {
			t.Fatal(err)
		}
		// Without its item the input would count as a chat message.
		if _, err := svc.Store.Conversations().UpsertItem(ctx, &store.ConvItem{SessionID: sess.ID, Thread: store.MainThread, Key: "input:" + input, Kind: convo.KindUser, Status: convo.StatusDone, Data: mustJSON(ItemData{Text: "check", Input: input})}); err != nil {
			t.Fatal(err)
		}
		s, _ := svc.Store.Sessions().Get(ctx, sess.ID)
		if err := svc.ApplyEvents(ctx, s, []convo.Event{{Type: convo.EventTurnStarted, Turn: "t" + input, Inputs: []string{input}}}); err != nil {
			t.Fatal(err)
		}
		if !news {
			if err := svc.RoutineReport(ctx, sess, input, false, ""); err != nil {
				t.Fatal(err)
			}
		}
		s, _ = svc.Store.Sessions().Get(ctx, sess.ID)
		if err := svc.ApplyEvents(ctx, s, []convo.Event{{Type: convo.EventTurnEnded, Turn: "t" + input, Status: convo.StatusDone}}); err != nil {
			t.Fatal(err)
		}
		if s, _ = svc.Store.Sessions().Get(ctx, sess.ID); s.Unread != news {
			t.Fatalf("news %v: unread = %v", news, s.Unread)
		}
	}
}
