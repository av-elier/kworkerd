package main

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/av-elier/kworkerd/internal/cli"
)

func TestMainAndCLIEntry(t *testing.T) {
	origArgs := os.Args
	origExit := exitFn
	t.Cleanup(func() {
		os.Args = origArgs
		exitFn = origExit
	})
	var gotCode int
	exitFn = func(code int) { gotCode = code }
	os.Args = []string{"kworkerd", "version"}
	main()
	if gotCode != 0 {
		t.Fatalf("main() exit code = %d, want 0", gotCode)
	}

	var out, errBuf bytes.Buffer
	if rc := cli.Run([]string{"kubectl-kworkerd", "--help"}, &out, &errBuf); rc != 0 || !strings.Contains(out.String(), "kubectl kworkerd") {
		t.Fatalf("plugin help rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
}
