package reconcile

import (
	"encoding/json"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/dseif0x/agents-operator/internal/config"
	"github.com/dseif0x/agents-operator/internal/k8s"
	"github.com/dseif0x/agents-operator/internal/runner"
	"github.com/dseif0x/agents-operator/internal/store"
)

func envOf(pod *corev1.Pod, name string) string {
	for _, e := range pod.Spec.Containers[0].Env {
		if e.Name == name {
			return e.Value
		}
	}
	return ""
}

// An offline session's pod carries the label the chart's NetworkPolicies
// select on, resolves nothing but its host aliases, and its agent is told.
func TestBuildPodOffline(t *testing.T) {
	cfg := testCfg()
	cfg.Offline = config.Offline{Enabled: true, HostAliases: []config.HostAlias{{IP: "10.43.0.9", Hostnames: []string{"gateway.llm.svc.cluster.local"}}}}
	s := testSession()

	online := BuildPod(s, cfg)
	if _, ok := online.Labels[k8s.LabelOffline]; ok || online.Spec.DNSPolicy != "" || online.Spec.DNSConfig != nil || len(online.Spec.HostAliases) != 0 {
		t.Fatalf("an online pod got offline settings: %v %v %v", online.Labels, online.Spec.DNSPolicy, online.Spec.HostAliases)
	}
	if strings.Contains(envOf(online, runner.EnvPersona), "offline") {
		t.Fatal("an online agent is told it is offline")
	}

	s.Offline = true
	s.Persona = "Be terse."
	pod := BuildPod(s, cfg)
	if pod.Labels[k8s.LabelOffline] != "true" {
		t.Fatalf("labels = %v", pod.Labels)
	}
	if pod.Spec.DNSPolicy != corev1.DNSNone || pod.Spec.DNSConfig == nil || len(pod.Spec.DNSConfig.Nameservers) != 1 || pod.Spec.DNSConfig.Nameservers[0] != "127.0.0.1" {
		t.Fatalf("dns = %v %+v", pod.Spec.DNSPolicy, pod.Spec.DNSConfig)
	}
	if len(pod.Spec.HostAliases) != 1 || pod.Spec.HostAliases[0].IP != "10.43.0.9" || pod.Spec.HostAliases[0].Hostnames[0] != "gateway.llm.svc.cluster.local" {
		t.Fatalf("host aliases = %+v", pod.Spec.HostAliases)
	}
	if p := envOf(pod, runner.EnvPersona); !strings.HasPrefix(p, "Be terse.\n\n") || !strings.HasSuffix(p, OfflineNote) {
		t.Fatalf("persona = %q", p)
	}
	// The other objects keep their labels: only the pod is selected.
	if _, ok := Labels(s)[k8s.LabelOffline]; ok {
		t.Fatal("the offline label is on every object")
	}

	// With DNS allowed the pod keeps the cluster's resolver.
	cfg.Offline.DNS = true
	pod = BuildPod(s, cfg)
	if pod.Spec.DNSPolicy != "" || pod.Spec.DNSConfig != nil || pod.Labels[k8s.LabelOffline] != "true" {
		t.Fatalf("dns allowed: %v %+v", pod.Spec.DNSPolicy, pod.Spec.DNSConfig)
	}
}

// Offline sessions get no git account they did not pick, no AI account
// without an endpoint of its own, and one account alone once they name it.
func TestOfflineCredentials(t *testing.T) {
	uc := testCredentials()
	uc.Accounts = append(uc.Accounts, &store.Account{ID: "local", UserID: "u1", Kind: store.AcctOpenAICompatible, Name: "Local models", BaseURL: "http://litellm/v1"})
	uc.Values[store.AccountSecretKey("local")] = []byte("v-local")
	described := func(d map[string][]byte) []string {
		var as []runner.AIAccount
		_ = json.Unmarshal(d[runner.EnvAIAccounts], &as)
		var ids []string
		for _, a := range as {
			ids = append(ids, a.ID)
		}
		return ids
	}
	s := testSession()
	s.Agent = runner.AgentOpenCode

	if got := described(BuildSecret(s, testCfg(), "tok", uc).Data); len(got) != 5 {
		t.Fatalf("online providers = %v", got)
	}
	s.Offline = true
	d := BuildSecret(s, testCfg(), "tok", uc).Data
	if got := strings.Join(described(d), ","); got != "ant,llm,local" {
		t.Fatalf("offline providers = %v", got)
	}
	if _, ok := d[runner.EnvGitHTTPS]; ok {
		t.Fatal("an offline session got git accounts it did not pick")
	}
	if _, ok := d[runner.EnvGitHubToken]; ok {
		t.Fatal("an offline session got the GitHub token")
	}
	for k, v := range d {
		if string(v) == "v-oai" || string(v) == "v-uj" {
			t.Fatalf("a cloud key is in the pod: %s", k)
		}
	}
	s.AIAccount = "local"
	d = BuildSecret(s, testCfg(), "tok", uc).Data
	if got := strings.Join(described(d), ","); got != "local" {
		t.Fatalf("picked provider = %v", got)
	}
	for k, v := range d {
		if string(v) == "v-llm" || string(v) == "v-ant" {
			t.Fatalf("another account's key is in the pod: %s", k)
		}
	}
	// A pick of git accounts still holds offline.
	s.PickGitAccounts, s.GitAccounts = true, []string{"any"}
	if _, ok := BuildSecret(s, testCfg(), "tok", uc).Data[runner.EnvGitHTTPS]; !ok {
		t.Fatal("the picked git account is missing")
	}
}
