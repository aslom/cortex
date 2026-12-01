package updater

import (
	"fmt"
	"os"
	"path/filepath"
)

// SelfPath is the running binary's own file.
//
// os.Executable rather than argv[0]: argv[0] can be a relative path, a bare name
// resolved through PATH, or a symlink, and this path is used to decide whether the file
// about to be renamed is the one we are running from — so it has to be the real file,
// not a spelling of it.
func SelfPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("cannot find this binary's own path: %w", err)
	}
	// Resolve symlinks: replacing a symlink would leave the real binary stale and the
	// link pointing at the new one, which is two versions installed and neither
	// obviously wrong.
	if real, rerr := filepath.EvalSymlinks(exe); rerr == nil {
		exe = real
	}
	return exe, nil
}

// PruneKept removes the copies of previous binaries kept beside target, and reports what
// it removed.
//
// # Three names, because three different things kept them
//
//	<target>-old            `run` replacing itself in place. Meant to be SEEN and run:
//	                        a user whose new version misbehaves needs the old one to be
//	                        obviously present and obviously executable.
//	<target>.old            an `update` run with --keep-backup. Debris by design --
//	                        without that flag it is deleted as soon as the new binary
//	                        answers -- so a dotted name is right for it.
//	<target>-old-<version>  the separate cortex-portable-updater's --self-update, which
//	                        no longer exists. Matched anyway: anyone who used it has
//	                        these lying about, and a cleanup command that ignores the
//	                        files from the version it replaced is not a cleanup.
//
// Failures are skipped rather than reported. The caller's question is "what went away",
// and a file that could not be removed is simply not in the answer — this is a tidying
// command, and failing it halfway through a list of unrelated files would be worse than
// reporting the shorter list.
func PruneKept(target string) ([]string, error) {
	if target == "" {
		return nil, fmt.Errorf("no binary to prune beside")
	}
	seen := map[string]bool{}
	var candidates []string
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			candidates = append(candidates, p)
		}
	}
	add(target + "-old")
	add(target + ".old")
	// The glob is last so the two exact names are reported in a stable order whatever
	// the directory holds.
	matches, err := filepath.Glob(target + "-old-*")
	if err != nil {
		return nil, err
	}
	for _, m := range matches {
		add(m)
	}

	var removed []string
	for _, c := range candidates {
		// Stat first, so a file that is not there is silently absent rather than
		// becoming an error the caller has to classify.
		if fi, serr := os.Lstat(c); serr != nil || fi.IsDir() {
			continue
		}
		if rerr := os.Remove(c); rerr == nil {
			removed = append(removed, c)
		}
	}
	return removed, nil
}
