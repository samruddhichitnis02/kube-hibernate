package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ModelDeploymentSpec describes one model and how it may move between tiers.
// +kubebuilder:validation:XValidation:rule="self.maxReplicas >= self.minReplicas",message="maxReplicas must be >= minReplicas"
type ModelDeploymentSpec struct {
	// ModelName is the name clients send in the "model" field of a request.
	// +kubebuilder:validation:MinLength=1
	ModelName string `json:"modelName"`

	// ModelPath is the directory with the weights, as seen inside the pod.
	// +kubebuilder:validation:MinLength=1
	ModelPath string `json:"modelPath"`

	// ModelVersion is a free-form label. Changing it starts a rolling update.
	// +optional
	ModelVersion string `json:"modelVersion,omitempty"`

	// GPUMemoryPercent is the share of the whole GPU that one HOT replica may use.
	// It is passed to vLLM and counted against the GPU budget.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	GPUMemoryPercent int32 `json:"gpuMemoryPercent"`

	// WarmGPUMemoryMiB is what a sleeping replica still holds on the GPU (CUDA context).
	// +kubebuilder:default=400
	// +kubebuilder:validation:Minimum=0
	WarmGPUMemoryMiB int32 `json:"warmGPUMemoryMiB,omitempty"`

	// HostMemoryMiB is the CPU RAM one replica needs while it is HOT or WARM.
	// +kubebuilder:default=2500
	// +kubebuilder:validation:Minimum=1
	HostMemoryMiB int32 `json:"hostMemoryMiB,omitempty"`

	// MinReplicas is the number of replicas that are never moved to COLD.
	// +kubebuilder:default=0
	// +kubebuilder:validation:Minimum=0
	MinReplicas int32 `json:"minReplicas,omitempty"`

	// MaxReplicas caps scale-out under load.
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=1
	MaxReplicas int32 `json:"maxReplicas,omitempty"`

	// TargetInFlight is the number of concurrent requests per replica above
	// which another replica is wanted.
	// +kubebuilder:default=8
	// +kubebuilder:validation:Minimum=1
	TargetInFlight int32 `json:"targetInFlight,omitempty"`

	// HotIdleTimeout is how long a HOT replica may be idle before it moves to WARM.
	// +kubebuilder:default="30s"
	HotIdleTimeout metav1.Duration `json:"hotIdleTimeout,omitzero"`

	// WarmIdleTimeout is how long a WARM replica may stay unused before it moves to COLD.
	// +kubebuilder:default="5m"
	WarmIdleTimeout metav1.Duration `json:"warmIdleTimeout,omitzero"`

	// Priority protects a model from eviction. Lower priority is evicted first.
	// +kubebuilder:default=0
	Priority int32 `json:"priority,omitempty"`

	// LoadFormat is the vLLM weight loader.
	// +kubebuilder:validation:Enum=runai_streamer;auto
	// +kubebuilder:default=runai_streamer
	LoadFormat string `json:"loadFormat,omitempty"`

	// Image is the vLLM server image.
	// +kubebuilder:validation:MinLength=1
	Image string `json:"image"`

	// ExtraArgs are appended to the "vllm serve" command line.
	// +optional
	ExtraArgs []string `json:"extraArgs,omitempty"`
}

// ModelDeploymentStatus is the observed state of a model.
type ModelDeploymentStatus struct {
	// State is the best tier any replica is in: Hot, Warm, Cold, or a transition.
	// +optional
	State string `json:"state,omitempty"`
	// +optional
	HotReplicas int32 `json:"hotReplicas"`
	// +optional
	WarmReplicas int32 `json:"warmReplicas"`
	// Replicas counts all pods of the model, in any state.
	// +optional
	Replicas int32 `json:"replicas"`
	// Revision is the hash of the pod settings that new replicas get.
	// +optional
	Revision string `json:"revision,omitempty"`
	// UpdatedReplicas counts pods that already run Revision.
	// +optional
	UpdatedReplicas int32 `json:"updatedReplicas"`
	// LastReason says which policy rule caused the last move.
	// +optional
	LastReason string `json:"lastReason,omitempty"`
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// ModelDeployment is one served model that can be HOT, WARM or COLD.
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=md
// +kubebuilder:printcolumn:name="Model",type=string,JSONPath=`.spec.modelName`
// +kubebuilder:printcolumn:name="State",type=string,JSONPath=`.status.state`
// +kubebuilder:printcolumn:name="GPU%",type=integer,JSONPath=`.spec.gpuMemoryPercent`
// +kubebuilder:printcolumn:name="Priority",type=integer,JSONPath=`.spec.priority`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.lastReason`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type ModelDeployment struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ModelDeploymentSpec   `json:"spec"`
	Status ModelDeploymentStatus `json:"status,omitempty"`
}

// ModelDeploymentList is a list of ModelDeployments.
// +kubebuilder:object:root=true
type ModelDeploymentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ModelDeployment `json:"items"`
}
