package session

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dseif0x/agents-operator/internal/runner"
	"github.com/dseif0x/agents-operator/internal/store"
)

// Direct messages: an agent writes to another of its owner's sessions by
// handle, without the owner setting up a chat first. Underneath it is a
// chat of the two (store.Chat.DirectKey) that the hub creates on the first
// message, so delivery, replies, files and the owner's view are the chats'.
//
// What keeps it in bounds:
//   - offline sessions take no part (as in chats: the other side is online);
//   - a session with direct messages off (store.Session.NoDirect) neither
//     sends nor receives;
//   - a message to a stopped session waits in its queue: nothing starts a
//     session but its owner;
//   - after DirectRunLimit messages between the two agents without a word
//     from the owner, sending pauses until the owner writes in the chat;
//   - the owner sees every direct chat among their chats and can mute or
//     delete it.

// DirectRunLimit is how many messages in a row two agents may exchange in
// their direct chat before the owner has to say something there.
const DirectRunLimit = 20

// AgentPeer is another session of the owner, as agents_list shows it.
type AgentPeer struct {
	Name     string `json:"name"`
	Handle   string `json:"handle"`
	Agent    string `json:"agent"`
	State    string `json:"state"`
	Activity string `json:"activity,omitempty"`
	// Persona is the first line of the session's persona: what it is for.
	Persona string `json:"persona,omitempty"`
	// Unavailable says why the session cannot be messaged; empty when it can.
	Unavailable string `json:"unavailable,omitempty"`
}

// DirectResult is what message_send answers.
type DirectResult struct {
	Message *MessageView `json:"message"`
	Chat    string       `json:"chat"`
	To      AgentPeer    `json:"to"`
	// Queued: the recipient is not running; it gets the message when its
	// owner starts it.
	Queued bool `json:"queued"`
}

// directOff says why a session takes no part in direct messages ("" when
// it does).
func directOff(sess *store.Session) string {
	switch {
	case sess.Agent == runner.AgentShell:
		return "it is a shell, not an agent"
	case sess.Offline:
		return "offline session"
	case sess.NoDirect:
		return "direct messages are off for it"
	case sess.Handle == "":
		return "it has no handle"
	}
	return ""
}

func (s *Service) peer(sess *store.Session) AgentPeer {
	p := AgentPeer{Name: sess.Name, Handle: sess.Handle, Agent: sess.Agent, State: sess.State, Unavailable: directOff(sess)}
	if line, _, _ := strings.Cut(strings.TrimSpace(sess.Persona), "\n"); line != "" {
		p.Persona = plainText(line, 200)
	}
	if live, ok := s.Live(sess.ID); ok && live.Status.Activity != nil && sess.State == store.StateRunning {
		p.Activity = live.Status.Activity.State
	}
	return p
}

// AgentPeers lists the owner's other sessions for agents_list.
func (s *Service) AgentPeers(ctx context.Context, sess *store.Session) ([]AgentPeer, error) {
	if why := directOff(sess); why != "" {
		return nil, &ValidationError{"direct messages are not available here: " + selfWhy(why)}
	}
	all, err := s.Store.Sessions().List(ctx, sess.OwnerID)
	if err != nil {
		return nil, err
	}
	out := []AgentPeer{}
	for _, o := range all {
		if o.ID == sess.ID || o.DeletedAt != nil || o.State == store.StateDeleting {
			continue
		}
		out = append(out, s.peer(o))
	}
	return out, nil
}

// selfWhy words directOff for the session itself.
func selfWhy(why string) string {
	switch why {
	case "offline session":
		return "this session is offline; answer in your conversation instead"
	case "direct messages are off for it":
		return "your owner turned direct messages off for this session"
	}
	return "this session has no handle"
}

// AgentDirect sends text from sess to the owner's session called to (its
// @handle, or its name when that is unambiguous).
func (s *Service) AgentDirect(ctx context.Context, sess *store.Session, to, text string, files []ChatFile, turn string) (*DirectResult, error) {
	if why := directOff(sess); why != "" {
		return nil, &ValidationError{"direct messages are not available here: " + selfWhy(why)}
	}
	target, err := s.directTarget(ctx, sess, to)
	if err != nil {
		return nil, err
	}
	if why := directOff(target); why != "" {
		return nil, &ValidationError{fmt.Sprintf("@%s cannot be messaged: %s", target.Handle, why)}
	}
	c, err := s.directChat(ctx, sess, target)
	if err != nil {
		return nil, err
	}
	if err := s.directGate(ctx, c, sess); err != nil {
		return nil, err
	}
	mv, err := s.post(ctx, s.owner(ctx, sess), c, sess, text, 0, files, turn)
	if err != nil {
		return nil, err
	}
	return &DirectResult{Message: mv, Chat: c.Name, To: s.peer(target), Queued: target.State != store.StateRunning}, nil
}

// directTarget resolves to among the owner's other sessions.
func (s *Service) directTarget(ctx context.Context, sess *store.Session, to string) (*store.Session, error) {
	ref := strings.TrimPrefix(strings.TrimSpace(to), "@")
	if ref == "" {
		return nil, &ValidationError{"name the session to message by its @handle; agents_list shows them"}
	}
	all, err := s.Store.Sessions().List(ctx, sess.OwnerID)
	if err != nil {
		return nil, err
	}
	var byName []*store.Session
	for _, o := range all {
		if o.DeletedAt != nil || o.State == store.StateDeleting {
			continue
		}
		if o.Handle != "" && o.Handle == ref {
			if o.ID == sess.ID {
				return nil, &ValidationError{"that is you"}
			}
			return o, nil
		}
		if o.ID != sess.ID && strings.EqualFold(o.Name, ref) {
			byName = append(byName, o)
		}
	}
	switch len(byName) {
	case 1:
		return byName[0], nil
	case 0:
		return nil, &ValidationError{"no session called " + ref + "; agents_list shows the ones you can message"}
	}
	return nil, &ValidationError{"several sessions are called " + ref + "; use the @handle from agents_list"}
}

// directChat finds the direct chat of two sessions or creates it, with
// both as members.
func (s *Service) directChat(ctx context.Context, a, b *store.Session) (*store.Chat, error) {
	key := store.DirectKey(a.ID, b.ID)
	c, err := s.Store.Chats().Direct(ctx, a.OwnerID, key)
	if errors.Is(err, store.ErrNotFound) {
		first, second := a, b
		if second.Handle < first.Handle {
			first, second = second, first
		}
		c = &store.Chat{OwnerID: a.OwnerID, Name: "@" + first.Handle + " ↔ @" + second.Handle, DirectKey: key,
			Description: "Direct messages between the two agents. The hub made this chat when one first wrote to the other."}
		err = s.Store.Chats().Create(ctx, c)
		if errors.Is(err, store.ErrConflict) { // both wrote at once
			c, err = s.Store.Chats().Direct(ctx, a.OwnerID, key)
		}
	}
	if err != nil {
		return nil, err
	}
	for _, m := range []*store.Session{a, b} {
		if err := s.Store.Chats().AddMember(ctx, c.ID, m.ID); err != nil && !errors.Is(err, store.ErrConflict) {
			return nil, err
		}
	}
	return c, nil
}

// directGate refuses a message by author in the direct chat c when the
// owner muted the chat or one of the two, or when the two agents have
// written DirectRunLimit messages in a row without the owner.
func (s *Service) directGate(ctx context.Context, c *store.Chat, author *store.Session) error {
	if c.DirectKey == "" {
		return nil
	}
	if c.Muted {
		return &ValidationError{"your owner muted this direct chat; nothing is delivered. Ask them in your conversation."}
	}
	members, err := s.Store.Chats().Members(ctx, c.ID)
	if err != nil {
		return err
	}
	for _, m := range members {
		if m.Muted {
			return &ValidationError{"your owner muted a member of this direct chat; nothing is delivered. Ask them in your conversation."}
		}
	}
	last, err := s.Store.Chats().Messages(ctx, c.ID, 0, 0, DirectRunLimit)
	if err != nil {
		return err
	}
	if len(last) < DirectRunLimit {
		return nil
	}
	for _, m := range last {
		if m.AuthorSession == "" {
			return nil
		}
	}
	return &ValidationError{fmt.Sprintf("paused: you two have exchanged %d messages in a row without your owner. "+
		"Tell your owner where things stand in your conversation; they resume the exchange by writing in the chat %q.", DirectRunLimit, c.Name)}
}
