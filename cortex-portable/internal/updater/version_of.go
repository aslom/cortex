package updater

import (
	"context"
	"os/exec"
	"time"
)

// runVersionOf executes `<path> version`.
//
// In its own file for the same reason internal/release's is: running a binary is the one
// genuinely consequential thing this package does to something it did not create, and it
// should be easy to find and review. No inherited stdin, one argument, a short deadline.
func runVersionOf(path string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "version").CombinedOutput()
	return string(out), err
}
