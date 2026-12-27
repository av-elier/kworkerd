package manager_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// One control plane serves the package: starting one takes about four
// seconds, and every test here paid it. A test isolates its objects in
// the namespace of its manager, through h.NewNamespace.
var shared *envtest.Harness

func TestMain(m *testing.M) {
	if os.Getenv("KWORKERD_HMAC_HELPER_CFG") != "" {
		os.Exit(m.Run())
	}
	h, err := envtest.StartMain()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	shared = h
	code := m.Run()
	// The manager of the controllers, if a test started it, is stopped
	// before the control plane; an error of its run fails the package.
	if err := stopControllers(); err != nil && code == 0 {
		fmt.Fprintln(os.Stderr, "the manager of the controllers stopped with an error:", err)
		code = 1
	}
	if err := h.Close(); err != nil && code == 0 {
		fmt.Fprintln(os.Stderr, "stopping the control plane:", err)
		code = 1
	}
	os.Exit(code)
}

// controlPlane returns the control plane of the package.
func controlPlane(t *testing.T) *envtest.Harness {
	t.Helper()
	if shared == nil {
		t.Fatal("the control plane of the package is not started")
	}
	return shared
}
