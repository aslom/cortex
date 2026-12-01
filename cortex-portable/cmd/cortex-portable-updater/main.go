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
  --latest          install the newest release whatever is installed now. For a dev or
                    main build, which has no position in the version sequence: use this
                    rather than looking up a version to pass to --ref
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
  --version         print this updater's version. Also -V, -v, or the bare word version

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
var knownFlags = []string{"--target", "--check", "--ref", "--latest", "--restart", "--force",
	"--min-age", "--keep-backup", "--yes", "--version", "-V", "--help",
	"--self-update", "--prune-old"}

type opts struct {
	target string
	ref    string
	// latest means "the newest release, whatever is installed now".
	//
	// It exists because the unorderable case had no answer that did not send the reader
	// looking something up. A dev or main build cannot be compared against a release, so
	// the updater refuses and names --ref <version> -- and the version it names is one it
	// has just printed, so the user is copying a string back to a program that already
	// knows it. "Give me the newest" needs no value at all.
	//
	// It is NOT a synonym for --ref with the newest version filled in. --ref is a
	// deliberate choice of a SPECIFIC release and skips the age wait with it; --latest
	// chooses no particular release, so the wait still applies and still protects against
	// taking something nobody has had time to withdraw.
	latest     bool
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
	// Both binaries in a release answer every spelling of this question, and they must
	// agree: release.Executable verifies a download by running `<binary> version`, and an
	// updater that knew only --version failed that check, reported itself unrunnable, and
	// blocked --self-update entirely. See the note in cmd/cortex-portable for why -V is
	// the conventional short form and why -v is accepted alongside it.
	if len(args) == 1 && (args[0] == "version" || args[0] == "-V" || args[0] == "-v") {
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
		case a == "--latest":
			o.latest = true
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
	// --latest and --ref state two different intentions -- "whatever is newest" and
	// "this exact release" -- so a command carrying both has not said which. Refusing is
	// better than picking one, since silently preferring --ref would make --latest look
	// like it had been honoured.
	if o.latest && o.ref != "" {
		fmt.Fprintf(os.Stderr, "cortex-portable-updater: --latest and --ref %s contradict each other. "+
			"--latest takes\n  the newest release; --ref takes the one you name. Pass one.\n", o.ref)
		return 2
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
	case !ok && o.latest:
		// Unorderable, and the user said "newest" rather than naming one. That is the
		// whole point of --latest, and it is the case a dev build is always in.
		fmt.Printf("\n%s has no position in the version sequence, and --latest says to take the "+
			"newest anyway.\n", orDash(selfVersion))
	case !ok:
		fmt.Printf("\n%s cannot be ordered against %s: a dev or main build has no position in the\n"+
			"version sequence, so this will not decide for you. To take the newest release:\n\n"+
			"    %s --self-update --latest --yes\n", orDash(selfVersion), rel.Version, selfPath())
		return 1
	case cmp >= 0:
		fmt.Println("\nthis updater is already current.")
		return 0
	}

	fmt.Printf("\nThis will:\n  download   %s\n  verify     against %s\n"+
		"  replace    %s\n  keep       %s-old-%s\n\nNothing else is written.\n",
		rel.AssetURL, rel.ChecksumsURL, self, self, orDash(selfVersion))
	if !o.yes {
		approved, answered := ask()
		if !answered {
			fmt.Printf("nobody answered, so nothing was changed.\n\n      %s --self-update --latest --yes\n",
				selfPath())
			return 1
		}
		if !approved {
			fmt.Println("not approved; nothing was changed")
			return 0
		}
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

// ask puts the one question these commands ask, and reports whether an answer ARRIVED
// as well as what it was.
//
// The two are different, and conflating them produced a real bug. A run with no human
// on the other end -- CI, a cron job, `< /dev/null` -- reads EOF, which the old
// single-bool version returned as "no". That is safe but it is not true, and it printed
// "not approved; nothing was changed" with exit 0, as though somebody had considered the
// plan and declined it.
//
// Reporting "nobody answered" lets the caller say so and name the unattended command,
// which is the one thing that case actually needs.
//
// This replaced an os.Stdin.Stat()/ModeCharDevice check, which cannot work: /dev/null is
// a character device too, so Stat cannot tell a terminal from it. Only an ioctl can, and
// that is a dependency this module does not have (`go mod tidy -diff` is a CI gate).
// Observing whether an answer arrives needs no detection at all, and is right for pipes,
// closed stdin and /dev/null alike.
func ask() (approved, answered bool) {
	fmt.Print("\nProceed? [y/N] ")
	var answer string
	if _, err := fmt.Scanln(&answer); err != nil && strings.TrimSpace(answer) == "" {
		fmt.Println()
		return false, false
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return true, true
	}
	return false, true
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
	// unorderable: the installed version has no position in the version sequence, so the
	// comparison cannot decide and the human is asked instead. See the case below.
	unorderable := false
	cmp, ok := version.Compare(installed, rel.Version)
	switch {
	case o.ref != "":
		// An explicit --ref is the one way to move backwards, so no comparison gates it.
	case !ok && o.latest:
		// Unorderable, and --latest is the user saying "newest, whatever I have now".
		fmt.Printf("\n%s has no position in the version sequence, and --latest says to take the "+
			"newest anyway.\n", orDash(installed))
	case !ok:
		// A dev or main build. Three versions of this were worse, each in the same way.
		//
		// The first said only "pass --ref to install a specific release" -- while already
		// KNOWING which one, printed two lines above. The second named the version, which
		// fixed the lookup but left the reader copying a string back to the program that
		// had just printed it. The third offered --latest, which is the right flag and
		// still the wrong default: the bare command, which is what people run, refused.
		//
		// What all three got wrong is that a dev build is the case where somebody MOST
		// wants to land on a release, and refusing is the least useful response to it.
		// So: an update is available, the one thing this cannot prove is that it is
		// newer, and that is a question for the human rather than grounds to stop.
		//
		// Not silently, though. The original caution was sound -- a build from main can
		// be newer than the newest release, and installing would be a downgrade -- so it
		// becomes a disclosure in the plan and a question, not a refusal.
		unorderable = true
	case cmp >= 0:
		fmt.Println("\nalready up to date.")
		reportSelf(rel)
		return 0
	}
	if o.check {
		fmt.Printf("\nan update is available: %s -> %s\n", orDash(installed), rel.Version)
		if unorderable {
			// Exit 10, not 0. A script asking "is there an update?" is better served by
			// yes-with-a-caveat than by the 0 this used to return, which means "current"
			// and was simply wrong for a dev build.
			fmt.Printf("  %s has no position in the version sequence, so this cannot prove the\n"+
				"  release is newer. Running without --check will ask before it installs.\n",
				orDash(installed))
		}
		reportSelf(rel)
		return exitUpdateAvailable
	}

	// The age rule, and only for an UNATTENDED resolution: --ref is a deliberate choice
	// and skips it, and so does a run that is about to ask a human.
	//
	// The wait exists so that no unattended machine takes a release nobody has had time
	// to withdraw. A person reading the plan, which now prints the release's age, is not
	// an unattended machine -- and refusing them with "pass --min-age 0" would be one
	// more flag to look up in the case that is already the most awkward one.
	if o.ref == "" && o.minAge > 0 && !(unorderable && !o.yes) {
		switch {
		case rel.PublishedAt.IsZero():
			// Unknown is not "old enough": that reading would turn a missing header into
			// an instant install of a release minutes old.
			fmt.Printf("\nrefusing: %s does not say when it was published, so the %s wait cannot be\n"+
				"applied. To install it anyway:\n\n    %s%s --min-age 0 --yes\n",
				rel.Tag, o.minAge, selfPath(), latestArg(o))
			return 1
		case time.Since(rel.PublishedAt) < o.minAge:
			fmt.Printf("\n%s was published %s ago, and this waits %s before installing a release\n"+
				"nobody has had time to withdraw. To install it now:\n\n    %s%s --min-age 0 --yes\n",
				rel.Version, time.Since(rel.PublishedAt).Round(time.Minute), o.minAge,
				selfPath(), latestArg(o))
			return 1
		}
	}

	if unorderable {
		fmt.Printf("\n%s has no position in the version sequence, so this cannot tell whether\n"+
			"%s is newer or older than what you have. If yours is a build from main, this\n"+
			"is a DOWNGRADE to the newest official release.\n", orDash(installed), rel.Version)
	}
	fmt.Printf("\nThis will:\n")
	fmt.Printf("  release    %s   (the newest official release)\n", rel.Tag)
	if !rel.PublishedAt.IsZero() {
		fmt.Printf("  published  %s ago\n", time.Since(rel.PublishedAt).Round(time.Minute))
	}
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
	if !o.yes {
		approved, answered := ask()
		switch {
		case !answered:
			// Exit 1, not 0: nothing happened and nobody chose that, so a script must be
			// able to tell this from a successful no-op.
			fmt.Printf("nobody answered, so nothing was changed -- stdin reached end of input.\n\n"+
				"  To install the newest official release unattended:\n\n      %s --latest --yes\n",
				selfPath())
			return 1
		case !approved:
			fmt.Println("not approved; nothing was changed")
			return 0
		}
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
		// --latest, not --ref: this is the dev-build case, which is exactly the one
		// --latest exists for, and a suggestion that makes the reader copy a version
		// string back to the program that printed it is the thing being fixed.
		fmt.Printf("\nthis updater is %s, which has no place in the version sequence. To put it on "+
			"the newest release:\n    %s --self-update --latest --yes\n", orDash(selfVersion), selfPath())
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

// latestArg echoes --latest back into a suggested command when it was given.
//
// Without it, a message printed during a --latest run would suggest a command that omits
// it -- and for the unorderable case that command would stop at the ordering gate, which
// is the gate --latest was passed to get through. A suggested command that does not work
// is worse than no suggestion.
func latestArg(o opts) string {
	if o.latest {
		return " --latest"
	}
	return ""
}
