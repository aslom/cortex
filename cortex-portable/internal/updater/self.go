package updater

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// SelfPath is the running updater's own file.
//
// os.Executable rather than argv[0]: argv[0] can be a relative path, a bare name
// resolved through PATH, or a symlink, and this is about to be renamed — so it has to be
// the real file, not a spelling of it.
func SelfPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("cannot find this updater's own path: %w", err)
	}
	// Resolve symlinks: replacing a symlink would leave the real binary stale and the
	// link pointing at the new one, which is two versions installed and neither
	// obviously wrong.
	if real, rerr := filepath.EvalSymlinks(exe); rerr == nil {
		exe = real
	}
	return exe, nil
}

// ReplaceSelf swaps the running updater for staged, keeping the old one under a name
// that records which version it was.
//
// # A process CAN replace its own executable on Unix
//
// rename(2) over a running binary is fine: the process holds an open inode and keeps
// executing from it, regardless of what the path now points to. What fails is WRITING
// INTO the file — ETXTBSY on Linux — which is why both steps here are renames.
//
// The consequence to keep in mind is that after this returns, the code still running is
// the OLD code. So the caller does this last and then exits: a self-update that went on
// to do more work would be doing it with the binary it just replaced, and reporting
// success for a version it never ran.
//
// # Why the old one is kept, and named
//
// <path>-old-<version>, rather than the .old that Replace uses for cortex-portable, and
// it is NOT deleted afterwards. Two reasons:
//
//   - The updater is the recovery tool. If the new one cannot resolve releases — which
//     is exactly the bug that shipped in v0.10.4-portable.1 — then deleting the one that
//     worked leaves no way back except a manual download.
//   - Verification here is weaker than for the server. cortex-portable proves itself by
//     answering /healthz; an updater can only be asked for its version, which a broken
//     build may well answer correctly.
//
// So the old binary stays, under a name that says what it is, and --prune-old removes
// them when the user is satisfied.
func ReplaceSelf(staged, selfVersion string, out io.Writer) (kept string, err error) {
	self, err := SelfPath()
	if err != nil {
		return "", err
	}
	if selfVersion == "" {
		selfVersion = "unknown"
	}
	kept = fmt.Sprintf("%s-old-%s", self, selfVersion)

	// A previous self-update of the same version would collide. Overwriting it is right:
	// it is a copy of the same version, so nothing is lost.
	_ = os.Remove(kept)
	if err := os.Rename(self, kept); err != nil {
		return "", fmt.Errorf("moving this updater aside (%s -> %s): %w", self, kept, err)
	}
	if err := os.Rename(staged, self); err != nil {
		// Put it back before reporting: a directory with no updater in it and a message
		// about why is the worst outcome available.
		if rerr := os.Rename(kept, self); rerr != nil {
			return "", fmt.Errorf("installing the new updater failed (%w) AND restoring the old "+
				"one failed (%v). The previous binary is at %s; move it back by hand", err, rerr, kept)
		}
		return "", fmt.Errorf("installing the new updater (%s -> %s): %w.\n\n"+
			"  The previous one has been put back. If this says \"invalid cross-device link\", the "+
			"download was staged on another filesystem; run from the directory holding the binary",
			staged, self, err)
	}
	fmt.Fprintf(out, "replaced %s\n  the previous one is kept as %s\n", self, kept)
	return kept, nil
}

// PruneOld removes the -old-<version> copies beside the running updater, and reports
// what it removed.
func PruneOld() ([]string, error) {
	self, err := SelfPath()
	if err != nil {
		return nil, err
	}
	matches, err := filepath.Glob(self + "-old-*")
	if err != nil {
		return nil, err
	}
	var removed []string
	for _, m := range matches {
		if rerr := os.Remove(m); rerr == nil {
			removed = append(removed, m)
		}
	}
	return removed, nil
}
