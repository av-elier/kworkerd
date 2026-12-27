package v1alpha1

// Condition is one condition of the status of a resource. It is declared
// here and not taken from k8s.io/apimachinery, because the upstream type
// declares constraints that this API does not have.

type Condition struct {
	Type string `json:"type"`
	// +kubebuilder:validation:Enum=True;False;Unknown
	Status string `json:"status"`
	// +kubebuilder:validation:Format=int64
	ObservedGeneration *int64 `json:"observedGeneration,omitempty"`
	// +kubebuilder:validation:Format=date-time
	LastTransitionTime string `json:"lastTransitionTime"`
	Reason             string `json:"reason"`
	Message            string `json:"message"`
}
