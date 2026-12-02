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
	// undated tags serve checksums.txt with NO Last-Modified, which is what makes the
	// age rule inapplicable rather than satisfied. See publishUndated.
	undated map[string]bool
	// order is publication order, newest last, for the list endpoint.
	order []string
	hits  map[string]int
}

func newFakeReleases(t *testing.T) *fakeReleases {
	t.Helper()
	f := &fakeReleases{
		tarballs: map[string][]byte{},
		sums:     map[string]string{},
		undated:  map[string]bool{},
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
	// GET /repos/<repo>/releases -- what --list reads. Registered alongside the
	// /latest route: ServeMux matches the LONGEST pattern, so /releases/latest still
	// wins over this one and the two cannot shadow each other.
	mux.HandleFunc("/repos/"+repo+"/releases", func(w http.ResponseWriter, r *http.Request) {
		f.hits["list"]++
		w.Header().Set("content-type", "application/json")
		// Newest first, as GitHub returns them.
		fmt.Fprint(w, "[")
		for i := len(f.order) - 1; i >= 0; i-- {
			tag := f.order[i]
			if i != len(f.order)-1 {
				fmt.Fprint(w, ",")
			}
			name := fmt.Sprintf("cortex-portable_%s_%s_%s.tar.gz", tag, goos(), goarch())
			fmt.Fprintf(w, `{"tag_name":%q,"published_at":"2024-03-04T05:06:07Z","draft":false,`+
				`"prerelease":false,"assets":[{"name":%q},{"name":"checksums.txt"}]}`,
				release.TagPrefix+tag, name)
		}
		// A tag that is NOT a portable release, which the real repository is full of:
		// cortex-portable lives in a fork of rossoctl/cortex, so upstream's own tags are
		// here too. List must drop it rather than offer something --to would refuse.
		fmt.Fprint(w, `,{"tag_name":"v0.11.0","published_at":"2024-01-01T00:00:00Z",`+
			`"draft":false,"prerelease":false,"assets":[]}`)
		// And a draft, which has no downloadable assets at all.
		fmt.Fprint(w, `,{"tag_name":"portable-v9.9.9-portable.1","published_at":null,`+
			`"draft":true,"prerelease":false,"assets":[]}`)
		fmt.Fprint(w, "]")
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
			// The age rule reads this header, so the fake must set it -- except where a
			// test is about its ABSENCE, which is a different outcome from "too new".
			if !f.undated[tag] {
				w.Header().Set("Last-Modified", "Mon, 02 Jan 2006 15:04:05 GMT")
			}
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
	f.order = append(f.order, tag)
}

// publishUndated publishes a release whose checksums.txt carries no Last-Modified.
//
// That is not a contrived case: it is what a release serves while its assets are still
// uploading, and what any mirror that drops the header serves forever. The rule under
// test is that unknown is NOT read as "old enough", because that reading would turn a
// missing header into an instant unattended install of a release minutes old.
func (f *fakeReleases) publishUndated(t *testing.T, tag string) {
	t.Helper()
	f.publish(t, tag, false)
	f.undated[tag] = true
}

func goos() string   { return osName }
func goarch() string { return archName }

// updateCmd returns `<bin> update <args...>` configured against the fake releases.
//
// `update` is a subcommand rather than a second binary: see cmd/cortex-portable/update.go
// for why the split went away. For this suite the consequence is that bin is a real
// cortex-portable, and the binary it REPLACES is a stamped fake in another directory --
// so a test still proves the whole path without the test binary updating itself.
func updateCmd(t *testing.T, bin, cwd string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(bin, append([]string{"update"}, args...)...)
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

// TestUpdate_TwoReleases walks the sequence the real thing will: a binary at v0.10.4,
// a newer release published, --check reporting it, the update applied, and then a
// second release on top of the first.
func TestUpdate_TwoReleases(t *testing.T) {
	binDir := t.TempDir()
	bin := build(t, "../../cmd/cortex-portable", "cortex-portable", binDir)

	f := newFakeReleases(t)
	releaseBase = f.srv.URL

	work := t.TempDir()
	target := filepath.Join(work, "cortex-portable")
	// The "installed" binary: the same shape the releases have.
	installFake(t, target, "v0.10.4-portable.1")

	// --- release one -------------------------------------------------------------
	f.publish(t, "v0.10.5-portable.1", false)

	// --check must report an update and exit 10, so a script can branch on the code.
	out, err := updateCmd(t, bin, work, "--check").CombinedOutput()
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
	// refusing one with no date instead: see TestUpdate_RefusesWhenPublicationIsUnknown.
	out, err = updateCmd(t, bin, work, "--yes").CombinedOutput()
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
	out, err = updateCmd(t, bin, work, "--yes").CombinedOutput()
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
	out, err = updateCmd(t, bin, work, "--yes").CombinedOutput()
	if err != nil {
		t.Fatalf("the second release did not install: %v\n%s", err, out)
	}
	if got := versionOf(t, target); got != "v0.10.5-portable.2" {
		t.Fatalf("after the second update the binary reports %q, want v0.10.5-portable.2.\n"+
			"The counter must order upward; see internal/version.\n%s", got, out)
	}

	// --- and backwards, which only --to allows -----------------------------------
	out, err = updateCmd(t, bin, work, "--yes", "--to", "v0.10.5-portable.1").CombinedOutput()
	if err != nil {
		t.Fatalf("--to an older release failed: %v\n%s", err, out)
	}
	if got := versionOf(t, target); got != "v0.10.5-portable.1" {
		t.Errorf("--to v0.10.5-portable.1 left the binary at %q", got)
	}

	// --ref is the spelling the separate updater used, kept as a synonym so that a
	// command somebody has in shell history or a script still works. Proven, not
	// assumed: a synonym nobody exercises is a synonym that quietly stops working.
	out, err = updateCmd(t, bin, work, "--yes", "--ref", "v0.10.5-portable.2").CombinedOutput()
	if err != nil {
		t.Fatalf("--ref, the old spelling of --to, failed: %v\n%s", err, out)
	}
	if got := versionOf(t, target); got != "v0.10.5-portable.2" {
		t.Errorf("--ref v0.10.5-portable.2 left the binary at %q", got)
	}

	// Both at once is a contradiction and must be refused rather than resolved: picking
	// one would make the other look as though it had been honoured.
	out, err = updateCmd(t, bin, work, "--yes", "--to", "v0.10.5-portable.1", "--latest").CombinedOutput()
	if exitCode(err) != 2 {
		t.Errorf("--to with --latest exited %d, want 2 (a usage error)\n%s", exitCode(err), out)
	}
	if !strings.Contains(string(out), "contradict") {
		t.Errorf("the refusal does not say the two flags contradict each other:\n%s", out)
	}
}

// TestUpdate_RefusesACorruptDownload. The checksum is the only thing standing between
// a tampered or truncated download and your PATH.
func TestUpdate_RefusesACorruptDownload(t *testing.T) {
	binDir := t.TempDir()
	bin := build(t, "../../cmd/cortex-portable", "cortex-portable", binDir)
	f := newFakeReleases(t)
	releaseBase = f.srv.URL
	f.publish(t, "v0.10.9-portable.1", true) // checksums.txt lists the wrong hash

	work := t.TempDir()
	target := filepath.Join(work, "cortex-portable")
	installFake(t, target, "v0.10.4-portable.1")

	out, err := updateCmd(t, bin, work, "--yes").CombinedOutput()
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

// TestUpdate_UsesTheRedirectNotTheAPI. The redirect is tried first on purpose: the API
// allows 60 unauthenticated requests an hour per IP, shared behind a NAT, and exhausting
// it is what broke cortex's documented one-liner install.
func TestUpdate_UsesTheRedirectNotTheAPI(t *testing.T) {
	binDir := t.TempDir()
	bin := build(t, "../../cmd/cortex-portable", "cortex-portable", binDir)
	f := newFakeReleases(t)
	releaseBase = f.srv.URL
	f.publish(t, "v0.10.6-portable.1", false)

	work := t.TempDir()
	installFake(t, filepath.Join(work, "cortex-portable"), "v0.10.4-portable.1")
	if out, err := updateCmd(t, bin, work, "--check").CombinedOutput(); exitCode(err) != 10 {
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

// TestUpdate_RefusesWhenPublicationIsUnknown.
//
// This test is named in a comment in TestUpdate_TwoReleases and did not exist: the
// comment explained that the fixture dates its releases in 2006, so the age rule is
// satisfied rather than exercised there, and pointed at a test for the absence case
// that was never written. It is written now.
//
// The rule: a release whose checksums.txt carries no Last-Modified has an UNKNOWN age,
// and unknown is not "old enough". Reading it as old enough would turn a missing header
// -- which is what a release serves while its assets are still uploading -- into an
// instant unattended install of a release minutes old.
func TestUpdate_RefusesWhenPublicationIsUnknown(t *testing.T) {
	binDir := t.TempDir()
	bin := build(t, "../../cmd/cortex-portable", "cortex-portable", binDir)
	f := newFakeReleases(t)
	releaseBase = f.srv.URL
	f.publishUndated(t, "v0.10.8-portable.1")

	work := t.TempDir()
	target := filepath.Join(work, "cortex-portable")
	installFake(t, target, "v0.10.4-portable.1")

	// --yes is what makes this run UNATTENDED, which is the only case the age rule
	// governs: a person reading a plan that prints the release's age is not a machine
	// taking a release nobody has had time to withdraw.
	out, err := updateCmd(t, bin, work, "--yes").CombinedOutput()
	if exitCode(err) != 1 {
		t.Fatalf("an unattended update of an undated release exited %d, want 1\n%s", exitCode(err), out)
	}
	if !strings.Contains(string(out), "does not say when it was published") {
		t.Errorf("the refusal does not name the reason:\n%s", out)
	}
	if got := versionOf(t, target); got != "v0.10.4-portable.1" {
		t.Errorf("the binary was replaced despite the refusal: %q", got)
	}

	// --min-age 0 is the documented way through, and the refusal names it. A suggested
	// command that does not work is worse than no suggestion, so it is run here.
	out, err = updateCmd(t, bin, work, "--yes", "--min-age", "0").CombinedOutput()
	if err != nil {
		t.Fatalf("--min-age 0, which the refusal above tells the user to pass, failed: %v\n%s", err, out)
	}
	if got := versionOf(t, target); got != "v0.10.8-portable.1" {
		t.Errorf("--min-age 0 did not install the release: the binary reports %q", got)
	}
}

// TestUpdate_ListsOnlyPortableReleases.
//
// --list is the one thing here that needs GitHub's API rather than a plain download,
// because /releases/latest's redirect names exactly one tag and there is no redirect
// that names all of them. What it must not do is offer something `--to` would refuse:
// cortex-portable lives in a directory inside a FORK of rossoctl/cortex, so upstream's
// own tags are in the same repository, and drafts have no downloadable assets at all.
func TestUpdate_ListsOnlyPortableReleases(t *testing.T) {
	binDir := t.TempDir()
	bin := build(t, "../../cmd/cortex-portable", "cortex-portable", binDir)
	f := newFakeReleases(t)
	releaseBase = f.srv.URL
	f.publish(t, "v0.10.5-portable.1", false)
	f.publish(t, "v0.10.5-portable.2", false)

	work := t.TempDir()
	installFake(t, filepath.Join(work, "cortex-portable"), "v0.10.5-portable.1")

	out, err := updateCmd(t, bin, work, "--list").CombinedOutput()
	if err != nil {
		t.Fatalf("--list failed: %v\n%s", err, out)
	}
	got := string(out)
	for _, want := range []string{"v0.10.5-portable.1", "v0.10.5-portable.2", "2024-03-04"} {
		if !strings.Contains(got, want) {
			t.Errorf("--list does not show %q:\n%s", want, got)
		}
	}
	// Upstream's own tag, which this cannot install.
	if strings.Contains(got, "v0.11.0") {
		t.Errorf("--list offers v0.11.0, which is an upstream cortex tag and not a portable "+
			"release; --to would refuse it:\n%s", got)
	}
	// The draft, which has no assets.
	if strings.Contains(got, "v9.9.9") {
		t.Errorf("--list offers a draft release, which has nothing to download:\n%s", got)
	}
	// Newest first, as the API returns them and as a reader expects.
	if i, j := strings.Index(got, "portable.2"), strings.Index(got, "portable.1"); i > j {
		t.Errorf("--list puts portable.2 after portable.1; it must be newest first:\n%s", got)
	}

	// Read-only, and that is a promise worth holding structurally: --list with a flag
	// that only describes a change has asked for two different things.
	out, err = updateCmd(t, bin, work, "--list", "--yes").CombinedOutput()
	if exitCode(err) != 2 {
		t.Errorf("--list --yes exited %d, want 2: --list changes nothing, so --yes has nothing "+
			"to approve\n%s", exitCode(err), out)
	}
}

// TestUpdate_PrunesKeptBinaries covers the cleanup that replaced --prune-old.
//
// Three names are kept by three different things -- `run` replacing itself in place,
// `update --keep-backup`, and the separate updater's own --self-update -- and the last
// of those no longer exists but its files are still on the machines that used it. A
// cleanup command that ignores the files left by the version it replaced is not a
// cleanup, so all three are matched.
func TestUpdate_PrunesKeptBinaries(t *testing.T) {
	binDir := t.TempDir()
	bin := build(t, "../../cmd/cortex-portable", "cortex-portable", binDir)
	work := t.TempDir()
	target := filepath.Join(work, "cortex-portable")
	installFake(t, target, "v0.10.4-portable.1")

	kept := []string{
		target + "-old",                    // run, replacing itself
		target + ".old",                    // update --keep-backup
		target + "-old-v0.10.4-portable.1", // the separate updater's --self-update
	}
	for _, k := range kept {
		if err := os.WriteFile(k, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// A neighbour that must survive: this deletes by exact name and by one glob, not by
	// "anything that looks old".
	bystander := filepath.Join(work, "cortex-portable-notes.old.txt")
	if err := os.WriteFile(bystander, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := updateCmd(t, bin, work, "--prune-old").CombinedOutput()
	if err != nil {
		t.Fatalf("--prune-old failed: %v\n%s", err, out)
	}
	for _, k := range kept {
		if _, serr := os.Stat(k); serr == nil {
			t.Errorf("--prune-old left %s behind", filepath.Base(k))
		}
		if !strings.Contains(string(out), filepath.Base(k)) {
			t.Errorf("--prune-old did not report removing %s:\n%s", filepath.Base(k), out)
		}
	}
	if _, serr := os.Stat(bystander); serr != nil {
		t.Errorf("--prune-old deleted %s, which it does not own", filepath.Base(bystander))
	}
	if _, serr := os.Stat(target); serr != nil {
		t.Error("--prune-old deleted the binary itself")
	}
	// Idempotent, and says so rather than failing.
	out, err = updateCmd(t, bin, work, "--prune-old").CombinedOutput()
	if err != nil {
		t.Fatalf("a second --prune-old failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "no kept copies") {
		t.Errorf("a second --prune-old does not say there was nothing to do:\n%s", out)
	}
}

// TestUpdate_SelfUpdateIsAnsweredNotRejected.
//
// --self-update was a flag on the separate binary, and the people most likely to type it
// are the ones who used that binary. "unknown flag" is true and useless: their question
// no longer has a subject, because updating cortex-portable IS updating the updater now.
// Saying that is the difference between a dead end and an answer.
func TestUpdate_SelfUpdateIsAnsweredNotRejected(t *testing.T) {
	binDir := t.TempDir()
	bin := build(t, "../../cmd/cortex-portable", "cortex-portable", binDir)
	work := t.TempDir()
	installFake(t, filepath.Join(work, "cortex-portable"), "v0.10.4-portable.1")

	out, err := updateCmd(t, bin, work, "--self-update", "--yes").CombinedOutput()
	if exitCode(err) != 2 {
		t.Fatalf("--self-update exited %d, want 2\n%s", exitCode(err), out)
	}
	got := string(out)
	// Not the generic suggestion, and not a lie: it must say the flag is gone AND that
	// nothing is missing.
	for _, want := range []string{"no --self-update", "nothing is missing", "update"} {
		if !strings.Contains(got, want) {
			t.Errorf("the answer to --self-update does not contain %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "did you mean") {
		t.Errorf("--self-update got a spelling suggestion rather than an explanation:\n%s", got)
	}
}

// TestUpdate_ListSaysWhenTheNewestReleaseIsMissingFromIt.
//
// The two endpoints disagree, and for a while. Measured against real GitHub on a release
// published 70 minutes earlier: /releases/latest redirected to it and the single-release
// API endpoint returned it with draft=false and five assets, while the releases LIST
// endpoint omitted it entirely -- with a cache-buster, against a 60-second max-age.
//
// That is the exact moment somebody runs --list: just after cutting a release, to check it
// is there. A silently missing row reads as a broken release or a broken command, so the
// command has to say which it is. The fake reproduces the split by publishing a release
// (which sets f.latest, the redirect) and then removing it from f.order (the list).
func TestUpdate_ListSaysWhenTheNewestReleaseIsMissingFromIt(t *testing.T) {
	binDir := t.TempDir()
	bin := build(t, "../../cmd/cortex-portable", "cortex-portable", binDir)
	f := newFakeReleases(t)
	releaseBase = f.srv.URL
	f.publish(t, "v0.10.5-portable.1", false)
	f.publish(t, "v0.10.5-portable.2", false)
	// Published, so the redirect names it -- but not in the list, as GitHub's was not.
	f.order = f.order[:len(f.order)-1]

	work := t.TempDir()
	installFake(t, filepath.Join(work, "cortex-portable"), "v0.10.5-portable.1")

	out, err := updateCmd(t, bin, work, "--list").CombinedOutput()
	if err != nil {
		t.Fatalf("--list failed: %v\n%s", err, out)
	}
	got := string(out)
	if !strings.Contains(got, "missing from the list above") {
		t.Errorf("--list did not say that the newest release is absent from it, so a release "+
			"that exists reads as one that does not:\n%s", got)
	}
	if !strings.Contains(got, "v0.10.5-portable.2") {
		t.Errorf("--list did not name the release it could not show:\n%s", got)
	}

	// And the note must NOT appear when the two agree, or it becomes noise that teaches
	// people to ignore it.
	f.order = append(f.order, "v0.10.5-portable.2")
	out, err = updateCmd(t, bin, work, "--list").CombinedOutput()
	if err != nil {
		t.Fatalf("--list failed: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "missing from the list above") {
		t.Errorf("--list warned about a stale list when the newest release WAS listed:\n%s", out)
	}
}
