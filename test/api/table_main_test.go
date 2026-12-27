package api

import (
	"fmt"
	"os"
	"testing"

	"github.com/av-elier/kworkerd/internal/test/envtest"
)

// harness is the one control plane that serves every test of the package.
var harness *envtest.Harness

func TestMain(m *testing.M) {
	h, err := envtest.StartMain()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	harness = h
	code := m.Run()
	if err := h.Close(); err != nil && code == 0 {
		fmt.Fprintln(os.Stderr, "stopping the control plane:", err)
		code = 1
	}
	os.Exit(code)
}
