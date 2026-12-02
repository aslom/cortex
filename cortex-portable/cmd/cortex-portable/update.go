package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aslom/cortex-portable/internal/live"
	"github.com/aslom/cortex-portable/internal/livenames"
	"github.com/aslom/cortex-portable/internal/release"
	"github.com/aslom/cortex-portable/internal/updater"
	pversion "github.com/aslom/cortex-portable/internal/version"
)

// # Updating is a subcommand, not a second binary
//
// This was `cortex-portable-updater`, a separate executable shipped in the same tarball.
// The split had one real argument behind it and several that did not survive contact
// with the thing being built.
//
// The argument that was real: a SERVING instance holds five pinned ports, so it must
// stop listening before a replacement can bind, and a process that has exited cannot
// report that the restart failed. Something outside has to hold that sequence.
//
// What was wrong with concluding "therefore a separate binary" is that the outside
// process does not have to be a different PROGRAM. `cortex-portable update --restart`
// runs in its own process, from its own shell, exactly as the updater did; that it was
// built from the same source changes nothing about who holds the sequence. Replacing a
// running binary's file is fine on Unix either way — rename(2) leaves the running
// process on its open inode — which the old updater's own comments documented.
//
// What the split cost, measured rather than guessed:
//
//   - A second version to keep current, which is a second thing that can be stale. It
//     was: the updater shipped in v0.10.4-portable.1 could not download anything, and
//     fixing it needed the broken binary to update itself.
//   - --self-update and --prune-old, two flags and about eighty lines, existed ONLY
//     because there were two binaries. Merged, updating cortex-portable IS updating the
//     updater, and both flags are gone (--prune-old survives as a cleanup for the kept
//     copies, which is a different job that happens to share the name).
//   - --check had to report on both binaries, so a user asking "is anything out of
//     date" got two answers. One binary, one answer.
//   - Discovery. `cortex-portable update` is the command somebody guesses. A second
//     executable name is something they have to be told, and the tarball held it
//     whether or not they ever looked.
//
// # What it writes, which is NOT what the rest of this binary promises
//
// `run` writes one directory you approved. This writes the binary it was pointed at,
// outside that directory, and a staging directory it deletes. That is a real difference
// in contract and it is handled the way the directory is: nothing happens without a
// printed plan and an explicit yes. `run`'s own daily check already crossed this line —
// see internal/live/selfupdate.go — so the merge adds no boundary that was not already
// there; it puts the whole of it in one place where a reader can see it.

// exitUpdateAvailable is --check's "yes" answer.
//
// A distinct code rather than text, so a script branches on it without parsing English:
// 0 current, 10 an update is available, anything else a failure.
const exitUpdateAvailable = 10

// minAgeDefault is the wait before an unattended install takes a release.
//
// Six hours, matching cortex's own `update.wait` and the daily check in `run`, for the
// reason that documents: a release that turns out to be broken gets a window in which no
// unattended machine has taken it. Measured from the upload time of the release's
// checksums.txt, which is when the release became complete rather than when its tag was
// created.
const minAgeDefault = 6 * time.Hour

type updateOpts struct {
	target string
	// ref is --to (or --ref, its older spelling): a SPECIFIC release, including an
	// older one. It skips the age wait, because naming a release is a deliberate act
	// and the wait exists to protect the undeliberate case.
	ref string
	// latest means "the newest release, whatever is installed now".
	//
	// Not a synonym for --to with the newest version filled in. --to chooses a
	// particular release; --latest chooses none, so the age wait still applies. It
	// exists for the unorderable case: a dev or main build cannot be compared against a
	// release, and without this the only way through was to copy a version string back
	// to the program that had just printed it.
	latest     bool
	check      bool
	list       bool
	restart    bool
	force      bool
	yes        bool
	keepBackup bool
	pruneOld   bool
	minAge     time.Duration
}

func cmdUpdate(args []string) int {
	o, code := parseUpdateFlags(args)
	if code >= 0 {
		return code
	}
	switch {
	case o.list:
		return updateList()
	case o.pruneOld:
		return updatePrune(o)
	}
	return updateRun(o)
}

// parseUpdateFlags reads the flag set and refuses the combinations that contradict each
// other. code is -1 when parsing succeeded and the caller should act.
//
// Split from cmdUpdate so that a test can assert the parser accepts every flag the help
// advertises WITHOUT reaching the network. That property is not hypothetical: `rm --help`
// once answered "unknown flag --help -- did you mean --help?" because a flag sat in the
// advertised list with no case in the parser, and this command has thirteen of them.
func parseUpdateFlags(args []string) (updateOpts, int) {
	o := updateOpts{minAge: minAgeDefault}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--target" || strings.HasPrefix(a, "--target="):
			v, ok := valueFor(args, &i, "--target")
			if !ok {
				return o, usageErr("--target needs a path to a cortex-portable binary")
			}
			o.target = v
		case a == "--to" || strings.HasPrefix(a, "--to="):
			v, ok := valueFor(args, &i, "--to")
			if !ok {
				return o, usageErr("--to needs a version, as vX.Y.Z-portable.N")
			}
			o.ref = v
		case a == "--ref" || strings.HasPrefix(a, "--ref="):
			v, ok := valueFor(args, &i, "--ref")
			if !ok {
				return o, usageErr("--ref needs a version, as vX.Y.Z-portable.N")
			}
			o.ref = v
		case a == "--min-age" || strings.HasPrefix(a, "--min-age="):
			v, ok := valueFor(args, &i, "--min-age")
			if !ok {
				return o, usageErr("--min-age needs a duration such as 6h, a day count such as 2d, or 0")
			}
			d, err := parseAge(v)
			if err != nil {
				return o, usageErr("--min-age " + v + ": " + err.Error())
			}
			o.minAge = d
		case a == "--check":
			o.check = true
		case a == "--list":
			o.list = true
		case a == "--latest":
			o.latest = true
		case a == "--restart":
			o.restart = true
		case a == "--force":
			o.force = true
		case a == "--yes" || a == "-y":
			o.yes = true
		case a == "--keep-backup":
			o.keepBackup = true
		case a == "--prune-old":
			o.pruneOld = true
		case a == "--self-update":
			// Answered rather than left as "unknown flag", because the people most
			// likely to type it are the ones who used the separate updater, and the
			// honest answer is that their question no longer has a subject.
			fmt.Fprintf(os.Stderr, "cortex-portable: there is no --self-update any more, and "+
				"nothing is missing.\n\n"+
				"  Updating used to be a second binary, cortex-portable-updater, which could update\n"+
				"  cortex-portable or itself. It is one binary now, so updating it IS updating the\n"+
				"  updater:\n\n"+
				"      %s update\n\n"+
				"  If you still have a cortex-portable-updater beside this binary, it is from an\n"+
				"  older release and does nothing this cannot. Delete it.\n", livenames.SelfShort())
			return o, 2
		case a == "-h" || a == "--help":
			printSubHelp(os.Stdout, "update")
			return o, 0
		default:
			return o, flagErr("update", a, cmdFlags["update"])
		}
	}

	// --latest and --to state two different intentions -- "whatever is newest" and
	// "this exact release" -- so a command carrying both has not said which. Refusing
	// beats picking one, because silently preferring --to would make --latest look as
	// though it had been honoured.
	if o.latest && o.ref != "" {
		return o, usageErr("--latest and --to " + o.ref + " contradict each other. --latest takes the " +
			"newest\n  release; --to takes the one you name. Pass one.")
	}
	// --check and --list both promise to change nothing, and --restart, --yes and
	// --keep-backup only describe a change. A command combining them has asked for two
	// different things, and the read-only promise is the one worth protecting.
	if ro := readOnlyFlag(o); ro != "" {
		if bad := changeFlag(o); bad != "" {
			return o, usageErr(ro + " changes nothing, so " + bad + " has nothing to act on. Drop one.")
		}
	}
	if o.check && o.list {
		return o, usageErr("--check compares one release against what you have; --list shows every " +
			"release.\n  Pass one.")
	}
	return o, -1
}

// readOnlyFlag and changeFlag name the flag a refusal should quote, so the message says
// which two flags disagreed rather than that something did.
func readOnlyFlag(o updateOpts) string {
	switch {
	case o.check:
		return "--check"
	case o.list:
		return "--list"
	}
	return ""
}

func changeFlag(o updateOpts) string {
	switch {
	case o.restart:
		return "--restart"
	case o.keepBackup:
		return "--keep-backup"
	case o.yes:
		return "--yes"
	}
	return ""
}

// parseAge accepts Go durations plus a bare day count, because "2d" is what people type
// for this and time.ParseDuration has no day unit.
func parseAge(v string) (time.Duration, error) {
	if v == "0" {
		return 0, nil
	}
	if days, ok := strings.CutSuffix(v, "d"); ok {
		n, err := strconv.Atoi(days)
		if err == nil {
			return time.Duration(n) * 24 * time.Hour, nil
		}
	}
	return time.ParseDuration(v)
}

// updateList prints the published releases. It changes nothing and needs no target: the
// question "what versions exist?" is worth answering on a machine with no binary to
// update yet.
func updateList() int {
	rels, err := release.List(0)
	if err != nil {
		return fail(err)
	}
	installed := pversion.Portable()
	fmt.Printf("releases of %s, newest first\n\n", release.Repo)
	for _, r := range rels {
		marks := []string{}
		if cmp, ok := pversion.Compare(installed, r.Version); ok && cmp == 0 {
			marks = append(marks, "installed")
		}
		if r.Prerelease {
			marks = append(marks, "prerelease")
		}
		if !r.HasAsset {
			// The one row that would otherwise fail confusingly: --to resolves, the
			// asset 404s, and it reads as a network problem.
			marks = append(marks, "no build for "+platform())
		}
		when := "   (no date)"
		if !r.PublishedAt.IsZero() {
			when = r.PublishedAt.Format("2006-01-02")
		}
		fmt.Printf("  %-26s %s", r.Version, when)
		if len(marks) > 0 {
			fmt.Printf("   %s", strings.Join(marks, ", "))
		}
		fmt.Println()
	}
	fmt.Printf("\nyou have %s\n", orDashUpd(installed))

	// Cross-check the list against what `update` would actually install, because the two
	// come from different GitHub endpoints and they DISAGREE for a while after a release.
	//
	// Measured, on a release published 70 minutes earlier: /releases/latest redirected to
	// it, the single-release API endpoint returned it with draft=false and all five
	// assets, and the releases LIST endpoint did not contain it at all -- with a
	// cache-buster and `Cache-Control: no-cache`, against a 60-second max-age. So the
	// list is eventually consistent and the redirect is not.
	//
	// Without this note the command is quietly wrong in the one situation where somebody
	// is most likely to run it: just after cutting a release, to check it is there. A
	// missing row reads as a broken release or a broken command, and it is neither.
	if latest, lerr := release.Latest(); lerr == nil {
		listed := false
		for _, r := range rels {
			if r.Version == latest.Version {
				listed = true
				break
			}
		}
		if !listed {
			fmt.Printf("\nnote: %s is the NEWEST release -- it is what a plain `update` would\n"+
				"      install -- and it is missing from the list above. That is GitHub's\n"+
				"      releases list lagging its own /releases/latest redirect, which happens\n"+
				"      for a while after publishing. The release is real; this list is stale.\n",
				latest.Version)
		}
	}

	fmt.Printf("\n  %s update --to VERSION     install one, including an older one\n", livenames.SelfShort())
	fmt.Printf("  %s update                  the newest, with a plan and a question\n", livenames.SelfShort())
	return 0
}

// updatePrune deletes the kept copies of previous binaries.
//
// Two names are kept by two different things, and both end up here: `<target>-old` from
// `run` replacing itself in place, and `<target>.old` from an update run with
// --keep-backup. The dotted one reads as debris and the plain one is meant to be seen
// and run -- see livenames.OldBinary -- which is why they differ and why one command
// removing both is the useful shape.
func updatePrune(o updateOpts) int {
	t, err := updater.FindTarget(o.target, mustCwd(), homeDir())
	if err != nil {
		return fail(err)
	}
	removed, err := updater.PruneKept(t.Path)
	if err != nil {
		return fail(err)
	}
	if len(removed) == 0 {
		fmt.Printf("no kept copies of a previous binary beside %s\n", t.Path)
		return 0
	}
	for _, r := range removed {
		fmt.Println("removed", r)
	}
	return 0
}

func updateRun(o updateOpts) int {
	cwd, home := mustCwd(), homeDir()
	t, err := updater.FindTarget(o.target, cwd, home)
	if err != nil {
		return fail(err)
	}
	installed, verr := updater.InstalledVersion(t.Path)
	if verr != nil {
		// Not fatal: a binary that cannot report its version can still be replaced, and
		// refusing would leave somebody stuck with exactly the broken build they are
		// trying to fix.
		fmt.Fprintf(os.Stderr, "note: %s does not report a version (%v); comparing nothing\n",
			t.Path, verr)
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

	self := selfBinary()
	fmt.Printf("target     %s%s\n", t.Path, sameAs(t.Path, self))
	fmt.Printf("installed  %s\n", orDashUpd(installed))
	fmt.Printf("available  %s   (tag %s)\n", rel.Version, rel.Tag)
	if t.PID != 0 {
		fmt.Printf("running    pid %d in %s\n", t.PID, t.Dir)
	}

	// Ordering is internal/version's, not a semver library's: a -portable.N suffix sorts
	// ABOVE the plain version here, and a stock semver compare gets that backwards.
	//
	// unorderable: the installed version has no position in the version sequence, so the
	// comparison cannot decide and the human is asked instead.
	unorderable := false
	cmp, ok := pversion.Compare(installed, rel.Version)
	switch {
	case o.ref != "":
		// An explicit --to is the one way to move backwards, so no comparison gates it.
	case !ok && o.latest:
		fmt.Printf("\n%s has no position in the version sequence, and --latest says to take the "+
			"newest anyway.\n", orDashUpd(installed))
	case !ok:
		// A dev or main build. This is the case where somebody MOST wants to land on a
		// release, so it is a question rather than a refusal -- but not a silent one: a
		// build from main can be newer than the newest release, and installing would be
		// a downgrade. That becomes a disclosure in the plan, below.
		unorderable = true
	case cmp >= 0:
		fmt.Println("\nalready up to date.")
		return 0
	}

	if o.check {
		fmt.Printf("\nan update is available: %s -> %s\n", orDashUpd(installed), rel.Version)
		if !rel.PublishedAt.IsZero() {
			fmt.Printf("  published %s ago\n", age(rel.PublishedAt))
		}
		if unorderable {
			// Exit 10, not 0. A script asking "is there an update?" is better served by
			// yes-with-a-caveat than by a 0 that means "current" and is simply wrong for
			// a dev build.
			fmt.Printf("  %s has no position in the version sequence, so this cannot prove the\n"+
				"  release is newer. Running without --check will ask before it installs.\n",
				orDashUpd(installed))
		}
		return exitUpdateAvailable
	}

	// The age rule, and only for an UNATTENDED resolution: --to is a deliberate choice
	// and skips it, and so does a run that is about to ask a human.
	//
	// The wait exists so that no unattended machine takes a release nobody has had time
	// to withdraw. A person reading a plan that prints the release's age is not an
	// unattended machine, and refusing them with "pass --min-age 0" would be one more
	// flag to look up in the case that is already the most awkward.
	if o.ref == "" && o.minAge > 0 && o.yes {
		switch {
		case rel.PublishedAt.IsZero():
			// Unknown is not "old enough": that reading would turn a missing header into
			// an instant install of a release minutes old.
			fmt.Printf("\nrefusing: %s does not say when it was published, so the %s wait cannot be\n"+
				"applied. To install it anyway:\n\n    %s update%s --min-age 0 --yes\n",
				rel.Tag, o.minAge, livenames.SelfShort(), latestArg(o))
			return 1
		case time.Since(rel.PublishedAt) < o.minAge:
			fmt.Printf("\n%s was published %s ago, and this waits %s before an unattended install\n"+
				"takes a release nobody has had time to withdraw. To install it now:\n\n"+
				"    %s update%s --min-age 0 --yes\n",
				rel.Version, age(rel.PublishedAt), o.minAge, livenames.SelfShort(), latestArg(o))
			return 1
		}
	}

	if unorderable {
		fmt.Printf("\n%s has no position in the version sequence, so this cannot tell whether\n"+
			"%s is newer or older than what you have. If yours is a build from main, this\n"+
			"is a DOWNGRADE to the newest official release.\n", orDashUpd(installed), rel.Version)
	}
	fmt.Printf("\nThis will:\n")
	if o.ref != "" {
		fmt.Printf("  release    %s   (the one you named)\n", rel.Tag)
	} else {
		fmt.Printf("  release    %s   (the newest official release)\n", rel.Tag)
	}
	if !rel.PublishedAt.IsZero() {
		fmt.Printf("  published  %s ago\n", age(rel.PublishedAt))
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
	fmt.Println("\nNothing outside those two paths is written: not your home directory, not the")
	fmt.Printf("%s directory, not any agent's settings.\n", livenames.DirName)

	if !o.yes {
		approved, answered := live.AskYesNo(os.Stdout, os.Stdin, "Proceed? [y/N] ")
		switch {
		case !answered:
			// Exit 1, not 0: nothing happened and nobody chose that, so a script must be
			// able to tell this from a successful no-op.
			fmt.Printf("nobody answered, so nothing was changed -- stdin reached end of input.\n\n"+
				"  To install the newest official release unattended:\n\n      %s update --latest --yes\n",
				livenames.SelfShort())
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
	// Runnable before it is installed. The updater learned this the hard way: a staged
	// binary that could not execute was once reported as a successful install.
	if xerr := release.Executable(staged); xerr != nil {
		return fail(xerr)
	}

	if o.restart && t.PID != 0 {
		if serr := updater.Stop(t, o.force, 10*time.Second, os.Stdout); serr != nil &&
			!errors.Is(serr, updater.ErrNotRunning) {
			return fail(serr)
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
		if serr := updater.Start(t, os.Stdout); serr != nil {
			fmt.Fprintf(os.Stderr, "cortex-portable: %v\n", serr)
			if rerr := updater.Rollback(t, backup); rerr != nil {
				fmt.Fprintf(os.Stderr, "  and the rollback failed too: %v\n", rerr)
				return 1
			}
			fmt.Fprintf(os.Stderr, "  rolled back to the previous binary. It is not running; start "+
				"it yourself with: %s run\n", t.Path)
			return 1
		}
	} else if t.PID != 0 {
		// The file is new and the process is not. Said out loud because the whole point
		// of a version number is that it tells you what is running, and here it would
		// not: `version` reports the new one while the server on the ports is still the
		// old code.
		fmt.Printf("\nnote: pid %d is still serving the PREVIOUS version -- a running process keeps\n"+
			"      its own copy of the binary. Restart it to pick this up, either by hand or\n"+
			"      with `%s update --restart`.\n", t.PID, livenames.SelfShort())
	}

	if backup != "" && !o.keepBackup {
		_ = os.Remove(backup)
	} else if backup != "" {
		fmt.Printf("kept %s\n", backup)
	}
	fmt.Printf("\nnow at %s\n", rel.Version)
	if sameFile(t.Path, selfBinary()) {
		// This process is still the old code: rename(2) left it on its open inode. It
		// is about to exit, so nothing is wrong -- but a reader who then wonders why
		// `--version` in THIS shell still said the old number deserves the reason.
		fmt.Printf("  this process is still running the old code (it holds the replaced file open),\n" +
			"  which is harmless because it is about to exit.\n")
	}
	return 0
}

// selfBinary is this binary's own file, resolved through symlinks, or "" if it cannot be
// determined. Never an error: it is used only to add a note, and a missing note is
// better than a failed update.
func selfBinary() string {
	p, err := updater.SelfPath()
	if err != nil {
		return ""
	}
	return p
}

// sameAs annotates the target line when the target is this very binary, which is the
// common case and worth saying: "replace /path/to/cortex-portable" reads differently
// once you know it is the file you just invoked.
func sameAs(target, self string) string {
	if sameFile(target, self) {
		return "   (this binary)"
	}
	return ""
}

// sameFile compares by inode where it can and by path otherwise, because two spellings
// of one file are the case this is for.
func sameFile(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	fa, erra := os.Stat(a)
	fb, errb := os.Stat(b)
	return erra == nil && errb == nil && os.SameFile(fa, fb)
}

// age is how long ago t was, rounded to something a person reads rather than to the
// nanosecond. Minutes for anything under a day, because the age rule is in hours.
func age(t time.Time) string {
	d := time.Since(t)
	if d < 24*time.Hour {
		return d.Round(time.Minute).String()
	}
	return fmt.Sprintf("%dd%s", int(d.Hours())/24, (d % (24 * time.Hour)).Round(time.Hour))
}

func platform() string { return release.AssetPlatform() }

func orDashUpd(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(unknown)"
	}
	return s
}

// latestArg echoes --latest back into a suggested command when it was given.
//
// Without it, a message printed during a --latest run would suggest a command that omits
// it -- and for the unorderable case that command would stop at the ordering gate, which
// is the gate --latest was passed to get through. A suggested command that does not work
// is worse than no suggestion.
func latestArg(o updateOpts) string {
	if o.latest {
		return " --latest"
	}
	return ""
}
