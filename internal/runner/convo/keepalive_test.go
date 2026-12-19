package convo

import (
	"context"
	"sync"
	"testing"
	"time"
)

// KeepAlive runs during a turn only, with the model the CLI reported, and
// not while the turn waits for the owner.
func TestSessionKeepAlive(t *testing.T) {
	old := keepAliveEvery
	keepAliveEvery = 5 * time.Millisecond
	defer func() { keepAliveEvery = old }()

	var mu sync.Mutex
	var got []string
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(got) }
	s := &Session{KeepAlive: func(_ context.Context, model string) {
		mu.Lock()
		got = append(got, model)
		mu.Unlock()
	}}
	s.init()
	s.handle(Event{Type: EventInfo, Info: &Info{Model: "litellm/local-a"}})
	time.Sleep(30 * time.Millisecond)
	if n := count(); n != 0 {
		t.Fatalf("%d keep-alives without a turn", n)
	}
	s.handle(Event{Type: EventTurnStarted, Turn: "1"})
	time.Sleep(60 * time.Millisecond)
	if n := count(); n < 3 || got[0] != "litellm/local-a" {
		t.Fatalf("keep-alives during the turn: %v", got)
	}
	s.handle(Event{Type: EventRequest, Request: &Request{ID: "r", Title: "May I?"}})
	time.Sleep(20 * time.Millisecond)
	n := count()
	time.Sleep(40 * time.Millisecond)
	if count() != n {
		t.Fatalf("keep-alives while waiting for the owner: %d -> %d", n, count())
	}
	s.handle(Event{Type: EventRequestDone, Request: &Request{ID: "r"}})
	time.Sleep(40 * time.Millisecond)
	if count() == n {
		t.Fatal("no keep-alives after the owner answered")
	}
	s.handle(Event{Type: EventTurnEnded, Turn: "1"})
	time.Sleep(20 * time.Millisecond)
	n = count()
	time.Sleep(40 * time.Millisecond)
	if count() != n {
		t.Fatalf("keep-alives after the turn: %d -> %d", n, count())
	}
}
