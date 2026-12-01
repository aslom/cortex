package view

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rossoctl/cortex/cmd/agentop/tui"
)

// TestSavePrefs_AtomicAndLabelled. This runs on a keypress while the viewer is up, so a
// half-written file would be read back as corrupt and the viewer would silently start
// from defaults next time.
func TestSavePrefs_AtomicAndLabelled(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, PrefsName)
	if err := savePrefs(path, tui.UserSettings{Theme: "dark"}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "theme: dark") {
		t.Errorf("the settings were not written: %q", body)
	}
	// It says what wrote it and that it is disposable: somebody who finds this file
	// should not have to guess.
	for _, want := range []string{"cortex-portable", "rm"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("the header does not mention %q:\n%s", want, body)
		}
	}
	// No temp file left behind by a successful write.
	if _, err := os.Stat(path + ".tmp"); err == nil {
		t.Error("savePrefs left its temp file behind")
	}
	// Mode 0600: the viewer's settings are unremarkable, but they live beside session
	// history and the directory is 0700, so the file should not be looser.
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("mode is %v, want 0600", perm)
	}
}

// TestObserve_NoticesSayWhereSettingsGo. The viewer's two writes are both a user's
// deliberate act, and both have to be stated: one is redirected into the portable
// directory, and one cannot be.
func TestObserve_NoticesSayWhereSettingsGo(t *testing.T) {
	// With a directory: the prefs path is named, and `rm` is mentioned.
	dir := t.TempDir()
	var out bytes.Buffer
	// Observe blocks on a terminal, so this exercises only the notices by cancelling
	// immediately — the TUI's own failure is not what is under test.
	noticesFor(t, &out, Options{Dir: dir, SavePrefs: true})
	got := out.String()
	if !strings.Contains(got, filepath.Join(dir, PrefsName)) {
		t.Errorf("the notice does not name the prefs file:\n%s", got)
	}
	if !strings.Contains(got, "yank") || !strings.Contains(got, "home directory") {
		t.Errorf("the notice does not disclose the yank write, which is the one that leaves the "+
			"directory:\n%s", got)
	}

	// Without one: persistence is off, and says so rather than silently forgetting.
	out.Reset()
	noticesFor(t, &out, Options{SavePrefs: true})
	if !strings.Contains(out.String(), "not being saved") {
		t.Errorf("the notice does not say settings are not saved:\n%s", out.String())
	}

	// Explicitly declined.
	out.Reset()
	noticesFor(t, &out, Options{Dir: dir, SavePrefs: false})
	if !strings.Contains(out.String(), "not being saved") {
		t.Errorf("--no-save-prefs is not reflected in the notice:\n%s", out.String())
	}
}

// noticesFor runs Observe far enough to emit its notices. tui.Run then fails for want of
// a terminal, which is expected and ignored: the notices are what this asserts.
func noticesFor(t *testing.T, out *bytes.Buffer, opt Options) {
	t.Helper()
	ctx, cancel := contextCancelled()
	defer cancel()
	_ = Observe(ctx, opt, out)
}

// contextCancelled returns a context that is already done, so tui.Run returns at once
// instead of waiting on a terminal this test does not have.
func contextCancelled() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx, func() {}
}
