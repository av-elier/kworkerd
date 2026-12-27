// Command crdcheck compares directories of CRD manifests.
//
//	crdcheck diff <dir a> <dir b>
//
// It prints every difference between the CRDs of the two directories,
// matched by CRD name, and exits with status 1 when a schema difference or
// a CRD present in only one directory was found. Differences between
// descriptions are printed in a section of their own and do not change the
// exit status.
package main

import (
	"fmt"
	"os"

	"github.com/av-elier/kworkerd/internal/crdcheck"
)

func main() {
	if len(os.Args) != 4 || os.Args[1] != "diff" {
		fmt.Fprintln(os.Stderr, "usage: crdcheck diff <dir a> <dir b>")
		os.Exit(2)
	}
	d, err := crdcheck.DiffDirs(os.Args[2], os.Args[3])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	code := 0
	if len(d.Files) > 0 {
		fmt.Println("Files:")
		for _, line := range d.Files {
			fmt.Println("  " + line)
		}
		code = 1
	}
	fmt.Printf("Schema differences: %d\n", len(d.Schema))
	for _, line := range d.Schema {
		fmt.Println("  " + line)
	}
	if len(d.Schema) > 0 {
		code = 1
	}
	fmt.Printf("Description differences: %d\n", len(d.Descriptions))
	for _, line := range d.Descriptions {
		fmt.Println("  " + line)
	}
	os.Exit(code)
}
