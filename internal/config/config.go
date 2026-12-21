// Package config loads the hub configuration from AGENTS_OPERATOR_* environment
// variables and fails fast on anything missing or malformed.
package config

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dseif0x/agents-operator/internal/egress"
)

// Prefix is prepended to every environment variable name.
const Prefix = "AGENTS_OPERATOR_"

// Resources is a CPU/memory request and limit pair in Kubernetes quantity
// syntax. Kept free of k8s types so it can live in the store too.
type Resources struct {
	Requests ResourceList `json:"requests"`
	Limits   ResourceList `json:"limits"`
}

// ResourceList is one side of Resources. On the wire it is a flat map like
// a Kubernetes resource list: cpu and memory plus any extended resource
// (nvidia.com/gpu, hugepages-2Mi …), which land in Extended.
type ResourceList struct {
	CPU      string
	Memory   string
	Extended map[string]string
}

// MarshalJSON writes the flat map form.
func (r ResourceList) MarshalJSON() ([]byte, error) {
	m := make(map[string]string, len(r.Extended)+2)
	for k, v := range r.Extended {
		m[k] = v
	}
	if r.CPU != "" {
		m["cpu"] = r.CPU
	}
	if r.Memory != "" {
		m["memory"] = r.Memory
	}
	return json.Marshal(m)
}

// UnmarshalJSON reads the flat map form; numbers (a chart value such as
// `cpu: 2`) are accepted and kept as written.
func (r *ResourceList) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return err
	}
	*r = ResourceList{}
	for k, v := range m {
		var s string
		switch t := v.(type) {
		case string:
			s = t
		case json.Number:
			s = t.String()
		case nil:
			continue
		default:
			return fmt.Errorf("resource %s: expected a quantity string, got %T", k, v)
		}
		switch k {
		case "cpu":
			r.CPU = s
		case "memory":
			r.Memory = s
		default:
			if r.Extended == nil {
				r.Extended = map[string]string{}
			}
			r.Extended[k] = s
		}
	}
	return nil
}

// Toleration mirrors corev1.Toleration without importing it.
type Toleration struct {
	Key               string `json:"key,omitempty"`
	Operator          string `json:"operator,omitempty"`
	Value             string `json:"value,omitempty"`
	Effect            string `json:"effect,omitempty"`
	TolerationSeconds *int64 `json:"tolerationSeconds,omitempty"`
}

// Config is the fully parsed hub configuration.
type Config struct {
	ListenAddr string
	// PprofAddr, when set, serves Go's net/http/pprof on its own listener
	// (e.g. ":6060") for chasing memory or goroutine leaks. Off by default:
	// it has no authentication, so only turn it on briefly.
	PprofAddr   string
	PublicURL   *url.URL
	DatabaseURL string
	Namespace   string
	// Kubeconfig is only used outside the cluster (make dev).
	Kubeconfig string

	RunnerImage           string
	RunnerImageTag        string
	RunnerImagePullPolicy string
	DefaultStorageClass   string
	DefaultPVCSize        string
	DefaultResources      Resources
	// MaxResources caps per-session resources; empty sides fall back to
	// the defaults (which then double as the cap).
	MaxResources       Resources
	RunnerNodeSelector map[string]string
	RunnerTolerations  []Toleration
	RunnerRuntimeClass string
	// RunnerGPUPriorityClass: priorityClassName for session pods with a GPU.
	RunnerGPUPriorityClass string
	// RunnerServiceAccount is the read-only ServiceAccount sessions may opt
	// into; empty means the option is off.
	RunnerServiceAccount string
	// RunnerNamespaceWrite enables the "namespace" access mode: a session
	// gets an account of its own with RunnerWriteClusterRole in the
	// namespaces it lists, on top of RunnerReadClusterRole (in the hub
	// namespace, or cluster-wide with RunnerClusterWideRead). The chart
	// grants the hub the RBAC for it and sets all four.
	RunnerNamespaceWrite   bool
	RunnerReadClusterRole  string
	RunnerWriteClusterRole string
	RunnerClusterWideRead  bool
	// RunnerNetworkPolicy says the chart's default-deny NetworkPolicy
	// covers session pods; only then may the hub add per-session egress
	// policies (alone, one would isolate the pod instead of opening it), and
	// only then does the chart grant the RBAC for them.
	RunnerNetworkPolicy bool
	// RunnerMCPAutoAllow lets sessions reach the MCP servers they picked on
	// the local network (cluster Services, LAN addresses).
	RunnerMCPAutoAllow bool
	// RunnerEgressAllowed are the ranges a session may open on top of that
	// policy, RunnerEgressDenied the ones it never may (the cluster's own).
	// Empty RunnerEgressAllowed turns per-session egress off.
	RunnerEgressAllowed []string
	RunnerEgressDenied  []string
	// Offline configures offline sessions (chart values
	// runner.networkPolicy.offline).
	Offline Offline
	// Sandbox configures the "sandbox" access mode: a vcluster per session.
	Sandbox Sandbox
	// HubServiceAccount is the hub's own ServiceAccount, which the sandbox
	// mode binds in each sandbox namespace.
	HubServiceAccount string
	// RunnerExtraEnv is injected into every session pod (non-secret).
	RunnerExtraEnv map[string]string
	// RunnerTmpInit adds the root init container that gives /tmp the sticky
	// bit (see reconcile.Config.TmpInit).
	RunnerTmpInit bool

	CookieSecret      []byte
	AdminUsername     string
	AdminPasswordHash string
	// AdminPassword is a plaintext alternative to AdminPasswordHash, hashed
	// at startup. The chart uses it for the generated password.
	AdminPassword string
	IdleStopAfter time.Duration
	// AttachmentMaxAge is how long the files of conversations and chats
	// keep their data (0 = for ever). The text is never removed.
	AttachmentMaxAge time.Duration
	AllowedHosts     []string
	LogLevel         string

	ReconcileInterval time.Duration
	StatusPollEvery   time.Duration
	// LeaderLease is the coordination.k8s.io Lease hubs elect a leader on;
	// empty runs without an election (development, exactly one process).
	// PodName is this process's identity in it.
	LeaderLease string
	PodName     string
	// ShutdownDelay is how long the hub stays up but unready after SIGTERM
	// before it releases the Lease and drains, so endpoints catch up.
	ShutdownDelay time.Duration
	// HubPodLabels lets the reconciler find itself for NetworkPolicy docs;
	// unused by code today, kept for the chart's sake.

	// Speech configures speech input: the hub hands recordings from the UI
	// to a speech-to-text service. Off unless Speech.URL is set.
	Speech Speech
	// Plugins are declared plugins (PLUGINS, chart values plugins): made or
	// updated at start with their owner, name and token (docs/PLUGINS.md).
	Plugins []PluginConfig
}

// PluginConfig is a plugin from the configuration. The token is read from
// the environment variable TokenEnv (a Secret's key).
type PluginConfig struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Owner    string `json:"owner"`
	TokenEnv string `json:"tokenEnv"`
	Token    string `json:"-"`
}

// Speech is the speech-to-text service behind the composer's microphone
// button (chart values speech.*): anything that speaks the OpenAI
// transcription API, a hosted service or a local Whisper server.
type Speech struct {
	// URL is the API's base URL; the hub posts to URL + "/audio/transcriptions".
	URL string
	// APIKey is sent as a bearer token; empty sends none.
	APIKey string
	// Model is the model name the service is asked for.
	Model string
	// Language is the language of the recordings (ISO 639-1, "de"); empty
	// lets the service detect it.
	Language string
	// Timeout is how long the hub waits for the service.
	Timeout time.Duration
	// StreamURL is the WebSocket address of a streaming speech-to-text
	// service (ws:// or wss://; http(s) is read as such): with it the UI
	// writes what is said into the field while it is said. Empty: every
	// dictation is one recording, transcribed after it ends.
	StreamURL string
}

// Enabled reports whether speech input is configured.
func (s Speech) Enabled() bool { return s.URL != "" }

// StreamEnabled reports whether live dictation is configured. It comes on
// top of speech input: the UI falls back to a recording when the stream
// fails, so it is off without a URL to post recordings to.
func (s Speech) StreamEnabled() bool { return s.Enabled() && s.StreamURL != "" }

// StreamKey is the key to send to the streaming service: the API key, when
// the stream is on the host the recordings go to. A key made for one
// service is not handed to another.
func (s Speech) StreamKey() string {
	a, errA := url.Parse(s.URL)
	b, errB := url.Parse(s.StreamURL)
	if errA != nil || errB != nil || !strings.EqualFold(a.Host, b.Host) {
		return ""
	}
	return s.APIKey
}

// Offline is what the hub knows of offline sessions. The chart's second
// NetworkPolicy does the work: it selects the pods the hub labels offline
// and lets them reach only what the owner of the cluster listed there.
type Offline struct {
	// Enabled offers the option; it needs the chart's NetworkPolicies.
	Enabled bool
	// DNS says offline pods may query the cluster DNS. Without it they get
	// a resolver that answers nothing, and HostAliases for the names they
	// need.
	DNS bool
	// HostAliases are written to an offline pod's /etc/hosts.
	HostAliases []HostAlias
}

// HostAlias is one /etc/hosts line: an address and its names.
type HostAlias struct {
	IP        string   `json:"ip"`
	Hostnames []string `json:"hostnames"`
}

func (o Offline) validate(networkPolicy bool) error {
	if !o.Enabled {
		return nil
	}
	if !networkPolicy {
		return fmt.Errorf("%sRUNNER_OFFLINE needs %sRUNNER_NETWORK_POLICY: without the chart's NetworkPolicies an offline session would not be cut off", Prefix, Prefix)
	}
	for _, a := range o.HostAliases {
		if _, err := netip.ParseAddr(a.IP); err != nil || len(a.Hostnames) == 0 {
			return fmt.Errorf("%sRUNNER_OFFLINE_HOST_ALIASES: each entry needs an ip and hostnames, got %q", Prefix, a.IP)
		}
	}
	return nil
}

// Sandbox is the "sandbox" access mode's configuration (chart values
// runner.sandbox.*): every such session gets a namespace named
// NamespacePrefix+<session id> with a vcluster installed by a Helm Job.
type Sandbox struct {
	Enabled         bool
	Domain          string // Ingress hosts go under <session>.<Domain>; empty turns Ingress sync off
	NamespacePrefix string
	PodSecurity     string // Pod Security Standard enforced in the namespace: baseline or restricted
	ChartRepo       string
	ChartName       string
	ChartVersion    string
	InstallerImage  string
	// HubRole and InstallerRole are the chart's two ClusterRoles bound in
	// each sandbox namespace: the hub's rights there, and the installer
	// Job's (removed again once the install succeeded).
	HubRole       string
	InstallerRole string
	// IngressFrom are NetworkPolicy peers (raw JSON) allowed to reach the
	// sandbox's workloads: the ingress controller.
	IngressFrom json.RawMessage
	// Values are extra vcluster chart values merged over the hub's.
	Values map[string]any
}

// EgressPolicy is what sessions may open on the local network. It is empty
// (off) without the chart's NetworkPolicy.
func (c *Config) EgressPolicy() (egress.Policy, error) {
	if !c.RunnerNetworkPolicy {
		return egress.Policy{}, nil
	}
	allowed, err := egress.ParsePrefixes(c.RunnerEgressAllowed)
	if err != nil {
		return egress.Policy{}, fmt.Errorf("%sRUNNER_EGRESS_ALLOWED: %w", Prefix, err)
	}
	denied, err := egress.ParsePrefixes(c.RunnerEgressDenied)
	if err != nil {
		return egress.Policy{}, fmt.Errorf("%sRUNNER_EGRESS_DENIED: %w", Prefix, err)
	}
	return egress.Policy{Allowed: allowed, Denied: denied}, nil
}

// RunnerImageRef returns image:tag.
func (c *Config) RunnerImageRef() string {
	return c.RunnerImage + ":" + c.RunnerImageTag
}

// PublicHost is the host[:port] part of PublicURL.
func (c *Config) PublicHost() string { return c.PublicURL.Host }

// Secure reports whether cookies must carry the Secure flag.
func (c *Config) Secure() bool { return c.PublicURL.Scheme == "https" }

type lookup func(string) (string, bool)

func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "agents-operator"
	}
	return h
}

// Load reads the configuration from the environment.
var pluginIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func Load() (*Config, error) {
	return load(os.LookupEnv)
}

func load(get lookup) (*Config, error) {
	var errs []error
	str := func(key, def string) string {
		if v, ok := get(Prefix + key); ok && v != "" {
			return v
		}
		return def
	}
	required := func(key string) string {
		v := str(key, "")
		if v == "" {
			errs = append(errs, fmt.Errorf("%s%s is required", Prefix, key))
		}
		return v
	}
	dur := func(key string, def time.Duration) time.Duration {
		v := str(key, "")
		if v == "" {
			return def
		}
		d, err := time.ParseDuration(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s%s: %w", Prefix, key, err))
		}
		return d
	}
	// age is a duration that may also be given in days ("30d").
	age := func(key string) time.Duration {
		v := str(key, "")
		if v == "" || v == "0" {
			return 0
		}
		var d time.Duration
		var err error
		if n, ok := strings.CutSuffix(v, "d"); ok {
			var days float64
			days, err = strconv.ParseFloat(n, 64)
			d = time.Duration(days * 24 * float64(time.Hour))
		} else {
			d, err = time.ParseDuration(v)
		}
		if err == nil && d < 0 {
			err = errors.New("must not be negative")
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s%s: %q is not a duration like 30d or 720h: %w", Prefix, key, v, err))
		}
		return d
	}
	boolean := func(key string, def bool) bool {
		v := str(key, "")
		if v == "" {
			return def
		}
		b, err := strconv.ParseBool(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s%s: %w", Prefix, key, err))
		}
		return b
	}
	jsonInto := func(key string, dst any) {
		v := str(key, "")
		if v == "" {
			return
		}
		if err := json.Unmarshal([]byte(v), dst); err != nil {
			errs = append(errs, fmt.Errorf("%s%s: invalid JSON: %w", Prefix, key, err))
		}
	}

	c := &Config{
		ListenAddr:             str("LISTEN_ADDR", ":8080"),
		PprofAddr:              str("PPROF_ADDR", ""),
		DatabaseURL:            required("DATABASE_URL"),
		Kubeconfig:             str("KUBECONFIG", ""),
		RunnerImage:            str("RUNNER_IMAGE", "ghcr.io/dseif0x/agents-operator-runner"),
		RunnerImageTag:         str("RUNNER_IMAGE_TAG", "latest"),
		RunnerImagePullPolicy:  str("RUNNER_IMAGE_PULL_POLICY", "IfNotPresent"),
		DefaultStorageClass:    str("DEFAULT_STORAGE_CLASS", ""),
		DefaultPVCSize:         str("DEFAULT_PVC_SIZE", "20Gi"),
		RunnerRuntimeClass:     str("RUNNER_RUNTIME_CLASS", ""),
		RunnerGPUPriorityClass: str("RUNNER_GPU_PRIORITY_CLASS", ""),
		RunnerServiceAccount:   str("RUNNER_SERVICE_ACCOUNT", ""),
		RunnerNamespaceWrite:   boolean("RUNNER_NAMESPACE_WRITE", false),
		RunnerReadClusterRole:  str("RUNNER_READ_CLUSTER_ROLE", "view"),
		RunnerWriteClusterRole: str("RUNNER_WRITE_CLUSTER_ROLE", "edit"),
		RunnerClusterWideRead:  boolean("RUNNER_CLUSTER_WIDE_READ", false),
		RunnerTmpInit:          boolean("RUNNER_TMP_INIT", true),
		RunnerNetworkPolicy:    boolean("RUNNER_NETWORK_POLICY", false),
		RunnerMCPAutoAllow:     boolean("RUNNER_MCP_AUTO_ALLOW", false),
		HubServiceAccount:      str("HUB_SERVICE_ACCOUNT", ""),
		Offline:                Offline{Enabled: boolean("RUNNER_OFFLINE", false), DNS: boolean("RUNNER_OFFLINE_DNS", false)},
		Sandbox: Sandbox{
			Enabled:         boolean("SANDBOX_ENABLED", false),
			Domain:          strings.ToLower(strings.Trim(str("SANDBOX_DOMAIN", ""), ". ")),
			NamespacePrefix: str("SANDBOX_NAMESPACE_PREFIX", "sandbox-"),
			PodSecurity:     str("SANDBOX_POD_SECURITY", "baseline"),
			ChartRepo:       str("SANDBOX_CHART_REPO", "https://charts.loft.sh"),
			ChartName:       str("SANDBOX_CHART_NAME", "vcluster"),
			ChartVersion:    str("SANDBOX_CHART_VERSION", "0.37.3"),
			InstallerImage:  str("SANDBOX_INSTALLER_IMAGE", "alpine/helm:3.22.0"),
			HubRole:         str("SANDBOX_HUB_ROLE", ""),
			InstallerRole:   str("SANDBOX_INSTALLER_ROLE", ""),
		},
		AdminUsername:     str("ADMIN_USERNAME", "admin"),
		AdminPasswordHash: str("ADMIN_PASSWORD_HASH", ""),
		AdminPassword:     str("ADMIN_PASSWORD", ""),
		IdleStopAfter:     dur("IDLE_STOP_AFTER", 0),
		AttachmentMaxAge:  age("ATTACHMENT_MAX_AGE"),
		LogLevel:          str("LOG_LEVEL", "info"),
		ReconcileInterval: dur("RECONCILE_INTERVAL", 30*time.Second),
		LeaderLease:       str("LEADER_LEASE", ""),
		PodName:           str("POD_NAME", hostname()),
		ShutdownDelay:     dur("SHUTDOWN_DELAY", 2*time.Second),
		StatusPollEvery:   dur("STATUS_POLL_INTERVAL", 10*time.Second),
		DefaultResources: Resources{
			Requests: ResourceList{CPU: str("DEFAULT_CPU_REQUEST", "250m"), Memory: str("DEFAULT_MEMORY_REQUEST", "512Mi")},
			Limits:   ResourceList{CPU: str("DEFAULT_CPU_LIMIT", "2"), Memory: str("DEFAULT_MEMORY_LIMIT", "4Gi")},
		},
	}
	if raw := str("PLUGINS", ""); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c.Plugins); err != nil {
			errs = append(errs, fmt.Errorf("%sPLUGINS must be a JSON list of {id, name, owner, tokenEnv}: %w", Prefix, err))
		}
		seen := map[string]bool{}
		for i := range c.Plugins {
			pc := &c.Plugins[i]
			switch {
			case !pluginIDRE.MatchString(pc.ID) || seen[pc.ID]:
				errs = append(errs, fmt.Errorf("%sPLUGINS[%d].id must be a unique name of a-z, 0-9 and -", Prefix, i))
			case pc.Owner == "":
				errs = append(errs, fmt.Errorf("%sPLUGINS[%d] (%s) needs an owner (a username)", Prefix, i, pc.ID))
			case pc.TokenEnv == "":
				errs = append(errs, fmt.Errorf("%sPLUGINS[%d] (%s) needs tokenEnv", Prefix, i, pc.ID))
			default:
				if v, ok := get(pc.TokenEnv); ok && len(v) >= 16 {
					pc.Token = v
				} else {
					errs = append(errs, fmt.Errorf("%sPLUGINS[%d] (%s): %s is unset or shorter than 16 characters", Prefix, i, pc.ID, pc.TokenEnv))
				}
			}
			seen[pc.ID] = true
		}
	}
	c.Speech = Speech{
		URL:       strings.TrimRight(str("SPEECH_URL", ""), "/"),
		APIKey:    str("SPEECH_API_KEY", ""),
		Model:     str("SPEECH_MODEL", "whisper-1"),
		Language:  str("SPEECH_LANGUAGE", ""),
		Timeout:   dur("SPEECH_TIMEOUT", time.Minute),
		StreamURL: speechStreamURL(str("SPEECH_STREAM_URL", "")),
	}
	if err := c.Speech.validate(); err != nil {
		errs = append(errs, err)
	}
	jsonInto("DEFAULT_RESOURCES", &c.DefaultResources)
	jsonInto("MAX_RESOURCES", &c.MaxResources)
	jsonInto("RUNNER_NODE_SELECTOR", &c.RunnerNodeSelector)
	jsonInto("RUNNER_TOLERATIONS", &c.RunnerTolerations)
	jsonInto("RUNNER_EXTRA_ENV", &c.RunnerExtraEnv)
	jsonInto("RUNNER_EGRESS_ALLOWED", &c.RunnerEgressAllowed)
	jsonInto("RUNNER_EGRESS_DENIED", &c.RunnerEgressDenied)
	jsonInto("RUNNER_OFFLINE_HOST_ALIASES", &c.Offline.HostAliases)
	if err := c.Offline.validate(c.RunnerNetworkPolicy); err != nil {
		errs = append(errs, err)
	}
	jsonInto("SANDBOX_VALUES", &c.Sandbox.Values)
	if v := str("SANDBOX_INGRESS_FROM", ""); v != "" {
		if !json.Valid([]byte(v)) {
			errs = append(errs, fmt.Errorf("%sSANDBOX_INGRESS_FROM: invalid JSON", Prefix))
		} else {
			c.Sandbox.IngressFrom = json.RawMessage(v)
		}
	}
	if c.Sandbox.Enabled {
		if err := c.Sandbox.validate(c.HubServiceAccount); err != nil {
			errs = append(errs, err)
		}
	}
	if _, err := c.EgressPolicy(); err != nil {
		errs = append(errs, err)
	}

	if raw := required("PUBLIC_URL"); raw != "" {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			errs = append(errs, fmt.Errorf("%sPUBLIC_URL must be an absolute http(s) URL", Prefix))
		} else {
			c.PublicURL = u
		}
	}

	if raw := required("COOKIE_SECRET"); raw != "" {
		b, err := hex.DecodeString(raw)
		if err != nil || len(b) < 32 {
			errs = append(errs, fmt.Errorf("%sCOOKIE_SECRET must be at least 32 bytes hex", Prefix))
		}
		c.CookieSecret = b
	}

	c.Namespace = str("NAMESPACE", "")
	if c.Namespace == "" {
		if b, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace"); err == nil {
			c.Namespace = strings.TrimSpace(string(b))
		}
	}
	if c.Namespace == "" {
		c.Namespace = "default"
	}

	if v := str("ALLOWED_HOSTS", ""); v != "" {
		for _, h := range strings.Split(v, ",") {
			if h = strings.TrimSpace(h); h != "" {
				c.AllowedHosts = append(c.AllowedHosts, strings.ToLower(h))
			}
		}
	}
	if c.PublicURL != nil {
		c.AllowedHosts = appendUnique(c.AllowedHosts, strings.ToLower(c.PublicURL.Host))
		if host := c.PublicURL.Hostname(); host != c.PublicURL.Host {
			c.AllowedHosts = appendUnique(c.AllowedHosts, strings.ToLower(host))
		}
	}
	if _, _, err := splitAddr(c.ListenAddr); err != nil {
		errs = append(errs, fmt.Errorf("%sLISTEN_ADDR: %w", Prefix, err))
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return c, nil
}

func appendUnique(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

func splitAddr(addr string) (string, int, error) {
	i := strings.LastIndex(addr, ":")
	if i < 0 {
		return "", 0, errors.New("missing port")
	}
	port, err := strconv.Atoi(addr[i+1:])
	if err != nil {
		return "", 0, fmt.Errorf("bad port: %w", err)
	}
	return addr[:i], port, nil
}

var speechLanguageRE = regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)

// speechStreamURL is a stream address as a WebSocket's: http is read as ws,
// https as wss. Anything else is left for validate to refuse.
func speechStreamURL(s string) string {
	if rest, ok := strings.CutPrefix(s, "http://"); ok {
		return "ws://" + rest
	}
	if rest, ok := strings.CutPrefix(s, "https://"); ok {
		return "wss://" + rest
	}
	return s
}

// validate checks the speech settings; all of them are optional.
func (s Speech) validate() error {
	if s.URL != "" {
		if u, err := url.Parse(s.URL); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("%sSPEECH_URL must be an absolute http(s) URL without credentials or a query, such as http://whisper:8000/v1", Prefix)
		}
	}
	if s.StreamURL != "" {
		if u, err := url.Parse(s.StreamURL); err != nil || u.Host == "" || (u.Scheme != "ws" && u.Scheme != "wss") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("%sSPEECH_STREAM_URL must be an absolute ws(s) or http(s) URL without credentials or a query, such as ws://whisper:8000/stream", Prefix)
		}
	}
	if s.Language != "" && !speechLanguageRE.MatchString(s.Language) {
		return fmt.Errorf("%sSPEECH_LANGUAGE must be a language code such as de or en", Prefix)
	}
	if s.Timeout <= 0 {
		return fmt.Errorf("%sSPEECH_TIMEOUT must be a positive duration", Prefix)
	}
	return nil
}

var (
	sandboxPrefixRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,14}[a-z0-9-])?$`)
	sandboxDomainRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)*[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// validate checks what the sandbox mode needs from the chart.
func (s Sandbox) validate(hubServiceAccount string) error {
	switch {
	case hubServiceAccount == "":
		return fmt.Errorf("%sSANDBOX_ENABLED needs %sHUB_SERVICE_ACCOUNT", Prefix, Prefix)
	case s.HubRole == "" || s.InstallerRole == "":
		return fmt.Errorf("%sSANDBOX_ENABLED needs %sSANDBOX_HUB_ROLE and %sSANDBOX_INSTALLER_ROLE", Prefix, Prefix, Prefix)
	case !sandboxPrefixRE.MatchString(s.NamespacePrefix):
		// A session id is 36 characters; prefix plus id must stay a DNS label.
		return fmt.Errorf("%sSANDBOX_NAMESPACE_PREFIX must be at most 16 lowercase letters, digits or dashes", Prefix)
	case s.PodSecurity != "baseline" && s.PodSecurity != "restricted":
		return fmt.Errorf("%sSANDBOX_POD_SECURITY must be baseline or restricted", Prefix)
	case s.Domain != "" && (len(s.Domain) > 200 || !sandboxDomainRE.MatchString(s.Domain)):
		return fmt.Errorf("%sSANDBOX_DOMAIN must be a DNS name", Prefix)
	case s.ChartRepo == "" && !strings.HasPrefix(s.ChartName, "oci://"):
		return fmt.Errorf("%sSANDBOX_CHART_REPO is empty and %sSANDBOX_CHART_NAME is not an oci:// reference", Prefix, Prefix)
	case s.ChartName == "" || s.ChartVersion == "" || s.InstallerImage == "":
		return fmt.Errorf("%sSANDBOX_CHART_NAME, _CHART_VERSION and _INSTALLER_IMAGE must be set", Prefix)
	}
	return nil
}
