package live

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aslom/cortex-portable/internal/livenames"
	"github.com/aslom/cortex-portable/internal/release"
)

// TestDecideOffer is the policy, tested as a table because every row here is a rule
// somebody will want to argue about, and the point of decideOffer being pure is that the
// argument can be had without a network, a clock or a filesystem.
func TestDecideOffer(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour) // comfortably past the 6h window
	fresh := now.Add(-30 * time.Minute)

	for _, tc := range []struct {
		name       string
		installed  string
		available  string
		published  time.Time
		unattended bool
		want       updateOffer
		why        string
	}{
		{
			name: "a newer release is offered", installed: "v0.10.4-portable.1",
			available: "v0.10.5-portable.1", published: old, want: offerAsk,
			why: "the ordinary case",
		},
		{
			name: "the same version is not offered", installed: "v0.10.5-portable.1",
			available: "v0.10.5-portable.1", published: old, want: offerNothing,
		},
		{
			name: "an older release is not offered", installed: "v0.10.6-portable.1",
			available: "v0.10.5-portable.1", published: old, want: offerNothing,
			why: "run never downgrades on its own; that is what the updater's --ref is for",
		},
		{
			name: "a release inside the 6h window waits", installed: "v0.10.4-portable.1",
			available: "v0.10.5-portable.1", published: fresh, want: offerNothing,
			why: "nothing takes a release in the window where it might still be withdrawn",
		},
		{
			name: "an undated release is not offered", installed: "v0.10.4-portable.1",
			available: "v0.10.5-portable.1", published: time.Time{}, want: offerNothing,
			why: "unknown is not old enough: that reading turns a missing header into an " +
				"instant offer of a release minutes old",
		},
		{
			name:      "a dev build is offered, because landing on a release is the point",
			installed: "dev", available: "v0.10.5-portable.1", published: old, want: offerAsk,
			why: "unorderable, so the human decides -- the plan says it may be a downgrade",
		},
		{
			name: "an unattended run is told, not asked", installed: "v0.10.4-portable.1",
			available: "v0.10.5-portable.1", published: old, unattended: true, want: offerNote,
			why: "--yes approves the directory listing, never replacing an executable",
		},
		{
			name: "nothing resolvable is not an offer", installed: "v0.10.4-portable.1",
			available: "", published: old, want: offerNothing,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := decideOffer(tc.installed, tc.available, tc.published, now, releaseMinAge, tc.unattended)
			if got != tc.want {
				t.Errorf("decideOffer(installed=%q, available=%q) = %v, want %v.\n%s",
					tc.installed, tc.available, got, tc.want, tc.why)
			}
		})
	}
}

// TestStampRoundTrip, and the two malformed cases that must not be errors.
func TestStampRoundTrip(t *testing.T) {
	dir := t.TempDir()

	if got := readStamp(dir); !got.IsZero() {
		t.Errorf("a missing stamp read as %v, want the zero time so the first run checks", got)
	}

	want := time.Date(2026, 11, 30, 9, 15, 0, 0, time.UTC)
	if err := writeStamp(dir, want); err != nil {
		t.Fatal(err)
	}
	if got := readStamp(dir); !got.Equal(want) {
		t.Errorf("stamp round-trip gave %v, want %v", got, want)
	}

	// Mode matters a little: the directory is 0700 but the file should not be laxer than
	// the rest of what this writes.
	st, err := os.Stat(livenames.UpdateStampPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Errorf("stamp mode %o, want 600", perm)
	}

	// Garbage reads as "never checked" rather than failing: the worst case is one extra
	// check, and failing a server's startup over an unparseable cache file would be absurd.
	if err := os.WriteFile(livenames.UpdateStampPath(dir), []byte("not a time\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readStamp(dir); !got.IsZero() {
		t.Errorf("a malformed stamp read as %v, want the zero time", got)
	}
}

// TestMaybeOffer_RespectsTheDailyWindow pins the rate limit, which is the whole reason
// the stamp exists: a server start must not make a network request every time.
func TestMaybeOffer_RespectsTheDailyWindow(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	defer restoreSeams(t)
	timeNow = func() time.Time { return now }

	called := 0
	latestRelease = func() (*release.Release, error) {
		called++
		return &release.Release{Version: "v9.9.9-portable.1", PublishedAt: now.Add(-48 * time.Hour)}, nil
	}

	// Checked an hour ago: no request at all.
	if err := writeStamp(dir, now.Add(-1*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if r, err := MaybeOffer(dir, Options{Version: "v0.1.0-portable.1"}, &out, strings.NewReader("")); err != nil || r != nil {
		t.Fatalf("MaybeOffer = (%v, %v), want (nil, nil) inside the window", r, err)
	}
	if called != 0 {
		t.Errorf("made %d release request(s) inside the 24h window, want 0", called)
	}
	if out.Len() != 0 {
		t.Errorf("printed %q inside the window, want silence", out.String())
	}

	// Checked 25 hours ago: one request.
	if err := writeStamp(dir, now.Add(-25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Unattended, so it notes and installs nothing -- this test is about the window, not
	// about the install.
	if _, err := MaybeOffer(dir, Options{Version: "v0.1.0-portable.1", ApproveAll: true}, &out, nil); err != nil {
		t.Fatal(err)
	}
	if called != 1 {
		t.Errorf("made %d release request(s) past the window, want 1", called)
	}
	if !strings.Contains(out.String(), "v9.9.9-portable.1") {
		t.Errorf("the note does not name the available version:\n%s", out.String())
	}
}

// TestMaybeOffer_WritesTheStampBeforeOfferingAnything is the anti-loop property, and it
// is the one most easily lost in a refactor.
//
// After an update this process re-execs, and the new process runs the same check. If the
// stamp were written only on success, a DECLINED update would loop: offer, decline,
// restart, offer. Writing it first makes the second pass skip whatever happened.
func TestMaybeOffer_WritesTheStampBeforeOfferingAnything(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	defer restoreSeams(t)
	timeNow = func() time.Time { return now }

	stampAtRequest := time.Time{}
	latestRelease = func() (*release.Release, error) {
		// Read it from inside the request: by now it must already be written.
		stampAtRequest = readStamp(dir)
		return &release.Release{Version: "v9.9.9-portable.1", PublishedAt: now.Add(-48 * time.Hour)}, nil
	}

	var out bytes.Buffer
	// Decline, which is the case that would loop.
	if _, err := MaybeOffer(dir, Options{Version: "v0.1.0-portable.1"}, &out, strings.NewReader("n\n")); err != nil {
		t.Fatal(err)
	}
	if stampAtRequest.IsZero() {
		t.Error("the stamp was still unwritten when the release was resolved. A declined update " +
			"would then loop after a restart: offer, decline, restart, offer.")
	}
	if !strings.Contains(out.String(), "not updating") {
		t.Errorf("declining did not say so:\n%s", out.String())
	}
	// And the next call, in the same instant, does nothing.
	var again bytes.Buffer
	if _, err := MaybeOffer(dir, Options{Version: "v0.1.0-portable.1"}, &again, strings.NewReader("y\n")); err != nil {
		t.Fatal(err)
	}
	if again.Len() != 0 {
		t.Errorf("the second call printed %q, want silence -- the stamp should have stopped it", again.String())
	}
}

// TestMaybeOffer_NoUpdateCheckMakesNoRequest. The flag has to stop the network request,
// not merely the offer: somebody who passes it is often on a machine that should not be
// talking to github at all.
func TestMaybeOffer_NoUpdateCheckMakesNoRequest(t *testing.T) {
	dir := t.TempDir()
	defer restoreSeams(t)
	called := 0
	latestRelease = func() (*release.Release, error) {
		called++
		return nil, nil
	}
	var out bytes.Buffer
	if _, err := MaybeOffer(dir, Options{Version: "dev", NoUpdateCheck: true}, &out, nil); err != nil {
		t.Fatal(err)
	}
	if called != 0 {
		t.Errorf("--no-update-check still made %d request(s)", called)
	}
	if _, err := os.Stat(livenames.UpdateStampPath(dir)); !os.IsNotExist(err) {
		t.Error("--no-update-check wrote the stamp; it should leave the directory alone entirely")
	}
}

// TestMaybeOffer_AFailedCheckIsNotFatal. An update check must never be the reason a
// server does not start.
func TestMaybeOffer_AFailedCheckIsNotFatal(t *testing.T) {
	dir := t.TempDir()
	defer restoreSeams(t)
	latestRelease = func() (*release.Release, error) {
		return nil, errFake
	}
	var out bytes.Buffer
	r, err := MaybeOffer(dir, Options{Version: "v0.1.0-portable.1"}, &out, strings.NewReader(""))
	if err != nil || r != nil {
		t.Fatalf("MaybeOffer = (%v, %v), want (nil, nil): a failed check is a note, not an error", r, err)
	}
	if !strings.Contains(out.String(), "could not check for updates") {
		t.Errorf("a failed check said nothing useful:\n%s", out.String())
	}
}

// TestMaybeOffer_EOFDoesNotBlockOrInstall. The server path is the sharp case: reading EOF
// as "no" is survivable, installing on it would not be, and hanging would be worst.
func TestMaybeOffer_EOFDoesNotBlockOrInstall(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	defer restoreSeams(t)
	timeNow = func() time.Time { return now }
	latestRelease = func() (*release.Release, error) {
		return &release.Release{Version: "v9.9.9-portable.1", PublishedAt: now.Add(-48 * time.Hour)}, nil
	}
	var out bytes.Buffer
	r, err := MaybeOffer(dir, Options{Version: "v0.1.0-portable.1"}, &out, strings.NewReader(""))
	if err != nil || r != nil {
		t.Fatalf("MaybeOffer = (%v, %v), want (nil, nil) on EOF", r, err)
	}
	if !strings.Contains(out.String(), "nobody answered") {
		t.Errorf("EOF was not reported as nobody answering:\n%s", out.String())
	}
}

// TestOldBinaryName pins the name the user asked for, and the distinction from the
// updater's own ".old".
func TestOldBinaryName(t *testing.T) {
	if got := livenames.OldBinary("/x/cortex-portable"); got != "/x/cortex-portable-old" {
		t.Errorf("OldBinary = %q, want /x/cortex-portable-old", got)
	}
}

var errFake = &fakeErr{}

type fakeErr struct{}

func (*fakeErr) Error() string { return "no network\nsecond line that must not be printed" }

// TestAFailedCheckPrintsOneLine: the error above has two lines on purpose. A server start
// is not the place for a stack of network detail.
func TestAFailedCheckPrintsOneLine(t *testing.T) {
	if got := firstLine(errFake.Error()); strings.Contains(got, "second line") {
		t.Errorf("firstLine kept the rest: %q", got)
	}
}

func restoreSeams(t *testing.T) {
	t.Helper()
	timeNow = time.Now
	latestRelease = release.Latest
}
