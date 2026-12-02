package e2e

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestRunOffersTheDailyUpdateAndHandsOver walks the whole scenario `run` now owns, with
// no second binary involved:
//
//	a cortex-portable at an older version, started in a fresh directory
//	→ it sets up the directory (approved)
//	→ it finds a newer release, prints the plan, and asks (approved)
//	→ it downloads, verifies the checksum, and replaces ITSELF
//	→ it keeps the previous binary as cortex-portable-old
//	→ it re-execs, and the NEW binary runs with the arguments the old one was given
//
// The released binary is the fake one: what it does once it runs is not what this
// mechanism cares about, and its `run` prints a handoff marker instead of binding five
// ports and blocking, which is what makes this test finite.
//
// The installed binary is the REAL one, because the half under test -- the stamp, the
// decision, the swap, the exec -- is all in it.
func TestRunOffersTheDailyUpdateAndHandsOver(t *testing.T) {
	requirePortBlock(t)
	f := newFakeReleases(t)
	releaseBase = f.srv.URL
	// The fake dates checksums.txt in 2006, so the 6-hour age rule is satisfied without
	// the test having to wait or fake a clock.
	const newVersion = "v9.9.9-portable.1"
	f.publish(t, newVersion, false)

	// The real binary, under the name it must replace, in a directory of its own so the
	// swap and the -old copy are unambiguous.
	work := t.TempDir()
	self := filepath.Join(work, "cortex-portable")
	built := build(t, "../../cmd/cortex-portable", "cortex-portable", t.TempDir())
	body, err := os.ReadFile(built)
	if err != nil {
		t.Fatal(err)
	}
	if werr := os.WriteFile(self, body, 0o755); werr != nil {
		t.Fatal(werr)
	}

	portableDir := filepath.Join(work, "wd", ".cortex-portable")
	if merr := os.MkdirAll(filepath.Dir(portableDir), 0o755); merr != nil {
		t.Fatal(merr)
	}

	wd := filepath.Join(work, "wd")

	// A first run, only to create the directory, then stopped.
	//
	// This is not ceremony, it is the only way to reach the update prompt from a test.
	// `run` asks TWO separate questions -- approve this directory, then approve replacing
	// the binary -- and the first one requires a real terminal: live.Setup refuses a pipe
	// with "stdin is not a terminal, so there is nobody to ask". `--yes` would answer it,
	// but --yes also makes the run UNATTENDED, which by design turns the update into a
	// note. So neither a pipe nor --yes can reach an interactive update on a fresh
	// directory.
	//
	// An existing directory can: Setup's Reuse path prints and does not ask. So the
	// directory is created once (--yes, update check off), that server is stopped, and the
	// run under test reuses it -- which is also the realistic shape, since a daily update
	// check by definition happens to a directory that already exists.
	//
	// (That --yes answers both questions is a real wart this test had to work around; it
	// is written up in the design as something to split.)
	first := startUntil(t, self, wd, []string{"run", "--dir", portableDir, "--yes", "--no-update-check"},
		releaseBase, "Stop with Ctrl-C")
	stop(t, first)
	// --no-update-check leaves no stamp, which is what lets the next run check. Asserted,
	// because if the flag ever started writing one this test would silently stop testing
	// the update at all and still pass everything above.
	if _, serr := os.Stat(filepath.Join(portableDir, "last-time-update-check")); serr == nil {
		t.Fatal("the setup run wrote an update stamp despite --no-update-check, so the run " +
			"under test would skip the check")
	}

	cmd := exec.Command(self, "run", "--dir", portableDir)
	cmd.Dir = wd
	cmd.Env = append(os.Environ(),
		"HOME="+decoyHome(t),
		"CORTEX_PORTABLE_RELEASE_BASE="+releaseBase,
		"CORTEX_PORTABLE_RELEASE_REPO=aslom/cortex-portable",
	)
	// The one remaining question is the update, and MaybeOffer reads an answer rather
	// than testing the device, so a pipe works.
	cmd.Stdin = strings.NewReader("y\n")
	out, rerr := cmd.CombinedOutput()
	got := string(out)
	if rerr != nil {
		t.Fatalf("run failed: %v\n%s", rerr, got)
	}

	for _, want := range []string{
		"An update is available",
		newVersion,
		"cortex-portable-old",
		"downloading...",
		"verified.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the update output does not mention %q:\n%s", want, got)
		}
	}

	// The handoff: the NEW binary ran, and it ran with the arguments the old one was
	// given. This is the assertion the whole test exists for -- everything above could
	// pass with the update applied and the restart silently skipped.
	if !strings.Contains(got, "fakebin-handoff version="+newVersion) {
		t.Errorf("the new binary did not take over. Expected a handoff marker from the "+
			"replacement, got:\n%s", got)
	}
	if !strings.Contains(got, "args=[run --dir "+portableDir+"]") {
		t.Errorf("the new binary ran with different arguments than the old one was given:\n%s", got)
	}

	// The swap, on disk.
	if v := versionOf(t, self); !strings.Contains(v, newVersion) {
		t.Errorf("%s reports %q, want the new version %s", self, v, newVersion)
	}
	old := self + "-old"
	if _, serr := os.Stat(old); serr != nil {
		t.Fatalf("the previous binary was not kept at %s: %v", old, serr)
	}
	if v := versionOf(t, old); strings.Contains(v, newVersion) {
		t.Errorf("%s reports the NEW version (%q); it should hold the one that was replaced", old, v)
	}
	// Still runnable, which is the point of keeping it under a plain name rather than a
	// dotted one.
	if st, serr := os.Stat(old); serr == nil && st.Mode().Perm()&0o111 == 0 {
		t.Errorf("%s is not executable (mode %o), so it is no use as a way back", old, st.Mode().Perm())
	}

	// The stamp, so the next start inside 24h makes no request.
	stamp := filepath.Join(portableDir, "last-time-update-check")
	if _, serr := os.Stat(stamp); serr != nil {
		t.Errorf("no %s was written, so every start would check again: %v", stamp, serr)
	}
}

// TestRunDoesNotUpdateUnattended. `--yes` approves the DIRECTORY listing. A CI job that
// said yes to creating a directory did not say yes to its own executable being replaced,
// and this is the test that keeps those two apart.
func TestRunDoesNotUpdateUnattended(t *testing.T) {
	requirePortBlock(t)
	f := newFakeReleases(t)
	releaseBase = f.srv.URL
	f.publish(t, "v9.9.9-portable.1", false)

	work := t.TempDir()
	self := filepath.Join(work, "cortex-portable")
	built := build(t, "../../cmd/cortex-portable", "cortex-portable", t.TempDir())
	body, err := os.ReadFile(built)
	if err != nil {
		t.Fatal(err)
	}
	if werr := os.WriteFile(self, body, 0o755); werr != nil {
		t.Fatal(werr)
	}
	before, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}

	wd := filepath.Join(work, "wd")
	if merr := os.MkdirAll(wd, 0o755); merr != nil {
		t.Fatal(merr)
	}
	portableDir := filepath.Join(wd, ".cortex-portable")

	// --yes and no stdin at all: as unattended as it gets.
	//
	// This one goes on to SERVE, so it must be stopped rather than waited on. The first
	// version of this test called CombinedOutput() and hung for the full ten-minute test
	// timeout -- and worse, left the server holding 47800-47804 afterwards, which then
	// failed the other test in this file with "something is already listening". A test
	// that leaks a daemon breaks its neighbours, and in a seatbelt sandbox ps cannot even
	// show you what you leaked (which is why the pid file below exists).
	//
	// So: read until the note has been printed, then stop it. The context is the backstop
	// for the case where the note never comes.
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "run", "--dir", portableDir, "--yes")
	cmd.Dir = wd
	cmd.Env = append(os.Environ(),
		"HOME="+decoyHome(t),
		"CORTEX_PORTABLE_RELEASE_BASE="+releaseBase,
		"CORTEX_PORTABLE_RELEASE_REPO=aslom/cortex-portable",
	)
	pipe, perr := cmd.StdoutPipe()
	if perr != nil {
		t.Fatal(perr)
	}
	cmd.Stderr = cmd.Stdout
	if serr := cmd.Start(); serr != nil {
		t.Fatal(serr)
	}
	var seen strings.Builder
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pipe)
		for sc.Scan() {
			seen.WriteString(sc.Text())
			seen.WriteByte('\n')
			// The note is printed before Serve binds anything; once it is out, this test
			// has what it came for.
			if strings.Contains(sc.Text(), "unattended") {
				return
			}
		}
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	// Stop it, and make sure it is really gone: a surviving server would fail every
	// other test that needs the port block.
	if cmd.Process != nil {
		_ = cmd.Process.Signal(syscall.SIGINT)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})
	got := seen.String()

	if !strings.Contains(got, "is available") {
		t.Errorf("an unattended run said nothing about the available update:\n%s", got)
	}
	if !strings.Contains(got, "unattended") {
		t.Errorf("the note does not explain why nothing happened:\n%s", got)
	}
	if strings.Contains(got, "downloading...") {
		t.Errorf("an unattended run DOWNLOADED an update:\n%s", got)
	}
	if _, serr := os.Stat(self + "-old"); serr == nil {
		t.Error("an unattended run replaced the binary: a -old copy exists")
	}
	after, rerr := os.ReadFile(self)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if len(before) != len(after) {
		t.Errorf("the binary changed size (%d -> %d) on an unattended run", len(before), len(after))
	}
}

// startUntil starts the binary and returns once marker has appeared in its output, so a
// test can act on a server that is up without sleeping and guessing.
func startUntil(t *testing.T, bin, dir string, args []string, relBase, marker string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"HOME="+decoyHome(t),
		"CORTEX_PORTABLE_RELEASE_BASE="+relBase,
		"CORTEX_PORTABLE_RELEASE_REPO=aslom/cortex-portable",
	)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if serr := cmd.Start(); serr != nil {
		t.Fatal(serr)
	}
	found := make(chan bool, 1)
	var seen strings.Builder
	go func() {
		sc := bufio.NewScanner(pipe)
		for sc.Scan() {
			seen.WriteString(sc.Text())
			seen.WriteByte('\n')
			if strings.Contains(sc.Text(), marker) {
				found <- true
				return
			}
		}
		found <- false
	}()
	select {
	case ok := <-found:
		if !ok {
			t.Fatalf("%s exited before printing %q:\n%s", bin, marker, seen.String())
		}
	case <-time.After(90 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("%s never printed %q:\n%s", bin, marker, seen.String())
	}
	return cmd
}

// stop ends a server the way a user would, and waits for the ports to be released.
//
// Waiting matters: the ports are pinned, so a test that moves on while the previous
// server is still shutting down fails the next one with "already listening" -- which is
// how this file's first version broke its own neighbour.
func stop(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	if cmd.Process == nil {
		return
	}
	_ = cmd.Process.Signal(syscall.SIGINT)
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
}
