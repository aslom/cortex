package e2e

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/aslom/cortex-portable/internal/release"
)

// fakeReleases serves what GitHub serves, so the updater's whole path — resolve,
// download, verify, extract, replace — runs with no network and no GitHub account.
//
// It implements the three things the updater reads, and deliberately in the shapes that
// matter rather than approximations:
//
//   - GET /<repo>/releases/latest answers 302 with a Location ending /releases/tag/<tag>,
//     because the updater reads the tag off the redirect WITHOUT following it (the
//     expensive-to-learn detail from cortex's installer: api.github.com's 60-per-hour
//     limit is shared behind a NAT).
//   - GET /repos/<repo>/releases/latest answers the API JSON, as the fallback.
//   - The asset and checksums.txt, with Last-Modified on the latter, which is what the
//     age rule measures.
type fakeReleases struct {
	srv      *httptest.Server
	latest   string
	tarballs map[string][]byte // tag -> tar.gz
	sums     map[string]string // tag -> checksums.txt body
	hits     map[string]int
}

func newFakeReleases(t *testing.T) *fakeReleases {
	t.Helper()
	f := &fakeReleases{
		tarballs: map[string][]byte{},
		sums:     map[string]string{},
		hits:     map[string]int{},
	}
	mux := http.NewServeMux()
	const repo = "aslom/cortex-portable"

	mux.HandleFunc("/"+repo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		f.hits["redirect"]++
		if f.latest == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Location", f.srv.URL+"/"+repo+"/releases/tag/"+release.TagPrefix+f.latest)
		w.WriteHeader(http.StatusFound)
	})
	mux.HandleFunc("/repos/"+repo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		f.hits["api"]++
		if f.latest == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("content-type", "application/json")
		fmt.Fprintf(w, `{"tag_name":%q}`, release.TagPrefix+f.latest)
	})
	mux.HandleFunc("/"+repo+"/releases/download/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/"+repo+"/releases/download/")
		tag, name, _ := strings.Cut(rest, "/")
		// The server is keyed by VERSION; the URL carries the prefixed tag.
		tag = strings.TrimPrefix(tag, release.TagPrefix)
		switch {
		case name == "checksums.txt":
			body, ok := f.sums[tag]
			if !ok {
				http.NotFound(w, r)
				return
			}
			// The age rule reads this header, so the fake must set it.
			w.Header().Set("Last-Modified", "Mon, 02 Jan 2006 15:04:05 GMT")
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			_, _ = w.Write([]byte(body))
		case strings.HasSuffix(name, ".tar.gz"):
			if _, ok := f.tarballs[tag]; !ok {
				http.NotFound(w, r)
				return
			}
			// REDIRECT, as GitHub does: release assets are served from
			// objects.githubusercontent.com. The first version of this fake handed the
			// bytes back directly, which made it simpler than reality in the one
			// dimension that mattered -- a single non-redirect-following HTTP client
			// passed every test here and failed on the first real download.
			f.hits["asset-redirect"]++
			w.Header().Set("Location", f.srv.URL+"/objects/"+tag+"/"+name)
			w.WriteHeader(http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	})
	// Where the asset redirect lands, standing in for objects.githubusercontent.com.
	mux.HandleFunc("/objects/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/objects/")
		tag, _, _ := strings.Cut(rest, "/")
		body, ok := f.tarballs[strings.TrimPrefix(tag, release.TagPrefix)]
		if !ok {
			http.NotFound(w, r)
			return
		}
		f.hits["asset"]++
		_, _ = w.Write(body)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// publish builds a release whose binary is a script reporting the given version, which
// is what the updater reads back with `version`.
func (f *fakeReleases) publish(t *testing.T, tag string, corrupt bool) {
	t.Helper()
	// A real executable, stamped with this tag. NOT a shell script: a script is not an
	// executable everywhere (this project's sandbox denies /bin/sh), and a fixture that
	// cannot exec makes the mechanism look broken when it is not. Stamping with
	// -ldflags -X is also how the real release build sets its version.
	body := buildFake(t, tag)
	_ = body
	var buf strings.Builder
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	hdr := &tar.Header{Name: "cortex-portable", Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	tgz := []byte(buf.String())
	f.tarballs[tag] = tgz

	sum := sha256.Sum256(tgz)
	hexSum := hex.EncodeToString(sum[:])
	if corrupt {
		// A checksum that will not match, to exercise the refusal.
		hexSum = strings.Repeat("0", 64)
	}
	name := fmt.Sprintf("cortex-portable_%s_%s_%s.tar.gz", tag, goos(), goarch())
	f.sums[tag] = hexSum + "  " + name + "\n"
	f.latest = tag
}

func goos() string   { return osName }
func goarch() string { return archName }

// updaterCmd builds the updater once per test binary and returns a configured command.
func updaterCmd(t *testing.T, bin, cwd string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(),
		"HOME="+decoyHome(t),
		// The one seam: an env var rather than a flag, because a flag that redirects
		// where a binary downloads itself from is a footgun on a real machine.
		"CORTEX_PORTABLE_RELEASE_BASE="+releaseBase,
		"CORTEX_PORTABLE_RELEASE_REPO=aslom/cortex-portable",
	)
	return cmd
}

var releaseBase string

// TestUpdater_TwoReleases walks the sequence the real thing will: a binary at v0.10.4,
// a newer release published, --check reporting it, the update applied, and then a
// second release on top of the first.
func TestUpdater_TwoReleases(t *testing.T) {
	binDir := t.TempDir()
	upd := build(t, "../../cmd/cortex-portable-updater", "cortex-portable-updater", binDir)

	f := newFakeReleases(t)
	releaseBase = f.srv.URL

	work := t.TempDir()
	target := filepath.Join(work, "cortex-portable")
	// The "installed" binary: the same shape the releases have.
	installFake(t, target, "v0.10.4-portable.1")

	// --- release one -------------------------------------------------------------
	f.publish(t, "v0.10.5-portable.1", false)

	// --check must report an update and exit 10, so a script can branch on the code.
	out, err := updaterCmd(t, upd, work, "--check").CombinedOutput()
	code := exitCode(err)
	if code != 10 {
		t.Fatalf("--check exited %d, want 10 (an update is available)\n%s", code, out)
	}
	for _, want := range []string{"installed  v0.10.4-portable.1", "available  v0.10.5-portable.1", "an update is available"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("--check output has no %q:\n%s", want, out)
		}
	}
	// --check changed nothing.
	if got := versionOf(t, target); got != "v0.10.4-portable.1" {
		t.Errorf("--check replaced the binary: it now reports %q", got)
	}

	// The age rule must refuse an unattended install of a release this new... except the
	// fake dates checksums.txt in 2006, so it is old enough. Prove the rule is wired by
	// refusing one with no date instead: see TestUpdater_RefusesWhenPublicationIsUnknown.
	out, err = updaterCmd(t, upd, work, "--yes").CombinedOutput()
	if err != nil {
		t.Fatalf("update failed: %v\n%s", err, out)
	}
	if got := versionOf(t, target); got != "v0.10.5-portable.1" {
		t.Fatalf("after the update the binary reports %q, want v0.10.5\n%s", got, out)
	}
	for _, want := range []string{"verified.", "installed", "now at v0.10.5"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("the update output has no %q:\n%s", want, out)
		}
	}
	// The backup is cleaned up by default.
	if _, serr := os.Stat(target + ".old"); serr == nil {
		t.Error("the .old backup was left behind without --keep-backup")
	}

	// Running it again is a no-op and says so.
	out, err = updaterCmd(t, upd, work, "--yes").CombinedOutput()
	if err != nil {
		t.Fatalf("a second run failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "already up to date") {
		t.Errorf("a second run did not report being up to date:\n%s", out)
	}

	// --- release two, which is the point of the test -----------------------------
	f.publish(t, "v0.10.5-portable.2", false)

	// The counter increments, which is why it is mandatory: with a bare v0.10.5 as the
	// first release, semver would sort v0.10.5-portable.2 BELOW it and a stock library
	// would refuse this update outright.
	out, err = updaterCmd(t, upd, work, "--yes").CombinedOutput()
	if err != nil {
		t.Fatalf("the second release did not install: %v\n%s", err, out)
	}
	if got := versionOf(t, target); got != "v0.10.5-portable.2" {
		t.Fatalf("after the second update the binary reports %q, want v0.10.5-portable.2.\n"+
			"The counter must order upward; see internal/version.\n%s", got, out)
	}

	// --- and backwards, which only --ref allows ----------------------------------
	out, err = updaterCmd(t, upd, work, "--yes", "--ref", "v0.10.5-portable.1").CombinedOutput()
	if err != nil {
		t.Fatalf("--ref to an older release failed: %v\n%s", err, out)
	}
	if got := versionOf(t, target); got != "v0.10.5-portable.1" {
		t.Errorf("--ref v0.10.5 left the binary at %q", got)
	}
}

// TestUpdater_RefusesACorruptDownload. The checksum is the only thing standing between
// a tampered or truncated download and your PATH.
func TestUpdater_RefusesACorruptDownload(t *testing.T) {
	binDir := t.TempDir()
	upd := build(t, "../../cmd/cortex-portable-updater", "cortex-portable-updater", binDir)
	f := newFakeReleases(t)
	releaseBase = f.srv.URL
	f.publish(t, "v0.10.9-portable.1", true) // checksums.txt lists the wrong hash

	work := t.TempDir()
	target := filepath.Join(work, "cortex-portable")
	installFake(t, target, "v0.10.4-portable.1")

	out, err := updaterCmd(t, upd, work, "--yes").CombinedOutput()
	if err == nil {
		t.Fatalf("the updater accepted a download whose checksum did not match:\n%s", out)
	}
	if !strings.Contains(string(out), "does not match its checksum") {
		t.Errorf("the refusal does not name the problem:\n%s", out)
	}
	// Untouched: the refusal happens before anything is replaced.
	if got := versionOf(t, target); got != "v0.10.4-portable.1" {
		t.Errorf("the binary was replaced despite the checksum failure: %q", got)
	}
	if _, serr := os.Stat(target + ".old"); serr == nil {
		t.Error("a backup was created although nothing was installed")
	}
}

// TestUpdater_UsesTheRedirectNotTheAPI. The redirect is tried first on purpose: the API
// allows 60 unauthenticated requests an hour per IP, shared behind a NAT, and exhausting
// it is what broke cortex's documented one-liner install.
func TestUpdater_UsesTheRedirectNotTheAPI(t *testing.T) {
	binDir := t.TempDir()
	upd := build(t, "../../cmd/cortex-portable-updater", "cortex-portable-updater", binDir)
	f := newFakeReleases(t)
	releaseBase = f.srv.URL
	f.publish(t, "v0.10.6-portable.1", false)

	work := t.TempDir()
	installFake(t, filepath.Join(work, "cortex-portable"), "v0.10.4-portable.1")
	if out, err := updaterCmd(t, upd, work, "--check").CombinedOutput(); exitCode(err) != 10 {
		t.Fatalf("--check exited %d:\n%s", exitCode(err), out)
	}
	if f.hits["redirect"] == 0 {
		t.Error("the redirect was never used; it must be tried before the rate-limited API")
	}
	if f.hits["api"] != 0 {
		t.Errorf("the API was called %d time(s) although the redirect answered; that is the "+
			"rate limit this ordering exists to avoid", f.hits["api"])
	}
}

func versionOf(t *testing.T, path string) string {
	t.Helper()
	out, err := exec.Command(path, "version").Output()
	if err != nil {
		t.Fatalf("%s version: %v", path, err)
	}
	return strings.TrimSpace(strings.TrimPrefix(strings.SplitN(string(out), "\n", 2)[0], "cortex-portable "))
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if ok := asExitError(err, &ee); ok {
		return ee.ExitCode()
	}
	return -1
}

// asExitError is errors.As, spelled out so this file needs no extra import beyond what
// it already uses.
func asExitError(err error, target **exec.ExitError) bool {
	if ee, ok := err.(*exec.ExitError); ok {
		*target = ee
		return true
	}
	return false
}

// osName and archName are runtime.GOOS/GOARCH, named here so the asset-name helper
// reads the same way the updater's does.
var (
	osName   = runtime.GOOS
	archName = runtime.GOARCH
)

// buildFake compiles test/fakebin stamped with tag and returns its bytes.
//
// Cached per tag per test binary: the same release is published in more than one test,
// and a Go build is the slowest thing in this file.
func buildFake(t *testing.T, tag string) []byte {
	t.Helper()
	fakeMu.Lock()
	defer fakeMu.Unlock()
	if b, ok := fakeCache[tag]; ok {
		return b
	}
	out := filepath.Join(t.TempDir(), "fakebin")
	cmd := exec.Command("go", "build", "-ldflags", "-X main.v="+tag, "-o", out, "../fakebin")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the fake release binary for %s: %v\n%s", tag, err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if fakeCache == nil {
		fakeCache = map[string][]byte{}
	}
	fakeCache[tag] = b
	return b
}

// installFake writes a stamped fake binary at path, as the "already installed" one.
func installFake(t *testing.T, path, tag string) {
	t.Helper()
	if err := os.WriteFile(path, buildFake(t, tag), 0o755); err != nil {
		t.Fatal(err)
	}
}

var (
	fakeMu    sync.Mutex
	fakeCache map[string][]byte
)

// TestFakeServerRedirectsAssets guards the fixture itself: if this fake ever stops
// redirecting, it stops testing the thing that broke in production.
func TestFakeServerRedirectsAssets(t *testing.T) {
	f := newFakeReleases(t)
	f.publish(t, "v0.10.7-portable.1", false)
	if f.hits["asset-redirect"] != 0 {
		t.Fatal("precondition")
	}
	rel, err := release.Pinned("v0.10.7-portable.1")
	if err != nil {
		t.Fatal(err)
	}
	// Pinned uses the package-level bases, which the subprocess tests set by env var;
	// in-process they are the defaults, so point them here.
	oldG, oldA, oldR := release.GitHubBase, release.APIBase, release.Repo
	release.GitHubBase, release.APIBase, release.Repo = f.srv.URL, f.srv.URL, "aslom/cortex-portable"
	t.Cleanup(func() { release.GitHubBase, release.APIBase, release.Repo = oldG, oldA, oldR })
	rel, err = release.Pinned("v0.10.7-portable.1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rel.Download(t.TempDir(), release.BinaryPortable); err != nil {
		t.Fatalf("downloading through a redirect failed: %v", err)
	}
	if f.hits["asset-redirect"] == 0 {
		t.Error("the asset was served without a redirect; this fake must mirror GitHub, which " +
			"redirects release assets to objects.githubusercontent.com")
	}
	if f.hits["asset"] == 0 {
		t.Error("the redirect was never followed")
	}
}
