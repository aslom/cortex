package live

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aslom/cortex-portable/internal/livenames"
)

// Options are what `run` was asked for.
type Options struct {
	// Dir is an explicit --dir, or "" for livenames.DirName in the working directory.
	Dir string
	// ApproveAll is --yes: skip the question, still print the listing.
	ApproveAll bool
	// UpstreamCABundle is --upstream-ca: an extra CA the proxy trusts upstream.
	UpstreamCABundle string
	// BridgePorts is --bridge-port: ports the bridge terminates on (default 443, 8443).
	BridgePorts []int
	// Version is the binary's version string, recorded in the descriptor.
	Version string
	// LaunchArgs are the flags this run was given, recorded so `update --restart` can
	// restart the instance as it is rather than as a default one. See
	// Descriptor.LaunchArgs.
	LaunchArgs []string
	// NoUpdateCheck is --no-update-check: skip the daily look for a newer release,
	// including the network request. See internal/live/selfupdate.go.
	NoUpdateCheck bool
	// ForceUpdateCheck is --update-check: look NOW, whatever the stamp says, and waive
	// the six-hour minimum age so a release published this morning can be seen.
	//
	// It is the opposite end of NoUpdateCheck rather than a separate feature, and the
	// two are mutually exclusive at the flag parser. Unattended runs ignore it: --yes
	// approves a directory listing and never an executable swap, so forcing the CHECK
	// in CI can still only produce a printed note.
	ForceUpdateCheck bool
}

// Resolve turns Options into an absolute directory and checks it is safe to write and,
// later, to delete.
func Resolve(opt Options, cwd, home string) (string, error) {
	dir := opt.Dir
	if dir == "" {
		dir = filepath.Join(cwd, livenames.DirName)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	if err := CheckDir(abs, cwd, home); err != nil {
		return "", err
	}
	return abs, nil
}

// CheckDir refuses directories that must never be created or removed.
//
// This function is the reason `rm` can call os.RemoveAll on a path derived from $PWD.
// It is a named, table-tested function rather than a few inline conditions precisely
// because every refusal here is a catastrophe avoided.
//
// A path outside the working directory is allowed: --dir IS the user's statement of
// where to write, and refusing /tmp would break every unattended run. So is a path
// inside $HOME, which a sandbox makes the common case. What is never allowed is a path
// that would make "remove this directory" mean something enormous.
func CheckDir(dir, cwd, home string) error {
	switch {
	case dir == "":
		return fmt.Errorf("no directory")
	case !filepath.IsAbs(dir):
		return fmt.Errorf("%s is not absolute", dir)
	}
	// ${ENV} expansion happens in core/config.Load, and this path is written into the
	// config as a YAML scalar. A "${" here would be expanded at load time into
	// something else entirely -- a failure a long way from its cause. Quotes,
	// backslashes and newlines break the scalar itself.
	if i := strings.IndexAny(dir, "${\"\\\n\r"); i >= 0 {
		return fmt.Errorf("the path %q contains %q. This path is written into a YAML config that "+
			"cortex expands ${ENV_VAR} in, so such a character fails later and somewhere else. "+
			"Use a path without it", dir, dir[i:i+1])
	}
	clean := filepath.Clean(dir)
	if parent := filepath.Dir(clean); clean == string(filepath.Separator) || parent == clean {
		return fmt.Errorf("%s is the filesystem root", clean)
	} else if parent == string(filepath.Separator) {
		return fmt.Errorf("%s is a top-level directory; cortex-portable will not create or remove one", clean)
	}
	if cwdAbs, err := filepath.Abs(cwd); err == nil && filepath.Clean(cwdAbs) == clean {
		return fmt.Errorf("%s is the current directory itself. cortex-portable needs a directory of "+
			"its own, because `rm` deletes it whole", clean)
	}
	if home != "" {
		homeAbs, err := filepath.Abs(home)
		if err == nil {
			homeAbs = filepath.Clean(homeAbs)
			if clean == homeAbs {
				return fmt.Errorf("%s is your home directory", clean)
			}
			if under(homeAbs, clean) {
				return fmt.Errorf("%s contains your home directory", clean)
			}
			// A directory INSIDE the home directory is allowed, including the default
			// ~/.cortex-portable from running this in ~.
			//
			// An earlier version refused that, on the reasoning that a home directory is
			// not a place to put disposable state. That was wrong, and a sandbox is where
			// it is most obviously wrong: in a sandbox, a container or a VM image, $HOME
			// IS the workspace, so "cd to a project directory" names a directory that
			// does not exist and the refusal leaves the user with nowhere to run at all.
			//
			// Nothing about being inside $HOME weakens the guarantee either. The
			// invariants are that exactly one named subdirectory is created, that the
			// user approved the printed listing, and that `rm` proves ownership through
			// the descriptor before it deletes anything — and all three hold here exactly
			// as they do under /tmp. What a home directory does deserve is to be said out
			// loud, so Setup's listing names it rather than letting it be a surprise.
			cortexDir := filepath.Join(homeAbs, ".cortex")
			if clean == cortexDir || under(clean, cortexDir) {
				return fmt.Errorf("%s is inside %s, which is the one directory this tool exists in "+
					"order not to touch", clean, cortexDir)
			}
		}
	}
	return nil
}

// under reports whether path is inside base (strictly below it).
func under(path, base string) bool {
	rel, err := filepath.Rel(base, path)
	if err != nil {
		return false
	}
	return rel != "." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".."
}

// Adoption is what Inspect decided about an existing directory.
type Adoption int

const (
	// Create: the directory is absent or empty.
	Create Adoption = iota
	// Reuse: our own descriptor is there and names this path. The restart case;
	// sessions/ keeps its history.
	Reuse
	// Move: our own descriptor is there and names a DIFFERENT path, so the directory
	// has been copied or moved. Its config still points at the old place and has to be
	// rewritten before anything runs. See PlanRelocation.
	Move
	// Refuse: something else is there.
	Refuse
)

// Inspect decides whether dir can be created, reused, relocated, or must be refused.
//
// Refusing a non-empty directory with no descriptor of ours is the important case:
// adopting it could pick up a foreign config, and it would make `rm` delete a
// directory this tool did not create. A descriptor that PARSES, with our schema, is
// the proof of authorship that rules that out — whichever path it names.
func Inspect(dir string) (Adoption, error) {
	ents, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return Create, nil
	}
	if err != nil {
		return Refuse, err
	}
	if len(ents) == 0 {
		return Create, nil
	}
	d, lerr := livenames.LoadDescriptor(dir)
	switch {
	case lerr == nil && filepath.Clean(d.Dir) == filepath.Clean(dir):
		return Reuse, nil
	case lerr == nil:
		// Written by this tool, somewhere else. That is a copy or a move, not a
		// stranger: the descriptor is our own format and our own schema. It used to be
		// refused, which was safe and unhelpful — a single binary and a disposable
		// directory are things people copy onto a stick or into an image.
		return Move, nil
	default:
		return Refuse, fmt.Errorf("%s is not empty and has no usable %s, so cortex-portable did not "+
			"create it (%v). Adopting it could pick up a config or a CA this tool knows nothing "+
			"about, and `rm` would delete the whole directory. Use --dir to name an empty or new path",
			dir, livenames.DescriptorName, lerr)
	}
}
