package store

import (
	"context"
	"encoding/json"
	"time"
)

// MainThread is a session's main conversation.
const MainThread = "main"

// Input states.
const (
	InputQueued    = "queued"
	InputSent      = "sent"
	InputCancelled = "cancelled"
)

// ConvItem is one item of a conversation (docs/design/conversations.md):
// a message given to the agent, a piece of its answer, a tool call, an
// error. Data holds the kind's fields as JSON.
type ConvItem struct {
	ID        int64           `json:"id"`
	SessionID string          `json:"session_id"`
	Thread    string          `json:"thread"`
	Turn      string          `json:"turn,omitempty"`
	Key       string          `json:"key"`
	Kind      string          `json:"kind"`
	Status    string          `json:"status"`
	Data      json.RawMessage `json:"data"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
	// Sub counts the steps of the sub-agent this tool call started. Only
	// the chat view (Service.ChatItems) fills it in; it is not stored.
	Sub *SubSteps `json:"sub,omitempty"`
}

// SubSteps sums up the items a sub-agent left under its tool call.
type SubSteps struct {
	// Steps is the number of tool calls, Running the items still running.
	Steps   int `json:"steps"`
	Running int `json:"running,omitempty"`
	// UpdatedAt is the last change of any of them.
	UpdatedAt time.Time `json:"updated_at"`
}

// MaxChatRows bounds a ChatPage: a page has fewer messages when the agent
// took more steps than this between them.
const MaxChatRows = 500

// ConvInput is a message from the owner until the agent takes it.
type ConvInput struct {
	ID        string
	SessionID string
	Thread    string
	Text      string
	Source    string
	// Fresh: the agent CLI starts a new conversation for this input.
	Fresh     bool
	State     string
	CreatedAt time.Time
	SentAt    *time.Time
	Files     []ConvFile
}

// ConvFile is a file that comes with an input; Data is only loaded by
// GetFile.
type ConvFile struct {
	ID          string `json:"id"`
	InputID     string `json:"-"`
	SessionID   string `json:"-"`
	OwnerID     string `json:"-"`
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	Size        int    `json:"size"`
	// Expired: the file's data was removed for its age (Files.Expire).
	Expired bool   `json:"expired,omitempty"`
	Data    []byte `json:"-"`
}

// Conversations is the conversation aggregate.
type Conversations interface {
	// UpsertItem inserts the item of (session, thread, key) or replaces its
	// turn, kind, status and data; it returns the stored row.
	UpsertItem(ctx context.Context, it *ConvItem) (*ConvItem, error)
	GetItem(ctx context.Context, sessionID, thread, key string) (*ConvItem, error)
	DeleteItem(ctx context.Context, sessionID, thread, key string) error
	// ListItems returns up to limit items before the id before (0: the
	// newest), oldest first.
	ListItems(ctx context.Context, sessionID, thread string, before int64, limit int) ([]*ConvItem, error)
	// ChatPage returns the items before the id before (0: the newest) up to
	// and including the limit-th message, oldest first, and whether there
	// are older ones. The main agent's tool calls and thinking come along
	// without counting as messages; a sub-agent's items are left out.
	ChatPage(ctx context.Context, sessionID, thread string, before int64, limit int) ([]*ConvItem, bool, error)
	// ChildItems returns the items of a sub-agent (the key of its tool
	// call), oldest first.
	ChildItems(ctx context.Context, sessionID, thread, parent string) ([]*ConvItem, error)
	// SubSteps sums up the sub-agents with the given tool call keys; keys
	// without items are missing from the result.
	SubSteps(ctx context.Context, sessionID, thread string, parents []string) (map[string]*SubSteps, error)
	// TurnItems returns the items of a turn, oldest first.
	TurnItems(ctx context.Context, sessionID, thread, turn string) ([]*ConvItem, error)
	// RunningItems returns the items of a turn still running.
	RunningItems(ctx context.Context, sessionID, thread, turn string) ([]*ConvItem, error)

	// AddInput stores a queued input with its files.
	AddInput(ctx context.Context, in *ConvInput) error
	GetInput(ctx context.Context, sessionID, id string) (*ConvInput, error)
	// QueuedInputs lists the queued inputs, oldest first, with their files
	// (without data).
	QueuedInputs(ctx context.Context, sessionID string) ([]*ConvInput, error)
	// UpdateInput replaces the text of a queued input (ErrConflict when it
	// is no longer queued).
	UpdateInput(ctx context.Context, sessionID, id, text string) (*ConvInput, error)
	// SetInputState moves a queued input to state; it reports false when the
	// input was not queued any more.
	SetInputState(ctx context.Context, sessionID, id, state string) (bool, error)
	// AddFile stores a file of no input (one the agent shares or reads).
	AddFile(ctx context.Context, f *ConvFile) error
	// ExpireFiles removes the data of the files created before the given
	// time and marks them, and the items that show them, as expired. It
	// returns how many files and bytes that were.
	ExpireFiles(ctx context.Context, before time.Time) (int, int64, error)
	// GetFile returns a file with its data (ErrNotFound for an expired one,
	// as from FileInfo and ReadFile).
	GetFile(ctx context.Context, sessionID, id string) (*ConvFile, error)
	// FileInfo returns a file without its data (Size is the data's length).
	FileInfo(ctx context.Context, sessionID, id string) (*ConvFile, error)
	// ReadFile returns up to n bytes of a file's data from off: serving a
	// file never loads all of it (a video player's range requests come
	// several at a time).
	ReadFile(ctx context.Context, id string, off, n int64) ([]byte, error)
}
