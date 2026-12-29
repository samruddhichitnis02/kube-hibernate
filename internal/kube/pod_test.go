package kube

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kube-hibernate/api/v1alpha1"
)

func md() *v1alpha1.ModelDeployment {
	return &v1alpha1.ModelDeployment{ObjectMeta: metav1.ObjectMeta{Name: "m", UID: "u"}, Spec: v1alpha1.ModelDeploymentSpec{
		ModelName: "it's", ModelPath: "/models/m", GPUMemoryPercent: 34, HostMemoryMiB: 1800, LoadFormat: "runai_streamer", Image: "img"}}
}

func TestRevisionChangesOnlyWithPodSettings(t *testing.T) {
	a, b := md(), md()
	b.Spec.HotIdleTimeout.Duration, b.Spec.Priority = time.Hour, 9
	if Revision(a) != Revision(b) {
		t.Error("a policy setting changed the revision and would restart pods")
	}
	b.Spec.ModelVersion = "v2"
	if Revision(a) == Revision(b) {
		t.Error("a new version must change the revision")
	}
}

func TestBuildPod(t *testing.T) {
	p := BuildPod(md(), "m-1", "ns")
	c := p.Spec.Containers[0]
	cmd := c.Command[2]
	for _, want := range []string{"KH_PHASE container_started", `'it'\''s'`, "0.34", "runai_streamer", "--enable-sleep-mode"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command misses %q: %s", want, cmd)
		}
	}
	if q := c.Resources.Requests.Memory(); q.Value() != 1800<<20 {
		t.Errorf("memory request = %s", q)
	}
	if len(p.OwnerReferences) != 1 || p.Spec.HostNetwork {
		t.Error("the pod must be owned by its ModelDeployment and stay on the pod network")
	}
}
