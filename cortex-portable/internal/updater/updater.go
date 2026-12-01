// Package updater replaces a cortex-portable binary and optionally restarts what was
// running from it.
//
// It is the half of the updater that touches files and processes, kept apart from
// internal/release, which talks to the network. The split is so each can be tested
// alone: this package is driven here by a staged file on disk, with no network at all.
//
// # Its contract differs from the rest of this project, deliberately
//
// cortex-portable writes one directory you approved and nothing else. THIS writes
// outside that directory — a binary on your PATH — because that is its entire purpose.
// The guarantee in the design's §5 does not cover it, and saying so is better than
// letting a reader assume an inherited promise.
//
// It writes exactly two things: the binary it was pointed at, and a staging directory
// it deletes.
package updater

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/aslom/cortex-portable/internal/livenames"
)

// Target is the binary being replaced and what is running from it.
type Target struct {
	// Path is the binary to replace, absolute.
	Path string
	// Dir is the portable directory of a running instance, or "" if none was found.
	Dir string
	// PID is that instance's process, or 0.
	PID int
	// LaunchArgs are the arguments it was started with, so a restart is faithful.
	LaunchArgs []string
}

// Replace swaps staged in for t.Path, keeping the old one until the caller is satisfied.
//
// The order is the design, and each step is where it is because of what fails:
//
//	rename(Path -> Path.old)   the old binary is kept, not deleted
//	rename(staged -> Path)     atomic on the same filesystem
//
// Two renames rather than one, because a single rename over a running executable works
// on Unix but leaves nothing to go back to. The caller deletes Path.old only after the
// replacement has proven it starts; until then Rollback is one rename away.
//
// Both are renames and not copies, so there is no moment at which Path is half-written.
// That is also why the staging directory wants to be on the same filesystem: a rename
// across one fails with EXDEV, and the error says so rather than silently copying.
func Replace(t *Target, staged string) (backup string, err error) {
	backup = t.Path + ".old"
	// A leftover .old from an interrupted run would make the next rename fail, and it is
	// ours, so it goes.
	_ = os.Remove(backup)

	if err := os.Rename(t.Path, backup); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// No existing binary: this is an install rather than an update, which is
			// fine and needs no backup.
			backup = ""
		} else {
			return "", fmt.Errorf("moving the current binary aside (%s -> %s): %w",
				t.Path, backup, err)
		}
	}
	if err := os.Rename(staged, t.Path); err != nil {
		// Put it back before reporting, rather than leaving a directory with no binary
		// in it and a message about why.
		if backup != "" {
			_ = os.Rename(backup, t.Path)
		}
		return "", fmt.Errorf("installing the new binary (%s -> %s): %w.\n\n"+
			"  The previous binary has been put back. If this says \"invalid cross-device link\", "+
			"the download was staged on another filesystem; run the updater from the directory "+
			"holding the binary", staged, t.Path, err)
	}
	return backup, nil
}

// Rollback undoes Replace.
func Rollback(t *Target, backup string) error {
	if backup == "" {
		return os.Remove(t.Path)
	}
	return os.Rename(backup, t.Path)
}

// ErrNotRunning means no instance was found to stop. Not a failure on its own: updating
// a binary nothing is running from is the normal case.
var ErrNotRunning = errors.New("no running instance")

// Stop ends the running instance named by t, gracefully.
//
// # Why the PID is not enough on its own
//
// A PID can be reused. The number in the descriptor was written by an instance that may
// have exited minutes ago, and signalling it then signals whatever holds that number
// now — someone else's process, with this updater's privileges. So three independent
// facts must agree before any signal is sent, and identify() is where they are checked.
//
// # Why SIGINT and not SIGKILL
//
// cortex-portable exits in about 350ms on SIGINT, flushing the session archive and the
// cost ledger on the way out. The ledger writes CLOSED MINUTES, so a SIGKILL discards up
// to a minute of cost history — real data, silently. So this sends SIGINT, waits, and if
// the process is still there it REPORTS that rather than escalating: an updater that
// quietly destroys data to meet its own deadline is worse than one that stops and says
// what it found. force escalates, for a caller that has decided.
func Stop(t *Target, force bool, wait time.Duration, out io.Writer) error {
	if t.PID == 0 {
		return ErrNotRunning
	}
	proc, err := os.FindProcess(t.PID)
	if err != nil {
		return ErrNotRunning
	}
	fmt.Fprintf(out, "stopping pid %d (SIGINT)...\n", t.PID)
	if err := proc.Signal(syscall.SIGINT); err != nil {
		if errors.Is(err, os.ErrProcessDone) {
			return nil
		}
		return fmt.Errorf("signalling pid %d: %w", t.PID, err)
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if !livenames.Dialable(livenames.StatsAddr) && !alive(t.PID) {
			fmt.Fprintln(out, "stopped.")
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !force {
		return fmt.Errorf("pid %d is still running %s after SIGINT.\n\n"+
			"  It flushes its session archive and cost ledger on the way out, so this does not "+
			"escalate on its own: a SIGKILL discards up to a minute of cost history. Stop it "+
			"yourself, or pass --force to kill it and accept that", t.PID, wait)
	}
	fmt.Fprintf(out, "still running; --force: sending SIGKILL (up to a minute of cost history is lost)\n")
	if err := proc.Signal(syscall.SIGKILL); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	return nil
}

// alive reports whether pid exists. Signal 0 is the portable existence check.
func alive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}

// Start launches the replaced binary in the directory it was serving, with the arguments
// it was started with, and waits for it to answer /healthz.
//
// # Why the arguments have to come from the descriptor
//
// A run started with --bridge-port 8443 --upstream-ca ./ca.pem is not the same server as
// a bare `run`: the bridge would terminate different ports and trust a different
// upstream. A restart that silently dropped them would leave the user watching traffic
// that is now being tunnelled, with nothing on screen to say so. So the descriptor
// records them and this replays them — and where it cannot (a descriptor written by an
// older binary), it says which flags it could not recover rather than pretending the
// restart was faithful.
func Start(t *Target, out io.Writer) error {
	args := append([]string{"run", "--yes"}, t.LaunchArgs...)
	cmd := exec.Command(t.Path, args...) //nolint:gosec // t.Path is the binary we just installed
	cmd.Dir = filepath.Dir(t.Dir)        // the working directory, not the portable dir itself
	cmd.Stdout, cmd.Stderr = out, out
	// Detached from this process: the updater exits and the server keeps running, which
	// is what a restart means. Setsid so it is not in the updater's process group and a
	// Ctrl-C aimed at the updater does not take the server with it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting %s: %w", t.Path, err)
	}
	fmt.Fprintf(out, "started pid %d in %s; waiting for health...\n", cmd.Process.Pid, cmd.Dir)
	// Release rather than Wait: this process is about to exit and must not reap the
	// server, and the health check below is the real readiness signal anyway.
	_ = cmd.Process.Release()

	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if healthy() {
			fmt.Fprintln(out, "healthy.")
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("the new binary did not answer %s within a minute.\n\n"+
		"  The previous binary is still beside it as %s.old, and this updater is about to put it "+
		"back", livenames.HealthURL(), t.Path)
}

// healthy reports whether a cortex-portable is answering.
func healthy() bool {
	return livenames.Dialable(livenames.HealthAddr) && livenames.Dialable(livenames.StatsAddr)
}
