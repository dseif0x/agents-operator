package convo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dseif0x/agents-operator/internal/runner"
)

// Input sources.
const (
	SourceOwner   = "owner"   // a message from the owner, queued in the hub
	SourceChat    = "chat"    // chat messages for the agent
	SourceRoutine = "routine" // a routine run, queued in the hub
)

// Pending is an input waiting for the agent.
type Pending struct {
	Input
	Source string
	// Claim is set for inputs queued in the hub: the session asks the hub
	// before sending them, so an edit or cancel there wins.
	Claim bool
	// Fresh: the turn starts in a new CLI conversation (a routine that wants
	// no history). It is never steered into a running turn.
	Fresh bool
	// OnSent runs once the agent took the input.
	OnSent func()
}

// Session runs one conversation: it keeps the CLI running (restarting it
// when it exits), hands it queued inputs one turn at a time, and passes its
// events on to the hub.
type Session struct {
	// New makes a driver for each (re)start, on model ("" = the default).
	New func(model string) Driver
	// StateFile keeps the CLI's conversation id across restarts.
	StateFile string
	// Send passes a batch of events to the hub; an error keeps them for the
	// next try.
	Send func(ctx context.Context, events []Event) error
	// Adopt finds an earlier CLI conversation to continue (a session that
	// was switched from the terminal) and its history; called once, before
	// the first start without a conversation id.
	Adopt func() (ref string, history []Event)
	// ClaimInput asks the hub whether a queued input may be sent now.
	ClaimInput func(ctx context.Context, id string) (bool, error)
	// KeepAlive is called about once a minute while a turn runs (and does
	// not wait for the owner), with the model in use: a model server that
	// stops idle models then keeps this one while a tool runs for long.
	KeepAlive func(ctx context.Context, model string)
	Log       *slog.Logger

	mu       sync.Mutex
	driver   Driver
	running  bool
	queue    []Pending
	known    map[string]bool // ids queued or sent while this runner lives
	turn     string
	turnSent []func()
	activity runner.Activity
	text     map[string]*strings.Builder // streamed text per item of the turn
	lastText string
	tools    map[string]string // running tools of the turn -> title
	outbox   []Event
	wake     chan struct{}
	flush    chan struct{}
	startErr string
	prefix   string // makes turn ids unique across CLI restarts
	lastAt   time.Time
	current  Pending           // the input of the running (or last) turn
	joined   []Pending         // inputs steered into the running turn
	requests map[string]string // waiting for the owner: id -> title
	memories []Note
	memVer   string // of memories
	memSent  string // the version the agent has
	model    string // the model in use, as the CLI names it

	// blank: the CLI process has a new conversation without a turn so far.
	blank bool
	// renew: the CLI runs (or is to start) without the kept conversation,
	// for a fresh input whose turn has not begun. Until then the state file
	// keeps the old conversation: a run cancelled meanwhile loses nothing.
	renew      bool
	newRef     string // the new conversation's id while renew is set
	background int    // how much the agent runs in the background
	// backgroundEnd is when the last of it ended.
	backgroundEnd time.Time
}

// backgroundSettle is how long a fresh run waits after background work
// ended: the CLI then goes on with a turn of its own, which shows only with
// the model's first output.
var backgroundSettle = 15 * time.Second

// errStartOver ends runOnce to start the CLI again at once, with or without
// the kept conversation (renew).
var errStartOver = errors.New("the agent CLI starts over for the next input")

// keepAliveEvery is how often KeepAlive is called during a turn.
var keepAliveEvery = time.Minute

// keepAlive calls KeepAlive for as long as turn runs.
func (s *Session) keepAlive(turn string) {
	t := time.NewTicker(keepAliveEvery)
	defer t.Stop()
	for range t.C {
		s.mu.Lock()
		running, waiting, model := s.turn == turn, len(s.requests) > 0, s.model
		s.mu.Unlock()
		if !running {
			return
		}
		if waiting || model == "" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		s.KeepAlive(ctx, model)
		cancel()
	}
}

// Note is one of the agent's memories.
type Note struct {
	ID   string
	Text string
}

// SetMemories replaces the agent's memories; the next input carries them.
func (s *Session) SetMemories(notes []Note) {
	var b strings.Builder
	for _, n := range notes {
		b.WriteString(n.ID + "\x00" + n.Text + "\x00")
	}
	s.mu.Lock()
	s.memories = notes
	s.memVer = b.String()
	s.mu.Unlock()
}

// memoryBlock is the memories to put before an input, "" when the agent
// has them already.
func (s *Session) memoryBlock() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.memVer == s.memSent {
		return ""
	}
	s.memSent = s.memVer
	var b strings.Builder
	if len(s.memories) == 0 {
		return "[agents-operator memories] You have no memories saved now (all were forgotten).\n\n"
	}
	b.WriteString("[agents-operator memories] What you keep across conversations (memory_save adds one, memory_forget removes one by its id):\n")
	for _, n := range s.memories {
		id := n.ID
		if len(id) > 8 {
			id = id[:8]
		}
		fmt.Fprintf(&b, "- (%s) %s\n", id, strings.ReplaceAll(n.Text, "\n", " "))
	}
	b.WriteString("\n")
	return b.String()
}

// SendNow gives the agent a queued input right away: into the running turn
// where the CLI can take it, else by stopping the turn and sending it next.
func (s *Session) SendNow(ctx context.Context, id string) {
	s.mu.Lock()
	var p Pending
	found := false
	for i, q := range s.queue {
		if q.ID == id {
			p, found = q, true
			s.queue = append(s.queue[:i:i], s.queue[i+1:]...)
			break
		}
	}
	d, turn := s.driver, s.turn
	s.mu.Unlock()
	if !found {
		return
	}
	if d == nil || turn == "" || turn == "pending" || p.Fresh {
		// Idle, or a fresh run: it goes first once the turn has ended.
		s.mu.Lock()
		s.queue = append([]Pending{p}, s.queue...)
		s.mu.Unlock()
		s.kick(s.wake)
		return
	}
	if p.Claim && s.ClaimInput != nil {
		if ok, err := s.ClaimInput(ctx, p.ID); err != nil || !ok {
			return
		}
	}
	if err := d.Steer(p.Input); err == nil {
		if p.OnSent != nil {
			go p.OnSent()
		}
		return
	}
	// No steering: stop the turn and send it as the next one.
	p.Claim = false
	s.mu.Lock()
	s.queue = append([]Pending{p}, s.queue...)
	s.mu.Unlock()
	_ = d.Interrupt()
}

// Respond answers a request of the agent.
func (s *Session) Respond(id string, r Response) error {
	s.mu.Lock()
	d := s.driver
	s.mu.Unlock()
	if d == nil {
		return ErrNotRunning
	}
	return d.Respond(id, r)
}

// SetModel switches the agent's model and keeps it for restarts.
func (s *Session) SetModel(model string) error {
	s.mu.Lock()
	d := s.driver
	s.mu.Unlock()
	if d == nil {
		return ErrNotRunning
	}
	if err := d.SetModel(model); err != nil {
		return err
	}
	st := s.load()
	st.Model = model
	s.save(st)
	return nil
}

// Current is the input the agent works on, and whether a turn runs.
func (s *Session) Current() (Pending, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current, s.turn != ""
}

// LastActive is when the conversation last did something: now while a
// turn runs (so idle stops never cut one off), else the last event.
func (s *Session) LastActive() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.turn != "" {
		return time.Now()
	}
	return s.lastAt
}

func (s *Session) init() {
	if s.wake == nil {
		s.known = map[string]bool{}
		s.text = map[string]*strings.Builder{}
		s.tools = map[string]string{}
		s.wake = make(chan struct{}, 1)
		s.flush = make(chan struct{}, 1)
		s.activity = runner.Activity{State: runner.ActivityExited, Since: time.Now()}
	}
}

func (s *Session) kick(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// Enqueue adds inputs; ids already known are ignored.
func (s *Session) Enqueue(ps ...Pending) {
	s.mu.Lock()
	s.init()
	added := false
	for _, p := range ps {
		if s.known[p.ID] {
			continue
		}
		s.known[p.ID] = true
		s.queue = append(s.queue, p)
		added = true
	}
	s.mu.Unlock()
	if added {
		s.Log.Debug("inputs queued", "count", len(ps))
		s.kick(s.wake)
	}
}

// Deliver hands an input to the agent right away: into the running turn
// when the agent can take messages during a turn (steering, what "Send now"
// did by hand), else it is queued for the next turn. Every input goes this
// way (the owner's messages, routine and webhook runs, chat messages), so a
// long turn no longer holds them back and back-to-back webhooks do not pile
// up. Inputs queued in the hub are claimed first.
func (s *Session) Deliver(ctx context.Context, ps ...Pending) {
	for _, p := range ps {
		s.deliver(ctx, p)
	}
}

func (s *Session) deliver(ctx context.Context, p Pending) {
	s.mu.Lock()
	s.init()
	if s.known[p.ID] {
		s.mu.Unlock()
		return
	}
	d, turn := s.driver, s.turn
	if d == nil || turn == "" || turn == "pending" || p.Fresh || s.othersWait() {
		// idle (dispatch sends it at once), others are waiting (keep the
		// order), or a fresh run, which begins a turn of its own
		s.mu.Unlock()
		s.Enqueue(p)
		return
	}
	s.known[p.ID] = true
	s.mu.Unlock()
	queue := func() {
		s.mu.Lock()
		s.queue = append(s.queue, p)
		s.mu.Unlock()
		s.kick(s.wake)
	}
	if p.Claim && s.ClaimInput != nil {
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		ok, err := s.ClaimInput(cctx, p.ID)
		cancel()
		if err != nil {
			queue() // no answer from the hub: dispatch claims it later
			return
		}
		if !ok {
			return // edited or cancelled meanwhile
		}
		p.Claim = false
	}
	if err := d.Steer(p.Input); err != nil {
		queue() // no steering (ACP) or the turn just ended: the next turn takes it
		return
	}
	s.Log.Debug("input steered into the running turn", "id", p.ID)
	s.mu.Lock()
	cur := s.turn
	s.joined = append(s.joined, p)
	s.mu.Unlock()
	if p.Source == SourceChat {
		s.push(Event{Type: EventItem, Item: &Item{Key: "input:" + p.ID, Kind: KindUser, Status: StatusDone, Text: p.Text, Source: p.Source}})
	}
	if cur != "" && cur != "pending" {
		s.push(Event{Type: EventInputsJoined, Turn: cur, Inputs: []string{p.ID}})
	}
	if p.OnSent != nil {
		go p.OnSent()
	}
}

// othersWait reports whether inputs wait that go before a new one. Fresh
// runs do not count: they wait for the turn's end, and a message for the
// running turn must not land in their new conversation. s.mu is held.
func (s *Session) othersWait() bool {
	return slices.ContainsFunc(s.queue, func(p Pending) bool { return !p.Fresh })
}

// TurnRoutine is the routine run the running turn works on: the latest
// routine input steered into it, else the one that started it.
func (s *Session) TurnRoutine() (Pending, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.turn == "" {
		return Pending{}, false
	}
	for i := len(s.joined) - 1; i >= 0; i-- {
		if s.joined[i].Source == SourceRoutine {
			return s.joined[i], true
		}
	}
	if s.current.Source == SourceRoutine {
		return s.current, true
	}
	return Pending{}, false
}

// Cancel drops queued inputs that were not sent yet.
func (s *Session) Cancel(ids ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	drop := map[string]bool{}
	for _, id := range ids {
		drop[id] = true
	}
	kept := s.queue[:0]
	for _, p := range s.queue {
		if !drop[p.ID] {
			kept = append(kept, p)
		}
	}
	s.queue = kept
}

// Interrupt stops the running turn.
func (s *Session) Interrupt() error {
	s.mu.Lock()
	d, turn := s.driver, s.turn
	s.mu.Unlock()
	if d == nil || turn == "" {
		return nil
	}
	return d.Interrupt()
}

// Background moves the agent's running foreground commands to the
// background, where the CLI can (Claude Code); the turn goes on.
func (s *Session) Background() error {
	s.mu.Lock()
	d, turn := s.driver, s.turn
	s.mu.Unlock()
	if d == nil || turn == "" {
		return nil
	}
	b, ok := d.(Backgrounder)
	if !ok {
		return ErrNoBackground
	}
	return b.Background()
}

// Turn is the running turn's id as the hub knows it ("" between turns).
func (s *Session) Turn() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.turn == "pending" {
		return ""
	}
	return s.turn
}

// Busy reports whether a turn runs.
func (s *Session) Busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turn != ""
}

// Activity is what the agent is doing, for the runner's /status.
func (s *Session) Activity() *runner.Activity {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	a := s.activity
	return &a
}

// Queued is how many inputs wait.
func (s *Session) Queued() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.queue)
}

func (s *Session) setActivity(state, detail, message string) {
	if s.activity.State != state || s.activity.Detail != detail {
		s.activity = runner.Activity{State: state, Detail: detail, Message: message, Since: time.Now()}
	}
}

// Run keeps the CLI running and feeds it until ctx ends.
func (s *Session) Run(ctx context.Context) {
	s.mu.Lock()
	s.init()
	s.mu.Unlock()
	go s.sender(ctx)
	backoff := 2 * time.Second
	for ctx.Err() == nil {
		started := time.Now()
		err := s.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errStartOver) {
			continue
		}
		if err != nil {
			s.Log.Warn("agent CLI stopped", "err", err)
		}
		if time.Since(started) > time.Minute {
			backoff = 2 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 60*time.Second)
	}
}

func (s *Session) runOnce(ctx context.Context) error {
	st := s.load()
	if st.Ref == "" && !st.Adopted {
		if s.Adopt != nil {
			if ref, history := s.Adopt(); ref != "" {
				s.Log.Info("continuing the earlier CLI conversation", "ref", ref, "items", len(history))
				st.Ref = ref
				for _, ev := range history {
					s.push(ev)
				}
			}
		}
		st.Adopted = true
		s.save(st)
	}
	ref := st.Ref
	s.mu.Lock()
	if s.renew {
		ref = ""
	}
	s.newRef, s.background, s.backgroundEnd = "", 0, time.Time{}
	s.mu.Unlock()
	d := s.New(st.Model)
	if err := d.Start(ctx, ref); err != nil {
		s.mu.Lock()
		s.startErr = err.Error()
		s.setActivity(runner.ActivityError, "the agent CLI does not start: "+err.Error(), "")
		s.mu.Unlock()
		s.push(Event{Type: EventInfo, Info: &Info{}, Error: "the agent CLI does not start: " + err.Error()})
		return err
	}
	s.mu.Lock()
	s.memSent = "" // a new CLI process gets the memories again
	s.prefix = randKey() + "-"
	s.driver, s.running, s.blank = d, true, ref == ""
	hadErr := s.startErr != ""
	s.setActivity(runner.ActivityWaitingInput, "", s.lastText)
	s.mu.Unlock()
	// An earlier start error is cleared once the CLI stays up a while, so a
	// CLI that dies right away keeps showing why.
	upTimer := time.AfterFunc(10*time.Second, func() {
		s.mu.Lock()
		s.startErr = ""
		s.mu.Unlock()
		if hadErr {
			s.push(Event{Type: EventInfo, Info: &Info{}})
		}
	})
	defer upTimer.Stop()
	started := time.Now()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for ev := range d.Events() {
			s.handle(ev)
		}
	}()
	for {
		select {
		case <-ctx.Done():
			d.Close()
			<-done
			return ctx.Err()
		case <-done:
			err := d.Wait()
			s.mu.Lock()
			s.driver, s.running, s.turn = nil, false, ""
			s.setActivity(runner.ActivityExited, "", "")
			if time.Since(started) < 10*time.Second {
				msg := "the agent CLI stopped right after starting"
				if err != nil {
					msg += ": " + err.Error()
				}
				s.startErr = msg
				s.setActivity(runner.ActivityError, msg, "")
			}
			startErr := s.startErr
			s.mu.Unlock()
			if startErr != "" {
				s.push(Event{Type: EventInfo, Info: &Info{}, Error: startErr})
			}
			return err
		case <-s.wake:
			if s.dispatch(ctx, d) {
				return s.stopIdle(d, done)
			}
		case <-time.After(2 * time.Second):
			if s.dispatch(ctx, d) {
				return s.stopIdle(d, done)
			}
		}
	}
}

// stopIdle stops the CLI between turns so that it can start over.
func (s *Session) stopIdle(d Driver, done <-chan struct{}) error {
	s.mu.Lock()
	s.driver, s.running = nil, false
	s.lastAt = time.Now() // not idle: an input waits for the new process
	s.mu.Unlock()
	d.Close()
	<-done
	_ = d.Wait()
	s.mu.Lock()
	s.turn = ""
	s.mu.Unlock()
	s.kick(s.wake)
	return errStartOver
}

// startOver reports whether the CLI has to start over before it gets p: a
// fresh run needs a conversation without turns, any other input the kept one
// (when the run the CLI was started over for was cancelled, or p went before
// it). Stopping the CLI would end what the agent left running in the
// background, so with that a fresh run continues the conversation instead.
// s.mu is held.
func (s *Session) startOver(p Pending) bool {
	if p.Fresh {
		return !s.blank && s.background == 0
	}
	return s.renew
}

// dispatch sends the next input when the agent is idle. It reports true,
// with the input still queued and unclaimed, when the CLI has to start over
// first.
func (s *Session) dispatch(ctx context.Context, d Driver) bool {
	for {
		s.mu.Lock()
		if s.turn != "" || len(s.queue) == 0 {
			s.mu.Unlock()
			return false
		}
		p := s.queue[0]
		if p.Fresh && !s.blank && time.Since(s.backgroundEnd) < backgroundSettle {
			s.mu.Unlock()
			return false // the next tick looks again
		}
		if s.startOver(p) {
			s.renew = p.Fresh
			s.mu.Unlock()
			s.Log.Info("starting the agent CLI over", "input", p.ID, "fresh", p.Fresh)
			return true
		}
		s.queue = s.queue[1:]
		s.mu.Unlock()
		if p.Claim && s.ClaimInput != nil {
			cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			ok, err := s.ClaimInput(cctx, p.ID)
			cancel()
			if err != nil {
				s.Log.Debug("cannot claim an input", "id", p.ID, "err", err)
				// No answer from the hub: try again later.
				s.mu.Lock()
				s.queue = append([]Pending{p}, s.queue...)
				s.mu.Unlock()
				return false
			}
			if !ok {
				s.Log.Debug("input no longer queued in the hub", "id", p.ID)
				continue // edited or cancelled meanwhile
			}
		}
		if p.Source == SourceChat {
			// The hub has no message for it yet: show what the agent got.
			s.push(Event{Type: EventItem, Item: &Item{Key: "input:" + p.ID, Kind: KindUser, Status: StatusDone, Text: p.Text, Source: p.Source}})
		}
		if block := s.memoryBlock(); block != "" {
			p.Text = block + p.Text
		}
		s.mu.Lock()
		if s.renew {
			// From here on the new conversation is the kept one, whatever
			// happens to the CLI or the runner during the turn. Adopted: a
			// restart must not look for an earlier one and find the old.
			st := s.load()
			st.Ref, st.Adopted = s.newRef, true
			s.save(st)
			s.renew = false
		}
		s.turn = "pending"
		s.current = p
		s.current.Fresh = p.Fresh && s.blank
		if p.OnSent != nil {
			s.turnSent = append(s.turnSent, p.OnSent)
		}
		s.mu.Unlock()
		if err := d.Send(p.Input); err != nil {
			s.mu.Lock()
			if s.turn == "pending" {
				s.turn = ""
			}
			if errors.Is(err, ErrBusy) {
				// The agent started a turn of its own meanwhile: send it next.
				p.Claim = false
				s.queue = append([]Pending{p}, s.queue...)
			} else {
				s.Log.Warn("cannot send an input to the agent", "err", err)
			}
			s.mu.Unlock()
		}
		return false
	}
}

// handle keeps track of the turn and forwards the event.
func (s *Session) handle(ev Event) {
	s.mu.Lock()
	s.lastAt = time.Now()
	if ev.Turn != "" {
		ev.Turn = s.prefix + ev.Turn
	}
	switch ev.Type {
	case EventTurnStarted:
		s.turn = ev.Turn
		s.blank = false
		ev.Fresh = s.current.Fresh && slices.Contains(ev.Inputs, s.current.ID)
		s.joined = nil
		s.text = map[string]*strings.Builder{}
		s.tools = map[string]string{}
		s.setActivity(runner.ActivityThinking, "", "")
		if s.KeepAlive != nil {
			go s.keepAlive(s.turn)
		}
		sent := s.turnSent
		s.turnSent = nil
		defer func() {
			for _, fn := range sent {
				go fn()
			}
		}()
	case EventItem:
		it := ev.Item
		switch it.Kind {
		case KindText, KindThinking:
			b := s.text[it.Key]
			if b == nil {
				b = &strings.Builder{}
				s.text[it.Key] = b
			}
			if it.Delta {
				b.WriteString(it.Text)
			} else if it.Text != "" {
				b.Reset()
				b.WriteString(it.Text)
			}
			// A finished item always carries its whole text, so the hub
			// never depends on every delta arriving.
			if it.Status != StatusRunning {
				cp := *it
				cp.Text, cp.Delta = b.String(), false
				ev.Item = &cp
				if it.Kind == KindText && it.Parent == "" {
					s.lastText = cp.Text
				}
			}
		case KindTool:
			if it.Status == StatusRunning {
				title := ""
				if it.Tool != nil {
					title = firstNonEmpty(it.Tool.Title, it.Tool.Name)
				}
				if title != "" || s.tools[it.Key] == "" {
					s.tools[it.Key] = title
				}
			} else {
				delete(s.tools, it.Key)
			}
		}
		if s.turn != "" && len(s.requests) == 0 {
			if len(s.tools) > 0 {
				detail := ""
				for _, t := range s.tools {
					detail = t
				}
				s.setActivity(runner.ActivityTool, detail, "")
			} else {
				s.setActivity(runner.ActivityThinking, "", "")
			}
		}
	case EventTurnEnded:
		s.turn = ""
		s.requests = nil
		switch ev.Status {
		case StatusFailed:
			s.setActivity(runner.ActivityError, ev.Error, "")
		default:
			s.setActivity(runner.ActivityWaitingInput, "", s.lastText)
		}
	case EventInfo:
		if ev.Info != nil && ev.Info.Ref != "" {
			if s.renew {
				s.newRef = ev.Info.Ref // kept once its first turn begins
			} else {
				s.saveRef(ev.Info.Ref)
			}
		}
		if ev.Info != nil && ev.Info.Model != "" {
			s.model = ev.Info.Model
		}
	case EventBackground:
		if s.background > 0 && len(ev.Background) == 0 {
			s.backgroundEnd = time.Now()
		}
		s.background = len(ev.Background)
	case EventRequest:
		if ev.Request != nil {
			if s.requests == nil {
				s.requests = map[string]string{}
			}
			s.requests[ev.Request.ID] = firstNonEmpty(ev.Request.Title, "Waiting for you")
			s.setActivity(runner.ActivityNeedsPermission, s.requests[ev.Request.ID], "")
		}
	case EventRequestDone:
		if ev.Request != nil {
			delete(s.requests, ev.Request.ID)
			if len(s.requests) == 0 && s.turn != "" {
				s.setActivity(runner.ActivityThinking, "", "")
			}
		}
	}
	s.mu.Unlock()
	if ev.Type == EventTurnEnded {
		s.kick(s.wake)
	}
	s.push(ev)
}

// push queues an event for the hub.
func (s *Session) push(ev Event) {
	s.mu.Lock()
	s.outbox = append(s.outbox, ev)
	// Without the hub for a long time: drop streamed deltas first, the
	// finished items carry the whole text.
	if len(s.outbox) > 20000 {
		kept := s.outbox[:0]
		for _, e := range s.outbox {
			if e.Type == EventItem && e.Item != nil && e.Item.Delta {
				continue
			}
			kept = append(kept, e)
		}
		s.outbox = kept
		if len(s.outbox) > 20000 {
			s.outbox = s.outbox[len(s.outbox)-20000:]
		}
	}
	s.mu.Unlock()
	s.kick(s.flush)
}

// sender batches events to the hub: at most every 100 ms, retrying while
// the hub is not connected.
//
// A batch the hub answers with an error is not retried as is forever: one
// event the hub cannot store (it once was a NUL byte Postgres rejects) would
// otherwise hold back everything after it, and the session's view stalls.
// The batch is halved until the failing event is alone; that event is
// dropped only once the event after it goes through on its own, which
// shows the hub works and that one event is the problem. When everything
// fails (the hub's database is down) nothing is dropped: the sender backs
// off and keeps trying.
func (s *Session) sender(ctx context.Context) {
	const maxBatch = 500
	limit := maxBatch
	backoff := time.Duration(0)
	for {
		wait := time.Second
		if backoff > wait {
			wait = backoff
		}
		select {
		case <-ctx.Done():
			return
		case <-s.flush:
			if backoff > 0 {
				// Rejections back off on the timer only, not on new events.
				select {
				case <-ctx.Done():
					return
				case <-time.After(backoff):
				}
			}
		case <-time.After(wait):
		}
		time.Sleep(100 * time.Millisecond)
		for {
			s.mu.Lock()
			n := min(len(s.outbox), limit)
			batch := append([]Event(nil), s.outbox[:n]...)
			var next []Event
			if n == 1 && len(s.outbox) > 1 {
				next = []Event{s.outbox[1]}
			}
			s.mu.Unlock()
			if n == 0 || s.Send == nil {
				break
			}
			err := s.send(ctx, batch)
			if err == nil {
				s.mu.Lock()
				s.outbox = s.outbox[n:]
				s.mu.Unlock()
				limit, backoff = maxBatch, 0
				continue
			}
			var he *runner.HubError
			if !errors.As(err, &he) {
				break // no hub: the next tick tries again
			}
			if n > 1 {
				limit = n / 2 // find the event the hub refuses
				continue
			}
			// The first event alone is refused. If the one after it goes
			// through, the hub works and that event is the problem.
			if next != nil && s.send(ctx, next) == nil {
				s.logger().Warn("dropping an event the hub refuses", "type", batch[0].Type, "turn", batch[0].Turn, "err", he.Msg)
				s.mu.Lock()
				s.outbox = s.outbox[2:]
				s.mu.Unlock()
				limit, backoff = maxBatch, 0
				continue
			}
			backoff = min(max(2*backoff, 2*time.Second), 30*time.Second)
			s.logger().Debug("the hub refuses events, backing off", "err", he.Msg, "backoff", backoff)
			break
		}
	}
}

func (s *Session) send(ctx context.Context, events []Event) error {
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return s.Send(sctx, events)
}

func (s *Session) logger() *slog.Logger {
	if s.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.Log
}

type state struct {
	Ref   string `json:"ref"`
	Model string `json:"model,omitempty"`
	// Adopted is set once an earlier CLI conversation was looked for.
	Adopted bool `json:"adopted,omitempty"`
}

func (s *Session) load() state {
	var st state
	if s.StateFile == "" {
		return st
	}
	if b, err := os.ReadFile(s.StateFile); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	return st
}

func (s *Session) save(st state) {
	if s.StateFile == "" {
		return
	}
	b, _ := json.Marshal(st)
	_ = os.MkdirAll(filepath.Dir(s.StateFile), 0o700)
	tmp := s.StateFile + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, s.StateFile)
	}
}

func (s *Session) loadRef() string { return s.load().Ref }

func (s *Session) saveRef(ref string) {
	st := s.load()
	if st.Ref == ref {
		return
	}
	st.Ref = ref
	s.save(st)
}
