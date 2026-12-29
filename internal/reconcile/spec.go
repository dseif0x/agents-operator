// Package reconcile turns session rows into Kubernetes objects and keeps
// them converged. The spec builders in this file are pure functions so they
// can be unit-tested without a cluster.
package reconcile

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/dseif0x/agents-operator/internal/agentdef"
	"github.com/dseif0x/agents-operator/internal/config"
	"github.com/dseif0x/agents-operator/internal/k8s"
	"github.com/dseif0x/agents-operator/internal/runner"
	"github.com/dseif0x/agents-operator/internal/store"
)

// Config is what the reconciler needs from the hub configuration.
type Config struct {
	Namespace           string
	RunnerImage         string // repository without tag
	RunnerImageTag      string
	ImagePullPolicy     string
	DefaultStorageClass string
	DefaultPVCSize      string
	DefaultResources    config.Resources
	// MaxResources caps what a session may ask for; a side left empty
	// falls back to the default, which then acts as the cap.
	MaxResources config.Resources
	NodeSelector map[string]string
	Tolerations  []config.Toleration
	// TopologySpread is set on every session pod; a constraint without a
	// labelSelector counts the session pods (all owners' sessions).
	TopologySpread []corev1.TopologySpreadConstraint
	RuntimeClass   string
	// GPUPriorityClass is the priorityClassName of session pods that get a
	// GPU (an extended resource named */gpu): with one GPU and no
	// time-slicing it decides which GPU workload may push out another.
	// Other sessions keep the default priority.
	GPUPriorityClass string
	// ServiceAccount is the read-only ServiceAccount a session may opt
	// into (its token is then mounted); empty means never.
	ServiceAccount string
	// NamespaceWrite allows the "namespace" access mode: a session gets an
	// account of its own, read-only like ServiceAccount plus WriteClusterRole
	// in the namespaces it lists (see access.go). The hub needs the RBAC the
	// chart grants for it.
	NamespaceWrite bool
	// ReadClusterRole and WriteClusterRole are the ClusterRoles those
	// accounts are bound to (view and edit by default); ClusterWideRead
	// binds the read role across the cluster instead of the hub namespace.
	ReadClusterRole  string
	WriteClusterRole string
	ClusterWideRead  bool
	ExtraEnv         map[string]string
	// Sandbox enables the "sandbox" access mode (sandbox.go): a vcluster per
	// session. HubServiceAccount is the hub's own account, bound in each
	// sandbox namespace.
	Sandbox           config.Sandbox
	HubServiceAccount string
	// NetworkPolicy says the chart's default-deny NetworkPolicy covers
	// session pods, so a session's own egress policy widens it (egress.go).
	NetworkPolicy bool
	// Offline configures offline sessions (BuildPod: label, DNS, hosts).
	Offline config.Offline
	// MCPAutoAllow opens, in a session's own NetworkPolicy, the remote MCP
	// servers it picked when they are on the local network (mcpegress.go).
	MCPAutoAllow bool
	// TmpInit adds an init container, running as root, that gives the /tmp
	// emptyDir the sticky bit (chmod 1777). Kubernetes creates emptyDirs
	// world-writable without it, and Claude Code refuses such a directory
	// for its cross-session messaging sockets (it vets every ancestor and
	// warns on every start). The non-root runner cannot change the mount's
	// mode, so this is the one place a session pod runs as root: one chmod,
	// with every capability dropped, before the runner starts. Clusters that
	// enforce the "restricted" Pod Security Standard cannot admit it and
	// turn it off; the warning is cosmetic.
	TmpInit bool
	// OrphanGrace is how old a labelled object without a row must be
	// before it is deleted.
	OrphanGrace time.Duration
	// CreatingTimeout marks a session failed when its pod has not become
	// ready in time.
	CreatingTimeout time.Duration
}

// Defaults fills unset durations.
func (c Config) Defaults() Config {
	if c.OrphanGrace == 0 {
		c.OrphanGrace = 2 * time.Minute
	}
	if c.CreatingTimeout == 0 {
		c.CreatingTimeout = 15 * time.Minute
	}
	if c.ImagePullPolicy == "" {
		c.ImagePullPolicy = "IfNotPresent"
	}
	if c.RunnerImageTag == "" {
		c.RunnerImageTag = "latest"
	}
	if c.ReadClusterRole == "" {
		c.ReadClusterRole = "view"
	}
	if c.WriteClusterRole == "" {
		c.WriteClusterRole = "edit"
	}
	if c.Sandbox.NamespacePrefix == "" {
		c.Sandbox.NamespacePrefix = "sandbox-"
	}
	if c.Sandbox.PodSecurity == "" {
		c.Sandbox.PodSecurity = "baseline"
	}
	return c
}

const (
	// RunnerUID is the non-root user every session pod runs as.
	RunnerUID int64 = 1000
	// ContainerName is the single container in a session pod.
	ContainerName = "runner"
	// WorkspacePath is where the PVC is mounted.
	WorkspacePath = "/workspace"
)

// ObjectName is the name shared by a session's PVC, Secret and Pod.
func ObjectName(sessionID string) string { return "agents-operator-" + sessionID }

// UserSecretName is the per-user credential Secret.
func UserSecretName(userID string) string { return "agents-operator-user-" + userID }

// SessionIDFromName is the inverse of ObjectName.
func SessionIDFromName(name string) (string, bool) {
	return strings.CutPrefix(name, "agents-operator-")
}

// ParseTopologySpread reads topologySpreadConstraints as Kubernetes writes
// them (a JSON list; empty or null for none) and checks what the API server
// would refuse, so a typo fails the hub's start and not every session's.
func ParseTopologySpread(raw []byte) ([]corev1.TopologySpreadConstraint, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	var out []corev1.TopologySpreadConstraint
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	for i, c := range out {
		switch {
		case c.MaxSkew < 1:
			return nil, fmt.Errorf("constraint %d: maxSkew must be at least 1", i)
		case c.TopologyKey == "":
			return nil, fmt.Errorf("constraint %d: topologyKey is required", i)
		case c.WhenUnsatisfiable != corev1.DoNotSchedule && c.WhenUnsatisfiable != corev1.ScheduleAnyway:
			return nil, fmt.Errorf("constraint %d: whenUnsatisfiable must be DoNotSchedule or ScheduleAnyway", i)
		}
	}
	return out, nil
}

// Labels returns the labels every per-session object carries.
func Labels(s *store.Session) map[string]string {
	return map[string]string{
		k8s.LabelSession:   s.ID,
		k8s.LabelOwner:     s.OwnerID,
		k8s.LabelManagedBy: k8s.ManagedBy,
		k8s.LabelName:      "agents-operator-runner",
		k8s.LabelComponent: "session",
	}
}

// BuildPVC returns the desired PersistentVolumeClaim.
func BuildPVC(s *store.Session, cfg Config) *corev1.PersistentVolumeClaim {
	size := s.PVCSize
	if size == "" {
		size = cfg.DefaultPVCSize
	}
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: ObjectName(s.ID), Namespace: cfg.Namespace, Labels: Labels(s)},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)},
			},
		},
	}
	sc := s.StorageClass
	if sc == "" {
		sc = cfg.DefaultStorageClass
	}
	if sc != "" {
		pvc.Spec.StorageClassName = ptr.To(sc)
	}
	return pvc
}

// BuildSecret returns the per-session Secret: the runner token plus the
// owner's accounts the session gets, as env (credentialEnv).
func BuildSecret(s *store.Session, cfg Config, token string, uc UserCredentials) *corev1.Secret {
	data := map[string][]byte{runner.EnvRunnerToken: []byte(token)}
	credentialEnv(data, s, uc)
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: ObjectName(s.ID), Namespace: cfg.Namespace, Labels: Labels(s),
			Annotations: map[string]string{k8s.AnnotationGeneration: strconv.Itoa(s.Generation)},
		},
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}
}

// ClampResources turns a session's wishes into pod resources: every limit
// is the session's value if given, else the default, and never more than
// the maximum (a maximum left empty falls back to the default, which then
// doubles as the cap). Requests never exceed limits.
func ClampResources(want, def, ceiling config.Resources) corev1.ResourceRequirements {
	limitCPU := minQty(firstNonEmpty(want.Limits.CPU, def.Limits.CPU), firstNonEmpty(ceiling.Limits.CPU, def.Limits.CPU))
	limitMem := minQty(firstNonEmpty(want.Limits.Memory, def.Limits.Memory), firstNonEmpty(ceiling.Limits.Memory, def.Limits.Memory))
	reqCPU := minQty(firstNonEmpty(want.Requests.CPU, def.Requests.CPU), limitCPU)
	reqMem := minQty(firstNonEmpty(want.Requests.Memory, def.Requests.Memory), limitMem)
	out := corev1.ResourceRequirements{Requests: corev1.ResourceList{}, Limits: corev1.ResourceList{}}
	set := func(list corev1.ResourceList, name corev1.ResourceName, v string) {
		if v == "" {
			return
		}
		if q, err := resource.ParseQuantity(v); err == nil {
			list[name] = q
		}
	}
	set(out.Requests, corev1.ResourceCPU, reqCPU)
	set(out.Requests, corev1.ResourceMemory, reqMem)
	set(out.Limits, corev1.ResourceCPU, limitCPU)
	set(out.Limits, corev1.ResourceMemory, limitMem)
	// Extended resources (nvidia.com/gpu …): the session's amount, else the
	// chart default, capped by the maximum. Kubernetes requires requests to
	// equal limits for them.
	names := map[string]bool{}
	for name := range want.Limits.Extended {
		names[name] = true
	}
	for name := range def.Limits.Extended {
		names[name] = true
	}
	for name := range names {
		v := minQty(firstNonEmpty(want.Limits.Extended[name], def.Limits.Extended[name]),
			firstNonEmpty(ceiling.Limits.Extended[name], def.Limits.Extended[name]))
		q, err := resource.ParseQuantity(v)
		if err != nil || q.Sign() <= 0 {
			continue
		}
		out.Limits[corev1.ResourceName(name)] = q
		out.Requests[corev1.ResourceName(name)] = q
	}
	return out
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// minQty returns the smaller of two quantities; an empty or unparsable
// side yields the other.
func minQty(a, b string) string {
	qa, errA := resource.ParseQuantity(a)
	qb, errB := resource.ParseQuantity(b)
	switch {
	case errA != nil && errB != nil:
		return ""
	case errA != nil:
		return b
	case errB != nil:
		return a
	}
	if qa.Cmp(qb) <= 0 {
		return a
	}
	return b
}

var dnsLabelRE = regexp.MustCompile(`[^a-z0-9-]+`)

// Hostname turns a session name into a valid DNS label.
func Hostname(name string) string {
	h := strings.ToLower(strings.TrimSpace(name))
	h = dnsLabelRE.ReplaceAllString(h, "-")
	h = strings.Trim(h, "-")
	if len(h) > 63 {
		h = strings.Trim(h[:63], "-")
	}
	if h == "" {
		h = "session"
	}
	return h
}

// OfflineNote tells the agent of an offline session what it cannot do, so
// that it does not spend its turns on installs and downloads that fail.
const OfflineNote = "This session is offline: the pod has no internet and no DNS. Downloads, package installs, web requests and git remotes fail; do not retry them. Work with what is in the workspace and on the machine, and tell the owner when a task needs something from outside."

// sessionPersona is the text added to the CLI's system prompt: the
// session's persona, and for an offline session the note above.
func sessionPersona(s *store.Session) string {
	if !s.Offline || s.Agent == runner.AgentShell {
		return s.Persona
	}
	if s.Persona == "" {
		return OfflineNote
	}
	return s.Persona + "\n\n" + OfflineNote
}

// BuildPod returns the desired Pod. Every security setting here is a hard
// requirement; there is deliberately no knob to relax them.
func BuildPod(s *store.Session, cfg Config) *corev1.Pod {
	cfg = cfg.Defaults()
	tag := s.ImageTag
	if tag == "" {
		tag = cfg.RunnerImageTag
	}
	repos := s.Repos
	if repos == nil {
		repos = []store.Repo{}
	}
	reposJSON, _ := json.Marshal(repos)
	access, namespaces := effectiveAccess(s, cfg)
	env := []corev1.EnvVar{
		{Name: runner.EnvAgent, Value: s.Agent},
		{Name: runner.EnvAutonomous, Value: strconv.FormatBool(s.Autonomous)},
		{Name: runner.EnvAgentGitCredentials, Value: strconv.FormatBool(!s.NoGitCredentials)},
		{Name: runner.EnvContextCompression, Value: strconv.FormatBool(s.ContextCompression)},
		{Name: runner.EnvInterface, Value: cmp.Or(s.Interface, store.InterfaceTerminal)},
		{Name: runner.EnvRepos, Value: string(reposJSON)},
		{Name: runner.EnvSessionName, Value: s.Name},
		{Name: runner.EnvWorkspace, Value: WorkspacePath},
		{Name: runner.EnvK8sAccess, Value: access},
		{Name: runner.EnvK8sNamespaces, Value: strings.Join(namespaces, ",")},
		{Name: runner.EnvEgress, Value: egressEnv(s, cfg)},
		{Name: "HOME", Value: WorkspacePath + "/home"},
	}
	sandbox := access == store.K8sAccessSandbox
	if sandbox {
		env = append(env,
			corev1.EnvVar{Name: "KUBECONFIG", Value: SandboxKubeconfigDir + "/config"},
			corev1.EnvVar{Name: runner.EnvSandboxNamespace, Value: SandboxNamespace(s.ID, cfg)},
			corev1.EnvVar{Name: runner.EnvSandboxHost, Value: SandboxHost(s, cfg)},
			corev1.EnvVar{Name: runner.EnvSandboxSecurity, Value: cfg.Sandbox.PodSecurity},
		)
	}
	if persona := sessionPersona(s); persona != "" {
		env = append(env, corev1.EnvVar{Name: runner.EnvPersona, Value: persona})
	}
	if s.Handle != "" {
		env = append(env, corev1.EnvVar{Name: runner.EnvHandle, Value: s.Handle})
	}
	if s.WorkDir != "" {
		env = append(env, corev1.EnvVar{Name: runner.EnvWorkDir, Value: s.WorkDir})
	}
	// The service checked the definition; one that no longer parses (a row
	// edited by hand) is left out rather than started under a bad name.
	if s.AgentDefinition != "" {
		if name, err := agentdef.Parse(s.AgentDefinition + "\n"); err == nil {
			env = append(env, corev1.EnvVar{Name: runner.EnvAgentDefinition, Value: s.AgentDefinition},
				corev1.EnvVar{Name: runner.EnvAgentDefinitionName, Value: name})
		}
	}
	for _, k := range sortedKeys(cfg.ExtraEnv) {
		if sandbox && k == "KUBECONFIG" {
			continue
		}
		env = append(env, corev1.EnvVar{Name: k, Value: cfg.ExtraEnv[k]})
	}
	for _, k := range sortedKeys(s.Env) {
		if sandbox && k == "KUBECONFIG" {
			continue
		}
		env = append(env, corev1.EnvVar{Name: k, Value: s.Env[k]})
	}

	nodeSelector := map[string]string{}
	for k, v := range cfg.NodeSelector {
		nodeSelector[k] = v
	}
	for k, v := range s.NodeSelector {
		nodeSelector[k] = v
	}
	var tolerations []corev1.Toleration
	for _, t := range append(append([]config.Toleration{}, cfg.Tolerations...), s.Tolerations...) {
		tolerations = append(tolerations, corev1.Toleration{
			Key: t.Key, Operator: corev1.TolerationOperator(t.Operator), Value: t.Value,
			Effect: corev1.TaintEffect(t.Effect), TolerationSeconds: t.TolerationSeconds,
		})
	}
	var spread []corev1.TopologySpreadConstraint
	for _, c := range cfg.TopologySpread {
		c = *c.DeepCopy()
		if c.LabelSelector == nil {
			c.LabelSelector = &metav1.LabelSelector{MatchLabels: map[string]string{
				k8s.LabelManagedBy: k8s.ManagedBy, k8s.LabelComponent: "session",
			}}
		}
		spread = append(spread, c)
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: ObjectName(s.ID), Namespace: cfg.Namespace, Labels: Labels(s),
			Annotations: map[string]string{k8s.AnnotationGeneration: strconv.Itoa(s.Generation)},
		},
		Spec: corev1.PodSpec{
			Hostname:                      Hostname(s.Name),
			RestartPolicy:                 corev1.RestartPolicyNever,
			AutomountServiceAccountToken:  ptr.To(false),
			EnableServiceLinks:            ptr.To(false),
			TerminationGracePeriodSeconds: ptr.To[int64](30),
			NodeSelector:                  nodeSelector,
			Tolerations:                   tolerations,
			TopologySpreadConstraints:     spread,
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot:   ptr.To(true),
				RunAsUser:      ptr.To(RunnerUID),
				RunAsGroup:     ptr.To(RunnerUID),
				FSGroup:        ptr.To(RunnerUID),
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Containers: []corev1.Container{{
				Name:            ContainerName,
				Image:           cfg.RunnerImage + ":" + tag,
				ImagePullPolicy: corev1.PullPolicy(cfg.ImagePullPolicy),
				Ports:           []corev1.ContainerPort{{Name: "ws", ContainerPort: runner.Port, Protocol: corev1.ProtocolTCP}},
				Env:             env,
				EnvFrom:         []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: ObjectName(s.ID)}}}},
				Resources:       ClampResources(s.Resources, cfg.DefaultResources, cfg.MaxResources),
				VolumeMounts: []corev1.VolumeMount{
					{Name: "workspace", MountPath: WorkspacePath},
					{Name: "tmp", MountPath: "/tmp"},
				},
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: ptr.To(false),
					ReadOnlyRootFilesystem:   ptr.To(true),
					RunAsNonRoot:             ptr.To(true),
					Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
				ReadinessProbe: &corev1.Probe{
					ProbeHandler:        corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstrFromInt(runner.Port)}},
					InitialDelaySeconds: 2, PeriodSeconds: 5, FailureThreshold: 3,
				},
				LivenessProbe: &corev1.Probe{
					ProbeHandler:        corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstrFromInt(runner.Port)}},
					InitialDelaySeconds: 30, PeriodSeconds: 20, FailureThreshold: 3,
				},
			}},
			Volumes: []corev1.Volume{
				{Name: "workspace", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: ObjectName(s.ID)}}},
				{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
			},
		},
	}
	if s.Offline {
		// The chart's NetworkPolicies select on the label: the usual one
		// leaves the pod out, the offline one takes it.
		pod.Labels[k8s.LabelOffline] = "true"
		for _, a := range cfg.Offline.HostAliases {
			pod.Spec.HostAliases = append(pod.Spec.HostAliases, corev1.HostAlias{IP: a.IP, Hostnames: a.Hostnames})
		}
		if !cfg.Offline.DNS {
			// No DNS server is reachable. A resolver that refuses at once
			// keeps every lookup from waiting for its timeout; names come
			// from /etc/hosts alone.
			pod.Spec.DNSPolicy = corev1.DNSNone
			pod.Spec.DNSConfig = &corev1.PodDNSConfig{
				Nameservers: []string{"127.0.0.1"},
				Options:     []corev1.PodDNSConfigOption{{Name: "timeout", Value: ptr.To("1")}, {Name: "attempts", Value: ptr.To("1")}},
			}
		}
	}
	// A session may pick its own runtime class; the chart's is the default.
	if rc := cmp.Or(s.RuntimeClass, cfg.RuntimeClass); rc != "" {
		pod.Spec.RuntimeClassName = ptr.To(rc)
	}
	if cfg.GPUPriorityClass != "" && wantsGPU(pod.Spec.Containers[0].Resources) {
		pod.Spec.PriorityClassName = cfg.GPUPriorityClass
	}
	switch access {
	case store.K8sAccessReadOnly:
		pod.Spec.ServiceAccountName = cfg.ServiceAccount
		pod.Spec.AutomountServiceAccountToken = ptr.To(true)
	case store.K8sAccessNamespace, store.K8sAccessNamespaceOnly:
		pod.Spec.ServiceAccountName = SessionAccountName(s.ID)
		pod.Spec.AutomountServiceAccountToken = ptr.To(true)
	case store.K8sAccessSandbox:
		// Only the vcluster's kubeconfig; no host identity at all.
		pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{Name: "sandbox-kubeconfig", VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{SecretName: SandboxKubeconfigName(s.ID), DefaultMode: ptr.To[int32](0o440)},
		}})
		c := &pod.Spec.Containers[0]
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: "sandbox-kubeconfig", MountPath: SandboxKubeconfigDir, ReadOnly: true})
	}
	if cfg.TmpInit {
		pod.Spec.InitContainers = []corev1.Container{{
			Name:            "tmp-sticky",
			Image:           cfg.RunnerImage + ":" + tag,
			ImagePullPolicy: corev1.PullPolicy(cfg.ImagePullPolicy),
			Command:         []string{"chmod", "1777", "/tmp"},
			VolumeMounts:    []corev1.VolumeMount{{Name: "tmp", MountPath: "/tmp"}},
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("16Mi")},
				Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("32Mi")},
			},
			SecurityContext: &corev1.SecurityContext{
				// Root owns the emptyDir, so chmod needs no capability.
				RunAsUser:                ptr.To[int64](0),
				RunAsGroup:               ptr.To[int64](0),
				RunAsNonRoot:             ptr.To(false),
				AllowPrivilegeEscalation: ptr.To(false),
				ReadOnlyRootFilesystem:   ptr.To(true),
				Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			},
		}}
	}
	return pod
}

// effectiveAccess is the access mode a pod actually gets: what the session
// asked for, if the hub is set up for it, else none.
func effectiveAccess(s *store.Session, cfg Config) (string, []string) {
	switch s.K8sAccess {
	case store.K8sAccessReadOnly:
		if cfg.ServiceAccount != "" {
			return store.K8sAccessReadOnly, nil
		}
	case store.K8sAccessNamespace, store.K8sAccessNamespaceOnly:
		if cfg.NamespaceWrite && len(s.K8sNamespaces) > 0 {
			return s.K8sAccess, s.K8sNamespaces
		}
	case store.K8sAccessSandbox:
		if cfg.Sandbox.Enabled {
			return store.K8sAccessSandbox, nil
		}
	}
	return store.K8sAccessOff, nil
}

// PodReady reports whether the pod is Running with Ready=True.
func PodReady(pod *corev1.Pod) bool {
	if pod == nil || pod.Status.Phase != corev1.PodRunning {
		return false
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// PodTerminal reports whether the pod has finished for good.
func PodTerminal(pod *corev1.Pod) bool {
	return pod != nil && (pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded)
}

// PodReason summarises why a pod is not ready, for the state_reason column.
func PodReason(pod *corev1.Pod) string {
	if pod == nil {
		return "pod missing"
	}
	if pod.DeletionTimestamp != nil {
		return "pod terminating"
	}
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
			return fmt.Sprintf("%s: %s", cs.State.Waiting.Reason, cs.State.Waiting.Message)
		}
		if cs.State.Terminated != nil {
			return fmt.Sprintf("container exited with code %d (%s)", cs.State.Terminated.ExitCode, cs.State.Terminated.Reason)
		}
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse {
			return fmt.Sprintf("%s: %s", c.Reason, c.Message)
		}
	}
	if pod.Status.Reason != "" {
		return pod.Status.Reason + ": " + pod.Status.Message
	}
	return "pod " + strings.ToLower(string(pod.Status.Phase))
}

// egressEnv is what the runner tells the agent about local network access:
// the session's destinations, when the hub opened them.
func egressEnv(s *store.Session, cfg Config) string {
	if !cfg.NetworkPolicy {
		return ""
	}
	return strings.Join(s.Egress, ",")
}

// wantsGPU reports whether a container asks for a GPU (nvidia.com/gpu,
// amd.com/gpu …).
func wantsGPU(r corev1.ResourceRequirements) bool {
	for name, q := range r.Limits {
		if strings.HasSuffix(string(name), "/gpu") && !q.IsZero() {
			return true
		}
	}
	return false
}
