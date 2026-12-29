package convo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCLI makes drivers that keep conversations like a CLI does: what each
// one was sent, by its id. A turn runs until the test ends it.
type fakeCLI struct {
	early bool // tell the conversation's id at start (Codex), not at the first turn (Claude Code)

	mu     sync.Mutex
	n      int
	starts []string            // the ref of each start
	convs  map[string][]string // conversation -> texts
	cur    *cliDriver
	onSend func()
}

type cliDriver struct {
	noDriver
	cli    *fakeCLI
	conv   string
	events chan Event
	once   sync.Once
	turn   string
	turns  int
}

// noDriver is the part of Driver these tests do not use.
type noDriver struct{}

func (noDriver) Interrupt() error               { return errors.New("a turn was interrupted") }
func (noDriver) Respond(string, Response) error { return nil }
func (noDriver) SetModel(string) error          { return nil }
func (noDriver) Wait() error                    { return nil }

func (c *fakeCLI) New(string) Driver { return &cliDriver{cli: c, events: make(chan Event, 100)} }

func (d *cliDriver) Start(_ context.Context, ref string) error {
	d.cli.mu.Lock()
	defer d.cli.mu.Unlock()
	d.cli.starts = append(d.cli.starts, ref)
	if d.conv = ref; ref == "" {
		d.cli.n++
		d.conv = fmt.Sprintf("conv-%d", d.cli.n)
	}
	d.cli.cur = d
	if d.cli.early {
		d.events <- Event{Type: EventInfo, Info: &Info{Ref: d.conv}}
	}
	return nil
}

func (d *cliDriver) Send(in Input) error {
	d.cli.mu.Lock()
	defer d.cli.mu.Unlock()
	if d.cli.onSend != nil {
		d.cli.onSend()
	}
	d.turns++
	d.turn = fmt.Sprintf("t%d", d.turns)
	d.cli.convs[d.conv] = append(d.cli.convs[d.conv], in.Text)
	d.events <- Event{Type: EventTurnStarted, Turn: d.turn, Inputs: []string{in.ID}}
	d.events <- Event{Type: EventInfo, Info: &Info{Ref: d.conv}}
	return nil
}

func (d *cliDriver) Steer(in Input) error {
	d.cli.mu.Lock()
	defer d.cli.mu.Unlock()
	d.cli.convs[d.conv] = append(d.cli.convs[d.conv], "steered "+in.Text)
	return nil
}

func (d *cliDriver) Events() <-chan Event { return d.events }

func (d *cliDriver) Close() {
	d.once.Do(func() {
		if d.turn != "" {
			d.events <- Event{Type: EventTurnEnded, Turn: d.turn, Status: StatusFailed}
		}
		close(d.events)
	})
}

type freshFixture struct {
	t    *testing.T
	cli  *fakeCLI
	s    *Session
	file string
	stop func()

	mu     sync.Mutex
	events []Event
	claims []string
	claim  func(id string) (bool, error)
}

func newFresh(t *testing.T, early bool) *freshFixture {
	f := &freshFixture{t: t, cli: &fakeCLI{early: early, convs: map[string][]string{}}, file: filepath.Join(t.TempDir(), "conversation.json")}
	f.start()
	t.Cleanup(func() { f.stop() })
	return f
}

// start runs a runner on the state file; after stop, a restarted one.
func (f *freshFixture) start() {
	f.s = &Session{New: f.cli.New, StateFile: f.file, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Adopt: func() (string, []Event) {
			// The newest conversation the CLI has, as AdoptClaude finds it.
			f.cli.mu.Lock()
			defer f.cli.mu.Unlock()
			if len(f.cli.convs) == 0 {
				return "", nil
			}
			return "conv-1", nil
		},
		Send: func(_ context.Context, evs []Event) error {
			f.mu.Lock()
			f.events = append(f.events, evs...)
			f.mu.Unlock()
			return nil
		},
		ClaimInput: func(_ context.Context, id string) (bool, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.claims = append(f.claims, id)
			if f.claim != nil {
				return f.claim(id)
			}
			return true, nil
		}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); f.s.Run(ctx) }()
	f.stop = func() { cancel(); <-done }
}

func (f *freshFixture) wait(what string, ok func() bool) {
	f.t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	f.cli.mu.Lock()
	defer f.cli.mu.Unlock()
	f.t.Fatalf("timed out waiting for %s; starts %q, conversations %v", what, f.cli.starts, f.cli.convs)
}

func (f *freshFixture) deliver(id string, fresh bool) {
	source := SourceOwner
	if fresh {
		source = SourceRoutine
	}
	f.s.Deliver(context.Background(), Pending{Input: Input{ID: id, Text: id}, Source: source, Claim: true, Fresh: fresh})
}

// working waits until the turn of input id runs.
func (f *freshFixture) working(id string) {
	f.t.Helper()
	f.wait("the turn of "+id, func() bool {
		p, busy := f.s.Current()
		return busy && p.ID == id && f.s.Turn() != ""
	})
}

func (f *freshFixture) endTurn() {
	f.t.Helper()
	f.cli.mu.Lock()
	d := f.cli.cur
	turn := d.turn
	d.turn = ""
	f.cli.mu.Unlock()
	d.events <- Event{Type: EventTurnEnded, Turn: turn, Status: StatusDone}
}

func (f *freshFixture) turn(id string, fresh bool) {
	f.t.Helper()
	f.deliver(id, fresh)
	f.working(id)
	f.endTurn()
	f.wait("the end of "+id, func() bool { return !f.s.Busy() })
}

// want checks the refs the CLI was started with and what each conversation got.
func (f *freshFixture) want(starts, convs string) {
	f.t.Helper()
	f.cli.mu.Lock()
	defer f.cli.mu.Unlock()
	if got := strings.Join(f.cli.starts, ","); got != starts {
		f.t.Errorf("started with %q, want %q", got, starts)
	}
	var got []string
	for i := 1; i <= f.cli.n; i++ {
		got = append(got, strings.Join(f.cli.convs[fmt.Sprintf("conv-%d", i)], ","))
	}
	if g := strings.Join(got, " | "); g != convs {
		f.t.Errorf("conversations got %q, want %q", g, convs)
	}
}

// freshTurns are the inputs whose turn was reported to begin a new conversation.
func (f *freshFixture) freshTurns() string {
	f.t.Helper()
	time.Sleep(300 * time.Millisecond) // the sender batches
	f.mu.Lock()
	defer f.mu.Unlock()
	var ids []string
	for _, ev := range f.events {
		if ev.Type == EventTurnStarted && ev.Fresh {
			ids = append(ids, ev.Inputs...)
		}
	}
	return strings.Join(ids, ",")
}

func eachCLI(t *testing.T, run func(t *testing.T, early bool)) {
	t.Run("ref at the first turn", func(t *testing.T) { run(t, false) })
	t.Run("ref at start", func(t *testing.T) { run(t, true) })
}

func TestFreshRunStartsWithoutResume(t *testing.T) {
	eachCLI(t, func(t *testing.T, early bool) {
		f := newFresh(t, early)
		f.turn("hello", false)
		f.turn("run1", true)
		// What follows continues in the new conversation, also after a restart
		// of the runner; the next run starts another one.
		f.turn("more", false)
		f.stop()
		f.start()
		f.turn("later", false)
		f.turn("run2", true)
		f.want(",,conv-2,", "hello | run1,more,later | run2")
		if got := f.freshTurns(); got != "run1,run2" {
			t.Errorf("fresh turns = %q", got)
		}
	})
}

func TestNotFreshIsUnchanged(t *testing.T) {
	f := newFresh(t, false)
	f.turn("hello", false)
	f.s.Deliver(context.Background(), Pending{Input: Input{ID: "run1", Text: "run1"}, Source: SourceRoutine, Claim: true})
	f.working("run1")
	f.s.Deliver(context.Background(), Pending{Input: Input{ID: "run2", Text: "run2"}, Source: SourceRoutine, Claim: true})
	f.endTurn()
	f.wait("idle", func() bool { return !f.s.Busy() })
	f.want("", "hello,run1,steered run2")
	if got := f.freshTurns(); got != "" {
		t.Errorf("fresh turns = %q", got)
	}
}

// A CLI that has had no turn is fresh already.
func TestFreshRunFirst(t *testing.T) {
	f := newFresh(t, true)
	f.turn("run1", true)
	f.turn("hello", false)
	f.want("", "run1,hello")
	if got := f.freshTurns(); got != "run1" {
		t.Errorf("fresh turns = %q", got)
	}
}

func TestFreshRunWaitsForTheTurn(t *testing.T) {
	f := newFresh(t, false)
	f.deliver("hello", false)
	f.working("hello")
	f.deliver("run1", true)
	f.s.SendNow(context.Background(), "run1") // neither steers nor interrupts
	f.deliver("run2", true)
	// A message for the running turn goes into it, past the waiting runs.
	f.deliver("more", false)
	time.Sleep(50 * time.Millisecond)
	f.want("", "hello,steered more")
	if n := f.s.Queued(); n != 2 {
		t.Fatalf("%d inputs wait, want the two runs", n)
	}
	f.endTurn()
	f.working("run1")
	f.deliver("join", false)
	f.endTurn()
	f.working("run2")
	f.endTurn()
	f.want(",,", "hello,steered more | run1,steered join | run2")
}

// Inputs queued before a fresh run get their own turn first, in the
// conversation they were written for.
func TestFreshRunKeepsTheOrder(t *testing.T) {
	f := newFresh(t, true)
	f.deliver("hello", false)
	f.working("hello")
	f.s.Enqueue(Pending{Input: Input{ID: "a", Text: "a"}}, Pending{Input: Input{ID: "run", Text: "run"}, Fresh: true}, Pending{Input: Input{ID: "b", Text: "b"}})
	for _, id := range []string{"a", "run", "b"} {
		f.endTurn()
		f.working(id)
	}
	f.want(",", "hello,a | run,b")
}

func TestFreshRunCancelledWhileStarting(t *testing.T) {
	eachCLI(t, func(t *testing.T, early bool) {
		f := newFresh(t, early)
		f.turn("hello", false)
		f.mu.Lock()
		f.claim = func(id string) (bool, error) { return id != "run1", nil }
		f.mu.Unlock()
		f.deliver("run1", true)
		f.wait("the claim", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return slices.Contains(f.claims, "run1") })
		if ref := f.s.loadRef(); ref != "conv-1" {
			t.Errorf("kept conversation = %q before any turn of the new one", ref)
		}
		f.turn("more", false)
		f.want(",,conv-1", "hello,more | ")
	})
}

// The runner dies after the CLI started over and before the input went to
// it: the input was not claimed, and the old conversation is still kept.
func TestFreshRunSurvivesARestartBeforeItsTurn(t *testing.T) {
	eachCLI(t, func(t *testing.T, early bool) {
		f := newFresh(t, early)
		f.turn("hello", false)
		f.mu.Lock()
		f.claim = func(string) (bool, error) { return false, errors.New("no hub") }
		f.mu.Unlock()
		f.deliver("run1", true)
		f.wait("the claim", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return slices.Contains(f.claims, "run1") })
		f.stop()
		f.claim = nil
		f.start()
		f.turn("run1", true) // the hub pushes it again
		f.want(",,conv-1,", "hello |  | run1")
	})
}

// Once the input goes to the CLI the old conversation is over, even when
// the runner dies before the CLI told the new one's id.
func TestFreshRunIsKeptBeforeItIsSent(t *testing.T) {
	f := newFresh(t, false)
	f.turn("hello", false)
	kept := state{Ref: "not sent"}
	f.cli.mu.Lock()
	f.cli.onSend = func() { kept = f.s.load() }
	f.cli.mu.Unlock()
	f.turn("run1", true)
	if kept.Ref != "" || !kept.Adopted {
		t.Fatalf("state when the input was sent = %+v, want no conversation and nothing to adopt", kept)
	}
	f.stop()
	f.s.save(kept)
	f.start()
	f.turn("more", false)
	f.want(",,", "hello | run1 | more")
}

func TestFreshRunSparesBackgroundWork(t *testing.T) {
	f := newFresh(t, false)
	f.turn("hello", false)
	background := func(list ...Background) {
		f.cli.mu.Lock()
		d := f.cli.cur
		f.cli.mu.Unlock()
		d.events <- Event{Type: EventBackground, Background: list}
		f.wait("the background list", func() bool { f.s.mu.Lock(); defer f.s.mu.Unlock(); return f.s.background == len(list) })
	}
	background(Background{ID: "b1", Title: "npm run dev"})
	f.turn("run1", true)
	f.want("", "hello,run1")
	// The work ended: the CLI may go on with it in a turn of its own, which
	// a fresh run must not cut off.
	background()
	f.deliver("run2", true)
	time.Sleep(50 * time.Millisecond)
	f.want("", "hello,run1")
	f.cli.mu.Lock()
	d := f.cli.cur
	d.turn = "own"
	f.cli.mu.Unlock()
	d.events <- Event{Type: EventTurnStarted, Turn: "own"}
	f.wait("its own turn", f.s.Busy)
	f.s.mu.Lock()
	f.s.backgroundEnd = time.Now().Add(-backgroundSettle)
	f.s.mu.Unlock()
	time.Sleep(50 * time.Millisecond)
	f.want("", "hello,run1")
	f.endTurn()
	f.working("run2")
	f.want(",", "hello,run1 | run2")
	if got := f.freshTurns(); got != "run2" {
		t.Errorf("fresh turns = %q, want only the one without background work", got)
	}
}
