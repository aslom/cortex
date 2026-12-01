package live

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aslom/cortex-portable/internal/livenames"
	"github.com/aslom/cortex-portable/internal/release"
	"github.com/aslom/cortex-portable/internal/updater"
	"github.com/aslom/cortex-portable/internal/version"
)

// # The daily update check, in `run`
//
// `run` looks for a newer official release at most once a day, and offers to install it.
// This is the path that needs no flag to discover: it happens on the command people
// already type. `update` is the one you reach for deliberately, and does more --
// --restart of another instance, --target elsewhere, --to an older release, --list.
//
// The two share internal/release and internal/updater, so there is one implementation of
// resolving, verifying and swapping a binary and two ways in. That mattered enough to
// name: while updating was a separate BINARY there were two implementations of the offer
// itself, and they disagreed about whether EOF meant "no".
//
// # Two different windows, which are easy to confuse
//
//	24 hours   how often to LOOK. Recorded in <dir>/last-time-update-check.
//	 6 hours   how old a RELEASE must be before it is offered, so that nothing takes a
//	           release in the window where it might still be withdrawn. Matches cortex's
//	           own update.wait and the updater's --min-age.
//
// A release younger than six hours is not offered and the stamp is still written: it will
// be offered at the next day's check, by which time it has aged past the window.
//
// # What this means for "writes only one directory"
//
// The stamp is inside the directory, so the check itself writes nothing new. The INSTALL
// does not: it replaces the binary and keeps the old one beside it, both outside the
// directory. That is a real widening of the guarantee and it is handled the way the
// directory itself is -- nothing happens without a printed plan and an explicit yes --
// and never happens unattended:
//
//   - `--yes` approves the DIRECTORY listing. It does not approve replacing a binary, so
//     an unattended run prints a one-line note and installs nothing. `run --yes` in CI
//     swapping its own executable is exactly the surprise worth avoiding.
//   - `--no-update-check` turns the whole thing off, including the network request.
//
// # Why the stamp is written BEFORE anything else happens
//
// Because of the restart. After replacing the binary this process re-executes itself, and
// the new process runs the same setup and reaches this same check. A stamp written only
// on success would be absent there, the new process would check again, and with the
// release now installed it would find itself current -- harmless. But a FAILED or
// DECLINED update would loop: offer, decline, restart, offer. Writing the stamp first
// makes the second pass skip regardless of what happened, and also stops a machine with
// no network from making the request on every single start.
type updateOffer int

const (
	// offerNothing: current, too new, or nothing resolvable.
	offerNothing updateOffer = iota
	// offerAsk: a human is there; print the plan and ask.
	offerAsk
	// offerNote: an update exists but this run is unattended; say so in one line and
	// install nothing.
	offerNote
)

// checkEvery is how often `run` looks. A day, matching gh's own cadence for the same job.
const checkEvery = 24 * time.Hour

// releaseMinAge is how old a release must be before `run` offers it. Six hours, the same
// number and the same reason as the updater's --min-age default.
const releaseMinAge = 6 * time.Hour

// decideOffer is the whole policy, as a pure function of facts.
//
// Pure on purpose: every branch here is a rule somebody will want to argue about, and an
// argument about a rule is only possible if the rule can be read and tested without a
// network, a clock or a filesystem. The I/O around it is deliberately dull.
func decideOffer(installed, available string, publishedAt, now time.Time,
	minAge time.Duration, unattended bool) (updateOffer, string) {
	if available == "" {
		return offerNothing, ""
	}
	cmp, ordered := version.Compare(installed, available)
	switch {
	case ordered && cmp >= 0:
		return offerNothing, ""
	case !publishedAt.IsZero() && now.Sub(publishedAt) < minAge:
		// Too new. Not an error and not worth a line: it will be offered tomorrow.
		return offerNothing, ""
	case publishedAt.IsZero():
		// No publication time means the age rule cannot be applied, and treating unknown
		// as "old enough" would turn a missing header into an instant offer of a release
		// minutes old. Decline to offer; the updater can still be pointed at it by hand.
		return offerNothing, ""
	}
	// Either a genuine upgrade, or an unorderable (dev/main) build. Both are offered; the
	// difference is what the plan says, which is the caller's business.
	if unattended {
		return offerNote, available
	}
	return offerAsk, available
}

// readStamp returns when the last check happened. A missing or unreadable stamp reads as
// the zero time, which means "check now".
//
// A malformed stamp is treated as missing rather than as an error: the worst case is one
// extra check, and failing a server's startup over an unparseable timestamp in a cache
// file would be absurd.
func readStamp(dir string) time.Time {
	b, err := os.ReadFile(livenames.UpdateStampPath(dir))
	if err != nil {
		return time.Time{}
	}
	t, perr := time.Parse(time.RFC3339, strings.TrimSpace(string(b)))
	if perr != nil {
		return time.Time{}
	}
	return t
}

// writeStamp records a check. Failure to write is reported to the caller, which treats it
// as a reason to skip the check entirely -- an unwritable stamp would mean checking on
// every start, which is the behaviour the stamp exists to prevent.
func writeStamp(dir string, now time.Time) error {
	return os.WriteFile(livenames.UpdateStampPath(dir),
		[]byte(now.UTC().Format(time.RFC3339)+"\n"), 0o600)
}

// Restart says the binary was replaced and this process should re-exec.
type Restart struct {
	// Self is the binary to run, which is the path just replaced.
	Self string
	// Kept is where the previous binary was moved.
	Kept string
	// From, To are the versions, for the message after the handoff.
	From, To string
}

// MaybeOffer runs the daily check and, if the user approves, installs the update.
//
// It returns a non-nil *Restart when the binary has been replaced and the caller should
// re-exec. Every failure is non-fatal and returns (nil, nil) after a note: an update
// check must never be the reason a server does not start.
func MaybeOffer(dir string, opt Options, out io.Writer, in io.Reader) (*Restart, error) {
	if opt.NoUpdateCheck {
		return nil, nil
	}
	now := timeNow()
	// --update-check is a person asking the question now, so the daily window does not
	// apply to it. The stamp is still WRITTEN below, because its other job is to stop a
	// declined update from looping after the re-exec, and that job is the same either
	// way.
	if last := readStamp(dir); !opt.ForceUpdateCheck && !last.IsZero() && now.Sub(last) < checkEvery {
		return nil, nil
	}
	// Before the network request and before any offer. See the type comment above: this
	// is what makes the post-restart pass skip, and what stops a machine with no network
	// from checking on every start.
	if err := writeStamp(dir, now); err != nil {
		fmt.Fprintf(out, "\nnote: skipping the update check -- %s is not writable (%v)\n",
			livenames.UpdateStampPath(dir), err)
		return nil, nil
	}

	rel, err := latestRelease()
	if err != nil {
		// One line, and no detail: a failed update check on a server start is noise, and
		// the person who wants the detail has `cortex-portable-updater --check`.
		fmt.Fprintf(out, "\nnote: could not check for updates (%v). Continuing.\n", firstLine(err.Error()))
		return nil, nil
	}

	unattended := opt.ApproveAll || in == nil
	// The six-hour wait exists so that nothing takes a release in the window where it
	// might still be withdrawn. --update-check is a human asking deliberately, and the
	// plan below prints the release's age, so the wait is theirs to waive -- which is
	// also the only way to see a release published in the last six hours at all.
	minAge := releaseMinAge
	if opt.ForceUpdateCheck && !unattended {
		minAge = 0
	}
	decision, available := decideOffer(opt.Version, rel.Version, rel.PublishedAt, now, minAge, unattended)
	switch decision {
	case offerNothing:
		return nil, nil
	case offerNote:
		// --yes approves the directory listing, not replacing an executable.
		fmt.Fprintf(out, "\nnote: cortex-portable %s is available (you have %s). This run is\n"+
			"      unattended, so nothing was changed. To install it:\n\n"+
			"          %s update --latest --yes\n", available, orDash(opt.Version),
			livenames.SelfShort())
		return nil, nil
	}

	self, serr := updater.SelfPath()
	if serr != nil {
		fmt.Fprintf(out, "\nnote: an update is available (%s) but this binary's own path could not be\n"+
			"      determined (%v), so it cannot replace itself. Continuing.\n", available, serr)
		return nil, nil
	}

	if _, ordered := version.Compare(opt.Version, rel.Version); !ordered {
		fmt.Fprintf(out, "\n%s has no position in the version sequence, so this cannot tell whether\n"+
			"%s is newer or older than what you have. If yours is a build from main, installing\n"+
			"it is a DOWNGRADE to the newest official release.\n", orDash(opt.Version), rel.Version)
	}
	fmt.Fprintf(out, "\nAn update is available: %s -> %s\n\n", orDash(opt.Version), rel.Version)
	fmt.Fprintf(out, "This will, OUTSIDE the directory above and nowhere else:\n")
	if !rel.PublishedAt.IsZero() {
		// Printed because the age rule may have been waived to get here: somebody who
		// passed --update-check is entitled to see that the release is twenty minutes
		// old before they say yes.
		fmt.Fprintf(out, "  published  %s ago\n", now.Sub(rel.PublishedAt).Round(time.Minute))
	}
	fmt.Fprintf(out, "  download   %s\n", rel.AssetURL)
	fmt.Fprintf(out, "  verify     against %s\n", rel.ChecksumsURL)
	fmt.Fprintf(out, "  replace    %s\n", self)
	fmt.Fprintf(out, "  keep       %s   (the version you have now, still runnable)\n", livenames.OldBinary(self))
	fmt.Fprintf(out, "  restart    this command, with the same arguments, using the new binary\n")
	fmt.Fprintf(out, "\nThe directory is untouched either way. Declining is remembered for a day.\n")

	approved, answered := AskYesNo(out, in, "Update and restart? [y/N] ")
	switch {
	case !answered:
		fmt.Fprintf(out, "\nnobody answered, so nothing was changed. Continuing with %s.\n", orDash(opt.Version))
		return nil, nil
	case !approved:
		fmt.Fprintf(out, "\nnot updating. Continuing with %s.\n", orDash(opt.Version))
		return nil, nil
	}

	kept, ierr := installOver(self, rel, out)
	if ierr != nil {
		// Non-fatal by design, and the wording matters: the user needs to know the old
		// binary is still the one running, because a half-done update is the one outcome
		// that would make them doubt it.
		fmt.Fprintf(out, "\nthe update failed and nothing was replaced: %v\n"+
			"Continuing with %s.\n", ierr, orDash(opt.Version))
		return nil, nil
	}
	return &Restart{Self: self, Kept: kept, From: opt.Version, To: rel.Version}, nil
}

// installOver downloads, verifies, and swaps the binary, keeping the old one beside it.
//
// Order is the whole of the safety: the replacement is downloaded, checksum-verified and
// proven runnable in a staging directory BEFORE the running binary is moved aside. If
// placing the new one fails after that move, the old one is moved back.
func installOver(self string, rel *release.Release, out io.Writer) (kept string, err error) {
	stage, beside, serr := release.StageDir(self)
	if serr != nil {
		return "", serr
	}
	defer os.RemoveAll(stage)
	if !beside {
		fmt.Fprintf(out, "note: staging in %s rather than beside the binary\n", stage)
	}

	fmt.Fprintln(out, "\ndownloading...")
	staged, derr := rel.Download(stage, release.BinaryPortable)
	if derr != nil {
		return "", derr
	}
	// Runnable before it is installed. The updater learned this the hard way: a staged
	// binary that could not execute was reported as a successful install once.
	if xerr := release.Executable(staged); xerr != nil {
		return "", fmt.Errorf("the downloaded binary does not run, so it was not installed: %w", xerr)
	}
	fmt.Fprintln(out, "verified.")

	old := livenames.OldBinary(self)
	// A previous -old from an earlier update would block the rename on some systems and
	// is of no further use: the version it holds is two behind.
	_ = os.Remove(old)
	if rerr := os.Rename(self, old); rerr != nil {
		return "", fmt.Errorf("could not move the current binary to %s: %w", old, rerr)
	}
	if rerr := os.Rename(staged, self); rerr != nil {
		// Put it back, so the failure leaves the user exactly where they started.
		if back := os.Rename(old, self); back != nil {
			return "", fmt.Errorf("could not place the new binary (%v) AND could not restore the old "+
				"one (%v). The binary you were running is at %s", rerr, back, old)
		}
		return "", fmt.Errorf("could not place the new binary, and the old one was restored: %w", rerr)
	}
	if cerr := os.Chmod(self, 0o755); cerr != nil {
		fmt.Fprintf(out, "note: could not set the executable bit on %s (%v)\n", self, cerr)
	}
	return old, nil
}

// AskYesNo reports whether an answer ARRIVED as well as what it was.
//
// # Why both bools, and not just the answer
//
// Conflating them produced a real bug. A run with no human on the other end -- CI, a
// cron job, `< /dev/null` -- reads EOF, which a single-bool version returned as "no".
// That is safe but it is not true, and it printed "not approved; nothing was changed"
// with exit 0, as though somebody had considered the plan and declined it.
//
// The reason is sharper on the path this package serves, which is the one that starts a
// SERVER: reading EOF as "no" is survivable, and blocking a server's startup waiting for
// an answer that will never come is not. Unattended runs never reach this function at
// all -- see offerNote -- so this is the belt to that braces.
//
// # Why there is no terminal DETECTION here
//
// There was, in the separate updater this merged in, and it cannot work:
// os.Stdin.Stat() with ModeCharDevice answers yes to /dev/null as readily as to a
// terminal, because both are character devices. Only an ioctl distinguishes them, which
// means golang.org/x/term, which `go mod tidy -diff` gates against. Observing whether
// an answer ARRIVES needs no detection at all, and is right for pipes, closed stdin and
// /dev/null alike.
//
// # Why it is exported
//
// Because `update` asks the same question in different words, and this is too easy to
// get subtly wrong to keep two copies of. There were two while updating was a separate
// binary, and the copy in that binary was the one that still had the Stat check. prompt
// carries the wording, which is all that genuinely differed.
func AskYesNo(out io.Writer, in io.Reader, prompt string) (approved, answered bool) {
	if in == nil {
		return false, false
	}
	fmt.Fprintf(out, "\n%s", prompt)
	var answer string
	if _, err := fmt.Fscanln(in, &answer); err != nil && strings.TrimSpace(answer) == "" {
		if errors.Is(err, io.EOF) || err != nil {
			fmt.Fprintln(out)
			return false, false
		}
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return true, true
	}
	return false, true
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(unknown)"
	}
	return s
}

// Test seams. Package vars for the same reason the rest of this package uses them: the
// policy above is worth testing against a fixed clock and a fixed release, and neither
// should require a network or waiting a day.
var (
	timeNow       = time.Now
	latestRelease = release.Latest
)

// RestartNote is what to print just before handing off, so a user who sees two banners
// knows why.
func (r *Restart) RestartNote() string {
	return fmt.Sprintf("\nupdated %s -> %s\n  previous binary kept at %s\n"+
		"  restarting %s with the same arguments...\n",
		orDash(r.From), r.To, filepath.Base(r.Kept), filepath.Base(r.Self))
}
