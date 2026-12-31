package main

import (
	"os"

	"github.com/av-elier/kworkerd/internal/cli"
)

var exitFn = os.Exit

func main() {
	exitFn(cli.Run(os.Args, os.Stdout, os.Stderr))
}
