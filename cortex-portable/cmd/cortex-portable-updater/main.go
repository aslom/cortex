// cortex-portable-updater downloads the newest cortex-portable release, verifies it,
// replaces the binary in the current directory, and can restart what was running.
//
// # Its contract is NOT cortex-portable's
//
// cortex-portable writes one directory you approved and nothing else. This writes
// outside that directory — a binary on your PATH — because that is its purpose. It is a
// separate program so that a reader does not have to work out which promise applies,
// and so that a network download path stays out of the binary that makes the promise.
//
// It writes exactly two things: the binary it was pointed at, and a staging directory it
// deletes.
//
// # Why it is separate rather than `cortex-portable update`
//
// A serving instance holds five ports, so it must stop listening before a replacement
// can bind — and once it has exited it cannot report that the restart failed. An outside
// process holds the whole sequence and can say which step broke. `cortex-portable
// update` could be added later as a wrapper that execs this; what it must not become is
// a second implementation.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aslom/cortex-portable/internal/cliflags"
	"github.com/aslom/cortex-portable/internal/release"
	"github.com/aslom/cortex-portable/internal/updater"
	"github.com/aslom/cortex-portable/internal/version"
)

// version is stamped by the release build, like cortex-portable's own.
var selfVersion = "dev"

// exitUpdateAvailable is --check's "yes" answer.
//
// A distinct code rather than text, so a script branches on it without parsing English:
// 0 current, 10 an update is available, anything else a failure.
const exitUpdateAvailable = 10

// minAgeDefault is the wait before an unattended install takes a release.
//
// Six hours, matching cortex's own `update.wait`, and for the reason that documents: a
// release that turns out to be broken gets a window in which no unattended machine has
// taken it. Measured from the upload time of the release's checksums.txt, which is when
// the release became complete rather than when its tag was created.
const minAgeDefault = 6 * time.Hour

const usage = `cortex-portable-updater - update the cortex-portable binary

Usage:
  cortex-portable-updater [flags]

  By default: resolve the newest release, verify it, and replace ./cortex-portable.

Flags:
  --target PATH     the binary to replace. Default ./cortex-portable, then PATH
  --check           resolve and compare only; change nothing.
                    Exit 0 = current, 10 = an update is available
  --ref TAG         install this release, including an older one. Skips the age wait
  --restart         after replacing, stop the running instance and start the new binary
                    in the same directory, with the flags it was started with
  --force           with --restart: SIGKILL if SIGINT does not stop it. This discards
                    up to a minute of cost history, which is why it is not the default
  --min-age D       how old a release must be before an unattended install takes it
                    (default 6h, matching cortex's own update.wait). 0 disables it
  --keep-backup     leave <target>.old in place after a successful update
  --self-update     replace THIS updater with the one from the newest release. The
                    previous binary is kept as cortex-portable-updater-old-<version>
  --prune-old       delete those kept copies
  --yes             do not ask. The plan still prints
  --version         print this updater's version

--check reports on both binaries: the cortex-portable it would update, and this
updater itself. A release tarball holds both, so updating either is one download.

What it writes: the binary at --target, and a staging directory it deletes. Nothing
else -- not your home directory, not any cortex-portable directory.

What verification proves: the release's checksums.txt is served by the same host as the
artifact, so a SHA-256 match proves the download was not corrupted. It does not prove
provenance: anyone who can publish a release satisfies it. cortex's own installer has
the same property.
`

// knownFlags is what Suggest matches a typo against, and what the short error lists.
// Kept beside the parser so a new flag added below without a line here shows up as a
// flag the error message does not know about.
var knownFlags = []string{"--target", "--check", "--ref", "--restart", "--force",
	"--min-age", "--keep-backup", "--yes", "--version", "--help",
	"--self-update", "--prune-old"}

type opts struct {
	target     string
	ref        string
	check      bool
	restart    bool
	force      bool
	yes        bool
	keepBackup bool
	selfUpdate bool
	pruneOld   bool
	minAge     time.Duration
}

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	// A bare `version`, as well as --version. Both binaries in a release must answer
	// the same spelling: release.Executable verifies a download by running
	// `<binary> version`, and an updater that only knew --version failed that check and
	// reported itself unrunnable -- which blocked --self-update entirely.
	if len(args) == 1 && args[0] == "version" {
		fmt.Printf("cortex-portable-updater %s\n", selfVersion)
		return 0
	}
	o := opts{minAge: minAgeDefault}
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func(name string) (string, bool) {
			if v, ok := strings.CutPrefix(a, name+"="); ok {
				return v, true
			}
			if i+1 < len(args) {
				i++
				return args[i], true
			}
			fmt.Fprintf(os.Stderr, "cortex-portable-updater: %s needs a value\n", name)
			return "", false
		}
		switch {
		case a == "--target" || strings.HasPrefix(a, "--target="):
			v, ok := next("--target")
			if !ok {
				return 2
			}
			o.target = v
		case a == "--ref" || strings.HasPrefix(a, "--ref="):
			v, ok := next("--ref")
			if !ok {
				return 2
			}
			o.ref = v
		case a == "--min-age" || strings.HasPrefix(a, "--min-age="):
			v, ok := next("--min-age")
			if !ok {
				return 2
			}
			d, err := parseAge(v)
			if err != nil {
				fmt.Fprintf(os.Stderr, "cortex-portable-updater: --min-age %s: %v\n", v, err)
				return 2
			}
			o.minAge = d
		case a == "--check":
			o.check = true
		case a == "--restart":
			o.restart = true
		case a == "--force":
			o.force = true
		case a == "--yes" || a == "-y":
			o.yes = true
		case a == "--keep-backup":
			o.keepBackup = true
		case a == "--self-update":
			o.selfUpdate = true
		case a == "--prune-old":
			o.pruneOld = true
		case a == "--version":
			fmt.Printf("cortex-portable-updater %s\n", selfVersion)
			return 0
		case a == "-h" || a == "--help":
			fmt.Print(usage)
			return 0
		default:
			// The suggestion, and NOT the whole usage block: a mistyped flag used to
			// print one useful line followed by twenty-five of help, which scrolled the
			// useful one off the top and made a typo look like the flag failing.
			fmt.Fprintf(os.Stderr, "cortex-portable-updater: %s\n\n  flags: %s\n"+
				"  `cortex-portable-updater --help` for what each one does.\n",
				cliflags.Suggest(a, knownFlags), cliflags.Known(knownFlags))
			return 2
		}
	}
	switch {
	case o.pruneOld:
		removed, err := updater.PruneOld()
		if err != nil {
			return fail(err)
		}
		if len(removed) == 0 {
			fmt.Println("no kept copies of this updater to remove")
			return 0
		}
		for _, r := range removed {
			fmt.Println("removed", r)
		}
		return 0
	case o.selfUpdate:
		return selfUpdate(o)
	}
	return update(o)
}

func parseAge(v string) (time.Duration, error) {
	if v == "0" {
		return 0, nil
	}
	if d, err := strconv.Atoi(strings.TrimSuffix(v, "d")); err == nil && strings.HasSuffix(v, "d") {
		return time.Duration(d) * 24 * time.Hour, nil
	}
	return time.ParseDuration(v)
}

// selfUpdate replaces the running updater.
//
// Separate from update() and mutually exclusive with it, because after ReplaceSelf the
// code still executing is the OLD code: going on to update cortex-portable too would do
// that with the binary just replaced, and report success for a version never run.
func selfUpdate(o opts) int {
	self, err := updater.SelfPath()
	if err != nil {
		return fail(err)
	}
	var rel *release.Release
	if o.ref != "" {
		rel, err = release.Pinned(o.ref)
	} else {
		rel, err = release.Latest()
	}
	if err != nil {
		return fail(err)
	}
	fmt.Printf("this updater  %s\n", selfVersion)
	fmt.Printf("available     %s   (tag %s)\n", rel.Version, rel.Tag)
	fmt.Printf("path          %s\n", self)

	cmp, ok := version.Compare(selfVersion, rel.Version)
	switch {
	case o.ref != "":
	case !ok:
		fmt.Printf("\n%s cannot be ordered against %s, so this will not decide for you:\n\n"+
			"    %s --self-update --ref %s --yes\n", orDash(selfVersion), rel.Version,
			selfPath(), rel.Version)
		return 1
	case cmp >= 0:
		fmt.Println("\nthis updater is already current.")
		return 0
	}

	fmt.Printf("\nThis will:\n  download   %s\n  verify     against %s\n"+
		"  replace    %s\n  keep       %s-old-%s\n\nNothing else is written.\n",
		rel.AssetURL, rel.ChecksumsURL, self, self, orDash(selfVersion))
	if !o.yes && !ask() {
		fmt.Println("not approved; nothing was changed")
		return 0
	}

	stage, beside, err := release.StageDir(self)
	if err != nil {
		return fail(err)
	}
	defer os.RemoveAll(stage)
	if !beside {
		fmt.Printf("note: staging in %s rather than beside the binary\n", stage)
	}
	fmt.Println("downloading...")
	staged, err := rel.Download(stage, release.BinaryUpdater)
	if err != nil {
		return fail(err)
	}
	fmt.Println("verified.")
	if err := release.Executable(staged); err != nil {
		return fail(err)
	}
	if _, err := updater.ReplaceSelf(staged, selfVersion, os.Stdout); err != nil {
		return fail(err)
	}
	fmt.Printf("\nnow at %s. Re-run it for anything else: this process is still the old "+
		"binary.\n", rel.Version)
	return 0
}

// ask puts the one question these commands ask.
func ask() bool {
	fmt.Print("\nProceed? [y/N] ")
	var answer string
	_, _ = fmt.Scanln(&answer)
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return true
	}
	return false
}

func update(o opts) int {
	cwd, err := os.Getwd()
	if err != nil {
		return fail(err)
	}
	home, _ := os.UserHomeDir()

	t, err := updater.FindTarget(o.target, cwd, home)
	if err != nil {
		return fail(err)
	}
	installed, verr := updater.InstalledVersion(t.Path)
	if verr != nil {
		// Not fatal: a binary that cannot report its version can still be replaced, and
		// refusing would leave somebody stuck with exactly the broken build they are
		// trying to fix.
		fmt.Fprintf(os.Stderr, "note: %s does not report a version (%v); comparing nothing\n", t.Path, verr)
		installed = ""
	}

	var rel *release.Release
	if o.ref != "" {
		rel, err = release.Pinned(o.ref)
	} else {
		rel, err = release.Latest()
	}
	if err != nil {
		return fail(err)
	}

	fmt.Printf("target     %s\n", t.Path)
	fmt.Printf("installed  %s\n", orDash(installed))
	fmt.Printf("available  %s   (tag %s)\n", rel.Version, rel.Tag)
	if t.PID != 0 {
		fmt.Printf("running    pid %d in %s\n", t.PID, t.Dir)
	}

	// Ordering is the version package's, not a semver library's: a -portable.N suffix
	// sorts ABOVE the plain version here, and a stock semver compare gets that backwards.
	cmp, ok := version.Compare(installed, rel.Version)
	switch {
	case o.ref != "":
		// An explicit --ref is the one way to move backwards, so no comparison gates it.
	case !ok:
		// Name the release. The first version of this message said only "pass --ref to
		// install a specific release" -- and it already KNEW which one, so the reader had
		// to go and look up something this program had just printed two lines above. A
		// refusal that withholds the answer it is holding is a worse refusal.
		fmt.Printf("\n%s cannot be ordered against %s: a dev or main build has no position in the\n"+
			"version sequence, and guessing one is how an updater downgrades somebody's working\n"+
			"tree. So this will not decide for you -- name the release and it will:\n\n"+
			"    %s --ref %s --yes\n\n"+
			"(--ref is the deliberate choice, so it skips both this check and the age wait.)\n",
			orDash(installed), rel.Version, selfPath(), rel.Version)
		if o.check {
			return 0
		}
		return 1
	case cmp >= 0:
		fmt.Println("\nalready up to date.")
		reportSelf(rel)
		return 0
	}
	if o.check {
		fmt.Printf("\nan update is available: %s -> %s\n", orDash(installed), rel.Version)
		reportSelf(rel)
		return exitUpdateAvailable
	}

	// The age rule, and only for an unattended resolution: --ref is a deliberate choice
	// and skips it.
	if o.ref == "" && o.minAge > 0 {
		switch {
		case rel.PublishedAt.IsZero():
			// Unknown is not "old enough": that reading would turn a missing header into
			// an instant install of a release minutes old.
			fmt.Printf("\nrefusing: %s does not say when it was published, so the %s wait cannot be "+
				"applied. Pass --min-age 0 to install anyway, or --ref %s\n",
				rel.Tag, o.minAge, rel.Version)
			return 1
		case time.Since(rel.PublishedAt) < o.minAge:
			fmt.Printf("\n%s was published %s ago, and this waits %s before installing a release "+
				"nobody has had time to withdraw.\n\n  Pass --min-age 0 to install it now, or "+
				"--ref %s.\n", rel.Version, time.Since(rel.PublishedAt).Round(time.Minute), o.minAge, rel.Version)
			return 1
		}
	}

	fmt.Printf("\nThis will:\n")
	fmt.Printf("  download   %s\n", rel.AssetURL)
	fmt.Printf("  verify     against %s\n", rel.ChecksumsURL)
	fmt.Printf("  replace    %s   (the old one is kept as %s.old until the new one works)\n",
		t.Path, filepath.Base(t.Path))
	if o.restart && t.PID != 0 {
		fmt.Printf("  stop       pid %d with SIGINT, then start the new binary in %s\n",
			t.PID, filepath.Dir(t.Dir))
		if len(t.LaunchArgs) > 0 {
			fmt.Printf("  with flags %s\n", strings.Join(t.LaunchArgs, " "))
		} else {
			fmt.Printf("  with flags (none recorded -- see the note after the restart)\n")
		}
	}
	fmt.Println("\nNothing outside those two paths is written.")
	if !o.yes && !ask() {
		fmt.Println("not approved; nothing was changed")
		return 0
	}

	stage, beside, err := release.StageDir(t.Path)
	if err != nil {
		return fail(err)
	}
	defer os.RemoveAll(stage)
	if !beside {
		fmt.Printf("note: staging in %s rather than beside the binary; if the install fails with "+
			"\"invalid cross-device link\", that is why\n", stage)
	}

	fmt.Println("downloading...")
	staged, err := rel.Download(stage, release.BinaryPortable)
	if err != nil {
		return fail(err)
	}
	fmt.Println("verified.")
	if err := release.Executable(staged); err != nil {
		return fail(err)
	}

	if o.restart && t.PID != 0 {
		if err := updater.Stop(t, o.force, 10*time.Second, os.Stdout); err != nil &&
			!errors.Is(err, updater.ErrNotRunning) {
			return fail(err)
		}
	}

	backup, err := updater.Replace(t, staged)
	if err != nil {
		return fail(err)
	}
	fmt.Printf("installed %s\n", t.Path)

	if o.restart && t.Dir != "" {
		if len(t.LaunchArgs) == 0 {
			fmt.Println("note: the descriptor recorded no launch flags (it was written by an older " +
				"binary), so this restarts with none. If the instance used --bridge-port or " +
				"--upstream-ca, stop it and start it yourself.")
		}
		if err := updater.Start(t, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "cortex-portable-updater: %v\n", err)
			if rerr := updater.Rollback(t, backup); rerr != nil {
				fmt.Fprintf(os.Stderr, "  and the rollback failed too: %v\n", rerr)
				return 1
			}
			fmt.Fprintf(os.Stderr, "  rolled back to the previous binary. It is not running; start "+
				"it yourself with: %s run\n", t.Path)
			return 1
		}
	}

	if backup != "" && !o.keepBackup {
		_ = os.Remove(backup)
	} else if backup != "" {
		fmt.Printf("kept %s\n", backup)
	}
	fmt.Printf("\nnow at %s\n", rel.Version)
	return 0
}

// reportSelf says whether the updater itself is current.
//
// On --check, because somebody asking "is anything out of date" means both binaries, and
// having to know to ask a second time is the kind of gap that leaves a stale updater in
// place for months -- which is exactly what happened with the one that shipped in
// v0.10.4-portable.1 and could not download anything.
func reportSelf(rel *release.Release) {
	cmp, ok := version.Compare(selfVersion, rel.Version)
	switch {
	case !ok:
		fmt.Printf("\nthis updater is %s, which has no place in the version sequence. To put it on "+
			"a release:\n    %s --self-update --ref %s --yes\n", orDash(selfVersion), selfPath(), rel.Version)
	case cmp < 0:
		fmt.Printf("\nthis updater is also out of date (%s -> %s):\n    %s --self-update\n",
			selfVersion, rel.Version, selfPath())
	default:
		fmt.Printf("\nthis updater is current (%s).\n", selfVersion)
	}
}

// selfPath is how to spell this binary in a command the reader can paste. argv[0] as
// typed, because they are standing in the shell they typed it in.
func selfPath() string {
	if len(os.Args) > 0 && os.Args[0] != "" {
		return os.Args[0]
	}
	return "cortex-portable-updater"
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func fail(err error) int {
	fmt.Fprintf(os.Stderr, "cortex-portable-updater: %v\n", err)
	return 1
}
