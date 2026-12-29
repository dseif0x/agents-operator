package reconcile

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/dseif0x/agents-operator/internal/k8s"
	"github.com/dseif0x/agents-operator/internal/store"
)

type harness struct {
	t   *testing.T
	ctx context.Context
	cs  kubernetes.Interface
	st  *store.Memory
	r   *Reconciler
	ns  string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cs := fake.NewClientset()
	inf := k8s.NewInformers(cs, "agents-operator", 0)
	if err := inf.Start(ctx); err != nil {
		t.Fatal(err)
	}
	st := store.NewMemory()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	r := New(testCfg(), st, cs, inf, nil, time.Hour, log)
	return &harness{t: t, ctx: ctx, cs: cs, st: st, r: r, ns: "agents-operator"}
}

// eventually polls until fn returns true; informer caches are async.
func (h *harness) eventually(msg string, fn func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatalf("timeout waiting for %s", msg)
}

func (h *harness) reconcile(id string) {
	h.t.Helper()
	if err := h.r.ReconcileOne(h.ctx, id); err != nil {
		h.t.Fatalf("reconcile: %v", err)
	}
}

func (h *harness) pod(id string) *corev1.Pod {
	p, err := h.cs.CoreV1().Pods(h.ns).Get(h.ctx, ObjectName(id), metav1.GetOptions{})
	if err != nil {
		return nil
	}
	return p
}

func (h *harness) pvc(id string) *corev1.PersistentVolumeClaim {
	p, err := h.cs.CoreV1().PersistentVolumeClaims(h.ns).Get(h.ctx, ObjectName(id), metav1.GetOptions{})
	if err != nil {
		return nil
	}
	return p
}

func (h *harness) secret(id string) *corev1.Secret {
	s, err := h.cs.CoreV1().Secrets(h.ns).Get(h.ctx, ObjectName(id), metav1.GetOptions{})
	if err != nil {
		return nil
	}
	return s
}

func (h *harness) session(id string) *store.Session {
	s, err := h.st.Sessions().Get(h.ctx, id)
	if err != nil {
		return nil
	}
	return s
}

func (h *harness) markReady(id string) {
	h.t.Helper()
	p := h.pod(id)
	p.Status.Phase = corev1.PodRunning
	p.Status.PodIP = "10.0.0.5"
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	if _, err := h.cs.CoreV1().Pods(h.ns).UpdateStatus(h.ctx, p, metav1.UpdateOptions{}); err != nil {
		h.t.Fatal(err)
	}
	h.eventually("pod ready in cache", func() bool { return PodReady(h.r.observe(id).pod) })
}

// converge runs the creating flow through to running.
func (h *harness) converge(id string) {
	h.t.Helper()
	h.reconcile(id) // pvc + secret
	h.eventually("pvc and secret in cache", func() bool {
		o := h.r.observe(id)
		return o.pvc != nil && o.secret != nil
	})
	h.reconcile(id) // pod
	h.eventually("pod in cache", func() bool { return h.r.observe(id).pod != nil })
	h.markReady(id)
	h.reconcile(id) // running
}

func newSession(h *harness) *store.Session {
	s := &store.Session{OwnerID: "u1", Name: "one", Agent: "claude", Repos: []store.Repo{{URL: "https://x/y.git", Path: "y"}}, State: store.StateCreating, PVCSize: "5Gi"}
	if err := h.st.Sessions().Create(h.ctx, s); err != nil {
		h.t.Fatal(err)
	}
	return s
}

func TestCreateStartsPod(t *testing.T) {
	h := newHarness(t)
	// The owner's API key account gets projected.
	if err := h.st.Accounts().Create(h.ctx, &store.Account{ID: "a1", UserID: "u1", Kind: store.AcctAnthropicAPIKey, Name: "Anthropic"}); err != nil {
		t.Fatal(err)
	}
	_, _ = h.cs.CoreV1().Secrets(h.ns).Create(h.ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: UserSecretName("u1"), Namespace: h.ns},
		Data:       map[string][]byte{store.AccountSecretKey("a1"): []byte("sk-ant")},
	}, metav1.CreateOptions{})
	s := newSession(h)
	h.converge(s.ID)

	if h.pvc(s.ID) == nil || h.secret(s.ID) == nil || h.pod(s.ID) == nil {
		t.Fatal("objects missing")
	}
	sec := h.secret(s.ID)
	if len(sec.Data["RUNNER_TOKEN"]) != 64 || string(sec.Data["ANTHROPIC_API_KEY"]) != "sk-ant" {
		t.Fatalf("secret data = %v", sec.Data)
	}
	if got := h.session(s.ID); got.State != store.StateRunning {
		t.Fatalf("state = %s (%s)", got.State, got.StateReason)
	}
	evs, _ := h.st.Events().List(h.ctx, s.ID, 0)
	if len(evs) < 4 {
		t.Fatalf("expected events, got %d", len(evs))
	}
	// Idempotent: another pass changes nothing.
	h.reconcile(s.ID)
	if got := h.session(s.ID); got.State != store.StateRunning {
		t.Fatalf("state after idempotent pass = %s", got.State)
	}
}

func TestStopKeepsPVCAndStartRotatesToken(t *testing.T) {
	h := newHarness(t)
	s := newSession(h)
	h.converge(s.ID)
	token1 := string(h.secret(s.ID).Data["RUNNER_TOKEN"])

	// Stop: pod goes, PVC and Secret stay.
	if _, err := h.st.Sessions().SetState(h.ctx, s.ID, store.StateStopping, ""); err != nil {
		t.Fatal(err)
	}
	h.reconcile(s.ID)
	h.eventually("pod deleted", func() bool { return h.r.observe(s.ID).pod == nil })
	h.reconcile(s.ID)
	if got := h.session(s.ID); got.State != store.StateStopped {
		t.Fatalf("state = %s", got.State)
	}
	if h.pvc(s.ID) == nil || h.secret(s.ID) == nil || h.pod(s.ID) != nil {
		t.Fatal("stop must keep pvc and secret and remove the pod")
	}

	// Start: generation bumps, token rotates, pod comes back on the same PVC.
	// The fake clientset assigns no UIDs, so mark the PVC to prove it survives.
	marked := h.pvc(s.ID)
	marked.Annotations = map[string]string{"test/marker": "kept"}
	if _, err := h.cs.CoreV1().PersistentVolumeClaims(h.ns).Update(h.ctx, marked, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.Sessions().Bump(h.ctx, s.ID, store.StateCreating); err != nil {
		t.Fatal(err)
	}
	h.reconcile(s.ID) // rotates secret
	h.eventually("secret rotated in cache", func() bool {
		sec := h.r.observe(s.ID).secret
		return sec != nil && sec.Annotations[k8s.AnnotationGeneration] == "2"
	})
	h.reconcile(s.ID) // creates pod
	h.eventually("pod in cache", func() bool { return h.r.observe(s.ID).pod != nil })
	token2 := string(h.secret(s.ID).Data["RUNNER_TOKEN"])
	if token1 == token2 || len(token2) != 64 {
		t.Fatal("runner token must rotate on start")
	}
	if h.pvc(s.ID).Annotations["test/marker"] != "kept" {
		t.Fatal("pvc was recreated")
	}
	if h.pod(s.ID).Annotations[k8s.AnnotationGeneration] != "2" {
		t.Fatal("pod generation annotation wrong")
	}
	h.markReady(s.ID)
	h.reconcile(s.ID)
	if got := h.session(s.ID); got.State != store.StateRunning {
		t.Fatalf("state = %s", got.State)
	}
}

func TestPodFailureRestartsAndCrashLoopFails(t *testing.T) {
	h := newHarness(t)
	s := newSession(h)
	h.converge(s.ID)

	die := func() {
		t.Helper()
		p := h.pod(s.ID)
		p.Status.Phase = corev1.PodFailed
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: ContainerName, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled"}}}}
		if _, err := h.cs.CoreV1().Pods(h.ns).UpdateStatus(h.ctx, p, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		h.eventually("failed pod in cache", func() bool { return PodTerminal(h.r.observe(s.ID).pod) })
		h.reconcile(s.ID)
	}
	// A pod that dies is replaced: restarting, the old pod goes, creating.
	for i := 1; i <= crashLimit; i++ {
		die()
		if got := h.session(s.ID); got.State != store.StateRestarting || got.StateReason != "restarting: container exited with code 137 (OOMKilled)" {
			t.Fatalf("crash %d: state = %s (%s)", i, got.State, got.StateReason)
		}
		h.reconcile(s.ID) // deletes the dead pod
		h.eventually("dead pod gone", func() bool { return h.r.observe(s.ID).pod == nil })
		h.reconcile(s.ID) // -> creating
		if got := h.session(s.ID); got.State != store.StateCreating {
			t.Fatalf("crash %d: state after the pod went = %s", i, got.State)
		}
		// The new generation: secret rotated, then a new pod.
		h.eventually("new pod", func() bool {
			h.reconcile(s.ID)
			p := h.r.observe(s.ID).pod
			return p != nil && p.DeletionTimestamp == nil && !PodTerminal(p)
		})
		h.markReady(s.ID)
		h.reconcile(s.ID)
		if got := h.session(s.ID); got.State != store.StateRunning {
			t.Fatalf("crash %d: not running again: %s", i, got.State)
		}
	}
	// One crash too many within the window: failed, the pod kept for logs.
	die()
	got := h.session(s.ID)
	if got.State != store.StateFailed || !strings.Contains(got.StateReason, "died 4 times") {
		t.Fatalf("crash loop: state = %s (%s)", got.State, got.StateReason)
	}
	if h.pod(s.ID) == nil {
		t.Fatal("failed pod must be kept for logs")
	}

	// Start from failed: the dead pod is replaced.
	if _, err := h.st.Sessions().Bump(h.ctx, s.ID, store.StateCreating); err != nil {
		t.Fatal(err)
	}
	h.reconcile(s.ID) // rotates the secret and deletes the stale pod in one pass
	h.eventually("secret rotated and old pod gone", func() bool {
		o := h.r.observe(s.ID)
		return o.secret != nil && o.secret.Annotations[k8s.AnnotationGeneration] == strconv.Itoa(h.session(s.ID).Generation) && o.pod == nil
	})
	h.reconcile(s.ID) // creates new pod
	h.eventually("new pod", func() bool { return h.r.observe(s.ID).pod != nil })
	if np := h.pod(s.ID); np.Status.Phase == corev1.PodFailed {
		t.Fatal("pod not replaced")
	}
}

func TestDeleteRemovesEverything(t *testing.T) {
	h := newHarness(t)
	s := newSession(h)
	h.converge(s.ID)
	if _, err := h.st.Sessions().SetState(h.ctx, s.ID, store.StateDeleting, ""); err != nil {
		t.Fatal(err)
	}
	h.reconcile(s.ID)
	h.eventually("objects gone", func() bool {
		o := h.r.observe(s.ID)
		return o.pod == nil && o.pvc == nil && o.secret == nil
	})
	h.reconcile(s.ID)
	if h.session(s.ID) != nil {
		t.Fatal("row should be deleted")
	}
	if h.pod(s.ID) != nil || h.pvc(s.ID) != nil || h.secret(s.ID) != nil {
		t.Fatal("objects remain")
	}
}

func TestOrphansAreRemovedAfterGrace(t *testing.T) {
	h := newHarness(t)
	orphan := &store.Session{ID: "99999999-9999-4999-8999-999999999999", OwnerID: "ghost", Name: "ghost", Agent: "shell"}
	pod := BuildPod(orphan, h.r.cfg)
	pvc := BuildPVC(orphan, h.r.cfg)
	// The fake API server does not stamp creation times; a real one does.
	pod.CreationTimestamp = metav1.Now()
	pvc.CreationTimestamp = metav1.Now()
	if _, err := h.cs.CoreV1().Pods(h.ns).Create(h.ctx, pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.cs.CoreV1().PersistentVolumeClaims(h.ns).Create(h.ctx, pvc, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	h.eventually("orphans in cache", func() bool {
		o := h.r.observe(orphan.ID)
		return o.pod != nil && o.pvc != nil
	})
	// Within the grace period nothing happens.
	h.r.ReconcileAll(h.ctx)
	h.reconcile(orphan.ID)
	if h.pod(orphan.ID) == nil {
		t.Fatal("orphan deleted too early")
	}
	// After the grace period both objects go.
	h.r.now = func() time.Time { return time.Now().Add(10 * time.Minute) }
	h.reconcile(orphan.ID)
	if h.pod(orphan.ID) != nil || h.pvc(orphan.ID) != nil {
		t.Fatal("orphans not deleted")
	}
}

func TestRunningPodDisappearsRestarts(t *testing.T) {
	h := newHarness(t)
	s := newSession(h)
	h.converge(s.ID)
	if err := h.cs.CoreV1().Pods(h.ns).Delete(h.ctx, ObjectName(s.ID), metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	h.eventually("pod gone", func() bool { return h.r.observe(s.ID).pod == nil })
	h.reconcile(s.ID)
	if got := h.session(s.ID); got.State != store.StateRestarting || got.StateReason != "restarting: pod disappeared" {
		t.Fatalf("state = %s (%s)", got.State, got.StateReason)
	}
	h.reconcile(s.ID)
	if got := h.session(s.ID); got.State != store.StateCreating {
		t.Fatalf("state = %s", got.State)
	}
	_, err := h.cs.CoreV1().Pods(h.ns).Get(h.ctx, ObjectName(s.ID), metav1.GetOptions{})
	if !apierrors.IsNotFound(err) {
		t.Fatal("no pod before the creating pass")
	}
}

func TestCreatingTimeout(t *testing.T) {
	h := newHarness(t)
	s := newSession(h)
	h.reconcile(s.ID)
	h.eventually("pvc and secret", func() bool {
		o := h.r.observe(s.ID)
		return o.pvc != nil && o.secret != nil
	})
	h.reconcile(s.ID)
	h.eventually("pod", func() bool { return h.r.observe(s.ID).pod != nil })
	// Pending forever: reason is surfaced, then timeout fails the session.
	p := h.pod(s.ID)
	p.CreationTimestamp = metav1.Now()
	if _, err := h.cs.CoreV1().Pods(h.ns).Update(h.ctx, p, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	p = h.pod(s.ID)
	p.Status.Phase = corev1.PodPending
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: ContainerName, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "no such image"}}}}
	if _, err := h.cs.CoreV1().Pods(h.ns).UpdateStatus(h.ctx, p, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	h.eventually("pending status", func() bool {
		o := h.r.observe(s.ID)
		return o.pod != nil && len(o.pod.Status.ContainerStatuses) == 1
	})
	h.reconcile(s.ID)
	if got := h.session(s.ID); got.State != store.StateCreating || got.StateReason != "ImagePullBackOff: no such image" {
		t.Fatalf("state = %s (%s)", got.State, got.StateReason)
	}
	h.r.now = func() time.Time { return time.Now().Add(time.Hour) }
	h.reconcile(s.ID)
	if got := h.session(s.ID); got.State != store.StateFailed {
		t.Fatalf("state = %s (%s)", got.State, got.StateReason)
	}
}

// accessHarness is a harness whose hub may hand out namespace write access.
func accessHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.r.cfg.ServiceAccount = "runner-view"
	h.r.cfg.NamespaceWrite = true
	return h
}

func (h *harness) roleBindings(id string) map[string]string {
	h.t.Helper()
	out := map[string]string{}
	list, err := h.cs.RbacV1().RoleBindings("").List(h.ctx, metav1.ListOptions{LabelSelector: k8s.LabelSession + "=" + id})
	if err != nil {
		h.t.Fatal(err)
	}
	for _, rb := range list.Items {
		out[rb.Namespace] = rb.RoleRef.Name
	}
	return out
}

func (h *harness) serviceAccount(id string) *corev1.ServiceAccount {
	sa, err := h.cs.CoreV1().ServiceAccounts(h.ns).Get(h.ctx, SessionAccountName(id), metav1.GetOptions{})
	if err != nil {
		return nil
	}
	return sa
}

// Namespace-only mode: the account and the write bindings, and no read
// binding anywhere; switching from namespace mode takes the read one away.
func TestNamespaceOnlyAccess(t *testing.T) {
	h := accessHarness(t)
	s := &store.Session{OwnerID: "u1", Name: "only", Agent: "claude", State: store.StateCreating, PVCSize: "5Gi",
		K8sAccess: store.K8sAccessNamespace, K8sNamespaces: []string{"dev"}}
	if err := h.st.Sessions().Create(h.ctx, s); err != nil {
		t.Fatal(err)
	}
	h.converge(s.ID)
	if got, want := h.roleBindings(s.ID), map[string]string{h.ns: "view", "dev": "edit"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("namespace mode bindings = %v, want %v", got, want)
	}
	edited := *h.session(s.ID)
	edited.K8sAccess = store.K8sAccessNamespaceOnly
	if _, err := h.st.Sessions().Update(h.ctx, &edited); err != nil {
		t.Fatal(err)
	}
	if err := h.r.ensureAccess(h.ctx, h.session(s.ID)); err != nil {
		t.Fatal(err)
	}
	if got, want := h.roleBindings(s.ID), map[string]string{"dev": "edit"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("namespace-only bindings = %v, want %v", got, want)
	}
	if h.serviceAccount(s.ID) == nil {
		t.Fatal("namespace-only mode without a service account")
	}
	if _, err := h.cs.RbacV1().ClusterRoleBindings().Get(h.ctx, ObjectName(s.ID), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatal("cluster-wide read binding in namespace-only mode")
	}
	// The same with cluster-wide read on the hub: still none.
	h.r.cfg.ClusterWideRead = true
	if err := h.r.ensureAccess(h.ctx, h.session(s.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.cs.RbacV1().ClusterRoleBindings().Get(h.ctx, ObjectName(s.ID), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatal("cluster-wide read binding in namespace-only mode with clusterWide")
	}
}

func TestNamespaceAccessLifecycle(t *testing.T) {
	h := accessHarness(t)
	s := &store.Session{OwnerID: "u1", Name: "ns", Agent: "claude", State: store.StateCreating, PVCSize: "5Gi",
		K8sAccess: store.K8sAccessNamespace, K8sNamespaces: []string{"dev", "staging"}}
	if err := h.st.Sessions().Create(h.ctx, s); err != nil {
		t.Fatal(err)
	}
	h.converge(s.ID)

	// The account, read access in the hub namespace and write access in each listed namespace.
	sa := h.serviceAccount(s.ID)
	if sa == nil || *sa.AutomountServiceAccountToken || sa.Labels[k8s.LabelSession] != s.ID {
		t.Fatalf("service account = %+v", sa)
	}
	want := map[string]string{h.ns: "view", "dev": "edit", "staging": "edit"}
	if got := h.roleBindings(s.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("role bindings = %v, want %v", got, want)
	}
	if p := h.pod(s.ID); p.Spec.ServiceAccountName != SessionAccountName(s.ID) || !*p.Spec.AutomountServiceAccountToken {
		t.Fatalf("pod identity = %q", p.Spec.ServiceAccountName)
	}
	if _, err := h.cs.RbacV1().ClusterRoleBindings().Get(h.ctx, ObjectName(s.ID), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatal("cluster-wide read binding without clusterWide")
	}

	// Stop: the pod goes and the credentials with it.
	if _, err := h.st.Sessions().SetState(h.ctx, s.ID, store.StateStopping, ""); err != nil {
		t.Fatal(err)
	}
	h.reconcile(s.ID)
	h.eventually("pod deleted", func() bool { return h.r.observe(s.ID).pod == nil })
	h.reconcile(s.ID)
	if h.session(s.ID).State != store.StateStopped || h.serviceAccount(s.ID) != nil || len(h.roleBindings(s.ID)) != 0 {
		t.Fatalf("stop left credentials: sa=%v bindings=%v", h.serviceAccount(s.ID) != nil, h.roleBindings(s.ID))
	}

	// Edited while stopped (one namespace dropped, cluster-wide read now) and started again.
	edited := *h.session(s.ID)
	edited.K8sNamespaces = []string{"dev"}
	if _, err := h.st.Sessions().Update(h.ctx, &edited); err != nil {
		t.Fatal(err)
	}
	h.r.cfg.ClusterWideRead = true
	if _, err := h.st.Sessions().Bump(h.ctx, s.ID, store.StateCreating); err != nil {
		t.Fatal(err)
	}
	h.reconcile(s.ID) // rotates the secret
	h.eventually("secret rotated", func() bool {
		sec := h.r.observe(s.ID).secret
		return sec != nil && sec.Annotations[k8s.AnnotationGeneration] == "2"
	})
	h.reconcile(s.ID) // account, bindings, pod
	want = map[string]string{"dev": "edit"}
	if got := h.roleBindings(s.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("role bindings after edit = %v, want %v", got, want)
	}
	crb, err := h.cs.RbacV1().ClusterRoleBindings().Get(h.ctx, ObjectName(s.ID), metav1.GetOptions{})
	if err != nil || crb.RoleRef.Name != "view" || crb.Subjects[0].Name != SessionAccountName(s.ID) || crb.Subjects[0].Namespace != h.ns {
		t.Fatalf("cluster role binding = %+v, %v", crb, err)
	}
	// A pass with everything in place changes nothing and a binding someone
	// pointed elsewhere is put back.
	rb, _ := h.cs.RbacV1().RoleBindings("dev").Get(h.ctx, ObjectName(s.ID), metav1.GetOptions{})
	rb.Subjects[0].Name = "someone-else"
	if _, err := h.cs.RbacV1().RoleBindings("dev").Update(h.ctx, rb, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := h.r.ensureAccess(h.ctx, h.session(s.ID)); err != nil {
		t.Fatal(err)
	}
	rb, _ = h.cs.RbacV1().RoleBindings("dev").Get(h.ctx, ObjectName(s.ID), metav1.GetOptions{})
	if rb.Subjects[0].Name != SessionAccountName(s.ID) {
		t.Fatalf("binding not repaired: %+v", rb.Subjects)
	}

	// Delete: everything goes, including the cluster-wide binding.
	h.eventually("pod in cache", func() bool { return h.r.observe(s.ID).pod != nil })
	if _, err := h.st.Sessions().SetState(h.ctx, s.ID, store.StateDeleting, ""); err != nil {
		t.Fatal(err)
	}
	h.reconcile(s.ID)
	h.eventually("objects gone", func() bool {
		o := h.r.observe(s.ID)
		return o.pod == nil && o.pvc == nil && o.secret == nil
	})
	h.reconcile(s.ID)
	if h.session(s.ID) != nil || h.serviceAccount(s.ID) != nil || len(h.roleBindings(s.ID)) != 0 {
		t.Fatal("delete left credentials")
	}
	if _, err := h.cs.RbacV1().ClusterRoleBindings().Get(h.ctx, ObjectName(s.ID), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatal("cluster role binding remains")
	}
}

func TestReadOnlyAndOffRemoveStaleAccess(t *testing.T) {
	h := accessHarness(t)
	s := &store.Session{OwnerID: "u1", Name: "ro", Agent: "claude", State: store.StateCreating, PVCSize: "5Gi", K8sAccess: store.K8sAccessReadOnly}
	if err := h.st.Sessions().Create(h.ctx, s); err != nil {
		t.Fatal(err)
	}
	// Leftovers from an earlier namespace-mode start are cleaned up on the way.
	if _, err := h.cs.RbacV1().RoleBindings("dev").Create(h.ctx, BuildRoleBinding(s, h.r.cfg, "dev", "edit"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	h.converge(s.ID)
	if p := h.pod(s.ID); p.Spec.ServiceAccountName != "runner-view" {
		t.Fatalf("read-only pod identity = %q", p.Spec.ServiceAccountName)
	}
	if h.serviceAccount(s.ID) != nil || len(h.roleBindings(s.ID)) != 0 {
		t.Fatal("read-only session kept namespace-mode objects")
	}
}

func TestNamespaceAccessWithoutHubSupportFails(t *testing.T) {
	h := newHarness(t)
	h.r.cfg.ServiceAccount = "runner-view"
	s := &store.Session{OwnerID: "u1", Name: "ns", Agent: "claude", State: store.StateCreating, PVCSize: "5Gi",
		K8sAccess: store.K8sAccessNamespace, K8sNamespaces: []string{"dev"}}
	if err := h.st.Sessions().Create(h.ctx, s); err != nil {
		t.Fatal(err)
	}
	h.reconcile(s.ID)
	h.eventually("pvc and secret", func() bool {
		o := h.r.observe(s.ID)
		return o.pvc != nil && o.secret != nil
	})
	h.reconcile(s.ID)
	if got := h.session(s.ID); got.State != store.StateFailed || !strings.Contains(got.StateReason, "namespaceWrite") {
		t.Fatalf("state = %s (%s)", got.State, got.StateReason)
	}
	if h.pod(s.ID) != nil {
		t.Fatal("pod created without the account it names")
	}
}

func TestOrphanedAccessIsRemoved(t *testing.T) {
	h := accessHarness(t)
	ghost := &store.Session{ID: "99999999-9999-4999-8999-999999999998", OwnerID: "ghost", Name: "ghost", Agent: "shell",
		K8sAccess: store.K8sAccessNamespace, K8sNamespaces: []string{"dev"}}
	sa := BuildServiceAccount(ghost, h.r.cfg)
	sa.CreationTimestamp = metav1.Now()
	if _, err := h.cs.CoreV1().ServiceAccounts(h.ns).Create(h.ctx, sa, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.cs.RbacV1().RoleBindings("dev").Create(h.ctx, BuildRoleBinding(ghost, h.r.cfg, "dev", "edit"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	// ReconcileAll finds them by label even without pod, PVC or Secret.
	h.r.ReconcileAll(h.ctx)
	found := false
	for h.r.queue.Len() > 0 {
		id, _ := h.r.queue.Get()
		found = found || id == ghost.ID
		h.r.queue.Done(id)
	}
	if !found {
		t.Fatal("orphaned access not enqueued")
	}
	// Young: kept. Old: removed.
	h.reconcile(ghost.ID)
	if h.serviceAccount(ghost.ID) == nil {
		t.Fatal("orphan removed too early")
	}
	h.r.now = func() time.Time { return time.Now().Add(10 * time.Minute) }
	h.reconcile(ghost.ID)
	if h.serviceAccount(ghost.ID) != nil || len(h.roleBindings(ghost.ID)) != 0 {
		t.Fatal("orphaned access not removed")
	}
	// Bindings without an account go right away.
	if _, err := h.cs.RbacV1().RoleBindings("dev").Create(h.ctx, BuildRoleBinding(ghost, h.r.cfg, "dev", "edit"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	h.r.now = time.Now
	h.reconcile(ghost.ID)
	if len(h.roleBindings(ghost.ID)) != 0 {
		t.Fatal("binding without account not removed")
	}
}

// A claim that never got a volume because its storage class does not exist
// is replaced once the session's record names another class; a claim with
// the session's class, or one that is bound, is left alone.
func TestReplaceUnboundClaimOfOtherClass(t *testing.T) {
	h := newHarness(t)
	s := newSession(h) // no class of its own: the hub's default, nfs-fast
	h.reconcile(s.ID)
	h.eventually("pvc and secret", func() bool { o := h.r.observe(s.ID); return o.pvc != nil && o.secret != nil })
	h.reconcile(s.ID)
	h.eventually("pod", func() bool { return h.r.observe(s.ID).pod != nil })
	setPhase := func(phase corev1.PersistentVolumeClaimPhase) {
		t.Helper()
		p := h.pvc(s.ID)
		p.Status.Phase = phase
		if _, err := h.cs.CoreV1().PersistentVolumeClaims(h.ns).UpdateStatus(h.ctx, p, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		h.eventually("claim phase", func() bool { o := h.r.observe(s.ID); return o.pvc != nil && o.pvc.Status.Phase == phase })
	}
	setPhase(corev1.ClaimPending)

	// Same class: waiting for its volume, nothing to replace.
	h.reconcile(s.ID)
	if p := h.pvc(s.ID); p == nil || *p.Spec.StorageClassName != "nfs-fast" || h.pod(s.ID) == nil {
		t.Fatal("a claim of the session's own class was replaced")
	}

	// The class the session asks for is another now: claim and pod go, and
	// come back right.
	h.r.cfg.DefaultStorageClass = "longhorn"
	h.reconcile(s.ID)
	if h.pvc(s.ID) != nil || h.pod(s.ID) != nil {
		t.Fatal("the claim of the other class and its pod are still there")
	}
	h.eventually("claim gone from cache", func() bool { o := h.r.observe(s.ID); return o.pvc == nil && o.pod == nil })
	h.reconcile(s.ID)
	h.eventually("new pvc", func() bool { o := h.r.observe(s.ID); return o.pvc != nil && o.secret != nil })
	if p := h.pvc(s.ID); *p.Spec.StorageClassName != "longhorn" {
		t.Fatalf("new claim class = %s", *p.Spec.StorageClassName)
	}
	h.reconcile(s.ID)
	h.eventually("new pod", func() bool { return h.r.observe(s.ID).pod != nil })

	// A bound claim is never touched, whatever the record says.
	setPhase(corev1.ClaimBound)
	h.r.cfg.DefaultStorageClass = "other"
	h.reconcile(s.ID)
	if p := h.pvc(s.ID); p == nil || *p.Spec.StorageClassName != "longhorn" {
		t.Fatal("a bound claim was replaced")
	}
}
