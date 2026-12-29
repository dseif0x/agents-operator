package session

import (
	"sync"

	"github.com/dseif0x/agents-operator/internal/store"
)

// Event is what the SSE endpoint streams to the UI.
type Event struct {
	// Type is "session" (changed), "deleted", "chat" (a chat changed;
	// Chat is nil when it was deleted), "chat_message" (a new message, or
	// its delivery state changed) or "project" (a project was created or
	// renamed; Project is nil when it was deleted, and then its sessions
	// and chats have no project any more).
	Type    string       `json:"type"`
	ID      string       `json:"id"`
	Session *View        `json:"session,omitempty"`
	Chat    *ChatView    `json:"chat,omitempty"`
	Message *MessageView `json:"message,omitempty"`
	Project *ProjectView `json:"project,omitempty"`
	// ParentID is where the contents of a deleted project went (type
	// "project" without Project); empty for no project.
	ParentID string `json:"parent_id,omitempty"`
	// Item is a conversation item that changed (type "item"; ID is the
	// session). Status "deleted" means it is gone.
	Item *store.ConvItem `json:"item,omitempty"`
	// Key and Sub: the steps of the sub-agent started by the tool call Key
	// changed (type "substeps"; ID is the session).
	Key string          `json:"key,omitempty"`
	Sub *store.SubSteps `json:"sub,omitempty"`
}

// Broker fans session events out to SSE subscribers, per owner.
type Broker struct {
	mu   sync.Mutex
	subs map[chan Event]string
}

// NewBroker returns an empty broker.
func NewBroker() *Broker { return &Broker{subs: map[chan Event]string{}} }

// Subscribe returns a channel of events for ownerID and a cancel func.
func (b *Broker) Subscribe(ownerID string) (<-chan Event, func()) {
	ch := make(chan Event, 64)
	b.mu.Lock()
	b.subs[ch] = ownerID
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		delete(b.subs, ch)
		b.mu.Unlock()
	}
}

// Publish delivers ev to every subscriber of ownerID. Slow subscribers
// miss events; the list page reloads on reconnect anyway.
func (b *Broker) Publish(ownerID string, ev Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch, owner := range b.subs {
		if owner != ownerID {
			continue
		}
		select {
		case ch <- ev:
		default:
		}
	}
}
