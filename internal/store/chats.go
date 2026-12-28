package store

import (
	"context"
	"time"
)

// Chat is a group of the owner's sessions talking to each other and to the
// owner, like a group chat.
type Chat struct {
	ID          string
	OwnerID     string
	Name        string
	Description string
	// Muted chats deliver nothing to their agents.
	Muted     bool
	CreatedAt time.Time
	UpdatedAt time.Time
	// NoNotifications keeps the hub from sending push notifications about
	// what agents write in the chat; the chat itself goes on as before.
	NoNotifications bool
	// ProjectID is the owner's project the chat is listed in; empty for
	// none. Set on Create, changed only by SetProject.
	ProjectID string
	// DirectKey marks a direct chat between two sessions, made by the hub
	// when one messages the other: their ids, sorted and joined with ":"
	// (DirectKey). Empty for a chat the owner made. Set on Create.
	DirectKey string
}

// DirectKey is the DirectKey of the direct chat between two sessions.
func DirectKey(a, b string) string {
	if b < a {
		a, b = b, a
	}
	return a + ":" + b
}

// ChatMember is a session in a chat.
type ChatMember struct {
	ChatID    string
	SessionID string
	// Muted members get nothing delivered, and their messages are not
	// delivered to other agents.
	Muted   bool
	AddedAt time.Time
}

// ChatMessage is one message. AuthorSession is empty for the owner.
type ChatMessage struct {
	ID            int64
	ChatID        string
	AuthorSession string
	// AuthorName is the author's session name when the message was posted,
	// shown once the session is gone.
	AuthorName string
	Text       string
	// Mentions are the session ids @mentioned (or replied to).
	Mentions []string
	// Everyone is set by @everyone: every agent is asked to answer.
	Everyone    bool
	ReplyTo     int64
	Attachments []ChatAttachment
	// Turn is the conversation turn an agent's message came from.
	Turn      string
	CreatedAt time.Time
}

// ChatAttachment describes an image of a message; the bytes are fetched
// separately (Chats.Attachment).
type ChatAttachment struct {
	ID          string `json:"id"`
	MessageID   int64  `json:"-"`
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	Size        int    `json:"size"`
	// Expired: the attachment's data was removed for its age.
	Expired bool `json:"expired,omitempty"`
}

// NewAttachment is an image to store with a new message.
type NewAttachment struct {
	Name        string
	ContentType string
	Data        []byte
}

// Delivery states of a message to a session.
const (
	DeliveryQueued    = "queued"
	DeliveryDelivered = "delivered"
)

// ChatDelivery is where a message stands for one recipient.
type ChatDelivery struct {
	MessageID int64
	SessionID string
	State     string
}

// OwnerReader is the reader id of the chat's owner in read markers.
const OwnerReader = "owner"

// Chats is the chat aggregate. Ownership is checked by the service.
type Chats interface {
	Create(ctx context.Context, c *Chat) error
	Get(ctx context.Context, id string) (*Chat, error)
	// Direct returns an owner's direct chat with the given DirectKey
	// (ErrNotFound when there is none yet).
	Direct(ctx context.Context, ownerID, key string) (*Chat, error)
	List(ctx context.Context, ownerID string) ([]*Chat, error)
	// Update replaces name, description, muted and notifications.
	Update(ctx context.Context, c *Chat) error
	// SetProject moves a chat into one of its owner's projects ("" takes it
	// out). ErrNotFound when the chat does not exist or the project is not
	// its owner's.
	SetProject(ctx context.Context, id, projectID string) error
	Delete(ctx context.Context, id string) error

	// AddMember is ErrConflict when the session is in the chat already.
	AddMember(ctx context.Context, chatID, sessionID string) error
	RemoveMember(ctx context.Context, chatID, sessionID string) error
	SetMemberMuted(ctx context.Context, chatID, sessionID string, muted bool) error
	Members(ctx context.Context, chatID string) ([]*ChatMember, error)
	// ChatsOf lists the ids of the chats a session is in.
	ChatsOf(ctx context.Context, sessionID string) ([]string, error)

	// Post stores m with its attachments and queues it for every session
	// in deliverTo, in one transaction. It fills m.ID, m.CreatedAt and
	// m.Attachments.
	Post(ctx context.Context, m *ChatMessage, files []NewAttachment, deliverTo []string) error
	// Messages returns up to limit messages, oldest first: the newest ones
	// before id `before` (0: the newest), or with after > 0 the oldest ones
	// after id `after`.
	Messages(ctx context.Context, chatID string, before, after int64, limit int) ([]*ChatMessage, error)
	Message(ctx context.Context, id int64) (*ChatMessage, error)
	// Attachment returns an image's description, chat and bytes
	// (ErrNotFound for an expired one, as from AttachmentInfo).
	Attachment(ctx context.Context, id string) (*ChatAttachment, string, []byte, error)
	// AttachmentInfo returns an attachment's description and chat, without
	// its bytes (Size is their length).
	AttachmentInfo(ctx context.Context, id string) (*ChatAttachment, string, error)
	// ReadAttachment returns up to n bytes of an attachment from off.
	ReadAttachment(ctx context.Context, id string, off, n int64) ([]byte, error)
	// ExpireAttachments removes the data of the attachments of messages
	// posted before the given time and marks them as expired. It returns
	// how many attachments and bytes that were.
	ExpireAttachments(ctx context.Context, before time.Time) (int, int64, error)
	// AttachmentBytes is the total size of an owner's files that still
	// have their data.
	AttachmentBytes(ctx context.Context, ownerID string) (int64, error)

	// Queued lists the messages still to be delivered to a session, oldest first.
	Queued(ctx context.Context, sessionID string) ([]*ChatMessage, error)
	MarkDelivered(ctx context.Context, sessionID string, messageIDs []int64) error
	Deliveries(ctx context.Context, messageIDs []int64) ([]ChatDelivery, error)

	// SetRead moves a reader's marker forward to lastID (never back).
	SetRead(ctx context.Context, chatID, reader string, lastID int64) error
	Read(ctx context.Context, chatID, reader string) (int64, error)
	// Unread counts messages after the reader's marker not written by it
	// (reader OwnerReader or a session id).
	Unread(ctx context.Context, chatID, reader string) (int, error)
}
