package session

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/dseif0x/agents-operator/internal/runner/convo"
	"github.com/dseif0x/agents-operator/internal/store"
)

func TestChatView(t *testing.T) {
	ctx := context.Background()
	svc, _, u := newService(t)
	if svc.Broker == nil {
		svc.Broker = NewBroker()
	}
	sess, err := svc.Create(ctx, u, CreateRequest{Name: "impl", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	events, cancel := svc.Broker.Subscribe(u.ID)
	defer cancel()
	item := func(it convo.Item) convo.Event { return convo.Event{Type: convo.EventItem, Turn: "t1", Item: &it} }
	tool := func(key, name, parent string) convo.Event {
		return item(convo.Item{Key: key, Kind: convo.KindTool, Status: convo.StatusDone, Parent: parent, Tool: &convo.Tool{Name: name, Kind: "task", Title: "title " + key, Input: `{"todos":[]}`, Output: "long output"}})
	}
	if err := svc.ApplyEvents(ctx, sess, []convo.Event{
		{Type: convo.EventTurnStarted, Turn: "t1"},
		item(convo.Item{Key: "think", Kind: convo.KindThinking, Status: convo.StatusDone, Text: "hmm"}),
		tool("agent", "Task", ""),
		tool("todo", "TodoWrite", ""),
		tool("sub1", "Bash", "agent"),
		tool("subtodo", "TodoWrite", "agent"),
		item(convo.Item{Key: "subtext", Kind: convo.KindText, Status: convo.StatusDone, Text: "sub says", Parent: "agent"}),
		item(convo.Item{Key: "answer", Kind: convo.KindText, Status: convo.StatusDone, Text: "done"}),
	}); err != nil {
		t.Fatal(err)
	}

	var sub *store.SubSteps
	for len(events) > 0 {
		if ev := <-events; ev.Type == "substeps" && ev.ID == sess.ID && ev.Key == "agent" {
			sub = ev.Sub
		}
	}
	if sub == nil || sub.Steps != 2 {
		t.Fatalf("substeps event = %+v", sub)
	}

	type view struct {
		Text string      `json:"text"`
		Slim bool        `json:"slim"`
		Tool *convo.Tool `json:"tool"`
	}
	byKey := func(items []*store.ConvItem) map[string]view {
		out := map[string]view{}
		for _, it := range items {
			var v view
			_ = json.Unmarshal(it.Data, &v)
			out[it.Key] = v
		}
		return out
	}
	check := func(items []*store.ConvItem) {
		t.Helper()
		got := byKey(items)
		if len(got) != 4 {
			t.Fatalf("items = %v", got)
		}
		if a := got["agent"]; !a.Slim || a.Tool.Input != "" || a.Tool.Output != "" || a.Tool.Title != "title agent" {
			t.Errorf("agent = %+v", a)
		}
		if v := got["think"]; !v.Slim || v.Text != "" {
			t.Errorf("thinking = %+v", v)
		}
		if v := got["todo"]; v.Slim || v.Tool.Input == "" {
			t.Errorf("a task list lost its input: %+v", v)
		}
		if v := got["answer"]; v.Slim || v.Text != "done" {
			t.Errorf("answer = %+v", v)
		}
		for _, it := range items {
			if (it.Sub != nil) != (it.Key == "agent") {
				t.Errorf("%s has sub %+v", it.Key, it.Sub)
			}
		}
	}
	items, more, err := svc.ChatItems(ctx, u.ID, sess.ID, 0, 0)
	if err != nil || more {
		t.Fatalf("more=%v, %v", more, err)
	}
	check(items)
	if items, err = svc.ChatTurn(ctx, u.ID, sess.ID, "t1"); err != nil {
		t.Fatal(err)
	}
	check(items)

	if items, err = svc.SubAgentItems(ctx, u.ID, sess.ID, "agent"); err != nil || len(items) != 3 {
		t.Fatalf("sub-agent items = %d, %v", len(items), err)
	}
	// The stored item keeps what the view leaves out.
	it, err := svc.Item(ctx, u.ID, sess.ID, "agent")
	if err != nil {
		t.Fatal(err)
	}
	if v := byKey([]*store.ConvItem{it})["agent"]; v.Slim || v.Tool.Output != "long output" {
		t.Fatalf("whole item = %+v", v)
	}

	// Another owner sees none of it.
	if _, _, err := svc.ChatItems(ctx, store.NewID(), sess.ID, 0, 0); err == nil {
		t.Error("another user read the chat")
	}
	if _, err := svc.Item(ctx, store.NewID(), sess.ID, "agent"); err == nil {
		t.Error("another user read an item")
	}
	if _, err := svc.SubAgentItems(ctx, store.NewID(), sess.ID, "agent"); err == nil {
		t.Error("another user read a sub-agent")
	}
}
