//go:build e2e

package main

import (
	"fmt"
	"os"

	"github.com/samsar/attn/internal/adapter/realhome"
)

// refusedNote is the file that says why this attn refused to run. goBuild links
// it in, so that it is the same however attn is started: by a link, or a copy.
var refusedNote string

// The attn that the end-to-end tests run (test/e2e, goBuild) ends before it does
// anything where a harness's folder is that of whoever runs the tests: it reads
// their sessions there, and an uninstall would take their own attn's hooks out.
// It says why in refusedNote too, by which the test that built it fails, whatever
// it makes of attn's exit, or the whole run, once that test is over. Where the
// note can't be written, as on another machine, attn ends all the same.
func init() {
	err := realhome.Check(os.Getenv)
	if err == nil {
		return
	}
	why := fmt.Sprintf("%q refused to run in a test: %v\n", os.Args, err)
	fmt.Fprint(os.Stderr, why)
	if err := os.WriteFile(refusedNote, []byte(why), 0o600); err != nil { //nolint:gosec // goBuild's own path
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(97)
}
