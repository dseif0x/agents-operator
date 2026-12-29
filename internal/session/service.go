// Package session holds the business logic: create, start, stop, delete,
// list, the runner status poller and the idle policy. It calls the store
// and the orchestrator; it never talks to Kubernetes for session objects.
package session

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/dseif0x/agents-operator/internal/agentdef"
	"github.com/dseif0x/agents-operator/internal/config"
	"github.com/dseif0x/agents-operator/internal/egress"
	"github.com/dseif0x/agents-operator/internal/github"
	"github.com/dseif0x/agents-operator/internal/names"
	"github.com/dseif0x/agents-operator/internal/push"
	"github.com/dseif0x/agents-operator/internal/reconcile"
	"github.com/dseif0x/agents-operator/internal/runner"
	"github.com/dseif0x/agents-operator/internal/store"
	"github.com/dseif0x/agents-operator/internal/term"
)

// ErrInvalidTransition is returned when an action does not apply to the
// session's current state.
var ErrInvalidTransition = errors.New("action not allowed in the session's current state")

// ValidationError describes a bad create request.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

// Defaults are applied to create requests that leave fields empty.
type Defaults struct {
	PVCSize      string `json:"pvc_size"`
	StorageClass string `json:"storage_class"`
	ImageTag     string `json:"image_tag"`
	Autonomous   bool   `json:"autonomous"`
	// Resources is what a session gets when it asks for nothing;
	// MaxResources the most it may ask for. Both are shown on the form.
	Resources    config.Resources `json:"resources"`
	MaxResources config.Resources `json:"max_resources"`
	RuntimeClass string           `json:"runtime_class"`
	// ServiceAccount is the name of the read-only runner ServiceAccount a
	// session may opt into; empty when the chart does not create one.
	ServiceAccount string `json:"service_account"`
	// K8sNamespaceWrite is whether the "namespace" access mode (write
	// access in chosen namespaces) is enabled on this hub.
	K8sNamespaceWrite bool `json:"k8s_namespace_write"`
	// K8sSandbox is whether the "sandbox" access mode (a vcluster per
	// session) is enabled; SandboxDomain is where its Ingress hosts live
	// (<session name>.<domain>), empty without Ingress sync.
	K8sSandbox    bool   `json:"k8s_sandbox"`
	SandboxDomain string `json:"sandbox_domain"`
	// Sandbox mirrors the reconciler's naming of sandbox namespaces.
	Sandbox reconcile.Config `json:"-"`
	// Namespace is the hub's own, which no session may write to.
	Namespace string `json:"-"`
	// Egress is what sessions may open on the local network; EgressAllowed
	// shows its ranges on the form (empty: the field is hidden).
	Egress        egress.Policy `json:"-"`
	EgressAllowed []string      `json:"egress_allowed"`
	// Offline is whether sessions may be offline (config.Offline).
	Offline bool `json:"offline"`
	// Speech is whether the hub transcribes recordings (config.Speech): the
	// UI then shows a microphone button next to its message fields.
	Speech bool `json:"speech"`
}

// Service is the session business logic.
type Service struct {
	Store         store.Store
	Orch          reconcile.Orchestrator
	Term          *term.Proxy
	Broker        *Broker
	Creds         *Credentials
	GitHub        *github.Client
	Defaults      Defaults
	IdleStopAfter time.Duration
	Log           *slog.Logger
	// Leading reports whether this process is the elected leader. Every
	// replica polls runners so its API answers carry live status, but only
	// the leader acts on what it sees (login export, idle stop, output
	// timestamps). nil means always.
	Leading func() bool
	// Uplinks carries chat messages to running sessions (nil: none).
	Uplinks ChatNotifier
	// Push sends notifications to the owner's devices (nil: none).
	Push Pusher

	live sync.Map // session id -> *Live
	// loginSynced remembers, per running session, the credential-file
	// change the poller last acted on, so each rotation is exported once.
	loginSynced sync.Map // session id -> time.Time
	now         func() time.Time
	// chatTurns are conversation turns started by chat messages (no push
	// when they end).
	chatTurns sync.Map
}

// Live is the last status polled from a session's runner.
type Live struct {
	Status    runner.Status
	FetchedAt time.Time
	Err       string
}

// CreateRequest is the JSON body of POST /sessions.
type CreateRequest struct {
	Name  string `json:"name"`
	Agent string `json:"agent"`
	// Repos are cloned side by side under /workspace. A session created
	// with exactly one starts its agent in that repository, any other in
	// /workspace; an edit never moves it (store.Session.WorkDir).
	Repos []store.Repo `json:"repos"`
	// RepoURL and Branch are a shorthand for a single first repo.
	RepoURL      string              `json:"repo_url"`
	Branch       string              `json:"branch"`
	ImageTag     string              `json:"image_tag"`
	PVCSize      string              `json:"pvc_size"`
	StorageClass string              `json:"storage_class"`
	RuntimeClass string              `json:"runtime_class"`
	Resources    config.Resources    `json:"resources"`
	NodeSelector map[string]string   `json:"node_selector"`
	Tolerations  []config.Toleration `json:"tolerations"`
	Env          map[string]string   `json:"env"`
	Autonomous   *bool               `json:"autonomous"`
	// GitCredentials false keeps the owner's SSH key and HTTPS/GitHub
	// tokens from the agent (the runner still clones with them). Default
	// true; on an edit, absent keeps the current value.
	GitCredentials *bool `json:"git_credentials"`
	// PickGitAccounts true limits the session to the git accounts
	// GitAccounts lists: ids of the owner's HTTPS token and SSH key
	// accounts; an empty list is a choice too (no git account). The pod
	// gets no other, so the runner clones with those alone. Default false:
	// every git account the owner has, also ones added later; a list is
	// refused then, so that it is never taken for a limit that is not in
	// force. On an edit, absent keeps the current value of either; turning
	// the pick off empties the list.
	PickGitAccounts *bool     `json:"pick_git_accounts"`
	GitAccounts     *[]string `json:"git_accounts"`
	// ContextCompression has an OpenCode session compress its context with
	// billion-context instead of OpenCode's own compaction. Default false;
	// on an edit, absent keeps the current value.
	ContextCompression *bool `json:"context_compression"`
	// Notifications false sends no push notifications about the session:
	// not when a turn ends, when the agent asks something or waits for a
	// permission, or when it fails. The UI is not affected. Default true;
	// on an edit, absent keeps the current value, and a change holds right
	// away, without a restart.
	Notifications *bool `json:"notifications"`
	// DirectMessages false keeps the session out of direct messages
	// between agents (agents_list, message_send): it neither sends nor
	// receives them. Default true; on an edit, absent keeps the current
	// value, and a change holds right away.
	DirectMessages *bool `json:"direct_messages"`
	// Interface is "conversation" (the agent CLI is driven through its
	// protocol and shown as a chat) or "terminal". Default: conversation
	// for Claude Code, Codex and OpenCode; on an edit, absent keeps it.
	Interface *string `json:"interface"`
	// Egress lists local network destinations the agent may reach beyond
	// the chart's NetworkPolicy: `192.168.1.10`, `192.168.1.0/24`,
	// `192.168.1.10:8080`. Each must lie in Defaults.Egress's allowed ranges.
	Egress []string `json:"egress"`
	// Offline true cuts the session off the network (docs/OFFLINE.md): its
	// pod reaches only what the hub's operator opened for offline sessions,
	// plus Egress and the MCP servers it picked. It gets no Kubernetes
	// access, no git account it did not pick, no AI account without an
	// endpoint of its own, and it cannot post in chats. Default false; on
	// an edit, absent keeps the current value.
	Offline *bool `json:"offline"`
	// Persona is free text on the agent's personality and role, added to
	// the CLI's own system prompt. Shell sessions refuse it.
	Persona string `json:"persona"`
	// AgentDefinition is an OpenCode agent definition (Markdown with
	// front matter: name, description, optionally tools and model; the
	// body is the agent's prompt) the session starts with --agent.
	AgentDefinition string `json:"agent_definition"`
	// K8sAccess is what kubectl in the pod may do: "off" (default), "readonly"
	// (the chart's read-only runner ServiceAccount), "namespace-only" (write
	// access in K8sNamespaces and nothing else) or "namespace" (read-only
	// plus write access in K8sNamespaces). Refused when the hub is not set
	// up for the mode.
	K8sAccess     string   `json:"k8s_access"`
	K8sNamespaces []string `json:"k8s_namespaces"`
	// AIAccount is the account a Claude Code or Codex session signs in
	// with ("" = the owner's default for the agent). Other agents refuse
	// it: OpenCode gets every provider account, the shell every account.
	// On an edit, absent keeps the current value.
	AIAccount *string `json:"ai_account"`
	// MCPServers are ids of the owner's MCP server accounts, Skills ids of
	// skills in the owner's library, that the agent gets. On an edit,
	// absent keeps the current lists.
	MCPServers *[]string `json:"mcp_servers"`
	Skills     *[]string `json:"skills"`
	// ProjectID puts a new session into one of the owner's projects. An
	// edit ignores it: PUT /sessions/{id}/project moves a session, so an
	// open settings form cannot undo a move made in the meantime.
	ProjectID string `json:"project_id"`

	// origin is the new session's OriginID; only Duplicate sets it.
	origin string
}

// MaxK8sNamespaces caps the namespaces a session may write to.
const MaxK8sNamespaces = 20

// protectedNamespaces never get write access from a session.
var protectedNamespaces = map[string]bool{"kube-system": true, "kube-public": true, "kube-node-lease": true}

// validateK8sAccess checks the access mode against what the hub offers and
// normalises the namespace list (trimmed, deduplicated, empty outside
// namespace mode).
func (s *Service) validateK8sAccess(req *CreateRequest) error {
	req.K8sAccess = cmp.Or(strings.TrimSpace(req.K8sAccess), store.K8sAccessOff)
	switch req.K8sAccess {
	case store.K8sAccessOff:
		req.K8sNamespaces = nil
		return nil
	case store.K8sAccessSandbox:
		if !s.Defaults.K8sSandbox {
			return &ValidationError{"sandbox clusters are not enabled (chart value runner.sandbox.enabled)"}
		}
		req.K8sNamespaces = nil
		return nil
	case store.K8sAccessReadOnly, store.K8sAccessNamespace, store.K8sAccessNamespaceOnly:
		if s.Defaults.ServiceAccount == "" {
			return &ValidationError{"no runner service account is configured (chart value runner.serviceAccount.enabled)"}
		}
	default:
		return &ValidationError{"k8s_access must be one of " + strings.Join(store.K8sAccessModes, ", ")}
	}
	if req.K8sAccess == store.K8sAccessReadOnly {
		req.K8sNamespaces = nil
		return nil
	}
	if !s.Defaults.K8sNamespaceWrite {
		return &ValidationError{"write access per namespace is not enabled (chart value runner.serviceAccount.namespaceWrite)"}
	}
	var namespaces []string
	seen := map[string]bool{}
	for _, ns := range req.K8sNamespaces {
		ns = strings.TrimSpace(ns)
		if ns == "" || seen[ns] {
			continue
		}
		if !dnsLabelRE.MatchString(ns) {
			return &ValidationError{"invalid namespace " + ns}
		}
		if ns == s.Defaults.Namespace || protectedNamespaces[ns] {
			return &ValidationError{"namespace " + ns + " cannot be written to from a session"}
		}
		seen[ns] = true
		namespaces = append(namespaces, ns)
	}
	if len(namespaces) == 0 {
		return &ValidationError{"namespace access needs at least one namespace"}
	}
	if len(namespaces) > MaxK8sNamespaces {
		return &ValidationError{fmt.Sprintf("at most %d namespaces per session", MaxK8sNamespaces)}
	}
	req.K8sNamespaces = namespaces
	return nil
}

// checkSandboxHost keeps sandbox Ingress hosts apart: a sandbox's hosts
// live under <session name>.<domain>, so two sandbox sessions (of any
// owner) cannot share a name that maps to the same DNS label.
func (s *Service) checkSandboxHost(ctx context.Context, selfID string, req CreateRequest) error {
	if req.K8sAccess != store.K8sAccessSandbox || s.Defaults.SandboxDomain == "" {
		return nil
	}
	label := reconcile.Hostname(req.Name)
	all, err := s.Store.Sessions().ListAll(ctx)
	if err != nil {
		return err
	}
	for _, other := range all {
		if other.ID != selfID && other.K8sAccess == store.K8sAccessSandbox && reconcile.Hostname(other.Name) == label {
			return &ValidationError{fmt.Sprintf("another sandbox session already uses %s.%s; pick a different name", label, s.Defaults.SandboxDomain)}
		}
	}
	return nil
}

// Kubernetes name and label syntax, checked here so a bad value is a 400
// with a message instead of a session stuck in "creating" with an API
// server error.
var (
	dnsLabelRE  = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	labelNameRE = regexp.MustCompile(`^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$`)
	labelValRE  = regexp.MustCompile(`^([A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?)?$`)
)

// minMemory is the least memory a session may ask for.
var minMemory = resource.MustParse("64Mi")

// extendedResourceRE matches Kubernetes extended resource names: a
// domain-qualified name (nvidia.com/gpu, example.com/fpga-1) or hugepages.
var extendedResourceRE = regexp.MustCompile(`^(hugepages-[A-Za-z0-9]+|([a-z0-9]([-a-z0-9]*[a-z0-9])?\.)+[a-z0-9]([-a-z0-9]*[a-z0-9])?/[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?)$`)

var tolerationEffects = map[string]bool{"": true, "NoSchedule": true, "PreferNoSchedule": true, "NoExecute": true}

// validateScheduling checks the per-session runtime class, node selector
// and tolerations.
func validateScheduling(req CreateRequest) error {
	if req.RuntimeClass != "" && !dnsLabelRE.MatchString(req.RuntimeClass) {
		return &ValidationError{"runtime_class must be a lowercase DNS label such as gvisor"}
	}
	for k, v := range req.NodeSelector {
		if !labelNameRE.MatchString(k) || len(k) > 317 {
			return &ValidationError{"invalid node selector key " + k}
		}
		if !labelValRE.MatchString(v) {
			return &ValidationError{"invalid node selector value for " + k}
		}
	}
	for _, t := range req.Tolerations {
		switch t.Operator {
		case "", "Equal":
			if t.Key == "" {
				return &ValidationError{"a toleration without a key must use operator Exists"}
			}
		case "Exists":
			if t.Value != "" {
				return &ValidationError{"a toleration with operator Exists cannot have a value"}
			}
		default:
			return &ValidationError{"toleration operator must be Equal or Exists"}
		}
		if t.Key != "" && (!labelNameRE.MatchString(t.Key) || len(t.Key) > 317) {
			return &ValidationError{"invalid toleration key " + t.Key}
		}
		if !labelValRE.MatchString(t.Value) {
			return &ValidationError{"invalid toleration value " + t.Value}
		}
		if !tolerationEffects[t.Effect] {
			return &ValidationError{"toleration effect must be NoSchedule, PreferNoSchedule or NoExecute"}
		}
		if t.TolerationSeconds != nil && t.Effect != "NoExecute" {
			return &ValidationError{"tolerationSeconds only applies to the NoExecute effect"}
		}
	}
	return nil
}

var nameRE = regexp.MustCompile(`^[\pL\pN][\pL\pN ._-]{0,62}$`)
var envKeyRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// reservedEnv cannot be overridden per session.
var reservedEnv = map[string]bool{
	runner.EnvRunnerToken: true, runner.EnvAgent: true, runner.EnvAutonomous: true, runner.EnvAgentGitCredentials: true, runner.EnvContextCompression: true, runner.EnvInterface: true, runner.EnvRepos: true,
	runner.EnvWorkspace: true, runner.EnvListen: true, "HOME": true, "PATH": true,
	runner.EnvGitSSH: true, runner.EnvGitHTTPS: true, runner.EnvGitHubToken: true, runner.EnvAIAccounts: true,
	runner.EnvMCPServers:  true,
	runner.EnvGitUserName: true, runner.EnvGitUserEmail: true, runner.EnvPrivateFile: true,
	runner.EnvK8sAccess: true, runner.EnvK8sNamespaces: true, runner.EnvEgress: true,
	runner.EnvSandboxNamespace: true, runner.EnvSandboxHost: true, runner.EnvSandboxSecurity: true,
	runner.EnvPersona: true, runner.EnvHandle: true, runner.EnvAgentDefinition: true, runner.EnvAgentDefinitionName: true,
	runner.EnvWorkDir: true,
}

// reservedEnvPrefixes start variables the hub sets that cannot be
// overridden per session either: login seeds and account keys.
var reservedEnvPrefixes = []string{runner.EnvSeedPrefix, runner.EnvSeedAccountPrefix, runner.EnvAIKeyPrefix, runner.EnvMCPTokenPrefix}

func reservedEnvKey(k string) bool {
	return reservedEnv[k] || slices.ContainsFunc(reservedEnvPrefixes, func(p string) bool { return strings.HasPrefix(k, p) })
}

// MaxRepos caps the repositories per session.
const MaxRepos = 10

var repoPathRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

var unsafePathChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// reservedPaths cannot be used as a repo directory under /workspace.
var reservedPaths = map[string]bool{"home": true, ".": true, "..": true}

// normaliseRepos merges the shorthand fields into the list, fills default
// paths from the URL and validates everything.
func normaliseRepos(req CreateRequest) ([]store.Repo, error) {
	repos := []store.Repo{}
	if u := strings.TrimSpace(req.RepoURL); u != "" {
		repos = append(repos, store.Repo{URL: u, Branch: req.Branch})
	}
	repos = append(repos, req.Repos...)
	if len(repos) > MaxRepos {
		return nil, &ValidationError{fmt.Sprintf("at most %d repositories per session", MaxRepos)}
	}
	seen := map[string]bool{}
	for i := range repos {
		r := &repos[i]
		r.URL = strings.TrimSpace(r.URL)
		r.Branch = strings.TrimSpace(r.Branch)
		r.Path = strings.TrimSpace(r.Path)
		if !validRepoURL(r.URL) {
			return nil, &ValidationError{"repository URL must be an https://, ssh:// or git@host:path URL: " + r.URL}
		}
		if strings.ContainsAny(r.Branch, " \t\n") || strings.HasPrefix(r.Branch, "-") {
			return nil, &ValidationError{"invalid branch " + r.Branch}
		}
		if r.Path == "" {
			r.Path = RepoPathFromURL(r.URL)
		}
		if !repoPathRE.MatchString(r.Path) || reservedPaths[r.Path] {
			return nil, &ValidationError{"invalid repository path " + r.Path + " (a single directory name, not \"home\")"}
		}
		if seen[r.Path] {
			return nil, &ValidationError{"duplicate repository path " + r.Path}
		}
		seen[r.Path] = true
	}
	return repos, nil
}

// RepoPathFromURL derives a checkout directory name from a git URL:
// git@github.com:x/y.git -> y.
func RepoPathFromURL(u string) string {
	s := strings.TrimRight(u, "/")
	s = strings.TrimSuffix(s, ".git")
	if i := strings.LastIndexAny(s, "/:"); i >= 0 {
		s = s[i+1:]
	}
	s = unsafePathChars.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-.")
	if s == "" {
		s = "repo"
	}
	return s
}

func (s *Service) leading() bool { return s.Leading == nil || s.Leading() }

func (s *Service) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// validate checks and normalises a request in place and returns the
// normalised repositories. It covers everything Create and Update share.
func (s *Service) validate(req *CreateRequest) ([]store.Repo, error) {
	req.Name = strings.TrimSpace(req.Name)
	if !nameRE.MatchString(req.Name) {
		return nil, &ValidationError{"name must be 1-63 characters: letters, digits, space, dot, underscore or dash"}
	}
	if !runner.ValidAgent(req.Agent) {
		return nil, &ValidationError{"agent must be one of " + strings.Join(runner.Agents, ", ")}
	}
	repos, err := normaliseRepos(*req)
	if err != nil {
		return nil, err
	}
	for _, q := range []string{req.Resources.Requests.CPU, req.Resources.Requests.Memory, req.Resources.Limits.CPU, req.Resources.Limits.Memory} {
		if q != "" {
			if _, err := resource.ParseQuantity(q); err != nil {
				return nil, &ValidationError{"invalid resource quantity " + q}
			}
		}
	}
	// A memory amount without a unit is bytes: "16" meant as 16Gi gives a
	// pod that cannot start, with an error that names something else.
	for _, q := range []string{req.Resources.Requests.Memory, req.Resources.Limits.Memory} {
		if q == "" {
			continue
		}
		if v := resource.MustParse(q); v.Cmp(minMemory) < 0 {
			return nil, &ValidationError{"memory " + q + " is less than 64Mi; write a unit, for example " + q + "Gi"}
		}
	}
	if len(req.Resources.Requests.Extended) > 0 {
		return nil, &ValidationError{"extended resources go under limits; Kubernetes sets the request to the same amount"}
	}
	for name, v := range req.Resources.Limits.Extended {
		if !extendedResourceRE.MatchString(name) {
			return nil, &ValidationError{"invalid extended resource name " + name + " (expected vendor.com/name or hugepages-<size>)"}
		}
		q, err := resource.ParseQuantity(v)
		if err != nil || q.Sign() <= 0 {
			return nil, &ValidationError{"invalid quantity for " + name}
		}
		if !strings.HasPrefix(name, "hugepages-") && q.MilliValue()%1000 != 0 {
			return nil, &ValidationError{name + " must be a whole number"}
		}
	}
	for k := range req.Env {
		if !envKeyRE.MatchString(k) || reservedEnvKey(k) {
			return nil, &ValidationError{"invalid or reserved env var " + k}
		}
	}
	if strings.ContainsAny(req.ImageTag, "/: \t") {
		return nil, &ValidationError{"invalid image tag"}
	}
	if err := validateScheduling(*req); err != nil {
		return nil, err
	}
	if err := s.validateK8sAccess(req); err != nil {
		return nil, err
	}
	egress, err := s.Defaults.Egress.Check(req.Egress)
	if err != nil {
		return nil, &ValidationError{"egress: " + err.Error()}
	}
	req.Egress = egress
	if err := validatePersona(req); err != nil {
		return nil, err
	}
	return repos, nil
}

// MaxPersona caps a session's persona.
const MaxPersona = 8 << 10

// MaxAgentDefinition caps an OpenCode agent definition.
const MaxAgentDefinition = 32 << 10

// validatePersona checks the persona (every agent but the shell) and the
// OpenCode agent definition: they go on a command line and into files, so
// they are plain text of bounded size.
func validatePersona(req *CreateRequest) error {
	clean := func(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")) }
	req.Persona, req.AgentDefinition = clean(req.Persona), clean(req.AgentDefinition)
	for _, t := range []string{req.Persona, req.AgentDefinition} {
		if !utf8.ValidString(t) || strings.ContainsRune(t, 0) {
			return &ValidationError{"the persona and agent definition must be plain UTF-8 text"}
		}
	}
	if req.Persona != "" && req.Agent == runner.AgentShell {
		return &ValidationError{"a shell session has no agent to give a persona"}
	}
	if len(req.Persona) > MaxPersona {
		return &ValidationError{fmt.Sprintf("the persona is limited to %d KiB", MaxPersona>>10)}
	}
	if req.AgentDefinition == "" {
		return nil
	}
	if req.Agent != runner.AgentOpenCode {
		return &ValidationError{"an agent definition is only supported for " + runner.AgentOpenCode + " sessions"}
	}
	if len(req.AgentDefinition) > MaxAgentDefinition {
		return &ValidationError{fmt.Sprintf("the agent definition is limited to %d KiB", MaxAgentDefinition>>10)}
	}
	if _, err := agentdef.Parse(req.AgentDefinition + "\n"); err != nil {
		return &ValidationError{err.Error()}
	}
	return nil
}

// newHandle picks a handle the owner does not use yet.
func (s *Service) newHandle(ctx context.Context, ownerID string) (string, error) {
	sessions, err := s.Store.Sessions().List(ctx, ownerID)
	if err != nil {
		return "", err
	}
	taken := map[string]bool{}
	for _, o := range sessions {
		taken[o.Handle] = true
	}
	return names.New(func(h string) bool { return taken[h] }), nil
}

// BackfillHandles gives every session without a handle one (sessions
// created before handles existed). Run at hub start.
func (s *Service) BackfillHandles(ctx context.Context) error {
	all, err := s.Store.Sessions().ListAll(ctx)
	if err != nil {
		return err
	}
	for _, sess := range all {
		if sess.Handle != "" {
			continue
		}
		for attempt := 0; ; attempt++ {
			h, err := s.newHandle(ctx, sess.OwnerID)
			if err != nil {
				return err
			}
			err = s.Store.Sessions().SetHandle(ctx, sess.ID, h)
			if errors.Is(err, store.ErrConflict) && attempt < 5 {
				continue
			}
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			break
		}
	}
	return nil
}

// Create validates the request, inserts the row and asks for convergence.
func (s *Service) Create(ctx context.Context, owner *store.User, req CreateRequest) (*store.Session, error) {
	if req.PVCSize == "" {
		req.PVCSize = s.Defaults.PVCSize
	}
	if q, err := resource.ParseQuantity(req.PVCSize); err != nil || q.Sign() <= 0 {
		return nil, &ValidationError{"pvc_size must be a positive Kubernetes quantity such as 20Gi"}
	}
	if req.StorageClass == "" {
		req.StorageClass = s.Defaults.StorageClass
	}
	repos, err := s.validate(&req)
	if err != nil {
		return nil, err
	}
	if err := s.checkSandboxHost(ctx, "", req); err != nil {
		return nil, err
	}
	projectID, err := s.checkProject(ctx, owner.ID, req.ProjectID)
	if err != nil {
		return nil, err
	}
	aiAccount := ""
	if req.AIAccount != nil {
		aiAccount = *req.AIAccount
	}
	offline := req.Offline != nil && *req.Offline
	if err := s.checkOffline(offline, req.K8sAccess); err != nil {
		return nil, err
	}
	if err := s.checkAIAccount(ctx, owner.ID, req.Agent, aiAccount, offline); err != nil {
		return nil, err
	}
	pickGit, gitAccounts, err := s.gitAccountPick(ctx, owner.ID, false, nil, req)
	if err != nil {
		return nil, err
	}
	var mcpServers, skills []string
	if req.MCPServers != nil {
		if mcpServers, err = s.checkMCPServers(ctx, owner.ID, *req.MCPServers); err != nil {
			return nil, err
		}
	}
	if req.Skills != nil {
		if skills, err = s.checkSkills(ctx, owner.ID, *req.Skills); err != nil {
			return nil, err
		}
	}
	autonomous := s.Defaults.Autonomous
	if req.Autonomous != nil {
		autonomous = *req.Autonomous
	}
	noGit := req.GitCredentials != nil && !*req.GitCredentials
	noNotifications := req.Notifications != nil && !*req.Notifications
	noDirect := req.DirectMessages != nil && !*req.DirectMessages
	compression := req.ContextCompression != nil && *req.ContextCompression
	iface := store.InterfaceTerminal
	if runner.HasConversation(req.Agent) {
		iface = store.InterfaceConversation
	}
	if req.Interface != nil {
		if iface, err = checkInterface(req.Agent, *req.Interface); err != nil {
			return nil, err
		}
	}
	sess := &store.Session{
		OwnerID: owner.ID, Name: req.Name, Agent: req.Agent, Repos: repos,
		ImageTag: req.ImageTag, PVCSize: req.PVCSize, StorageClass: req.StorageClass, RuntimeClass: req.RuntimeClass, Resources: req.Resources,
		NodeSelector: req.NodeSelector, Tolerations: req.Tolerations, Env: req.Env, Autonomous: autonomous,
		NoGitCredentials: noGit, PickGitAccounts: pickGit, GitAccounts: gitAccounts, NoNotifications: noNotifications, NoDirect: noDirect, Egress: req.Egress, Persona: req.Persona, AgentDefinition: req.AgentDefinition, K8sAccess: req.K8sAccess, K8sNamespaces: req.K8sNamespaces,
		AIAccount: aiAccount, ContextCompression: compression, Interface: iface, State: store.StateCreating,
		MCPServers: mcpServers, Skills: skills, OriginID: req.origin, ProjectID: projectID, Offline: offline,
	}
	// One repository: the agent starts in it, so its CLI loads the
	// repository's own settings, instructions and skills right away. Decided
	// here once; later edits to the repository list do not move the agent.
	if len(repos) == 1 {
		sess.WorkDir = repos[0].Path
	}
	// A handle another request took in the meantime is a conflict: pick again.
	for attempt := 0; ; attempt++ {
		h, err := s.newHandle(ctx, owner.ID)
		if err != nil {
			return nil, err
		}
		sess.Handle = h
		err = s.Store.Sessions().Create(ctx, sess)
		if errors.Is(err, store.ErrConflict) && attempt < 5 {
			sess.ID = ""
			continue
		}
		if err != nil {
			return nil, s.projectErr(ctx, owner.ID, projectID, err)
		}
		break
	}
	s.event(ctx, sess.ID, "user", "created by "+owner.Username)
	s.recordRepoUsage(ctx, owner.ID, nil, repos)
	s.Orch.Notify(sess.ID)
	s.SessionChanged(ctx, sess)
	return sess, nil
}

// Update replaces a stopped or failed session's editable settings. The
// agent, PVC size and storage class stay: they shape the volume and the
// CLI state on it. Everything else only matters when the next pod is
// built, which is exactly what a stopped session is waiting for; repos
// added here are cloned on that start (existing directories are left
// alone), and the AGENTS.md is regenerated. The directory the agent starts
// in stays as well, whatever happens to the repository list.
func (s *Service) Update(ctx context.Context, owner *store.User, id string, req CreateRequest) (*store.Session, error) {
	sess, err := s.Get(ctx, owner.ID, id)
	if err != nil {
		return nil, err
	}
	// A running session keeps its pod: the settings apply when it restarts
	// (the owner is offered a restart).
	if sess.State == store.StateDeleting {
		return nil, ErrInvalidTransition
	}
	req.Agent, req.PVCSize, req.StorageClass = sess.Agent, sess.PVCSize, sess.StorageClass
	repos, err := s.validate(&req)
	if err != nil {
		return nil, err
	}
	if err := s.checkSandboxHost(ctx, sess.ID, req); err != nil {
		return nil, err
	}
	next := *sess
	next.Name, next.Repos, next.ImageTag, next.RuntimeClass = req.Name, repos, req.ImageTag, req.RuntimeClass
	next.K8sAccess, next.K8sNamespaces = req.K8sAccess, req.K8sNamespaces
	next.Egress = req.Egress
	next.Persona, next.AgentDefinition = req.Persona, req.AgentDefinition
	next.Resources, next.NodeSelector, next.Tolerations, next.Env = req.Resources, req.NodeSelector, req.Tolerations, req.Env
	if req.Autonomous != nil {
		next.Autonomous = *req.Autonomous
	}
	if req.GitCredentials != nil {
		next.NoGitCredentials = !*req.GitCredentials
	}
	if next.PickGitAccounts, next.GitAccounts, err = s.gitAccountPick(ctx, owner.ID, sess.PickGitAccounts, sess.GitAccounts, req); err != nil {
		return nil, err
	}
	if req.Notifications != nil {
		next.NoNotifications = !*req.Notifications
	}
	if req.DirectMessages != nil {
		next.NoDirect = !*req.DirectMessages
	}
	if req.ContextCompression != nil {
		next.ContextCompression = *req.ContextCompression
	}
	if req.Interface != nil {
		if next.Interface, err = checkInterface(sess.Agent, *req.Interface); err != nil {
			return nil, err
		}
	}
	if req.Offline != nil {
		next.Offline = *req.Offline
	}
	if err := s.checkOffline(next.Offline, next.K8sAccess); err != nil {
		return nil, err
	}
	if req.AIAccount != nil {
		next.AIAccount = *req.AIAccount
	}
	if req.AIAccount != nil || next.Offline != sess.Offline {
		// Also when only the mode changed: an OpenCode session may name an
		// account while it is offline and not otherwise.
		if err := s.checkAIAccount(ctx, owner.ID, sess.Agent, next.AIAccount, next.Offline); err != nil {
			return nil, err
		}
	}
	if req.MCPServers != nil {
		if next.MCPServers, err = s.checkMCPServers(ctx, owner.ID, *req.MCPServers); err != nil {
			return nil, err
		}
	}
	if req.Skills != nil {
		if next.Skills, err = s.checkSkills(ctx, owner.ID, *req.Skills); err != nil {
			return nil, err
		}
	}
	updated, err := s.Store.Sessions().Update(ctx, &next)
	if err != nil {
		return nil, err
	}
	s.event(ctx, id, "user", "settings changed by "+owner.Username)
	if req.Skills != nil {
		s.pushSkills(ctx, updated) // skills apply right away
	}
	s.recordRepoUsage(ctx, owner.ID, sess.Repos, repos)
	s.SessionChanged(ctx, updated)
	return updated, nil
}

// checkInterface validates a requested interface for an agent.
func checkInterface(agent, iface string) (string, error) {
	switch iface {
	case store.InterfaceTerminal:
		return iface, nil
	case store.InterfaceConversation:
		if !runner.HasConversation(agent) {
			return "", &ValidationError{"only Claude Code, Codex and OpenCode sessions can run as a conversation"}
		}
		return iface, nil
	}
	return "", &ValidationError{`interface must be "conversation" or "terminal"`}
}

// checkOffline accepts the offline mode where the hub offers it, and only
// without Kubernetes access: the API server is a way out, and a sandbox
// cluster's pods are not offline.
func (s *Service) checkOffline(offline bool, k8sAccess string) error {
	switch {
	case !offline:
		return nil
	case !s.Defaults.Offline:
		return &ValidationError{"offline sessions are not enabled on this hub (chart value runner.networkPolicy.offline.enabled)"}
	case cmp.Or(k8sAccess, store.K8sAccessOff) != store.K8sAccessOff:
		return &ValidationError{"an offline session cannot have Kubernetes access: set k8s_access to off"}
	}
	return nil
}

// checkAIAccount accepts "" or an account of the owner's that agent signs
// in with. An offline OpenCode or shell session may name one too: it then
// gets that account alone instead of all of them (reconcile.credentialEnv).
func (s *Service) checkAIAccount(ctx context.Context, ownerID, agent, id string, offline bool) error {
	if id == "" {
		return nil
	}
	kinds, ok := reconcile.SignInKinds[agent]
	if !ok && offline && agent == runner.AgentOpenCode {
		kinds, ok = reconcile.ProviderKinds, true
	}
	if !ok {
		return &ValidationError{"only Claude Code and Codex sessions pick an AI account (and OpenCode sessions that are offline); other " + agent + " sessions get all of them"}
	}
	a, err := s.Store.Accounts().Get(ctx, ownerID, id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !slices.Contains(kinds, a.Kind)) {
		return &ValidationError{"ai_account is not an account " + agent + " can sign in with"}
	}
	return err
}

// gitAccountPick is a session's git account pick after a request: what it
// had (pick and ids; false and nil for a new session), changed by what the
// request sends. A list the request sends is validated: the owner's git
// accounts, each once. An id the session had already whose account is gone
// since is dropped rather than refused, so sending back what a GET returned
// always works. A list the request does not send stays as it is, such ids
// included; a start skips them.
func (s *Service) gitAccountPick(ctx context.Context, ownerID string, pick bool, ids []string, req CreateRequest) (bool, []string, error) {
	if req.PickGitAccounts != nil {
		pick = *req.PickGitAccounts
	}
	if !pick {
		if req.GitAccounts != nil && len(*req.GitAccounts) > 0 {
			return false, nil, &ValidationError{"git_accounts needs pick_git_accounts: without it the session gets every git account"}
		}
		return false, []string{}, nil
	}
	if req.GitAccounts == nil {
		return true, nonNil(ids), nil
	}
	out := []string{}
	for _, id := range *req.GitAccounts {
		if slices.Contains(out, id) {
			continue
		}
		a, err := s.Store.Accounts().Get(ctx, ownerID, id)
		if errors.Is(err, store.ErrNotFound) && slices.Contains(ids, id) {
			continue
		}
		if errors.Is(err, store.ErrNotFound) || (err == nil && !store.GitAccountKind(a.Kind)) {
			return false, nil, &ValidationError{"git_accounts lists something that is not one of your git accounts"}
		}
		if err != nil {
			return false, nil, err
		}
		out = append(out, id)
	}
	return true, out, nil
}

// checkMCPServers validates the MCP server accounts a session gets: the
// owner's accounts of kind mcp_server, each once.
func (s *Service) checkMCPServers(ctx context.Context, ownerID string, ids []string) ([]string, error) {
	out := []string{}
	for _, id := range ids {
		if slices.Contains(out, id) {
			continue
		}
		a, err := s.Store.Accounts().Get(ctx, ownerID, id)
		if errors.Is(err, store.ErrNotFound) || (err == nil && a.Kind != store.AcctMCPServer) {
			return nil, &ValidationError{"mcp_servers lists something that is not one of your MCP servers"}
		}
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	if len(out) > MaxSessionMCPServers {
		return nil, &ValidationError{fmt.Sprintf("at most %d MCP servers per session", MaxSessionMCPServers)}
	}
	return out, nil
}

// checkSkills validates the skills a session gets: skills of the owner's
// library, each once.
func (s *Service) checkSkills(ctx context.Context, ownerID string, ids []string) ([]string, error) {
	out := []string{}
	size := 0
	for _, id := range ids {
		if slices.Contains(out, id) {
			continue
		}
		sk, err := s.Store.Skills().Get(ctx, ownerID, id)
		if errors.Is(err, store.ErrNotFound) {
			return nil, &ValidationError{"skills lists something that is not in your skill library"}
		}
		if err != nil {
			return nil, err
		}
		size += len(sk.Instructions) + len(sk.Description)
		out = append(out, id)
	}
	if size > MaxSessionSkillBytes {
		return nil, &ValidationError{fmt.Sprintf("the skills of a session are limited to %d MiB together", MaxSessionSkillBytes>>20)}
	}
	return out, nil
}

// Limits on what a session gets. Skills reach the runner over the uplink,
// whose frames may be 80 MiB (runner.UplinkMaxFrame).
const (
	MaxSessionMCPServers = 20
	MaxSessionSkillBytes = 24 << 20
)

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// recordRepoUsage counts repositories that are new to the session.
func (s *Service) recordRepoUsage(ctx context.Context, ownerID string, before, after []store.Repo) {
	had := map[string]bool{}
	for _, r := range before {
		had[store.RepoKey(r.URL)] = true
	}
	for _, r := range after {
		if had[store.RepoKey(r.URL)] {
			continue
		}
		if err := s.Store.RepoUsage().Increment(ctx, ownerID, store.RepoKey(r.URL)); err != nil {
			s.Log.Debug("record repo usage failed", "err", err)
		}
	}
}

func validRepoURL(raw string) bool {
	if strings.HasPrefix(raw, "git@") && strings.Contains(raw, ":") && !strings.ContainsAny(raw, " \t\n") {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	switch u.Scheme {
	case "https", "ssh", "http":
		return true
	}
	return false
}

// Get returns the session if it belongs to ownerID, else ErrNotFound. Not
// leaking the existence of other users' sessions is deliberate.
func (s *Service) Get(ctx context.Context, ownerID, id string) (*store.Session, error) {
	sess, err := s.Store.Sessions().Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if sess.OwnerID != ownerID {
		return nil, store.ErrNotFound
	}
	return sess, nil
}

// List returns the owner's sessions, newest first.
func (s *Service) List(ctx context.Context, ownerID string) ([]*store.Session, error) {
	return s.Store.Sessions().List(ctx, ownerID)
}

// Start recreates the pod for a stopped or failed session.
func (s *Service) Start(ctx context.Context, owner *store.User, id string) (*store.Session, error) {
	sess, err := s.Get(ctx, owner.ID, id)
	if err != nil {
		return nil, err
	}
	if sess.State != store.StateStopped && sess.State != store.StateFailed {
		return nil, ErrInvalidTransition
	}
	updated, err := s.Store.Sessions().Bump(ctx, id, store.StateCreating)
	if err != nil {
		return nil, err
	}
	s.event(ctx, id, "user", "start requested by "+owner.Username)
	s.Orch.Notify(id)
	s.SessionChanged(ctx, updated)
	return updated, nil
}

// Restart replaces the session's pod (new settings, a stuck agent): a
// running one goes and is created again; a stopped or failed one starts.
// The workspace, the conversation and the CLI's state stay.
func (s *Service) Restart(ctx context.Context, owner *store.User, id string) (*store.Session, error) {
	sess, err := s.Get(ctx, owner.ID, id)
	if err != nil {
		return nil, err
	}
	switch sess.State {
	case store.StateStopped, store.StateFailed:
		return s.Start(ctx, owner, id)
	case store.StateRunning, store.StateCreating:
	case store.StateRestarting:
		return sess, nil
	default:
		return nil, ErrInvalidTransition
	}
	updated, err := s.Store.Sessions().SetState(ctx, id, store.StateRestarting, "restart requested")
	if err != nil {
		return nil, err
	}
	s.event(ctx, id, "user", "restart requested by "+owner.Username)
	s.live.Delete(id)
	s.Orch.Notify(id)
	s.SessionChanged(ctx, updated)
	return updated, nil
}

// Stop deletes the pod but keeps the PVC and the row.
func (s *Service) Stop(ctx context.Context, owner *store.User, id string) (*store.Session, error) {
	sess, err := s.Get(ctx, owner.ID, id)
	if err != nil {
		return nil, err
	}
	if sess.State != store.StateRunning && sess.State != store.StateCreating {
		return nil, ErrInvalidTransition
	}
	updated, err := s.Store.Sessions().SetState(ctx, id, store.StateStopping, "")
	if err != nil {
		return nil, err
	}
	s.event(ctx, id, "user", "stop requested by "+owner.Username)
	s.live.Delete(id)
	s.Orch.Notify(id)
	s.SessionChanged(ctx, updated)
	return updated, nil
}

// Delete removes everything. The row goes once the objects are gone.
func (s *Service) Delete(ctx context.Context, owner *store.User, id string) (*store.Session, error) {
	sess, err := s.Get(ctx, owner.ID, id)
	if err != nil {
		return nil, err
	}
	if sess.State == store.StateDeleting {
		return sess, nil
	}
	updated, err := s.Store.Sessions().SetState(ctx, id, store.StateDeleting, "")
	if err != nil {
		return nil, err
	}
	s.event(ctx, id, "user", "delete requested by "+owner.Username)
	s.live.Delete(id)
	s.Orch.Notify(id)
	s.SessionChanged(ctx, updated)
	return updated, nil
}

// RestartAgent relaunches the agent CLI inside the running pod.
func (s *Service) RestartAgent(ctx context.Context, owner *store.User, id string) error {
	sess, err := s.Get(ctx, owner.ID, id)
	if err != nil {
		return err
	}
	if sess.State != store.StateRunning {
		return ErrInvalidTransition
	}
	if _, err := s.Term.Control(ctx, id, runner.Control{T: runner.MsgRestart}, ""); err != nil {
		return err
	}
	s.event(ctx, id, "user", "agent restart requested by "+owner.Username)
	return nil
}

// SaveLogin exports the CLI's credential files from the running session
// into the owner's accounts so later sessions start logged in: into the
// login account the session signed in with, else into a new one, which the
// session then uses.
func (s *Service) SaveLogin(ctx context.Context, owner *store.User, id, kind string) error {
	if _, ok := runner.LoginFiles[kind]; !ok {
		return &ValidationError{"unknown login kind"}
	}
	sess, err := s.Get(ctx, owner.ID, id)
	if err != nil {
		return err
	}
	if sess.State != store.StateRunning {
		return ErrInvalidTransition
	}
	target, err := s.Creds.loginAccount(ctx, sess, kind)
	if err != nil {
		return err
	}
	a, err := s.exportLogin(ctx, sess, kind, target)
	if err != nil {
		return err
	}
	if target == nil && runner.LoginKindForAgent(sess.Agent) == kind {
		next := *sess
		next.AIAccount = a.ID
		if _, err := s.Store.Sessions().Update(ctx, &next); err != nil {
			return err
		}
	}
	s.event(ctx, id, "user", kindLabel[kind]+" saved to account "+a.Name+" by "+owner.Username)
	return nil
}

// exportLogin asks the session's runner for the CLI's current login files
// and stores the bundle in account target, or a new login account when nil.
func (s *Service) exportLogin(ctx context.Context, sess *store.Session, kind string, target *store.Account) (*store.Account, error) {
	reply, err := s.Term.Control(ctx, sess.ID, runner.Control{T: runner.MsgExportLogin, Kind: kind}, runner.MsgLogin)
	if err != nil {
		return nil, err
	}
	data, err := decodeBase64(reply.Data)
	if err != nil || len(data) == 0 {
		return nil, errors.New("runner returned an empty login")
	}
	id := ""
	if target != nil {
		id = target.ID
	}
	return s.Creds.SaveLogin(ctx, sess.OwnerID, id, kind, data)
}

// syncLogin keeps a saved login current. Claude Code's OAuth refresh tokens
// are single use: once the CLI in one session has refreshed, the pair saved
// earlier is dead and a new session seeded from it lands on the login
// screen. So whenever a runner reports that its CLI rewrote the credential
// file, and the session signed in with a saved login account, that account
// is replaced with the fresh copy. Sessions on other accounts are left alone.
func (s *Service) syncLogin(ctx context.Context, sess *store.Session, st runner.Status) {
	if st.LoginUpdatedAt == nil {
		return
	}
	kind := runner.LoginKindForAgent(sess.Agent)
	if kind == "" {
		return
	}
	at := *st.LoginUpdatedAt
	if v, ok := s.loginSynced.Load(sess.ID); ok && !at.After(v.(time.Time)) {
		return
	}
	saved, err := s.Creds.loginAccount(ctx, sess, kind)
	if err != nil {
		s.Log.Warn("poller: list accounts failed", "session", sess.ID, "err", err)
		return
	}
	// One attempt per change, success or not: a runner that cannot export
	// (the CLI logged out, say) must not be asked again every ten seconds.
	s.loginSynced.Store(sess.ID, at)
	if saved == nil || !at.After(saved.UpdatedAt) {
		return
	}
	if _, err := s.exportLogin(ctx, sess, kind, saved); err != nil {
		s.Log.Warn("poller: refreshing saved login failed", "session", sess.ID, "kind", kind, "err", err)
		return
	}
	s.Log.Info("saved login refreshed from session", "session", sess.ID, "kind", kind, "account", saved.ID)
	s.event(ctx, sess.ID, "login", "account "+saved.Name+" refreshed from this session")
}

// Events lists the session's event log, newest first.
func (s *Service) Events(ctx context.Context, ownerID, id string) ([]*store.Event, error) {
	if _, err := s.Get(ctx, ownerID, id); err != nil {
		return nil, err
	}
	return s.Store.Events().List(ctx, id, store.EventsKeep)
}

// Logs returns the runner container's logs (useful for failed sessions).
func (s *Service) Logs(ctx context.Context, ownerID, id string) ([]byte, error) {
	if _, err := s.Get(ctx, ownerID, id); err != nil {
		return nil, err
	}
	return s.Orch.PodLogs(ctx, id, 500)
}

// Attached records that a user opened the terminal.
func (s *Service) Attached(ctx context.Context, id string) {
	_ = s.Store.Sessions().TouchAttached(ctx, id, s.clock())
}

// Live returns the last polled runner status.
func (s *Service) Live(id string) (*Live, bool) {
	v, ok := s.live.Load(id)
	if !ok {
		return nil, false
	}
	return v.(*Live), true
}

func (s *Service) event(ctx context.Context, id, kind, msg string) {
	if err := s.Store.Events().Add(ctx, id, kind, msg); err != nil {
		s.Log.Debug("record event failed", "err", err)
		return
	}
	_ = s.Store.Events().Prune(ctx, id, store.EventsKeep)
}

// SessionChanged implements reconcile.Notifier.
func (s *Service) SessionChanged(_ context.Context, sess *store.Session) {
	if s.Broker != nil {
		s.Broker.Publish(sess.OwnerID, Event{Type: "session", ID: sess.ID, Session: s.viewPtr(sess)})
	}
}

// SessionDeleted implements reconcile.Notifier.
func (s *Service) SessionDeleted(_ context.Context, id, ownerID string) {
	s.live.Delete(id)
	if s.Broker != nil {
		s.Broker.Publish(ownerID, Event{Type: "deleted", ID: id})
	}
}

// ---- status polling, idle policy, metrics ----

var sessionsGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
	Name: "agents_operator_sessions_total",
	Help: "Number of sessions by state.",
}, []string{"state"})

var pollErrors = prometheus.NewCounter(prometheus.CounterOpts{
	Name: "agents_operator_runner_status_poll_errors_total",
	Help: "Failed runner status polls.",
})

// RegisterMetrics registers the session metrics on reg.
func RegisterMetrics(reg prometheus.Registerer) {
	reg.MustRegister(sessionsGauge, pollErrors)
}

// RunPoller polls every running session's runner status on the given
// cadence, records last output, applies the idle policy and refreshes the
// metrics. It returns when ctx is done.
func (s *Service) RunPoller(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = 10 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		s.PollOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// PollOnce does one polling pass. Exported for tests.
func (s *Service) PollOnce(ctx context.Context) {
	all, err := s.Store.Sessions().ListAll(ctx)
	if err != nil {
		s.Log.Warn("poller: list sessions failed", "err", err)
		return
	}
	counts := map[string]int{}
	for _, st := range store.States {
		counts[st] = 0
	}
	now := s.clock()
	for _, sess := range all {
		counts[sess.State]++
		if sess.State != store.StateRunning {
			s.live.Delete(sess.ID)
			s.loginSynced.Delete(sess.ID)
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		st, err := s.Term.Status(pctx, sess.ID)
		cancel()
		if err != nil {
			pollErrors.Inc()
			s.live.Store(sess.ID, &Live{FetchedAt: now, Err: err.Error()})
			continue
		}
		live := &Live{Status: st, FetchedAt: now}
		prev, _ := s.live.Load(sess.ID)
		s.live.Store(sess.ID, live)
		if changed(prev, live) {
			s.SessionChanged(ctx, refresh(sess, st))
		}
		if !s.leading() {
			continue
		}
		if p, ok := prev.(*Live); ok {
			s.notifyActivity(sess, p, live)
		}
		s.syncLogin(ctx, sess, st)
		if st.LastOutputAt != nil {
			_ = s.Store.Sessions().TouchOutput(ctx, sess.ID, *st.LastOutputAt)
		}
		if s.IdleStopAfter > 0 {
			last := sess.UpdatedAt
			if st.LastOutputAt != nil && st.LastOutputAt.After(last) {
				last = *st.LastOutputAt
			}
			if now.Sub(last) > s.IdleStopAfter && st.Clients == 0 {
				s.Log.Info("stopping idle session", "session", sess.ID, "idle", now.Sub(last))
				if updated, err := s.Store.Sessions().SetState(ctx, sess.ID, store.StateStopping, "idle for "+now.Sub(last).Truncate(time.Minute).String()); err == nil {
					s.event(ctx, sess.ID, "idle", "stopped after "+s.IdleStopAfter.String()+" without output")
					s.Orch.Notify(sess.ID)
					s.SessionChanged(ctx, updated)
				}
			}
		}
	}
	for st, n := range counts {
		sessionsGauge.WithLabelValues(st).Set(float64(n))
	}
	// Chat uplinks: the leader holds them, a follower drops any it had.
	if ul, ok := s.Uplinks.(interface {
		Ensure(context.Context, []*store.Session)
		CloseAll()
	}); ok {
		if s.leading() {
			ul.Ensure(ctx, all)
			s.RunDueRoutines(ctx)
			s.RunDuePluginBatches(ctx)
		} else {
			ul.CloseAll()
		}
	}
}

// Pusher sends a notification to a user's devices.
type Pusher interface {
	Notify(userID string, n push.Notification)
}

// notifyActivity tells the owner when an agent starts waiting for them
// (a permission prompt) or a turn fails, once per change, unless the
// session's notifications are off.
func (s *Service) notifyActivity(sess *store.Session, prev, cur *Live) {
	if s.Push == nil || sess.NoNotifications || cur.Status.Activity == nil {
		return
	}
	state := cur.Status.Activity.State
	if prev.Status.Activity != nil && prev.Status.Activity.State == state {
		return
	}
	var title string
	switch state {
	case runner.ActivityNeedsPermission:
		title = sess.Name + " needs you"
	case runner.ActivityError:
		title = sess.Name + " hit an error"
	default:
		return
	}
	body := cur.Status.Activity.Detail
	if body == "" {
		body = "Open the session to see what it is waiting for."
	}
	s.Push.Notify(sess.OwnerID, push.Notification{Title: title, Body: body, URL: "/sessions/" + sess.ID, Tag: "session-" + sess.ID})
}

func refresh(sess *store.Session, st runner.Status) *store.Session {
	c := *sess
	if st.LastOutputAt != nil {
		t := *st.LastOutputAt
		c.LastOutputAt = &t
	}
	return &c
}

// changed reports whether the parts of the status the list page shows moved.
func changed(prev any, cur *Live) bool {
	p, ok := prev.(*Live)
	if !ok || p == nil {
		return true
	}
	a, b := p.Status, cur.Status
	return p.Err != cur.Err || a.Running != b.Running || a.NeedsAttention != b.NeedsAttention ||
		(a.ExitCode == nil) != (b.ExitCode == nil) || a.Tail != b.Tail || activityChanged(a.Activity, b.Activity)
}

func activityChanged(a, b *runner.Activity) bool {
	if (a == nil) != (b == nil) {
		return true
	}
	return a != nil && (a.State != b.State || a.Detail != b.Detail || a.Message != b.Message)
}

// ---- API view ----

// View is the JSON shape of a session in the API.
type View struct {
	ID             string              `json:"id"`
	Name           string              `json:"name"`
	Agent          string              `json:"agent"`
	Repos          []store.Repo        `json:"repos"`
	ImageTag       string              `json:"image_tag"`
	PVCSize        string              `json:"pvc_size"`
	StorageClass   string              `json:"storage_class"`
	RuntimeClass   string              `json:"runtime_class"`
	Resources      config.Resources    `json:"resources"`
	NodeSelector   map[string]string   `json:"node_selector"`
	Tolerations    []config.Toleration `json:"tolerations"`
	Env            map[string]string   `json:"env"`
	Autonomous     bool                `json:"autonomous"`
	GitCredentials bool                `json:"git_credentials"`
	// PickGitAccounts: the session gets only the git accounts GitAccounts
	// lists by id; false is every git account of the owner's.
	PickGitAccounts bool     `json:"pick_git_accounts"`
	GitAccounts     []string `json:"git_accounts"`
	// ContextCompression: billion-context instead of OpenCode's compaction.
	ContextCompression bool   `json:"context_compression"`
	Interface          string `json:"interface"`
	// Notifications: whether the hub sends push notifications about the
	// session.
	Notifications bool `json:"notifications"`
	// Unread: the agent finished a turn the owner has not looked at yet.
	Unread bool `json:"unread"`
	// DirectMessages: whether the session takes part in direct messages
	// between agents.
	DirectMessages bool `json:"direct_messages"`
	// Conversation is the hub's summary of a conversation session: model,
	// context use, the running turn, queued messages.
	Conversation json.RawMessage `json:"conversation,omitempty"`
	Egress       []string        `json:"egress"`
	Offline      bool            `json:"offline"`
	Persona      string          `json:"persona"`
	// Handle is the session's immutable chat name; mention it as @handle.
	Handle          string   `json:"handle"`
	AgentDefinition string   `json:"agent_definition"`
	K8sAccess       string   `json:"k8s_access"`
	K8sNamespaces   []string `json:"k8s_namespaces"`
	AIAccount       string   `json:"ai_account"`
	MCPServers      []string `json:"mcp_servers"`
	Skills          []string `json:"skills"`
	// WorkDir is the directory under /workspace the agent starts in; empty
	// is /workspace itself. Fixed at creation.
	WorkDir string `json:"work_dir"`
	// OriginID groups duplicates (store.Session.OriginID); null for a
	// session that is not a copy.
	OriginID *string `json:"origin_id"`
	// ProjectID is the project the session is listed in; null for none.
	ProjectID *string `json:"project_id"`
	// SandboxNamespace and SandboxHost describe the session's sandbox
	// cluster (sandbox mode only): its host namespace and the DNS name its
	// Ingress hosts go under.
	SandboxNamespace string     `json:"sandbox_namespace,omitempty"`
	SandboxHost      string     `json:"sandbox_host,omitempty"`
	State            string     `json:"state"`
	StateReason      string     `json:"state_reason"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	LastAttachedAt   *time.Time `json:"last_attached_at"`
	LastOutputAt     *time.Time `json:"last_output_at"`
	// Live fields come from the runner and are absent when it is unreachable.
	AgentRunning   *bool  `json:"agent_running,omitempty"`
	ExitCode       *int   `json:"exit_code,omitempty"`
	NeedsAttention bool   `json:"needs_attention"`
	Tail           string `json:"tail,omitempty"`
	// Activity is the agent's own account of what it is doing (from its
	// hooks), when the runner has one.
	Activity    *runner.Activity `json:"activity,omitempty"`
	Clients     int              `json:"clients"`
	RunnerError string           `json:"runner_error,omitempty"`
	PodName     string           `json:"pod_name"`
}

// View converts a row plus live status into the API shape.
func (s *Service) View(sess *store.Session) View {
	v := View{
		ID: sess.ID, Name: sess.Name, Agent: sess.Agent, Repos: sess.Repos,
		ImageTag: sess.ImageTag, PVCSize: sess.PVCSize, StorageClass: sess.StorageClass, RuntimeClass: sess.RuntimeClass, Resources: sess.Resources,
		NodeSelector: sess.NodeSelector, Tolerations: sess.Tolerations, Env: sess.Env, Autonomous: sess.Autonomous,
		GitCredentials: !sess.NoGitCredentials, PickGitAccounts: sess.PickGitAccounts, GitAccounts: nonNil(sess.GitAccounts), Notifications: !sess.NoNotifications, Unread: sess.Unread, DirectMessages: !sess.NoDirect, ContextCompression: sess.ContextCompression, Egress: sess.Egress, Offline: sess.Offline, Persona: sess.Persona, Handle: sess.Handle, WorkDir: sess.WorkDir, AgentDefinition: sess.AgentDefinition, K8sAccess: cmp.Or(sess.K8sAccess, store.K8sAccessOff), K8sNamespaces: sess.K8sNamespaces,
		AIAccount: sess.AIAccount, MCPServers: nonNil(sess.MCPServers), Skills: nonNil(sess.Skills), Interface: cmp.Or(sess.Interface, store.InterfaceTerminal), Conversation: sess.Conversation, State: sess.State, StateReason: sess.StateReason, CreatedAt: sess.CreatedAt, UpdatedAt: sess.UpdatedAt,
		LastAttachedAt: sess.LastAttachedAt, LastOutputAt: sess.LastOutputAt, PodName: reconcile.ObjectName(sess.ID),
	}
	if v.K8sAccess == store.K8sAccessSandbox && s.Defaults.K8sSandbox {
		v.SandboxNamespace = reconcile.SandboxNamespace(sess.ID, s.Defaults.Sandbox)
		v.SandboxHost = reconcile.SandboxHost(sess, s.Defaults.Sandbox)
	}
	if sess.OriginID != "" {
		origin := sess.OriginID
		v.OriginID = &origin
	}
	if sess.ProjectID != "" {
		project := sess.ProjectID
		v.ProjectID = &project
	}
	if v.Repos == nil {
		v.Repos = []store.Repo{}
	}
	if v.K8sNamespaces == nil {
		v.K8sNamespaces = []string{}
	}
	if v.Egress == nil {
		v.Egress = []string{}
	}
	if v.NodeSelector == nil {
		v.NodeSelector = map[string]string{}
	}
	if v.Tolerations == nil {
		v.Tolerations = []config.Toleration{}
	}
	if v.Env == nil {
		v.Env = map[string]string{}
	}
	if live, ok := s.Live(sess.ID); ok {
		if live.Err != "" {
			v.RunnerError = live.Err
		} else {
			running := live.Status.Running
			v.AgentRunning = &running
			v.ExitCode = live.Status.ExitCode
			v.NeedsAttention = live.Status.NeedsAttention
			v.Tail = live.Status.Tail
			v.Activity = live.Status.Activity
			v.Clients = live.Status.Clients
			if live.Status.LastOutputAt != nil && (v.LastOutputAt == nil || live.Status.LastOutputAt.After(*v.LastOutputAt)) {
				v.LastOutputAt = live.Status.LastOutputAt
			}
		}
	}
	return v
}

func (s *Service) viewPtr(sess *store.Session) *View {
	v := s.View(sess)
	return &v
}

// String helps logging.
func (v View) String() string { return fmt.Sprintf("%s (%s, %s)", v.Name, v.ID, v.State) }
