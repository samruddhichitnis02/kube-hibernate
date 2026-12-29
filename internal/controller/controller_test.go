package controller

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/event"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"kube-hibernate/api/v1alpha1"
	"kube-hibernate/internal/kube"
	"kube-hibernate/internal/policy"
	"kube-hibernate/internal/tier"
	"kube-hibernate/internal/vllm"
)

// podExec creates real pod objects in the test API server. No kubelet runs
// there, so "ready" is immediate and vLLM is never contacted.
type podExec struct {
	c  client.Client
	mu sync.Mutex
	n  int
}

func (e *podExec) Start(ctx context.Context, s tier.Spec, id string) (tier.Ready, error) {
	e.mu.Lock()
	e.n++
	e.mu.Unlock()
	return tier.Ready{Endpoint: "http://" + id}, e.c.Create(ctx, kube.BuildPod(s.Object, id, s.Object.Namespace))
}
func (e *podExec) Sleep(context.Context, string, string) error { return nil }
func (e *podExec) Wake(context.Context, string, string) error  { return nil }
func (e *podExec) Healthy(context.Context, string) error       { return nil }
func (e *podExec) Stop(ctx context.Context, id string) error {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: id, Namespace: "default"}}
	return client.IgnoreNotFound(e.c.Delete(ctx, p, client.GracePeriodSeconds(0)))
}

func TestControllerWithRealAPIServer(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS is not set; run: make test")
	}
	ctrl.SetLogger(logr.Discard())
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)
	env := &envtest.Environment{CRDDirectoryPaths: []string{"../../deploy/crd"}, ErrorIfCRDPathMissing: true, Scheme: scheme}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan event.GenericEvent, 100)
	exec := &podExec{c: c}
	tiers := tier.New(exec, DefaultOptions(), nil, Notifier("default", ch))
	if err := (&ModelDeploymentReconciler{Client: mgr.GetClient(), Tiers: tiers, VLLM: vllm.New(time.Second), GPUTotalMiB: 6000, Changes: ch}).SetupWithManager(mgr); err != nil {
		t.Fatal(err)
	}
	applied := make(chan tier.Options, 10)
	key := types.NamespacedName{Namespace: "default", Name: "tiering-policy"}
	if err := (&PolicyReconciler{Client: mgr.GetClient(), Key: key, Apply: func(o tier.Options) { applied <- o }}).SetupWithManager(mgr); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = mgr.Start(ctx) }()
	go func() { _ = tiers.Run(ctx) }()

	wait := func(what string, f func() bool) {
		t.Helper()
		for range 200 {
			if f() {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("timed out: %s", what)
	}
	md := &v1alpha1.ModelDeployment{ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "default"},
		Spec: v1alpha1.ModelDeploymentSpec{ModelName: "model-a", ModelPath: "/models/a", GPUMemoryPercent: 30, Image: "img"}}
	get := func() *v1alpha1.ModelDeployment {
		var out v1alpha1.ModelDeployment
		_ = c.Get(ctx, client.ObjectKey{Namespace: "default", Name: "a"}, &out)
		return &out
	}
	pods := func() []corev1.Pod {
		var l corev1.PodList
		_ = c.List(ctx, &l, client.InNamespace("default"), client.MatchingLabels{kube.LabelModel: "a"})
		return l.Items
	}

	// The CRD's validation and defaults work.
	bad := md.DeepCopy()
	bad.Spec.MinReplicas, bad.Spec.MaxReplicas = 3, 2
	if err := c.Create(ctx, bad); !apierrors.IsInvalid(err) {
		t.Fatalf("minReplicas > maxReplicas was accepted: %v", err)
	}
	if err := c.Create(ctx, md); err != nil {
		t.Fatal(err)
	}
	wait("status is Cold", func() bool { return get().Status.State == string(policy.Cold) })
	if s := get().Spec; s.LoadFormat != "runai_streamer" || s.HotIdleTimeout.Duration != 30*time.Second || s.MaxReplicas != 1 {
		t.Fatalf("defaults are missing: %+v", s)
	}
	var svc corev1.Service
	if err := c.Get(ctx, client.ObjectKeyFromObject(md), &svc); err != nil || svc.Spec.Type != corev1.ServiceTypeClusterIP {
		t.Fatalf("service must exist and be cluster-internal: %v %v", svc.Spec.Type, err)
	}

	// Demand creates a pod and the status follows.
	l, err := tiers.Acquire(ctx, "model-a", "")
	if err != nil {
		t.Fatal(err)
	}
	wait("status is Hot", func() bool { s := get().Status; return s.State == string(policy.Hot) && s.HotReplicas == 1 })
	l.Release()

	// Somebody deletes the pod: the operator notices and replaces it on demand.
	old := pods()[0]
	if err := c.Delete(ctx, &old, client.GracePeriodSeconds(0)); err != nil {
		t.Fatal(err)
	}
	l, err = tiers.Acquire(ctx, "model-a", old.Name)
	if err != nil {
		t.Fatal(err)
	}
	l.Release()
	if l.Replica == old.Name {
		t.Fatal("the deleted pod was handed out again")
	}

	// A policy change does not restart pods; a version change does.
	upd := get()
	upd.Spec.Priority = 5
	if err := c.Update(ctx, upd); err != nil {
		t.Fatal(err)
	}
	wait("generation observed", func() bool { s := get(); return s.Status.ObservedGeneration == s.Generation })
	if n := exec.count(); n != 2 {
		t.Fatalf("%d starts, want 2", n)
	}
	upd = get()
	upd.Spec.ModelVersion = "v2"
	if err := c.Update(ctx, upd); err != nil {
		t.Fatal(err)
	}
	wait("rolling update done", func() bool {
		s := get().Status
		return s.Replicas == 1 && s.UpdatedReplicas == 1 && s.State == string(policy.Hot) && len(pods()) == 1 &&
			pods()[0].Labels[kube.LabelRevision] == s.Revision && exec.count() == 3
	})

	// The policy ConfigMap is loaded live; a broken one is ignored.
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}, Data: map[string]string{"mode": "nonsense"}}
	if err := c.Create(ctx, cm); err != nil {
		t.Fatal(err)
	}
	cm.Data["mode"] = "swap"
	if err := c.Update(ctx, cm); err != nil {
		t.Fatal(err)
	}
	select {
	case o := <-applied:
		if o.Policy.Mode != policy.ModeSwap {
			t.Fatalf("mode = %s", o.Policy.Mode)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("settings were not applied")
	}

	if err := c.Delete(ctx, get()); err != nil {
		t.Fatal(err)
	}
	wait("pods are gone", func() bool { return len(pods()) == 0 })
}

func (e *podExec) count() int { e.mu.Lock(); defer e.mu.Unlock(); return e.n }
