package kube

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"kube-hibernate/api/v1alpha1"
	"kube-hibernate/internal/coldstart"
)

const (
	// LabelModel holds the ModelDeployment name.
	LabelModel = "kubehibernate.io/model"
	// LabelRevision holds the revision the pod was built from.
	LabelRevision = "kubehibernate.io/revision"
	// LabelManaged marks pods owned by the operator.
	LabelManaged = "kubehibernate.io/managed"
	// Port is the vLLM HTTP port.
	Port = 8000
)

// Endpoint is the base URL of a pod.
func Endpoint(p *corev1.Pod) string { return fmt.Sprintf("http://%s:%d", p.Status.PodIP, Port) }

// Revision hashes the settings that need a new pod. Policy settings such as
// timeouts and priority are left out, so changing them restarts nothing.
func Revision(md *v1alpha1.ModelDeployment) string {
	s := md.Spec
	b, _ := json.Marshal([]any{s.ModelName, s.ModelPath, s.ModelVersion, s.GPUMemoryPercent, s.HostMemoryMiB, s.LoadFormat, s.Image, s.ExtraArgs})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:5])
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Command is the container command line.
func Command(s *v1alpha1.ModelDeploymentSpec) string {
	// vllm-rs is vLLM's Rust API server. It starts the same Python engine but
	// saves the memory of a second Python process.
	args := []string{"vllm-rs", "serve", quote(s.ModelPath), "--host", "0.0.0.0",
		"--served-model-name", quote(s.ModelName),
		"--port", fmt.Sprint(Port),
		"--gpu-memory-utilization", fmt.Sprintf("%.2f", float64(s.GPUMemoryPercent)/100),
		"--load-format", quote(s.LoadFormat),
		"--enable-sleep-mode"}
	for _, a := range s.ExtraArgs {
		args = append(args, quote(a))
	}
	return "echo " + coldstart.StartedMarker + "; exec " + strings.Join(args, " ")
}

// BuildPod returns the vLLM pod for one replica.
func BuildPod(md *v1alpha1.ModelDeployment, name, namespace string) *corev1.Pod {
	s := &md.Spec
	probe := func(period, failures int32) *corev1.Probe {
		return &corev1.Probe{
			ProbeHandler:  corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/health", Port: intstr.FromInt32(Port)}},
			PeriodSeconds: period, FailureThreshold: failures, TimeoutSeconds: 3,
		}
	}
	host := func(name, path string, t corev1.HostPathType) corev1.Volume {
		return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: path, Type: &t}}}
	}
	grace := int64(1) // only drained or idle replicas are stopped, so there is nothing to wait for
	startup := probe(2, 150)
	gpu := corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}
	// The memory request also gives the pod its share of swap (kubelet LimitedSwap).
	requests := gpu.DeepCopy()
	requests[corev1.ResourceMemory] = *resource.NewQuantity(int64(s.HostMemoryMiB)<<20, resource.BinarySI)
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: namespace,
			Labels:          map[string]string{LabelManaged: "true", LabelModel: md.Name, LabelRevision: Revision(md)},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(md, v1alpha1.GroupVersion.WithKind("ModelDeployment"))},
		},
		Spec: corev1.PodSpec{
			RestartPolicy:                 corev1.RestartPolicyNever, // the operator replaces failed pods
			TerminationGracePeriodSeconds: &grace,
			AutomountServiceAccountToken:  new(false),
			EnableServiceLinks:            new(false),
			Containers: []corev1.Container{{
				Name: "vllm", Image: s.Image, ImagePullPolicy: corev1.PullIfNotPresent,
				Command: []string{"/bin/sh", "-c", Command(s)},
				Env: []corev1.EnvVar{
					{Name: "VLLM_SERVER_DEV_MODE", Value: "1"}, // needed for /sleep and /wake_up
					{Name: "HF_HUB_OFFLINE", Value: "1"},
					{Name: "VLLM_NO_USAGE_STATS", Value: "1"},
					{Name: "VLLM_CACHE_ROOT", Value: "/cache/vllm"},    // keeps torch.compile results between starts
					{Name: "TRITON_CACHE_DIR", Value: "/cache/triton"}, // keeps compiled GPU kernels between starts
					{Name: "MALLOC_ARENA_MAX", Value: "2"},
				},
				Ports:          []corev1.ContainerPort{{Name: "http", ContainerPort: Port}},
				Resources:      corev1.ResourceRequirements{Limits: gpu, Requests: requests},
				StartupProbe:   startup,
				ReadinessProbe: probe(5, 2),
				LivenessProbe:  probe(10, 6),
				VolumeMounts: []corev1.VolumeMount{
					{Name: "models", MountPath: "/models", ReadOnly: true},
					{Name: "cache", MountPath: "/cache"},
					{Name: "shm", MountPath: "/dev/shm"},
				},
			}},
			Volumes: []corev1.Volume{
				host("models", "/models", corev1.HostPathDirectory),
				host("cache", "/var/lib/kube-hibernate/cache", corev1.HostPathDirectoryOrCreate),
				{Name: "shm", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}},
			},
		},
	}
}
