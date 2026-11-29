// Package runner holds the wire protocol shared between the hub and the
// agent-runner process that lives inside every session pod.
//
// The WebSocket protocol is deliberately tiny:
//
//   - binary frames carry raw PTY bytes in both directions, with no framing;
//   - text frames carry small JSON control messages (see Control).
//
// The same protocol is spoken between browser and hub, and between hub and
// runner. The hub never inspects binary frames.
package runner

import (
	"encoding/json"
	"time"
)

// Port is the TCP port the runner listens on inside the pod.
const Port = 7681

// Default PTY size used until the first client sends a resize.
const (
	DefaultCols = 220
	DefaultRows = 50
)

// ScrollbackSize is the size of the runner's ring buffer of raw PTY output.
const ScrollbackSize = 2 << 20 // 2 MiB

// Ping cadence shared by every WebSocket hop.
const (
	PingInterval = 20 * time.Second
	PingMisses   = 3
)

// Control message types (the "t" field).
const (
	// Client to server.
	MsgResize      = "resize"       // {"t":"resize","cols":220,"rows":50}
	MsgRestart     = "restart"      // {"t":"restart"}
	MsgExportLogin = "export_login" // {"t":"export_login","kind":"claude_login"} — hub only

	// Server to client.
	MsgHello = "hello" // {"t":"hello","scrollback":true,"cols":220,"rows":50}
	MsgExit  = "exit"  // {"t":"exit","code":0}
	MsgLogin = "login" // {"t":"login","kind":"claude_login","data":"<base64>"} — reply to export_login
	MsgError = "error" // {"t":"error","message":"..."}
	// MsgDetached tells an attached client that another one took the
	// session over; its connection is closed with CloseDetached right after.
	MsgDetached = "detached" // {"t":"detached"}
)

// Single attach: one browser at a time drives the PTY (its size, its
// input), so a phone and a desktop no longer fight over the terminal size.
// A WebSocket to /ws with AttachParam=1 is an attachment and takes over from
// the previous one; without it (the hub's own control connections) it
// detaches nobody.
const (
	AttachParam = "attach"
	// CloseDetached is the WebSocket close code of a detached client, passed
	// through by the hub so the browser knows not to reconnect on its own.
	CloseDetached = 4001
)

// Control is the JSON payload of every text frame.
type Control struct {
	T          string `json:"t"`
	Cols       int    `json:"cols,omitempty"`
	Rows       int    `json:"rows,omitempty"`
	Code       *int   `json:"code,omitempty"`
	Scrollback bool   `json:"scrollback,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Data       string `json:"data,omitempty"`
	Message    string `json:"message,omitempty"`
}

// Status is the JSON body of GET /status on the runner. The hub polls it
// every ten seconds to drive the session list.
type Status struct {
	Agent            string     `json:"agent"`
	AgentPID         int        `json:"agent_pid"`
	Running          bool       `json:"running"`
	ExitCode         *int       `json:"exit_code,omitempty"`
	Restarts         int        `json:"restarts"`
	StartedAt        time.Time  `json:"started_at"`
	LastOutputAt     *time.Time `json:"last_output_at,omitempty"`
	BytesSinceAttach int64      `json:"bytes_since_attach"`
	Cols             int        `json:"cols"`
	Rows             int        `json:"rows"`
	Clients          int        `json:"clients"`
	// NeedsAttention is true when the agent has gone quiet with the
	// terminal ending in something that looks like a prompt.
	NeedsAttention bool `json:"needs_attention"`
	// Tail is the last visible line of output, ANSI stripped, for list pages.
	Tail string `json:"tail,omitempty"`
	// LoginUpdatedAt is set when the agent CLI itself rewrote its credential
	// file after boot (a login, or an OAuth token refresh). The hub uses it
	// to keep the account's saved login current, because refreshed OAuth
	// tokens invalidate the pair that was saved before.
	LoginUpdatedAt *time.Time `json:"login_updated_at,omitempty"`
	// Activity is what the agent is doing according to its own hooks
	// (Claude Code today), present once the first hook event arrived. When
	// set, NeedsAttention is derived from it rather than from the tail.
	Activity *Activity `json:"activity,omitempty"`
}

// Activity states, as reported by the agent CLI's hooks.
const (
	ActivityThinking        = "thinking"         // a turn is running, no tool at the moment
	ActivityTool            = "tool"             // a tool call is executing; Detail names it
	ActivityNeedsPermission = "needs_permission" // blocked on a permission or MCP prompt
	ActivityWaitingInput    = "waiting_input"    // the turn ended; Message is the reply
	ActivityError           = "error"            // the turn failed; Detail says why
	ActivityExited          = "exited"           // the CLI session ended
)

// Activity is the agent's current state as told by its hooks.
type Activity struct {
	State string `json:"state"`
	// Detail is a short description: the tool and its target, the
	// permission asked for, or the error.
	Detail string `json:"detail,omitempty"`
	// Message is the last assistant message, trimmed, after a turn ends.
	Message string    `json:"message,omitempty"`
	Since   time.Time `json:"since"`
}

// NeedsAttention reports whether the state means a human should look.
func (a *Activity) NeedsAttention() bool {
	if a == nil {
		return false
	}
	switch a.State {
	case ActivityNeedsPermission, ActivityWaitingInput, ActivityError:
		return true
	}
	return false
}

// HookPort is the loopback port the runner receives agent hook events on;
// HookURL is where the `agent-runner hook` helper posts them.
const (
	HookPort = 7682
	HookURL  = "http://127.0.0.1:7682/hook"
)

// Agent identifiers understood by the runner image.
const (
	AgentClaude   = "claude"
	AgentOpenCode = "opencode"
	AgentCodex    = "codex"
	// AgentShell is a plain bash shell. It is not an AI agent but is handy
	// for debugging a pod and for tests.
	AgentShell = "shell"
)

// Session interfaces.
const (
	InterfaceTerminal     = "terminal"
	InterfaceConversation = "conversation"
)

// HasConversation reports whether an agent can run as a conversation.
func HasConversation(agent string) bool {
	return agent == AgentClaude || agent == AgentCodex || agent == AgentOpenCode
}

// Agents lists every agent the runner image understands.
var Agents = []string{AgentClaude, AgentOpenCode, AgentCodex, AgentShell}

// ValidAgent reports whether name is one of Agents.
func ValidAgent(name string) bool {
	for _, a := range Agents {
		if a == name {
			return true
		}
	}
	return false
}

// Login kinds that can be exported from a running session and seeded into
// a new one.
const (
	LoginClaude = "claude_login"
	LoginCodex  = "codex_login"
)

// LoginFiles maps a login kind to the files, relative to HOME, that make up
// a logged-in state. The first entry is the credential file and must exist
// for an export to succeed; the others are copied when present. Claude Code
// keeps its OAuth tokens in .claude/.credentials.json but decides whether
// to show onboarding (and the login screen) from .claude.json, so both are
// needed for a new session to start signed in.
var LoginFiles = map[string][]string{
	LoginClaude: {".claude/.credentials.json", ".claude.json"},
	LoginCodex:  {".codex/auth.json"},
}

// LoginKindForAgent is the login kind an agent's CLI produces, or "" when
// the agent has no exportable login.
func LoginKindForAgent(agent string) string {
	switch agent {
	case AgentClaude:
		return LoginClaude
	case AgentCodex:
		return LoginCodex
	}
	return ""
}

// LoginFile is the credential file of a login kind (the first of LoginFiles).
var LoginFile = func() map[string]string {
	m := map[string]string{}
	for k, files := range LoginFiles {
		m[k] = files[0]
	}
	return m
}()

// LoginBundle is the exported form of a login: every captured file by its
// HOME-relative path. It travels base64-encoded in the "login" control
// message and is stored as-is in the user's Secret.
type LoginBundle struct {
	Files map[string][]byte `json:"files"`
}

// EncodeLoginBundle serialises a bundle.
func EncodeLoginBundle(b LoginBundle) ([]byte, error) { return json.Marshal(b) }

// DecodeLoginBundle parses a stored login. Values saved before bundles
// existed are the raw credential file; they are wrapped as a one-file bundle
// so old saves keep working.
func DecodeLoginBundle(kind string, data []byte) LoginBundle {
	var b LoginBundle
	if err := json.Unmarshal(data, &b); err == nil && b.Files != nil {
		return b
	}
	return LoginBundle{Files: map[string][]byte{LoginFile[kind]: data}}
}

// GitHTTPSCredential is one HTTPS git account: the token git gets for Host
// (a host name, a pattern such as *.example.com, or "*" for any other).
type GitHTTPSCredential struct {
	Host     string `json:"host"`
	Username string `json:"username,omitempty"`
	Token    string `json:"token"`
}

// GitSSHKey is one SSH git account: the private key ssh uses for Host.
type GitSSHKey struct {
	Host string `json:"host"`
	Key  string `json:"key"`
}

// AIAccount describes an AI account a session gets, without its key: that
// is in the variable KeyEnv. Kind is a store.Acct* kind.
type AIAccount struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	BaseURL string   `json:"base_url,omitempty"`
	Models  []string `json:"models,omitempty"`
	KeyEnv  string   `json:"key_env"`
}

// MCPServer is a remote MCP server a session gets (EnvMCPServers); its
// bearer token is in the variable TokenEnv.
type MCPServer struct {
	// Name is the server's name in the CLIs' configuration: lower case
	// letters, digits, - and _.
	Name     string `json:"name"`
	URL      string `json:"url"`
	TokenEnv string `json:"token_env,omitempty"`
}

// SkillDef is a skill a session gets (EnvSkills), written as
// <skills dir>/<Name>/SKILL.md for each CLI.
type SkillDef struct {
	Name         string `json:"name"`
	Description  string `json:"description"`
	Instructions string `json:"instructions"`
}

// Environment variables the runner reads. All of them are injected by the
// hub through the per-session Secret or the pod spec.
const (
	EnvRunnerToken = "RUNNER_TOKEN"
	EnvAgent       = "AGENT"
	EnvAutonomous  = "AUTONOMOUS"
	// EnvAgentGitCredentials is "false" when the agent must not get the git
	// credentials (EnvGitSSH, EnvGitHTTPS, GH_TOKEN): the runner then
	// keeps them to itself and uses them only to clone. Absent means true.
	EnvAgentGitCredentials = "AGENT_GIT_CREDENTIALS"
	// EnvContextCompression is "true" when an OpenCode session compresses
	// its context with billion-context instead of OpenCode's compaction.
	EnvContextCompression = "AGENT_CONTEXT_COMPRESSION"
	// EnvEgress lists, comma-separated, the local network destinations the
	// session's NetworkPolicy opens; only used for the generated AGENTS.md.
	EnvEgress = "EGRESS"
	// EnvPersona is the session's persona, added to the agent CLI's own
	// system prompt: --append-system-prompt for Claude Code, a section of
	// ~/.codex/AGENTS.md for Codex, an instructions file for OpenCode.
	EnvPersona = "AGENT_PERSONA"
	// EnvInterface is "conversation" when the runner drives the agent CLI
	// through its structured protocol (docs/design/conversations.md) and
	// the terminal runs a shell; anything else is the terminal mode.
	EnvInterface = "AGENT_INTERFACE"
	// EnvHandle is the session's chat handle ("eager_turing").
	EnvHandle = "AGENT_HANDLE"
	// EnvWorkDir is the directory under WORKSPACE the agent starts in (a
	// repository's directory name); absent means the workspace itself.
	EnvWorkDir = "AGENT_WORKDIR"
	// EnvAgentDefinition is an OpenClaude session's agent definition and
	// EnvAgentDefinitionName its name: the runner writes it to
	// ~/.openclaude/agents/<name>.md and starts the CLI with --agent <name>.
	EnvAgentDefinition     = "AGENT_DEFINITION"
	EnvAgentDefinitionName = "AGENT_DEFINITION_NAME"
	EnvRepos               = "REPOS"    // JSON list of {url, branch, path}; cloned under WORKSPACE
	EnvGitHubToken         = "GH_TOKEN" // GitHub token for gh and https clones of github.com
	EnvGitUserName         = "GIT_USER_NAME"
	EnvGitUserEmail        = "GIT_USER_EMAIL"
	// EnvGitHTTPS is the owner's HTTPS git accounts, JSON []GitHTTPSCredential,
	// answered per host by `agent-runner git-credential`.
	EnvGitHTTPS = "AGENTS_OPERATOR_GIT_HTTPS"
	// EnvGitSSH is the owner's SSH keys, JSON []GitSSHKey. Runner-only: it
	// writes them to files and an ssh config with one Host block per key.
	EnvGitSSH     = "AGENTS_OPERATOR_GIT_SSH"
	EnvSeedPrefix = "AGENTS_OPERATOR_LOGIN_" // + upper(kind): base64 credential file to seed
	// EnvSeedAccountPrefix + upper(kind) is the id of the account the seed
	// above comes from; a session switched to another account is re-seeded.
	EnvSeedAccountPrefix = "AGENTS_OPERATOR_SEED_ACCOUNT_"
	// EnvAIAccounts describes the AI accounts an OpenCode or shell session
	// gets, JSON []AIAccount; each key is in its own variable (KeyEnv).
	EnvAIAccounts = "AGENTS_OPERATOR_AI_ACCOUNTS"
	// EnvMCPServers lists the MCP servers the session gets, JSON
	// []MCPServer; each token is in its own variable (EnvMCPTokenPrefix).
	EnvMCPServers     = "AGENTS_OPERATOR_MCP_SERVERS"
	EnvMCPTokenPrefix = "AGENTS_OPERATOR_MCP_TOKEN_"
	// EnvAIKeyPrefix starts the variables holding those keys.
	EnvAIKeyPrefix = "AGENTS_OPERATOR_KEY_"
	// EnvPrivateFile is set by `agent-runner init`: the file holding the
	// runner-only variables above (RUNNER_TOKEN, the SSH keys, the login
	// seeds), moved out of the environment so PID 1 does not carry them.
	EnvPrivateFile = "AGENTS_OPERATOR_PRIVATE_FILE"
	// EnvClaudeOAuthToken is Claude Code's own long-lived token variable (the
	// output of `claude setup-token`); EnvAnthropicAPIKey its API key. The
	// runner only looks at them to skip the CLI's onboarding prompts.
	EnvClaudeOAuthToken = "CLAUDE_CODE_OAUTH_TOKEN"
	EnvAnthropicAPIKey  = "ANTHROPIC_API_KEY"
	EnvAnthropicBaseURL = "ANTHROPIC_BASE_URL"
	EnvOpenAIAPIKey     = "OPENAI_API_KEY"
	EnvWorkspace        = "WORKSPACE"               // defaults to /workspace
	EnvListen           = "RUNNER_LISTEN"           // defaults to :7681
	EnvHookListen       = "RUNNER_HOOK_LISTEN"      // defaults to 127.0.0.1:7682
	EnvHookURL          = "RUNNER_HOOK_URL"         // where `agent-runner hook` posts; defaults to HookURL
	EnvSessionName      = "AGENTS_OPERATOR_SESSION" // human name, used for the prompt/hostname
	EnvK8sAccess        = "K8S_ACCESS"              // off, readonly, namespace or sandbox: what kubectl in the pod may do
	EnvK8sNamespaces    = "K8S_NAMESPACES"          // comma-separated namespaces with write access (namespace mode)
	EnvSandboxNamespace = "SANDBOX_NAMESPACE"       // host namespace of the session's vcluster (sandbox mode)
	EnvSandboxHost      = "SANDBOX_HOST"            // DNS name the sandbox's Ingress hosts live under (sandbox mode, may be empty)
	EnvSandboxSecurity  = "SANDBOX_POD_SECURITY"    // Pod Security Standard enforced in the sandbox's host namespace
)
