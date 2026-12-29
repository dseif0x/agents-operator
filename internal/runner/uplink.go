package runner

import "encoding/json"

// The uplink carries chat traffic between the hub and a runner. The hub
// opens it (GET UplinkPath with the runner token), so the network direction
// stays hub -> pod: a session pod never connects to the hub. Over it:
//
//   - the runner sends requests on behalf of its agent (the chat tools of
//     `agent-runner mcp`): {"id":1,"op":"chat_send","args":{...}}, answered
//     with {"id":1,"ok":true,"result":...} or {"id":1,"error":"..."};
//   - the hub pushes messages queued for the agent:
//     {"event":"deliver","deliveries":[...]}. The runner hands them to the
//     agent when it is idle and confirms with the "delivered" op; until
//     then the hub pushes them again on every (re)connect, and the runner
//     ignores ids it already has.
const UplinkPath = "/uplink"

// Uplink ops (runner -> hub).
const (
	OpChatsList = "chats_list"
	OpChatInfo  = "chat_info"
	OpChatRead  = "chat_read"
	OpChatSend  = "chat_send"
	// Direct messages: one agent to another session of its owner, without
	// a chat set up first.
	OpAgentsList  = "agents_list"  // -> the owner's other sessions
	OpMessageSend = "message_send" // MessageSendArgs
	OpAttachment  = "attachment"   // {"id":"<attachment id>"} -> UplinkFile
	OpDelivered   = "delivered"    // {"ids":[1,2]}

	// Conversation sessions (docs/design/conversations.md).
	OpEvents     = "events"      // {"events":[...]}: what the agent did
	OpInputClaim = "input_claim" // {"id":"<input id>"} -> {"ok":true} when it may be sent
	OpInputFile  = "input_file"  // {"id":"<file id>"} -> UplinkFile
	// Routine runs: the agent reports no news or a failure for the input it
	// works on. {"input":"<input id>","reason":"..."}
	OpRoutineNoUpdate = "routine_no_update"
	OpRoutineFailure  = "routine_report_failure"
	// Memories: {"text":"..."} / {"id":"<id prefix>"} / {}.
	OpMemorySave   = "memory_save"
	OpMemoryForget = "memory_forget"
	OpMemoryList   = "memory_list"
	// OpShareFile sends files to the owner in the conversation:
	// ShareFileArgs -> {"ok":true}.
	OpShareFile = "share_file"
)

// ShareFileArgs are the arguments of OpShareFile.
type ShareFileArgs struct {
	Files []UplinkFile `json:"files"`
	// Text is a caption for the files.
	Text string `json:"text,omitempty"`
	// Turn is the conversation turn the agent shares from.
	Turn string `json:"turn,omitempty"`
}

// MaxShareFile bounds a file the agent shares with the owner.
const MaxShareFile = 25 << 20

// Hub pushes.
const (
	// EventDeliver is the hub's push of queued chat messages.
	EventDeliver = "deliver"
	// EventInputs pushes the owner's queued messages to a conversation
	// session; the runner claims each before the agent gets it.
	EventInputs = "inputs"
	// EventInterrupt stops the running turn.
	EventInterrupt = "interrupt"
	// EventCancel drops queued inputs (IDs) the runner holds.
	EventCancel = "cancel"
	// EventRespond answers a request of the agent (RequestID, Response).
	EventRespond = "respond"
	// EventSetModel switches the agent's model (Model).
	EventSetModel = "set_model"
	// EventMemories replaces the agent's memories (Memories).
	EventMemories = "memories"
	// EventSendNow gives queued inputs (IDs) to the agent right away.
	EventSendNow = "send_now"
	// EventSkills replaces the skills the session gets (Skills): on every
	// connect and whenever the owner changes them. The runner writes them
	// where the CLIs look; Claude Code picks changes up while it runs.
	EventSkills = "skills"
	// EventBackground moves the agent's running foreground commands to the
	// background (Ctrl+B in Claude Code).
	EventBackground = "background"
)

// MemoryNote is one of the agent's memories.
type MemoryNote struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// ConvoResponse answers a permission (Option: allow, allow_always, deny) or
// a question (Answers by question id); convo.Response on the wire.
type ConvoResponse struct {
	Option  string            `json:"option,omitempty"`
	Answers map[string]string `json:"answers,omitempty"`
	Message string            `json:"message,omitempty"`
}

// UplinkFrame is one JSON text frame of the uplink, in either direction.
type UplinkFrame struct {
	ID     int64           `json:"id,omitempty"`
	Op     string          `json:"op,omitempty"`
	Args   json.RawMessage `json:"args,omitempty"`
	OK     bool            `json:"ok,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`

	Event      string         `json:"event,omitempty"`
	Deliveries []ChatDelivery `json:"deliveries,omitempty"`
	Inputs     []ConvoInput   `json:"inputs,omitempty"`
	IDs        []string       `json:"ids,omitempty"`
	RequestID  string         `json:"request_id,omitempty"`
	Response   *ConvoResponse `json:"response,omitempty"`
	Model      string         `json:"model,omitempty"`
	Memories   []MemoryNote   `json:"memories,omitempty"`
	// HasMemories marks a memories event (an empty list is one too).
	HasMemories bool       `json:"has_memories,omitempty"`
	Skills      []SkillDef `json:"skills,omitempty"`
	// HasSkills marks a skills event (an empty list is one too).
	HasSkills bool `json:"has_skills,omitempty"`
}

// ConvoInput is a message from the owner for a conversation session.
type ConvoInput struct {
	ID    string     `json:"id"`
	Text  string     `json:"text"`
	Files []ChatFile `json:"files,omitempty"`
	// Source is "owner" or "routine".
	Source string `json:"source,omitempty"`
	// Fresh asks for a new CLI conversation for this input; a runner that
	// does not know it takes the input as any other.
	Fresh bool `json:"fresh,omitempty"`
}

// ChatAuthor is who wrote a chat message.
type ChatAuthor struct {
	Kind      string `json:"kind"` // "owner" or "session"
	SessionID string `json:"session_id,omitempty"`
	Name      string `json:"name"`
	Handle    string `json:"handle,omitempty"`
}

// ChatFile describes an image of a chat message. Path is filled in by the
// runner once the file is on disk.
type ChatFile struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	Size        int    `json:"size"`
	Path        string `json:"path,omitempty"`
	// Expired: the hub removed the file for its age; only its name is left.
	Expired bool `json:"expired,omitempty"`
}

// ChatMessage is a chat message as the runner and its agent see it.
type ChatMessage struct {
	ID          int64      `json:"id"`
	ChatID      string     `json:"chat_id"`
	Author      ChatAuthor `json:"author"`
	Text        string     `json:"text"`
	Mentions    []string   `json:"mentions,omitempty"`
	Everyone    bool       `json:"everyone,omitempty"`
	ReplyTo     int64      `json:"reply_to,omitempty"`
	Attachments []ChatFile `json:"attachments,omitempty"`
	CreatedAt   string     `json:"created_at"`
}

// ChatDelivery is a queued message for the agent.
type ChatDelivery struct {
	ChatMessage
	ChatName string `json:"chat_name"`
	// Address is "open" (to everyone: answer if you have something to
	// add), "direct" (mentions or replies to the agent) or "everyone"
	// (@everyone: answer).
	Address string `json:"address"`
	// Earlier is how many unread messages of the chat were not delivered.
	Earlier int `json:"earlier"`
	// Direct: the message came in a direct chat of two agents.
	Direct bool `json:"direct,omitempty"`
}

// UplinkFile is an image's bytes (base64 in JSON).
type UplinkFile struct {
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	Data        []byte `json:"data"`
}

// ChatSendArgs are the arguments of OpChatSend.
type ChatSendArgs struct {
	Chat    string `json:"chat"`
	Text    string `json:"text"`
	ReplyTo int64  `json:"reply_to,omitempty"`
	// Images carries the attached files of any type (the wire name is from
	// when only images were allowed).
	Images []UplinkFile `json:"images,omitempty"`
	// Turn is the conversation turn the agent posts from (conversation
	// sessions), so the chat can show the work behind the message.
	Turn string `json:"turn,omitempty"`
}

// MessageSendArgs are the arguments of OpMessageSend.
type MessageSendArgs struct {
	// To is the recipient's @handle (or session name).
	To    string       `json:"to"`
	Text  string       `json:"text"`
	Files []UplinkFile `json:"files,omitempty"`
	Turn  string       `json:"turn,omitempty"`
}

// ChatRefArgs name a chat (OpChatInfo) and, for OpChatRead, a window.
type ChatRefArgs struct {
	Chat  string `json:"chat"`
	Since int64  `json:"since,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

// UplinkMaxFrame bounds an uplink frame: up to five 10 MiB images in base64.
const UplinkMaxFrame = 80 << 20

// HubError is a request the hub answered with an error: the uplink works,
// the hub refused or failed this request. Transport problems (no uplink,
// timeouts) are other errors.
type HubError struct{ Msg string }

func (e *HubError) Error() string { return e.Msg }
