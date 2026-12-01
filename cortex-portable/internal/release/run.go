package release

import (
	"context"
	"os/exec"
	"time"
)

// runVersion executes `<path> version` and returns its output.
//
// Separate file so the one place this package starts a process is easy to find: a
// downloaded binary is untrusted input, and running it at all is a decision worth
// being able to review in isolation. It is run with no arguments beyond `version`, no
// inherited stdin, and a short deadline.
func runVersion(path string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "version").CombinedOutput()
	return string(out), err
}
