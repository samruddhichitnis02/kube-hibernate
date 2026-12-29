// The operator: ModelDeployment controller, tiering policy and the internal lease API.
package main

import (
	"errors"
	"flag"
	"net/http"
	"os"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"kube-hibernate/api/v1alpha1"
	"kube-hibernate/internal/controller"
	"kube-hibernate/internal/kube"
	"kube-hibernate/internal/leaseapi"
	"kube-hibernate/internal/tier"
	"kube-hibernate/internal/vllm"
)

func main() {
	ns := flag.String("namespace", "kube-hibernate", "namespace of the models")
	configMap := flag.String("policy-configmap", "tiering-policy", "ConfigMap with the policy settings")
	apiAddr := flag.String("api-addr", ":9090", "internal lease API")
	metricsAddr := flag.String("metrics-addr", ":8080", "Prometheus metrics")
	probeAddr := flag.String("probe-addr", ":8081", "health probes")
	gpuTotal := flag.Int("gpu-total-mib", 6144, "total memory of the GPU")
	startTimeout := flag.Duration("start-timeout", 5*time.Minute, "limit for one cold start")
	flag.Parse()
	ctrl.SetLogger(zap.New())
	if err := run(*ns, *configMap, *apiAddr, *metricsAddr, *probeAddr, *gpuTotal, *startTimeout); err != nil {
		ctrl.Log.Error(err, "operator stopped")
		os.Exit(1)
	}
}

func run(ns, configMap, apiAddr, metricsAddr, probeAddr string, gpuTotal int, startTimeout time.Duration) error {
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(v1alpha1.AddToScheme(scheme))
	cfg, err := ctrl.GetConfig()
	if err != nil {
		return err
	}
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme: scheme, HealthProbeBindAddress: probeAddr,
		Metrics: metricsserver.Options{BindAddress: metricsAddr},
		Cache:   cache.Options{DefaultNamespaces: map[string]cache.Config{ns: {}}},
	})
	if err != nil {
		return err
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	vc := vllm.New(60 * time.Second)
	changes := make(chan event.GenericEvent, 1024)
	exec := &kube.Executor{Client: cs, Namespace: ns, VLLM: vc, StartTimeout: startTimeout}

	// Read the settings before the first decision, so that no wrong default is ever acted on.
	opts := controller.DefaultOptions()
	key := types.NamespacedName{Namespace: ns, Name: configMap}
	ctx := ctrl.SetupSignalHandler()
	var cm corev1.ConfigMap
	if err := mgr.GetAPIReader().Get(ctx, key, &cm); client.IgnoreNotFound(err) != nil {
		return err
	} else if err == nil {
		if opts, err = controller.ParseOptions(cm.Data); err != nil {
			return err
		}
	}

	obs := tier.NewMetrics(metrics.Registry)
	tiers := tier.New(exec, opts, obs, controller.Notifier(ns, changes))
	obs.Bind(tiers)

	if err := (&controller.ModelDeploymentReconciler{Client: mgr.GetClient(), Tiers: tiers, VLLM: vc, GPUTotalMiB: gpuTotal, Changes: changes}).SetupWithManager(mgr); err != nil {
		return err
	}
	if err := (&controller.PolicyReconciler{Client: mgr.GetClient(), Key: key, Apply: tiers.SetOptions}).SetupWithManager(mgr); err != nil {
		return err
	}
	if err := errors.Join(mgr.Add(manager.RunnableFunc(tiers.Run)),
		mgr.Add(&manager.Server{Name: "lease-api", Server: &http.Server{Addr: apiAddr, Handler: leaseapi.Handler(tiers), ReadHeaderTimeout: 5 * time.Second}}),
		mgr.AddHealthzCheck("ping", healthz.Ping), mgr.AddReadyzCheck("ping", healthz.Ping)); err != nil {
		return err
	}
	return mgr.Start(ctx)
}
