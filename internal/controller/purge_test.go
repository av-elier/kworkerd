package controller

import (
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/av-elier/kworkerd/api/v1alpha1"
	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func purgeBuildTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func TestBuildPurgeJobS3AddressingStyle(t *testing.T) {
	scheme := purgeBuildTestScheme(t)
	worker := &v1alpha1.Worker{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "payments",
			UID:       types.UID("11111111-2222-3333-4444-555555555555"),
		},
		Spec: v1alpha1.WorkerSpec{
			Source: v1alpha1.WorkerSource{
				Inline: &v1alpha1.WorkerSourceInline{Code: "export default {}"},
			},
		},
	}
	style := func(s string) *v1alpha1.ClusterStoreS3Config {
		return &v1alpha1.ClusterStoreS3Config{AddressingStyle: ptr.To(s)}
	}
	build := func(t *testing.T, store *v1alpha1.ClusterStore) []string {
		t.Helper()
		job, err := BuildPurgeJob(worker, store, "s3://my-bucket/prod/payments/", testRuntime, scheme)
		if err != nil {
			t.Fatal(err)
		}
		return job.Spec.Template.Spec.Containers[0].Args
	}
	hasArg := func(args []string, want string) bool {
		for _, a := range args {
			if a == want {
				return true
			}
		}
		return false
	}
	flag := "--" + stagercontract.FlagS3AddressingStyle + "="

	t.Run("auto omits the flag for v0.2.0 parity", func(t *testing.T) {
		for _, store := range []*v1alpha1.ClusterStore{
			{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://my-bucket"}},
			{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://my-bucket", S3: style("Auto")}},
			{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://my-bucket", Endpoint: ptr.To("https://s3.example.test")}},
		} {
			args := build(t, store)
			for _, a := range args {
				if strings.HasPrefix(a, flag) {
					t.Fatalf("Auto must omit --s3-addressing-style, got %q in %v", a, args)
				}
			}
		}
	})

	t.Run("path and virtual-hosted emit the flag", func(t *testing.T) {
		args := build(t, &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://my-bucket", S3: style("Path")}})
		if !hasArg(args, flag+stagercontract.S3AddressingPath) {
			t.Fatalf("Path store missing %q in %v", flag+stagercontract.S3AddressingPath, args)
		}
		args = build(t, &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://my-bucket", Endpoint: ptr.To("https://s3.example.test"), S3: style("VirtualHosted")}})
		if !hasArg(args, flag+stagercontract.S3AddressingVirtualHosted) {
			t.Fatalf("VirtualHosted store missing %q in %v", flag+stagercontract.S3AddressingVirtualHosted, args)
		}
	})

	t.Run("gs stores never get the flag", func(t *testing.T) {
		args := build(t, &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "gs://my-bucket", S3: style("Path")}})
		for _, a := range args {
			if strings.HasPrefix(a, flag) {
				t.Fatalf("gs store must not get --s3-addressing-style, got %q in %v", a, args)
			}
		}
	})
}
