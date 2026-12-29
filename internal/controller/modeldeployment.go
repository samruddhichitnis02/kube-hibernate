// Package controller connects Kubernetes objects with the tier manager.
package controller

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/source"

	"kube-hibernate/api/v1alpha1"
	"kube-hibernate/internal/kube"
	"kube-hibernate/internal/policy"
	"kube-hibernate/internal/tier"
	"kube-hibernate/internal/vllm"
)

// Tiers is the part of tier.Manager used here.
type Tiers interface {
	Upsert(tier.Spec)
	Remove(name string)
	Adopt(name, id, revision, endpoint string, state policy.State)
	Knows(name, id string) bool
	Lost(name, id, reason string)
	Snapshot() []tier.Status
}

// ModelDeploymentReconciler keeps the manager, the Service and the status in
// line with each ModelDeployment. It does not choose tiers; the manager does.
type ModelDeploymentReconciler struct {
	client.Client
	Tiers       Tiers
	VLLM        *vllm.Client
	GPUTotalMiB int
	// Changes delivers the names of models whose tier changed.
	Changes <-chan event.GenericEvent
}

// +kubebuilder:rbac:groups=kubehibernate.io,resources=modeldeployments,verbs=get;list;watch
// +kubebuilder:rbac:groups=kubehibernate.io,resources=modeldeployments/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups="",resources=pods/log,verbs=get
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch

// Reconcile handles one ModelDeployment.
func (r *ModelDeploymentReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var md v1alpha1.ModelDeployment
	if err := r.Get(ctx, req.NamespacedName, &md); err != nil {
		if apierrors.IsNotFound(err) {
			r.Tiers.Remove(req.Name)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	if !md.DeletionTimestamp.IsZero() {
		r.Tiers.Remove(req.Name)
		return ctrl.Result{}, nil
	}
	r.Tiers.Upsert(r.spec(&md))
	if err := r.ensureService(ctx, &md); err != nil {
		return ctrl.Result{}, fmt.Errorf("service: %w", err)
	}
	retry, err := r.syncPods(ctx, &md)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("pods: %w", err)
	}
	if err := r.updateStatus(ctx, &md); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{RequeueAfter: 100 * time.Millisecond}, nil
		}
		return ctrl.Result{}, fmt.Errorf("status: %w", err)
	}
	return ctrl.Result{RequeueAfter: retry}, nil
}

func (r *ModelDeploymentReconciler) spec(md *v1alpha1.ModelDeployment) tier.Spec {
	s := md.Spec
	return tier.Spec{Name: md.Name, ModelName: s.ModelName, Revision: kube.Revision(md), Object: md.DeepCopy(),
		Policy: policy.Model{
			Priority: int(s.Priority), HotMiB: r.GPUTotalMiB * int(s.GPUMemoryPercent) / 100,
			WarmMiB: int(s.WarmGPUMemoryMiB), RAMMiB: int(s.HostMemoryMiB),
			Min: int(s.MinReplicas), Max: int(s.MaxReplicas), TargetInFlight: int(s.TargetInFlight),
			HotIdle: s.HotIdleTimeout.Duration, WarmIdle: s.WarmIdleTimeout.Duration,
		}}
}

func (r *ModelDeploymentReconciler) ensureService(ctx context.Context, md *v1alpha1.ModelDeployment) error {
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: md.Name, Namespace: md.Namespace}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, svc, func() error {
		svc.Labels = map[string]string{kube.LabelManaged: "true", kube.LabelModel: md.Name}
		svc.Spec.ClusterIP = corev1.ClusterIPNone // headless and cluster-internal, never a NodePort
		svc.Spec.Selector = map[string]string{kube.LabelModel: md.Name}
		svc.Spec.Ports = []corev1.ServicePort{{Name: "http", Protocol: corev1.ProtocolTCP, Port: kube.Port, TargetPort: intstr.FromInt32(kube.Port)}}
		return controllerutil.SetControllerReference(md, svc, r.Scheme())
	})
	return err
}

// syncPods reports dead pods to the manager and adopts pods it does not know,
// which happens after an operator restart.
func (r *ModelDeploymentReconciler) syncPods(ctx context.Context, md *v1alpha1.ModelDeployment) (time.Duration, error) {
	var pods corev1.PodList
	if err := r.List(ctx, &pods, client.InNamespace(md.Namespace), client.MatchingLabels{kube.LabelModel: md.Name}); err != nil {
		return 0, err
	}
	var retry time.Duration
	for i := range pods.Items {
		p := &pods.Items[i]
		known := r.Tiers.Knows(md.Name, p.Name)
		switch {
		case !p.DeletionTimestamp.IsZero():
			r.Tiers.Lost(md.Name, p.Name, "pod is being deleted")
		case p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded:
			if known {
				r.Tiers.Lost(md.Name, p.Name, "pod ended: "+string(p.Status.Phase))
			} else if err := r.Delete(ctx, p); client.IgnoreNotFound(err) != nil {
				return 0, err
			}
		case known:
		case p.Status.PodIP == "":
			retry = time.Second
		default:
			c, cancel := context.WithTimeout(ctx, time.Second)
			asleep, err := r.VLLM.IsSleeping(c, kube.Endpoint(p))
			cancel()
			if err != nil { // still starting; look again soon
				log.FromContext(ctx).Info("found a pod that does not answer yet", "pod", p.Name)
				retry = time.Second
				continue
			}
			state := policy.Hot
			if asleep {
				state = policy.Warm
			}
			r.Tiers.Adopt(md.Name, p.Name, p.Labels[kube.LabelRevision], kube.Endpoint(p), state)
		}
	}
	return retry, nil
}

func (r *ModelDeploymentReconciler) updateStatus(ctx context.Context, md *v1alpha1.ModelDeployment) error {
	old := md.Status.DeepCopy()
	for _, s := range r.Tiers.Snapshot() {
		if s.Name != md.Name {
			continue
		}
		st := &md.Status
		st.State, st.LastReason = string(s.State), truncate(s.LastReason, 200)
		st.HotReplicas, st.WarmReplicas = int32(s.Hot), int32(s.Warm)
		st.Replicas, st.UpdatedReplicas = int32(len(s.Replicas)), int32(s.Updated)
		st.Revision, st.ObservedGeneration = kube.Revision(md), md.Generation
		c := metav1.Condition{Type: "Serving", Status: metav1.ConditionFalse, Reason: string(s.State),
			Message: "no HOT replica; the router holds requests until one is ready", ObservedGeneration: md.Generation}
		if s.Hot > 0 {
			c.Status, c.Message = metav1.ConditionTrue, "at least one replica answers immediately"
		}
		meta.SetStatusCondition(&st.Conditions, c)
	}
	if apiequality.Semantic.DeepEqual(old, &md.Status) {
		return nil
	}
	return r.Status().Update(ctx, md)
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// SetupWithManager registers the watches.
func (r *ModelDeploymentReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.ModelDeployment{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.Pod{})
	if r.Changes != nil {
		b = b.WatchesRawSource(source.Channel(r.Changes, &handler.EnqueueRequestForObject{}))
	}
	return b.Named("modeldeployment").Complete(r)
}

// Notifier turns manager callbacks into reconcile events. It never blocks the manager.
func Notifier(namespace string, ch chan<- event.GenericEvent) func(string) {
	return func(name string) {
		ch <- event.GenericEvent{Object: &v1alpha1.ModelDeployment{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}}
	}
}

// PolicyReconciler applies the policy ConfigMap while the operator runs.
type PolicyReconciler struct {
	client.Client
	Key   types.NamespacedName
	Apply func(tier.Options)
}

// Reconcile reloads the settings. A broken ConfigMap keeps the previous settings.
func (r *PolicyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if req.NamespacedName != r.Key {
		return ctrl.Result{}, nil
	}
	var cm corev1.ConfigMap
	if err := r.Get(ctx, req.NamespacedName, &cm); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	o, err := ParseOptions(cm.Data)
	if err != nil {
		log.FromContext(ctx).Error(err, "policy ConfigMap is invalid; keeping the previous settings")
		return ctrl.Result{}, nil
	}
	log.FromContext(ctx).Info("policy settings loaded", "options", fmt.Sprintf("%+v", o))
	r.Apply(o)
	return ctrl.Result{}, nil
}

// SetupWithManager registers the watch.
func (r *PolicyReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&corev1.ConfigMap{}).Named("policy").Complete(r)
}
