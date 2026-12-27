package controller

import (
	"os"
	"testing"

	"github.com/av-elier/kworkerd/api/v1alpha1"
)

// TestProbeS3AgainstAServer runs the probe against the S3 server the
// environment names: KWORKERD_S3_ENDPOINT, KWORKERD_S3_ACCESS_KEY_ID,
// and KWORKERD_S3_SECRET_ACCESS_KEY. Without them the test is skipped:
// the evidence that the probe passes against the emulator of the
// project is the recorded run of this test, in the walkthrough of
// Block 3.
func TestProbeS3AgainstAServer(t *testing.T) {
	endpoint, id, secret := os.Getenv("KWORKERD_S3_ENDPOINT"), os.Getenv("KWORKERD_S3_ACCESS_KEY_ID"), os.Getenv("KWORKERD_S3_SECRET_ACCESS_KEY")
	if endpoint == "" || id == "" || secret == "" {
		t.Skip("KWORKERD_S3_ENDPOINT, KWORKERD_S3_ACCESS_KEY_ID, and KWORKERD_S3_SECRET_ACCESS_KEY are not set")
	}
	store := &v1alpha1.ClusterStore{Spec: v1alpha1.ClusterStoreSpec{Bucket: "s3://kworkerd-probe/base", Endpoint: &endpoint}}
	target, _, err := Targets(store, "us-east-1", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	credentials := Credentials{"AWS_ACCESS_KEY_ID": id, "AWS_SECRET_ACCESS_KEY": secret}
	for run := 1; run <= 2; run++ {
		if got := ProbeS3(t.Context(), target, credentials); !got.OK {
			t.Fatalf("run %d: %s", run, got.Message)
		}
		t.Logf("run %d: the six requests of the probe answered as expected against %s", run, endpoint)
	}
	wrong := Credentials{"AWS_ACCESS_KEY_ID": id, "AWS_SECRET_ACCESS_KEY": secret + "-wrong"}
	if got := ProbeS3(t.Context(), target, wrong); !got.CredentialsRefused {
		t.Fatalf("with a wrong secret key the probe returned %+v, want the credentials refused", got)
	}
	t.Logf("a wrong secret key is refused: %s", ProbeS3(t.Context(), target, wrong).Message)
}
