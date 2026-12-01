// fakebin stands in for a released cortex-portable inside the updater's tests.
//
// It answers `version` the way the real binary does and nothing else. A real build
// would be 21 MB and some twenty seconds per release, and the update mechanism — resolve,
// verify, extract, replace, roll back — does not care what the binary does once it runs.
// What it DOES have to be is a real executable: a shell script is not one everywhere
// (this project's own sandbox denies /bin/sh), and a test that silently cannot exec its
// fixture reports the mechanism as broken.
//
// The version is stamped with -ldflags "-X main.v=<tag>", which is also how the real
// release build sets its own, so the test exercises that path too.
package main

import (
	"fmt"
	"os"
)

var v = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Printf("cortex-portable %s\n", v)
		return
	}
	fmt.Fprintf(os.Stderr, "fakebin: only `version` is implemented\n")
	os.Exit(2)
}
