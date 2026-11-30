package session

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"github.com/dseif0x/agents-operator/internal/push"
	"github.com/dseif0x/agents-operator/internal/runner"
	"github.com/dseif0x/agents-operator/internal/runner/convo"
	"github.com/dseif0x/agents-operator/internal/store"
)

type fakePusher struct {
	mu   sync.Mutex
	sent []push.Notification
}

func (f *fakePusher) Notify(_ string, n push.Notification) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, n)
}

func TestChatPush(t *testing.T) {
	svc, u, ss, c := chatFixture(t)
	fp := &fakePusher{}
	svc.Push = fp
	ctx := context.Background()
	if _, err := svc.PostChatMessage(ctx, u, c.ID, "owner speaking", 0, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AgentPost(ctx, ss[1], c.ID, "## Done\n**LGTM**, merged `fix/x`.", 0, nil, ""); err != nil {
		t.Fatal(err)
	}
	if len(fp.sent) != 1 {
		t.Fatalf("sent = %+v", fp.sent)
	}
	n := fp.sent[0]
	if n.Title != "launch · review" || n.Body != "Done LGTM, merged fix/x." || n.URL != "/chats/"+c.ID || n.Tag != "chat-"+c.ID {
		t.Fatalf("notification = %+v", n)
	}
}

func TestActivityPush(t *testing.T) {
	svc, _, u := newService(t)
	fp := &fakePusher{}
	svc.Push = fp
	sess, _ := svc.Create(context.Background(), u, CreateRequest{Name: "impl", Agent: "claude"})
	live := func(state, detail string) *Live {
		return &Live{Status: runner.Status{Activity: &runner.Activity{State: state, Detail: detail}}}
	}
	svc.notifyActivity(sess, live(runner.ActivityThinking, ""), live(runner.ActivityNeedsPermission, "Bash: rm -rf build"))
	svc.notifyActivity(sess, live(runner.ActivityNeedsPermission, ""), live(runner.ActivityNeedsPermission, "Bash: rm -rf build")) // no change
	svc.notifyActivity(sess, live(runner.ActivityTool, ""), live(runner.ActivityWaitingInput, ""))                                 // not notified
	svc.notifyActivity(sess, &Live{}, live(runner.ActivityError, "authentication_failed"))
	if len(fp.sent) != 2 || fp.sent[0].Title != "impl needs you" || fp.sent[0].Body != "Bash: rm -rf build" || fp.sent[0].URL != "/sessions/"+sess.ID ||
		fp.sent[1].Title != "impl hit an error" {
		t.Fatalf("sent = %+v", fp.sent)
	}
}

func TestConversationPush(t *testing.T) {
	svc, _, u := newService(t)
	fp := &fakePusher{}
	svc.Push = fp
	ctx := context.Background()
	sess, err := svc.Create(ctx, u, CreateRequest{Name: "impl", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	apply := func(evs ...convo.Event) {
		t.Helper()
		if err := svc.ApplyEvents(ctx, sess, evs); err != nil {
			t.Fatal(err)
		}
	}
	// A turn that ends: its last answer.
	apply(convo.Event{Type: convo.EventTurnStarted, Turn: "t1"},
		convo.Event{Type: convo.EventItem, Turn: "t1", Item: &convo.Item{Key: "a", Kind: convo.KindText, Status: convo.StatusDone, Text: "working on it"}},
		convo.Event{Type: convo.EventItem, Turn: "t1", Item: &convo.Item{Key: "sub", Kind: convo.KindText, Status: convo.StatusDone, Text: "sub-agent text", Parent: "tool1"}})
	apply(convo.Event{Type: convo.EventItem, Turn: "t1", Item: &convo.Item{Key: "b", Kind: convo.KindText, Status: convo.StatusDone, Text: "**Done**: tests pass."}})
	apply(convo.Event{Type: convo.EventTurnEnded, Turn: "t1", Status: convo.StatusDone})
	// A question, once even when the runner repeats it.
	req := &convo.Request{ID: "r1", Kind: "question", Questions: []convo.Question{{ID: "q", Question: "Which branch?"}}}
	apply(convo.Event{Type: convo.EventTurnStarted, Turn: "t2"}, convo.Event{Type: convo.EventRequest, Turn: "t2", Request: req})
	apply(convo.Event{Type: convo.EventRequest, Turn: "t2", Request: req})
	// Stopped by the owner: nothing.
	apply(convo.Event{Type: convo.EventTurnEnded, Turn: "t2", Status: convo.StatusInterrupted})
	// A turn for a chat message: the chat notifies.
	apply(convo.Event{Type: convo.EventTurnStarted, Turn: "t3", Inputs: []string{"chat-msg-7"}},
		convo.Event{Type: convo.EventItem, Turn: "t3", Item: &convo.Item{Key: "c", Kind: convo.KindText, Status: convo.StatusDone, Text: "replied in the chat"}},
		convo.Event{Type: convo.EventTurnEnded, Turn: "t3", Status: convo.StatusDone})
	// A failure.
	apply(convo.Event{Type: convo.EventTurnStarted, Turn: "t4"}, convo.Event{Type: convo.EventTurnEnded, Turn: "t4", Status: convo.StatusFailed, Error: "rate limited"})

	want := []push.Notification{
		{Title: "impl", Body: "Done: tests pass."},
		{Title: "impl needs you", Body: "Which branch?"},
		{Title: "impl hit an error", Body: "rate limited"},
	}
	if len(fp.sent) != len(want) {
		t.Fatalf("sent = %+v", fp.sent)
	}
	for i, w := range want {
		n := fp.sent[i]
		if n.Title != w.Title || n.Body != w.Body || n.URL != "/sessions/"+sess.ID || n.Tag != "session-"+sess.ID {
			t.Fatalf("notification %d = %+v, want %+v", i, n, w)
		}
	}
}

func TestAgentFiles(t *testing.T) {
	svc, _, u := newService(t)
	ctx := context.Background()
	sess, err := svc.Create(ctx, u, CreateRequest{Name: "impl", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	// A picture the agent read shows on its step.
	png := []byte("\x89PNG\r\n\x1a\nfake")
	if err := svc.ApplyEvents(ctx, sess, []convo.Event{{Type: convo.EventTurnStarted, Turn: "t1"},
		{Type: convo.EventItem, Turn: "t1", Item: &convo.Item{Key: "tool1", Kind: convo.KindTool, Status: convo.StatusDone, Tool: &convo.Tool{Output: "[image]"}, Files: []convo.File{{Name: "home.png", ContentType: "image/png", Data: png}}}}}); err != nil {
		t.Fatal(err)
	}
	it, err := svc.Store.Conversations().GetItem(ctx, sess.ID, "main", "tool1")
	if err != nil {
		t.Fatal(err)
	}
	var d ItemData
	_ = json.Unmarshal(it.Data, &d)
	if len(d.Files) != 1 || d.Files[0].Name != "home.png" {
		t.Fatalf("tool files = %+v", d.Files)
	}
	f, err := svc.OwnerInputFile(ctx, u.ID, sess.ID, d.Files[0].ID)
	if err != nil || string(f.Data) != string(png) {
		t.Fatalf("file = %+v, %v", f, err)
	}
	// Files the agent shares: an item of their own in the turn.
	res, err := svc.AgentShareFiles(ctx, sess, runner.ShareFileArgs{Turn: "t1", Text: "the build log", Files: []runner.UplinkFile{{Name: "build.log", ContentType: "text/plain; charset=utf-8", Data: []byte("ok\n")}}})
	if err != nil {
		t.Fatal(err)
	}
	if m := res.(map[string]any); m["shared"].([]string)[0] != "build.log" {
		t.Fatalf("result = %+v", res)
	}
	items, _ := svc.Store.Conversations().TurnItems(ctx, sess.ID, "main", "t1")
	var shared *ItemData
	for _, it := range items {
		if it.Kind == KindFiles {
			var d ItemData
			_ = json.Unmarshal(it.Data, &d)
			shared = &d
		}
	}
	if shared == nil || shared.Text != "the build log" || len(shared.Files) != 1 || shared.Files[0].ContentType != "text/plain; charset=utf-8" {
		t.Fatalf("shared = %+v", shared)
	}
	if _, err := svc.AgentShareFiles(ctx, sess, runner.ShareFileArgs{Files: []runner.UplinkFile{{Name: "empty"}}}); err == nil {
		t.Fatal("an empty file was shared")
	}
}

// A session with notifications off sends no push for anything it does. The
// conversation and what the UI hears of it are as before.
func TestSessionNotificationsOff(t *testing.T) {
	svc, _, u := newService(t)
	fp := &fakePusher{}
	svc.Push = fp
	ctx := context.Background()
	off, on := false, true
	loud, err := svc.Create(ctx, u, CreateRequest{Name: "loud", Agent: "claude"})
	if err != nil || !svc.View(loud).Notifications {
		t.Fatalf("notifications are on unless turned off: %+v, %v", loud, err)
	}
	sess, err := svc.Create(ctx, u, CreateRequest{Name: "impl", Agent: "claude", Notifications: &off})
	if err != nil || svc.View(sess).Notifications {
		t.Fatalf("created without notifications: %+v, %v", sess, err)
	}
	events, cancel := svc.Broker.Subscribe(u.ID)
	defer cancel()

	live := func(state, detail string) *Live {
		return &Live{Status: runner.Status{Activity: &runner.Activity{State: state, Detail: detail}}}
	}
	// Everything a session notifies about: a question, the end of a turn, a
	// failed turn, and for a terminal session a permission prompt and an
	// error. waiting reports whether the question was stored as pending
	// and announced to the UI.
	everything := func(sess *store.Session, n string) (waiting bool) {
		t.Helper()
		apply := func(evs ...convo.Event) {
			t.Helper()
			if err := svc.ApplyEvents(ctx, sess, evs); err != nil {
				t.Fatal(err)
			}
		}
		for len(events) > 0 {
			<-events
		}
		apply(convo.Event{Type: convo.EventTurnStarted, Turn: "t" + n},
			convo.Event{Type: convo.EventRequest, Turn: "t" + n, Request: &convo.Request{ID: "r" + n, Kind: "question", Questions: []convo.Question{{ID: "q", Question: "Which branch?"}}}})
		it, err := svc.Store.Conversations().GetItem(ctx, sess.ID, store.MainThread, "request:r"+n)
		waiting = err == nil && it.Status == "pending"
		announced := false
		for len(events) > 0 {
			if ev := <-events; ev.Type == "item" && ev.ID == sess.ID && ev.Item.Key == "request:r"+n && ev.Item.Status == "pending" {
				announced = true
			}
		}
		apply(convo.Event{Type: convo.EventItem, Turn: "t" + n, Item: &convo.Item{Key: "a" + n, Kind: convo.KindText, Status: convo.StatusDone, Text: "Done."}},
			convo.Event{Type: convo.EventTurnEnded, Turn: "t" + n, Status: convo.StatusDone})
		apply(convo.Event{Type: convo.EventTurnStarted, Turn: "f" + n}, convo.Event{Type: convo.EventTurnEnded, Turn: "f" + n, Status: convo.StatusFailed, Error: "rate limited"})
		svc.notifyActivity(sess, live(runner.ActivityThinking, ""), live(runner.ActivityNeedsPermission, "Bash: rm -rf build"))
		svc.notifyActivity(sess, &Live{}, live(runner.ActivityError, "authentication_failed"))
		return waiting && announced
	}

	if !everything(sess, "1") {
		t.Fatal("without notifications the question did not reach the conversation")
	}
	if len(fp.sent) != 0 {
		t.Fatalf("sent with notifications off: %+v", fp.sent)
	}
	// An edit that does not mention them keeps them off.
	sess, err = svc.Update(ctx, u, sess.ID, CreateRequest{Name: "impl2"})
	if err != nil || sess.Name != "impl2" || svc.View(sess).Notifications {
		t.Fatalf("after an edit: %+v, %v", sess, err)
	}
	everything(sess, "2")
	if len(fp.sent) != 0 {
		t.Fatalf("sent after an edit that kept them off: %+v", fp.sent)
	}
	// Another session of the same owner is not affected.
	if !everything(loud, "3") || len(fp.sent) != 5 {
		t.Fatalf("the other session sent %d: %+v", len(fp.sent), fp.sent)
	}
	// Turned on again, on a session that keeps running: the next events notify.
	fp.sent = nil
	if sess, err = svc.Update(ctx, u, sess.ID, CreateRequest{Name: "impl2", Notifications: &on}); err != nil || !svc.View(sess).Notifications {
		t.Fatalf("turned on: %+v, %v", sess, err)
	}
	if !everything(sess, "4") {
		t.Fatal("the question did not reach the conversation")
	}
	var titles []string
	for _, n := range fp.sent {
		titles = append(titles, n.Title)
	}
	if want := []string{"impl2 needs you", "impl2", "impl2 hit an error", "impl2 needs you", "impl2 hit an error"}; !slices.Equal(titles, want) {
		t.Fatalf("sent with notifications on = %q, want %q", titles, want)
	}
}

// A chat with notifications off sends no push for what agents write in it;
// the messages, their deliveries and the unread count are as before.
func TestChatNotificationsOff(t *testing.T) {
	svc, u, ss, c := chatFixture(t)
	fp := &fakePusher{}
	svc.Push = fp
	ctx := context.Background()
	off, on := false, true
	if !c.Notifications {
		t.Fatalf("notifications are on unless turned off: %+v", c)
	}
	if v, err := svc.UpdateChat(ctx, u, c.ID, ChatInput{Notifications: &off}); err != nil || v.Notifications || v.Muted {
		t.Fatalf("turned off: %+v, %v", v, err)
	}
	m, err := svc.AgentPost(ctx, ss[1], c.ID, "merged", 0, nil, "")
	if err != nil || len(m.Deliveries) != 2 {
		t.Fatalf("message = %+v, %v", m, err)
	}
	if len(fp.sent) != 0 {
		t.Fatalf("sent with notifications off: %+v", fp.sent)
	}
	if v, err := svc.GetChat(ctx, u, c.ID); err != nil || v.Unread != 1 || v.LastMessage == nil || v.LastMessage.Text != "merged" {
		t.Fatalf("chat = %+v, %v", v, err)
	}
	// A change that does not mention them keeps them off.
	name := "launch-2"
	if v, err := svc.UpdateChat(ctx, u, c.ID, ChatInput{Name: &name}); err != nil || v.Name != name || v.Notifications {
		t.Fatalf("renamed: %+v, %v", v, err)
	}
	if _, err := svc.AgentPost(ctx, ss[1], c.ID, "still quiet", 0, nil, ""); err != nil || len(fp.sent) != 0 {
		t.Fatalf("sent after a rename: %+v, %v", fp.sent, err)
	}
	// Another chat with the same agent is not affected, and one can be
	// created without notifications.
	other, err := svc.CreateChat(ctx, u, ChatInput{Name: &name, Members: []string{ss[1].ID}})
	if err != nil || !other.Notifications {
		t.Fatalf("another chat: %+v, %v", other, err)
	}
	if _, err := svc.AgentPost(ctx, ss[1], other.ID, "over here", 0, nil, ""); err != nil || len(fp.sent) != 1 || fp.sent[0].URL != "/chats/"+other.ID {
		t.Fatalf("the other chat sent %+v, %v", fp.sent, err)
	}
	if quiet, err := svc.CreateChat(ctx, u, ChatInput{Name: &name, Notifications: &off}); err != nil || quiet.Notifications {
		t.Fatalf("created without notifications: %+v, %v", quiet, err)
	}
	// Turned on again.
	if v, err := svc.UpdateChat(ctx, u, c.ID, ChatInput{Notifications: &on}); err != nil || !v.Notifications {
		t.Fatalf("turned on: %+v, %v", v, err)
	}
	if _, err := svc.AgentPost(ctx, ss[1], c.ID, "back", 0, nil, ""); err != nil || len(fp.sent) != 2 || fp.sent[1].URL != "/chats/"+c.ID {
		t.Fatalf("sent with notifications on again: %+v, %v", fp.sent, err)
	}
}
