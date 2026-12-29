package session

import (
	"context"
	"encoding/json"

	"github.com/dseif0x/agents-operator/internal/runner/convo"
	"github.com/dseif0x/agents-operator/internal/store"
)

// The chat view of a conversation. The stored items are everything the agent
// did; the chat shows messages with the steps folded between them. So a page
// is counted in messages, a sub-agent's steps are a number on its tool call,
// and a step comes without its input and output until someone opens it.

// Messages on a page of the chat view.
const (
	chatPage    = 60
	maxChatPage = 200
)

// itemParent is the tool call a sub-agent's item belongs to, else "".
func itemParent(it *store.ConvItem) string {
	var d struct {
		Parent string `json:"parent"`
	}
	_ = json.Unmarshal(it.Data, &d)
	return d.Parent
}

// slimItem returns a step without its bulk: a tool call's input and output,
// the text of a thought. "slim" in its data tells that there is more to
// fetch. Task lists stay whole, the chat draws them from their input or
// output.
func slimItem(it *store.ConvItem) *store.ConvItem {
	if it.Kind != convo.KindTool && it.Kind != convo.KindThinking {
		return it
	}
	// Raw fields, so what this code does not know passes through.
	var d map[string]json.RawMessage
	if json.Unmarshal(it.Data, &d) != nil {
		return it
	}
	cut := false
	drop := func(m map[string]json.RawMessage, k string) {
		if _, ok := m[k]; ok {
			delete(m, k)
			cut = true
		}
	}
	if it.Kind == convo.KindThinking {
		drop(d, "text")
	} else {
		var tool map[string]json.RawMessage
		var name string
		if json.Unmarshal(d["tool"], &tool) != nil || tool == nil {
			return it
		}
		_ = json.Unmarshal(tool["name"], &name)
		if name == "TodoWrite" || name == "plan" {
			return it
		}
		drop(tool, "input")
		drop(tool, "output")
		d["tool"] = mustJSON(tool)
	}
	if !cut {
		return it
	}
	d["slim"] = json.RawMessage("true")
	c := *it
	c.Data = mustJSON(d)
	return &c
}

// foldItems slims items and puts the sub-agents' counts on their tool calls.
func (s *Service) foldItems(ctx context.Context, sessionID string, items []*store.ConvItem) ([]*store.ConvItem, error) {
	var tools []string
	for _, it := range items {
		if it.Kind == convo.KindTool {
			tools = append(tools, it.Key)
		}
	}
	subs, err := s.Store.Conversations().SubSteps(ctx, sessionID, store.MainThread, tools)
	if err != nil {
		return nil, err
	}
	out := make([]*store.ConvItem, 0, len(items))
	for _, it := range items {
		it = slimItem(it)
		if sub := subs[it.Key]; sub != nil {
			c := *it
			c.Sub = sub
			it = &c
		}
		out = append(out, it)
	}
	return out, nil
}

// ChatItems returns a page of the chat view: up to limit messages before the
// id before (0: the newest) with the main agent's steps between them, and
// whether there are older ones.
func (s *Service) ChatItems(ctx context.Context, ownerID, id string, before int64, limit int) ([]*store.ConvItem, bool, error) {
	if _, err := s.Get(ctx, ownerID, id); err != nil {
		return nil, false, err
	}
	if limit <= 0 {
		limit = chatPage
	}
	items, more, err := s.Store.Conversations().ChatPage(ctx, id, store.MainThread, before, min(limit, maxChatPage))
	if err != nil {
		return nil, false, err
	}
	items, err = s.foldItems(ctx, id, items)
	return items, more, err
}

// ChatTurn returns the chat view of one turn.
func (s *Service) ChatTurn(ctx context.Context, ownerID, id, turn string) ([]*store.ConvItem, error) {
	all, err := s.TurnItems(ctx, ownerID, id, turn)
	if err != nil {
		return nil, err
	}
	var items []*store.ConvItem
	for _, it := range all {
		if itemParent(it) == "" {
			items = append(items, it)
		}
	}
	return s.foldItems(ctx, id, items)
}

// SubAgentItems returns the chat view of what a sub-agent did, by the key of
// the tool call that started it.
func (s *Service) SubAgentItems(ctx context.Context, ownerID, id, parent string) ([]*store.ConvItem, error) {
	if _, err := s.Get(ctx, ownerID, id); err != nil {
		return nil, err
	}
	items, err := s.Store.Conversations().ChildItems(ctx, id, store.MainThread, parent)
	if err != nil {
		return nil, err
	}
	return s.foldItems(ctx, id, items)
}

// Item returns one item whole.
func (s *Service) Item(ctx context.Context, ownerID, id, key string) (*store.ConvItem, error) {
	if _, err := s.Get(ctx, ownerID, id); err != nil {
		return nil, err
	}
	return s.Store.Conversations().GetItem(ctx, id, store.MainThread, key)
}

// publishSubSteps tells the owner's browsers the new counts of sub-agents.
// Best effort: a page that misses one has them right on its next load.
func (s *Service) publishSubSteps(ctx context.Context, sess *store.Session, parents []string) {
	if s.Broker == nil || len(parents) == 0 {
		return
	}
	subs, err := s.Store.Conversations().SubSteps(ctx, sess.ID, store.MainThread, parents)
	if err != nil {
		s.Log.Warn("cannot count a sub-agent's steps", "session", sess.ID, "err", err)
		return
	}
	for key, sub := range subs {
		s.Broker.Publish(sess.OwnerID, Event{Type: "substeps", ID: sess.ID, Key: key, Sub: sub})
	}
}
