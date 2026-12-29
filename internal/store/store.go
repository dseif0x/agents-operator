// Package store is the Postgres access layer. One interface per aggregate,
// a Postgres implementation, and an in-memory implementation for tests.
package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/dseif0x/agents-operator/internal/config"
)

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// ErrConflict is returned on unique violations.
var ErrConflict = errors.New("conflict")

// Session interfaces.
const (
	InterfaceTerminal     = "terminal"
	InterfaceConversation = "conversation"
)

// normaliseInterface fills the interface and the summary.
func normaliseInterface(s *Session) {
	if s.Interface != InterfaceConversation {
		s.Interface = InterfaceTerminal
	}
	if len(s.Conversation) == 0 {
		s.Conversation = json.RawMessage(`{}`)
	}
}

// Session states. See docs/ARCHITECTURE.md for the transitions.
const (
	StateCreating = "creating"
	StateRunning  = "running"
	StateStopping = "stopping"
	// StateRestarting replaces the pod: the old one goes, then the session
	// is created again (a restart by the owner, or after the pod died).
	StateRestarting = "restarting"
	StateStopped    = "stopped"
	StateFailed     = "failed"
	StateDeleting   = "deleting"
)

// States lists every state, for validation and metrics.
var States = []string{StateCreating, StateRunning, StateStopping, StateRestarting, StateStopped, StateFailed, StateDeleting}

// Kubernetes access modes of a session (Session.K8sAccess).
const (
	K8sAccessOff       = "off"
	K8sAccessReadOnly  = "readonly"
	K8sAccessNamespace = "namespace"
	// K8sAccessNamespaceOnly is namespace mode without the read access to
	// the rest of the cluster: the session sees and changes only the
	// namespaces it lists.
	K8sAccessNamespaceOnly = "namespace-only"
	// K8sAccessSandbox gives the session a virtual cluster (vcluster) of its
	// own, in a host namespace created for it, and only that cluster's
	// kubeconfig: the agent is cluster-admin there and has no host access.
	K8sAccessSandbox = "sandbox"
)

// K8sAccessModes lists every mode, for validation.
var K8sAccessModes = []string{K8sAccessOff, K8sAccessReadOnly, K8sAccessNamespace, K8sAccessNamespaceOnly, K8sAccessSandbox}

// K8sAccessPerNamespace reports whether the mode gives the session an
// account of its own with write access in listed namespaces.
func K8sAccessPerNamespace(mode string) bool {
	return mode == K8sAccessNamespace || mode == K8sAccessNamespaceOnly
}

// User is a login account.
type User struct {
	ID           string
	Username     string
	PasswordHash string
	CreatedAt    time.Time
	Disabled     bool
}

// Account kinds. An account is one credential with a name: AI accounts
// sign in to a model provider, git accounts to a git host. Values live in
// the per-user Kubernetes Secret under AccountSecretKey, never here.
const (
	// AcctAnthropicAPIKey is an Anthropic API key, with an optional base URL
	// (a gateway such as LiteLLM).
	AcctAnthropicAPIKey = "anthropic_api_key"
	// AcctClaudeOAuthToken is a long-lived Claude Code token from
	// `claude setup-token`, projected as CLAUDE_CODE_OAUTH_TOKEN. Unlike a
	// saved login it never rotates, so any number of sessions can share it.
	AcctClaudeOAuthToken = "claude_oauth_token"
	// AcctClaudeLogin and AcctCodexLogin are a CLI's saved login files
	// (runner.LoginBundle), saved from a session.
	AcctClaudeLogin = "claude_login"
	AcctCodexLogin  = "codex_login"
	// AcctOpenAIAPIKey is an OpenAI API key.
	AcctOpenAIAPIKey = "openai_api_key"
	// AcctOpenAICompatible is any OpenAI-compatible endpoint: base URL, key
	// and optionally the models to offer (else the endpoint's model list).
	AcctOpenAICompatible = "openai_compatible"
	// AcctUnjailed is an unjailedai.com key (base URL optional): an
	// OpenAI-compatible endpoint whose models OpenCode is told the limits of.
	AcctUnjailed = "unjailed"
	// AcctGitHTTPS is a token for one git host over HTTPS (username
	// optional); the one for github.com is also the GitHub CLI's token.
	AcctGitHTTPS = "git_https"
	// AcctGitSSH is an SSH private key for one git host.
	AcctGitSSH = "git_ssh"
	// AcctMCPServer is a remote MCP server (streamable HTTP): its URL in
	// BaseURL, its bearer token as the value. Sessions pick the ones they
	// get (Session.MCPServers).
	AcctMCPServer = "mcp_server"
)

// AccountKinds lists every accepted kind, in the order the UI offers them.
var AccountKinds = []string{
	AcctAnthropicAPIKey, AcctClaudeOAuthToken, AcctClaudeLogin, AcctOpenAIAPIKey, AcctCodexLogin,
	AcctOpenAICompatible, AcctUnjailed, AcctGitHTTPS, AcctGitSSH, AcctMCPServer,
}

// ValidAccountKind reports whether kind is known.
func ValidAccountKind(kind string) bool { return slices.Contains(AccountKinds, kind) }

// GitAccountKind reports whether kind is a git account (one per host).
func GitAccountKind(kind string) bool { return kind == AcctGitHTTPS || kind == AcctGitSSH }

// AnyHost is the host of a git account that serves every host no other
// account of its kind names.
const AnyHost = "*"

// Account is one row of the accounts table.
type Account struct {
	ID     string
	UserID string
	Kind   string
	Name   string
	// Host is the git host (git accounts only): "github.com", a pattern
	// such as "*.example.com", or AnyHost.
	Host string
	// BaseURL is the endpoint (Anthropic key, OpenAI-compatible, Unjailed).
	BaseURL string
	// Username is the HTTPS username (git_https; empty = x-access-token).
	Username string
	// Models is the model list of an OpenAI-compatible endpoint; empty =
	// ask the endpoint.
	Models    []string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// AccountSecretKey is the key of an account's value in the user's Secret.
func AccountSecretKey(id string) string { return "acct-" + id }

// Profile is a user's settings that are not credentials.
type Profile struct {
	UserID   string
	GitName  string
	GitEmail string
	// Defaults maps an agent (claude, codex) to the account its sessions
	// use when they do not pick one.
	Defaults  map[string]string
	UpdatedAt time.Time
}

// Legacy credential kinds: the fixed slots of user_credentials before
// accounts. Only the migration (session.MigrateCredentials) reads them.
const (
	CredAnthropicAPIKey  = "anthropic_api_key"
	CredAnthropicBaseURL = "anthropic_base_url"
	CredOpenAIAPIKey     = "openai_api_key"
	CredUnjailedAPIKey   = "unjailed_api_key"
	CredUnjailedBaseURL  = "openclaude_base_url"
	CredGitSSHKey        = "git_ssh_key"
	CredGitHTTPSToken    = "git_https_token"
	CredGitHubToken      = "github_token"
	CredGitUserName      = "git_user_name"
	CredGitUserEmail     = "git_user_email"
	CredClaudeOAuthToken = "claude_oauth_token"
	CredClaudeLogin      = "claude_login"
	CredCodexLogin       = "codex_login"
)

// Credential is a legacy user_credentials row: the user has a value of a
// given kind in their Kubernetes Secret under SecretRef.
type Credential struct {
	UserID    string
	Kind      string
	SecretRef string
	UpdatedAt time.Time
}

// Repo is one repository checked out into /workspace/<Path> on first boot.
// The agent starts in /workspace, one level above every repo, or in the
// session's WorkDir.
type Repo struct {
	URL    string `json:"url"`
	Branch string `json:"branch,omitempty"`
	Path   string `json:"path"`
}

// Session is one row of the sessions table.
type Session struct {
	ID           string
	OwnerID      string
	Name         string
	Agent        string
	Repos        []Repo
	ImageTag     string
	PVCSize      string
	StorageClass string
	// RuntimeClass overrides the chart-wide runtimeClassName; empty = default.
	RuntimeClass string
	// K8sAccess is what the pod may do in the cluster: K8sAccessOff (no
	// identity), K8sAccessReadOnly (the chart's read-only runner
	// ServiceAccount) or K8sAccessNamespace (an account of its own, read-only
	// like the shared one plus write access in K8sNamespaces),
	// K8sAccessNamespaceOnly (the same account without the read access) or
	// K8sAccessSandbox (a vcluster of its own, see reconcile/sandbox.go).
	K8sAccess     string
	K8sNamespaces []string
	Resources     config.Resources
	NodeSelector  map[string]string
	Tolerations   []config.Toleration
	Env           map[string]string
	Autonomous    bool
	// NoGitCredentials keeps the owner's git credentials (SSH key, HTTPS
	// and GitHub tokens) from the agent. The runner still clones with them
	// on first boot; the agent can commit but not push or use the GitHub API.
	NoGitCredentials bool
	// PickGitAccounts limits the session to the git accounts GitAccounts
	// lists by id (an empty list: no git account): the pod gets no other,
	// so the runner clones with those alone. False is every git account the
	// owner has, also ones added later; GitAccounts is empty then.
	PickGitAccounts bool
	GitAccounts     []string
	// Offline cuts the pod off the network: it reaches only what the chart
	// opens for offline sessions (a local model gateway) and what the
	// session itself opens (Egress, its MCP servers). See docs/OFFLINE.md.
	Offline bool
	// NoDirect keeps the session out of direct messages between agents:
	// it neither sends nor receives them.
	NoDirect bool
	// NoNotifications keeps the hub from sending push notifications about
	// the session (a finished turn, a question or permission request, an
	// error). What the UI shows, "Needs you" included, is not affected.
	NoNotifications bool
	// Unread: the agent finished a turn the owner has not looked at yet.
	// Only SetUnread changes it; Update ignores it.
	Unread bool
	// ContextCompression has an OpenCode session compress its context with
	// billion-context (a plugin baked into the runner image) instead of
	// OpenCode's own compaction.
	ContextCompression bool
	// Egress lists the local network destinations the agent may reach on
	// top of the chart's NetworkPolicy, in internal/egress canonical form
	// (`192.168.1.10`, `192.168.1.0/24`, `192.168.1.10:8080`).
	Egress []string
	// Persona is free text on the agent's personality and role, added to
	// the CLI's own system prompt (Claude Code, Codex and OpenCode).
	Persona string
	// Handle is the session's immutable chat name ("eager_turing"), unique
	// per owner; chat mentions store it. Set once, never updated.
	Handle string
	// WorkDir is the directory under /workspace the agent starts in: the
	// repository's directory for a session created with exactly one, empty
	// for /workspace itself (every session from before the column, and
	// sessions created with no or several repositories). Set once, never
	// updated: Claude Code keeps its conversations per working directory.
	WorkDir string
	// OriginID groups duplicates: a session made by duplicating another one
	// gets that session's OriginID, or its ID when it has none, so copies of
	// copies share one. Empty for a session that is not a copy. Set once,
	// never updated, and kept when the session it names is deleted.
	OriginID string
	// ProjectID is the owner's project the session is listed in; empty for
	// none. Only SetProject changes it, never Update.
	ProjectID string
	// AgentDefinition is an OpenClaude agent definition (Markdown with
	// front matter, see internal/agentdef) the session starts with --agent.
	AgentDefinition string
	// AIAccount is the account a Claude Code or Codex session signs in
	// with; empty = the owner's default for the agent.
	AIAccount string
	// MCPServers are the ids of the owner's MCP server accounts the agent
	// gets; Skills the ids of skills from the owner's library.
	MCPServers []string
	Skills     []string
	// Interface is InterfaceTerminal or InterfaceConversation (the runner
	// drives the CLI through its protocol; docs/design/conversations.md).
	Interface string
	// Conversation is the hub's summary of the conversation (model,
	// context use, the running turn), JSON.
	Conversation   json.RawMessage
	State          string
	StateReason    string
	Generation     int
	CreatedAt      time.Time
	UpdatedAt      time.Time
	LastAttachedAt *time.Time
	LastOutputAt   *time.Time
	DeletedAt      *time.Time
}

// Event is one row of session_events.
type Event struct {
	ID        int64
	SessionID string
	At        time.Time
	Kind      string
	Message   string
}

// Users is the user aggregate.
type Users interface {
	Create(ctx context.Context, u *User) error
	GetByID(ctx context.Context, id string) (*User, error)
	GetByUsername(ctx context.Context, username string) (*User, error)
	// UpsertPassword creates the user or replaces its password hash.
	UpsertPassword(ctx context.Context, username, passwordHash string) (*User, error)
}

// Sessions is the session aggregate.
type Sessions interface {
	Create(ctx context.Context, s *Session) error
	Get(ctx context.Context, id string) (*Session, error)
	List(ctx context.Context, ownerID string) ([]*Session, error)
	ListAll(ctx context.Context) ([]*Session, error)
	// Update replaces the editable settings (name, repos, image tag,
	// runtime class, service account, resources, node selector,
	// tolerations, env, autonomous, git credentials and accounts,
	// notifications) and returns the updated row.
	Update(ctx context.Context, s *Session) (*Session, error)
	// SetState updates state and reason. It returns the updated row.
	SetState(ctx context.Context, id, state, reason string) (*Session, error)
	// SetHandle gives a session without a handle one (ErrNotFound when it
	// already has one, ErrConflict when the owner uses it elsewhere).
	SetHandle(ctx context.Context, id, handle string) error
	// Bump increments generation and sets the state, in one statement.
	Bump(ctx context.Context, id, state string) (*Session, error)
	TouchAttached(ctx context.Context, id string, at time.Time) error
	TouchOutput(ctx context.Context, id string, at time.Time) error
	Delete(ctx context.Context, id string) error
	CountByState(ctx context.Context) (map[string]int, error)
	// SetConversation replaces the conversation summary.
	SetConversation(ctx context.Context, id string, conv json.RawMessage) error
	// SetProject moves a session into one of its owner's projects ("" takes
	// it out) and returns the updated row. ErrNotFound when the session does
	// not exist or the project is not its owner's.
	SetProject(ctx context.Context, id, projectID string) (*Session, error)
	// SetNotifications turns a session's push notifications on or off
	// (no_notifications) without touching anything else.
	SetNotifications(ctx context.Context, id string, on bool) (*Session, error)
	// SetUnread marks a session as having something the owner has not seen,
	// or as read, without touching anything else (updated_at included).
	SetUnread(ctx context.Context, id string, unread bool) (*Session, error)
	// Ungroup clears origin_id on an owner's sessions whose origin_id is
	// originKey (the duplicates of a family), returning the ones it changed.
	Ungroup(ctx context.Context, ownerID, originKey string) ([]*Session, error)
}

// Credentials is the legacy user_credentials aggregate, kept for the
// migration to accounts.
type Credentials interface {
	Upsert(ctx context.Context, c *Credential) error
	Delete(ctx context.Context, userID, kind string) error
	List(ctx context.Context, userID string) ([]*Credential, error)
	// UserIDs lists the users that still have rows.
	UserIDs(ctx context.Context) ([]string, error)
}

// Accounts is the accounts aggregate.
type Accounts interface {
	// Create inserts a, filling ID and timestamps. ErrConflict when the user
	// has an AI account of that name or a git account of that kind and host.
	Create(ctx context.Context, a *Account) error
	// Update replaces name, host, base URL, username and models and bumps
	// updated_at (also the way to record that the value changed).
	Update(ctx context.Context, a *Account) error
	Get(ctx context.Context, userID, id string) (*Account, error)
	// List returns the user's accounts, oldest first.
	List(ctx context.Context, userID string) ([]*Account, error)
	Delete(ctx context.Context, userID, id string) error
}

// Profiles is the user_profiles aggregate.
type Profiles interface {
	// Get returns the profile, or an empty one when none is stored.
	Get(ctx context.Context, userID string) (*Profile, error)
	Put(ctx context.Context, p *Profile) error
}

// Events is the session_events aggregate.
type Events interface {
	Add(ctx context.Context, sessionID, kind, message string) error
	List(ctx context.Context, sessionID string, limit int) ([]*Event, error)
	// Prune keeps only the newest keep events for the session.
	Prune(ctx context.Context, sessionID string, keep int) error
}

// RepoUsage counts how often a user started a session with a repository.
// It survives session deletion so the picker can rank by real use.
type RepoUsage interface {
	Increment(ctx context.Context, userID, repoKey string) error
	// List returns repoKey -> count for the user.
	List(ctx context.Context, userID string) (map[string]int, error)
}

// RepoKey normalises a git URL so https, ssh and git@ spellings of the same
// repository count together: "github.com/owner/repo" in lower case.
func RepoKey(u string) string {
	s := strings.TrimSpace(strings.ToLower(u))
	s = strings.TrimSuffix(strings.TrimRight(s, "/"), ".git")
	for _, prefix := range []string{"https://", "http://", "ssh://"} {
		s = strings.TrimPrefix(s, prefix)
	}
	if i := strings.Index(s, "@"); i >= 0 && !strings.Contains(s[:i], "/") {
		s = s[i+1:] // drop user@
	}
	s = strings.Replace(s, ":", "/", 1) // git@host:owner/repo -> host/owner/repo
	return strings.TrimSuffix(s, "/")
}

// Store bundles the aggregates.
type Store interface {
	Users() Users
	Sessions() Sessions
	Credentials() Credentials
	Accounts() Accounts
	Profiles() Profiles
	Chats() Chats
	Projects() Projects
	Conversations() Conversations
	Routines() Routines
	Memories() Memories
	Skills() Skills
	Push() PushSubscriptions
	Tokens() APITokens
	Plugins() Plugins
	Settings() Settings
	Events() Events
	RepoUsage() RepoUsage
	Ping(ctx context.Context) error
	Close()
}

// EventsKeep is how many events are retained per session.
const EventsKeep = 200

// NewID returns a random UUIDv4 string.
func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}
