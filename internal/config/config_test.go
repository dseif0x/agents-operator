package config

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) lookup {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestLoadRequired(t *testing.T) {
	_, err := load(env(map[string]string{}))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"DATABASE_URL", "PUBLIC_URL", "COOKIE_SECRET"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %s: %v", want, err)
		}
	}
}

func TestLoadDefaults(t *testing.T) {
	c, err := load(env(map[string]string{
		"AGENTS_OPERATOR_DATABASE_URL":       "postgres://x",
		"AGENTS_OPERATOR_PUBLIC_URL":         "https://agents-operator.example.com",
		"AGENTS_OPERATOR_COOKIE_SECRET":      strings.Repeat("ab", 32),
		"AGENTS_OPERATOR_NAMESPACE":          "agents-operator",
		"AGENTS_OPERATOR_ALLOWED_HOSTS":      "localhost:8080, Other.Example.com",
		"AGENTS_OPERATOR_RUNNER_TOLERATIONS": `[{"key":"arm","operator":"Exists"}]`,
		"AGENTS_OPERATOR_IDLE_STOP_AFTER":    "4h",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.ListenAddr != ":8080" || c.DefaultPVCSize != "20Gi" || c.RunnerImageTag != "latest" {
		t.Errorf("defaults wrong: %+v", c)
	}
	if c.LeaderLease != "" || c.PodName == "" || c.ShutdownDelay != 2*time.Second {
		t.Errorf("leader defaults wrong: lease=%q pod=%q delay=%s", c.LeaderLease, c.PodName, c.ShutdownDelay)
	}
	if !c.Secure() || c.PublicHost() != "agents-operator.example.com" {
		t.Errorf("public url wrong: %+v", c.PublicURL)
	}
	want := []string{"localhost:8080", "other.example.com", "agents-operator.example.com"}
	if strings.Join(c.AllowedHosts, ",") != strings.Join(want, ",") {
		t.Errorf("allowed hosts = %v", c.AllowedHosts)
	}
	if len(c.RunnerTolerations) != 1 || c.RunnerTolerations[0].Key != "arm" {
		t.Errorf("tolerations = %+v", c.RunnerTolerations)
	}
	if c.IdleStopAfter.Hours() != 4 {
		t.Errorf("idle = %v", c.IdleStopAfter)
	}
	if c.DefaultResources.Limits.CPU != "2" {
		t.Errorf("resources = %+v", c.DefaultResources)
	}
}

func TestLoadBadValues(t *testing.T) {
	_, err := load(env(map[string]string{
		"AGENTS_OPERATOR_DATABASE_URL":  "postgres://x",
		"AGENTS_OPERATOR_PUBLIC_URL":    "not a url",
		"AGENTS_OPERATOR_COOKIE_SECRET": "abcd",
		"AGENTS_OPERATOR_LISTEN_ADDR":   "nope",
	}))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"PUBLIC_URL", "COOKIE_SECRET", "LISTEN_ADDR"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %s: %v", want, err)
		}
	}
}

func TestResourceListJSON(t *testing.T) {
	var r Resources
	// A chart value with a bare number and an extended resource.
	if err := json.Unmarshal([]byte(`{"requests":{"cpu":"250m"},"limits":{"cpu":2,"memory":"4Gi","nvidia.com/gpu":"1"}}`), &r); err != nil {
		t.Fatal(err)
	}
	if r.Limits.CPU != "2" || r.Limits.Memory != "4Gi" || r.Limits.Extended["nvidia.com/gpu"] != "1" || r.Requests.CPU != "250m" || r.Requests.Extended != nil {
		t.Fatalf("parsed = %+v", r)
	}
	out, _ := json.Marshal(r.Limits)
	if string(out) != `{"cpu":"2","memory":"4Gi","nvidia.com/gpu":"1"}` {
		t.Fatalf("marshal = %s", out)
	}
	// Empty sides marshal as {} and round-trip.
	out, _ = json.Marshal(ResourceList{})
	if string(out) != `{}` {
		t.Fatalf("empty = %s", out)
	}
	if err := json.Unmarshal([]byte(`{"cpu":true}`), &r.Limits); err == nil {
		t.Fatal("non-quantity accepted")
	}
}

func TestEgressPolicy(t *testing.T) {
	base := map[string]string{
		"AGENTS_OPERATOR_DATABASE_URL":          "postgres://x",
		"AGENTS_OPERATOR_PUBLIC_URL":            "https://agents-operator.example.com",
		"AGENTS_OPERATOR_COOKIE_SECRET":         strings.Repeat("ab", 32),
		"AGENTS_OPERATOR_RUNNER_EGRESS_ALLOWED": `["192.168.0.0/16"]`,
		"AGENTS_OPERATOR_RUNNER_EGRESS_DENIED":  `["10.42.0.0/16"]`,
	}
	// Without the chart's NetworkPolicy the ranges are ignored: off.
	c, err := load(env(base))
	if err != nil {
		t.Fatal(err)
	}
	if p, err := c.EgressPolicy(); err != nil || p.Enabled() {
		t.Fatalf("policy without network policy = %+v, %v", p, err)
	}
	base["AGENTS_OPERATOR_RUNNER_NETWORK_POLICY"] = "true"
	if c, err = load(env(base)); err != nil {
		t.Fatal(err)
	}
	p, err := c.EgressPolicy()
	if err != nil || len(p.Allowed) != 1 || p.Allowed[0].String() != "192.168.0.0/16" || len(p.Denied) != 1 {
		t.Fatalf("policy = %+v, %v", p, err)
	}
	// A bad CIDR stops the hub at startup.
	base["AGENTS_OPERATOR_RUNNER_EGRESS_ALLOWED"] = `["192.168.0.0/33"]`
	if _, err := load(env(base)); err == nil || !strings.Contains(err.Error(), "RUNNER_EGRESS_ALLOWED") {
		t.Fatalf("bad CIDR: %v", err)
	}
}

func TestLoadSandbox(t *testing.T) {
	base := map[string]string{
		"AGENTS_OPERATOR_DATABASE_URL":  "postgres://x",
		"AGENTS_OPERATOR_PUBLIC_URL":    "https://agents-operator.example.com",
		"AGENTS_OPERATOR_COOKIE_SECRET": strings.Repeat("ab", 32),
	}
	with := func(extra map[string]string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	ok := map[string]string{
		"AGENTS_OPERATOR_SANDBOX_ENABLED":        "true",
		"AGENTS_OPERATOR_SANDBOX_DOMAIN":         "Sandbox.Example.com.",
		"AGENTS_OPERATOR_HUB_SERVICE_ACCOUNT":    "agents-operator",
		"AGENTS_OPERATOR_SANDBOX_HUB_ROLE":       "hub",
		"AGENTS_OPERATOR_SANDBOX_INSTALLER_ROLE": "installer",
		"AGENTS_OPERATOR_SANDBOX_VALUES":         `{"controlPlane":{"statefulSet":{"scheduling":{"nodeSelector":{"kubernetes.io/arch":"amd64"}}}}}`,
		"AGENTS_OPERATOR_SANDBOX_INGRESS_FROM":   `[{"namespaceSelector":{}}]`,
	}
	c, err := load(env(with(ok)))
	if err != nil {
		t.Fatal(err)
	}
	s := c.Sandbox
	if !s.Enabled || s.Domain != "sandbox.example.com" || s.NamespacePrefix != "sandbox-" || s.PodSecurity != "baseline" ||
		s.ChartName != "vcluster" || s.ChartVersion == "" || s.InstallerImage == "" || len(s.IngressFrom) == 0 || s.Values["controlPlane"] == nil {
		t.Fatalf("sandbox = %+v", s)
	}
	for key, bad := range map[string]string{
		"AGENTS_OPERATOR_HUB_SERVICE_ACCOUNT":      "",
		"AGENTS_OPERATOR_SANDBOX_POD_SECURITY":     "privileged",
		"AGENTS_OPERATOR_SANDBOX_NAMESPACE_PREFIX": "Way-Too-Long-Prefix-",
		"AGENTS_OPERATOR_SANDBOX_DOMAIN":           "bad_domain",
		"AGENTS_OPERATOR_SANDBOX_INGRESS_FROM":     "[",
	} {
		m := with(ok)
		m[key] = bad
		if _, err := load(env(m)); err == nil {
			t.Errorf("%s=%q accepted", key, bad)
		}
	}
	// Off: nothing is checked.
	if _, err := load(env(base)); err != nil {
		t.Fatal(err)
	}
}

func TestLoadSpeech(t *testing.T) {
	base := map[string]string{
		"AGENTS_OPERATOR_DATABASE_URL":  "postgres://x",
		"AGENTS_OPERATOR_PUBLIC_URL":    "https://agents-operator.example.com",
		"AGENTS_OPERATOR_COOKIE_SECRET": strings.Repeat("ab", 32),
	}
	with := func(extra map[string]string) lookup {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return env(m)
	}
	// Off unless a URL is set; the other settings alone turn nothing on.
	c, err := load(with(map[string]string{"AGENTS_OPERATOR_SPEECH_MODEL": "x", "AGENTS_OPERATOR_SPEECH_API_KEY": "k"}))
	if err != nil || c.Speech.Enabled() {
		t.Fatalf("speech without a URL: %+v, %v", c, err)
	}
	c, err = load(with(map[string]string{"AGENTS_OPERATOR_SPEECH_URL": "http://whisper.ai.svc:8000/v1/"}))
	if err != nil {
		t.Fatal(err)
	}
	if s := c.Speech; !s.Enabled() || s.URL != "http://whisper.ai.svc:8000/v1" || s.Model != "whisper-1" || s.Language != "" || s.APIKey != "" || s.Timeout != time.Minute {
		t.Errorf("defaults = %+v", s)
	}
	c, err = load(with(map[string]string{
		"AGENTS_OPERATOR_SPEECH_URL":      "https://api.openai.com/v1",
		"AGENTS_OPERATOR_SPEECH_API_KEY":  "sk-x",
		"AGENTS_OPERATOR_SPEECH_MODEL":    "gpt-4o-mini-transcribe",
		"AGENTS_OPERATOR_SPEECH_LANGUAGE": "de",
		"AGENTS_OPERATOR_SPEECH_TIMEOUT":  "90s",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if s := c.Speech; s.URL != "https://api.openai.com/v1" || s.APIKey != "sk-x" || s.Model != "gpt-4o-mini-transcribe" || s.Language != "de" || s.Timeout != 90*time.Second {
		t.Errorf("speech = %+v", s)
	}
	// Live dictation: off without a stream address, and without a service
	// to post recordings to, which the UI falls back on.
	if c.Speech.StreamEnabled() || c.Speech.StreamKey() != "" {
		t.Errorf("a stream without an address: %+v", c.Speech)
	}
	c, err = load(with(map[string]string{"AGENTS_OPERATOR_SPEECH_STREAM_URL": "ws://whisper.ai.svc:8000/stream"}))
	if err != nil || c.Speech.Enabled() || c.Speech.StreamEnabled() {
		t.Fatalf("a stream without a URL for recordings: %+v, %v", c, err)
	}
	// The address is a WebSocket's, however it is written; the key goes to
	// the stream only when it is on the host the recordings go to.
	for given, want := range map[string]struct {
		url string
		key string
	}{
		"ws://whisper.ai.svc:8000/stream":        {"ws://whisper.ai.svc:8000/stream", "k"},
		"http://WHISPER.ai.svc:8000/v1/realtime": {"ws://WHISPER.ai.svc:8000/v1/realtime", "k"},
		"https://whisper.ai.svc:8000/stream/":    {"wss://whisper.ai.svc:8000/stream/", "k"},
		"wss://stt.example.com/stream":           {"wss://stt.example.com/stream", ""},
		"ws://whisper.ai.svc:9000/stream":        {"ws://whisper.ai.svc:9000/stream", ""},
	} {
		c, err = load(with(map[string]string{
			"AGENTS_OPERATOR_SPEECH_URL":        "http://whisper.ai.svc:8000/v1",
			"AGENTS_OPERATOR_SPEECH_API_KEY":    "k",
			"AGENTS_OPERATOR_SPEECH_STREAM_URL": given,
		}))
		if err != nil {
			t.Fatalf("%s: %v", given, err)
		}
		if s := c.Speech; !s.StreamEnabled() || s.StreamURL != want.url || s.StreamKey() != want.key {
			t.Errorf("%s: stream = %q, key %q, want %q, key %q", given, s.StreamURL, s.StreamKey(), want.url, want.key)
		}
	}
	for name, bad := range map[string]map[string]string{
		"a stream without a scheme":  {"AGENTS_OPERATOR_SPEECH_STREAM_URL": "whisper:8000/stream"},
		"a stream with credentials":  {"AGENTS_OPERATOR_SPEECH_STREAM_URL": "wss://user:key@stt.example.com/stream"},
		"a stream with a query":      {"AGENTS_OPERATOR_SPEECH_STREAM_URL": "wss://stt.example.com/stream?key=abc"},
		"a stream of another scheme": {"AGENTS_OPERATOR_SPEECH_STREAM_URL": "ftp://stt.example.com/stream"},
		"a stream without a host":    {"AGENTS_OPERATOR_SPEECH_STREAM_URL": "ws:///stream"},
		"a URL without a scheme":     {"AGENTS_OPERATOR_SPEECH_URL": "whisper:8000/v1"},
		"a URL with credentials":     {"AGENTS_OPERATOR_SPEECH_URL": "https://user:key@stt.example.com/v1"},
		"a URL with a query":         {"AGENTS_OPERATOR_SPEECH_URL": "https://stt.example.com/v1?key=abc"},
		"another scheme":             {"AGENTS_OPERATOR_SPEECH_URL": "file:///etc/passwd"},
		"a language that is none":    {"AGENTS_OPERATOR_SPEECH_URL": "http://whisper:8000/v1", "AGENTS_OPERATOR_SPEECH_LANGUAGE": "german, please"},
		"a timeout that is none":     {"AGENTS_OPERATOR_SPEECH_URL": "http://whisper:8000/v1", "AGENTS_OPERATOR_SPEECH_TIMEOUT": "soon"},
		"a timeout of nothing":       {"AGENTS_OPERATOR_SPEECH_URL": "http://whisper:8000/v1", "AGENTS_OPERATOR_SPEECH_TIMEOUT": "0s"},
		"a timeout in the past":      {"AGENTS_OPERATOR_SPEECH_URL": "http://whisper:8000/v1", "AGENTS_OPERATOR_SPEECH_TIMEOUT": "-5s"},
	} {
		if _, err := load(with(bad)); err == nil || !strings.Contains(err.Error(), "SPEECH_") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestLoadAttachmentMaxAge(t *testing.T) {
	base := map[string]string{
		"AGENTS_OPERATOR_DATABASE_URL":  "postgres://x",
		"AGENTS_OPERATOR_PUBLIC_URL":    "https://agents-operator.example.com",
		"AGENTS_OPERATOR_COOKIE_SECRET": strings.Repeat("ab", 32),
	}
	for v, want := range map[string]time.Duration{"": 0, "0": 0, "30d": 30 * 24 * time.Hour, "1.5d": 36 * time.Hour, "720h": 720 * time.Hour, "90m": 90 * time.Minute} {
		m := map[string]string{"AGENTS_OPERATOR_ATTACHMENT_MAX_AGE": v}
		for k, b := range base {
			m[k] = b
		}
		c, err := load(env(m))
		if err != nil || c.AttachmentMaxAge != want {
			t.Errorf("ATTACHMENT_MAX_AGE=%q: %v, %v (want %v)", v, c.AttachmentMaxAge, err, want)
		}
	}
	for _, v := range []string{"30", "xd", "-1d", "-5h", "1w"} {
		m := map[string]string{"AGENTS_OPERATOR_ATTACHMENT_MAX_AGE": v}
		for k, b := range base {
			m[k] = b
		}
		if _, err := load(env(m)); err == nil || !strings.Contains(err.Error(), "ATTACHMENT_MAX_AGE") {
			t.Errorf("ATTACHMENT_MAX_AGE=%q: err = %v", v, err)
		}
	}
}

func TestLoadOffline(t *testing.T) {
	with := func(extra map[string]string) (*Config, error) {
		m := map[string]string{
			"AGENTS_OPERATOR_DATABASE_URL":  "postgres://x",
			"AGENTS_OPERATOR_PUBLIC_URL":    "https://agents-operator.example.com",
			"AGENTS_OPERATOR_COOKIE_SECRET": strings.Repeat("ab", 32),
		}
		for k, v := range extra {
			m[Prefix+k] = v
		}
		return load(env(m))
	}
	c, err := with(nil)
	if err != nil || c.Offline.Enabled {
		t.Fatalf("default = %+v, %v", c, err)
	}
	// Without the NetworkPolicies an offline session would not be cut off.
	if _, err := with(map[string]string{"RUNNER_OFFLINE": "true"}); err == nil {
		t.Fatal("offline accepted without the network policy")
	}
	c, err = with(map[string]string{"RUNNER_OFFLINE": "true", "RUNNER_NETWORK_POLICY": "true", "RUNNER_OFFLINE_HOST_ALIASES": `[{"ip":"10.43.0.9","hostnames":["gw.llm.svc"]}]`})
	if err != nil || !c.Offline.Enabled || c.Offline.DNS || len(c.Offline.HostAliases) != 1 || c.Offline.HostAliases[0].Hostnames[0] != "gw.llm.svc" {
		t.Fatalf("offline = %+v, %v", c, err)
	}
	if _, err := with(map[string]string{"RUNNER_OFFLINE": "true", "RUNNER_NETWORK_POLICY": "true", "RUNNER_OFFLINE_HOST_ALIASES": `[{"ip":"gw","hostnames":["x"]}]`}); err == nil {
		t.Fatal("a host alias without an address accepted")
	}
}
