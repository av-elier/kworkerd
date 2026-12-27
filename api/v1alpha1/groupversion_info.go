// Package v1alpha1 holds the Go types of the v1alpha1 API of kworkerd. The
// CRDs under api/kworkerd.io/v1alpha1/ are generated from these types; edit
// the markers here and never the generated files.
// +kubebuilder:object:generate=true
// +groupName=kworkerd.io
package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// GroupVersion is the group version of the v1alpha1 API.
var GroupVersion = schema.GroupVersion{Group: "kworkerd.io", Version: "v1alpha1"}

// addKnownTypes registers the Go types of this group version in a scheme.
// It is maintained by hand: a new root type is added here, because no
// generator writes this call.
func addKnownTypes(s *runtime.Scheme) error {
	s.AddKnownTypes(GroupVersion, &ClusterStore{}, &ClusterStoreList{}, &Worker{}, &WorkerList{})
	// AddToGroupVersion makes the status and the options of the group
	// version usable.
	metav1.AddToGroupVersion(s, GroupVersion)
	return nil
}

// SchemeBuilder adds the types of this group version to a scheme.
var SchemeBuilder = runtime.NewSchemeBuilder(addKnownTypes)

// AddToScheme adds the types of this group version to a scheme. The
// controller adds them to the scheme it builds, which also holds the core
// types of Kubernetes.
var AddToScheme = SchemeBuilder.AddToScheme
