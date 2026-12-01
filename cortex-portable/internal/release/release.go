// Package release resolves and downloads cortex-portable releases.
//
// It is the half of the updater that talks to the network, kept separate from the half
// that replaces files so each can be tested on its own.
//
// # Resolving "latest" uses two sources, and that is not redundancy
//
// Copied from cortex's own installer, including the reason, which was paid for:
// api.github.com allows 60 unauthenticated requests per hour PER IP, shared by everyone
// behind one NAT, and exhausting it broke the documented one-liner install and told
// people to go find a version by hand. So the redirect goes first — GET
// /releases/latest WITHOUT following it, because the redirect TARGET carries the tag and
// the page behind it is never needed — and the API is the fallback.
//
// A shape check is the backstop: each source yields a tag or nothing, and reaching the
// end empty means neither answered (an error page, a rate-limit body, a schema change),
// so this fails with advice rather than building a download URL out of garbage.
//
// # What verification proves
//
// SHA-256 against the release's checksums.txt, which is served by the same host as the
// artifact. That proves the download was not CORRUPTED; it does not prove PROVENANCE,
// because anyone who can publish a release satisfies it. cortex's installer has the same
// property. Closing it needs a signature over the checksums, which is a release-process
// change rather than something this code can do alone.
package release

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Repo is where releases come from: owner/name on GitHub.
//
// It is the REPOSITORY, not the module path, and the two differ here. cortex-portable is
// a directory inside a fork of rossoctl/cortex rather than a repository of its own —
// that is what lets it add no file outside its own directory — so its releases are
// published on that fork. Defaulting this to the module path produced a 404 against a
// repository that does not exist, which is the kind of mistake that only shows up when
// somebody runs the thing.
//
// Override at build time for a different fork:
//
//	go build -ldflags "-X github.com/aslom/cortex-portable/internal/release.Repo=you/cortex"
//
// GitHubBase and APIBase are vars for the end-to-end test, which stands up a local
// server rather than reaching GitHub.
var (
	Repo       = "aslom/cortex"
	GitHubBase = "https://github.com"
	APIBase    = "https://api.github.com"
)

// init lets the end-to-end test point every URL at a local server. An environment
// variable rather than a flag: a flag that redirects where a binary downloads itself
// from is a footgun on a real machine, and this is only ever set by the test.
func init() {
	if v := os.Getenv("CORTEX_PORTABLE_RELEASE_BASE"); v != "" {
		GitHubBase, APIBase = v, v
	}
	if v := os.Getenv("CORTEX_PORTABLE_RELEASE_REPO"); v != "" {
		Repo = v
	}
}

// TagPrefix prefixes every portable git tag.
//
// This was removed once and is back for a different and better reason. The first reason
// was a version collision with upstream's own v0.10.4 tag, which the mandatory counter
// solved on its own. The reason it returned is WORKFLOW collision: upstream cortex's
// build.yaml and release-binaries.yaml both trigger on `tags: ['v*']`, so pushing
// v0.10.4-portable.1 set off the entire cortex release machinery — multi-arch container
// images and a full binary release — for a change to one subdirectory. Measured: two
// such runs still going after six minutes, and the portable release never built at all.
//
// So the git tag is "portable-v0.10.4-portable.1" and the version is
// "v0.10.4-portable.1". It looks redundant and it is: the prefix answers GitHub's tag
// filters, and the suffix is what makes releases orderable.
const TagPrefix = "portable-"

// versionRE is the shape check, applied to the version after the prefix is stripped.
// Reaching the end of resolution without matching it means no source answered usefully,
// which must fail rather than produce a URL.
//
// The counter is required, because the version scheme always carries one (see
// internal/version): a tag without it is not a portable release of ours.
var versionRE = regexp.MustCompile(`^v\d+\.\d+\.\d+(?:-[0-9A-Za-z.\-]+)?[-.]portable\.\d+$`)

// SplitRef turns either spelling into both, so --ref accepts the version a person reads
// off a binary as readily as the tag they see on GitHub.
func SplitRef(ref string) (tag, version string) {
	v := strings.TrimPrefix(strings.TrimSpace(ref), TagPrefix)
	return TagPrefix + v, v
}

// Release is what was resolved.
type Release struct {
	// Version is what the binary reports and what Compare orders: "v0.10.4-portable.1".
	Version string
	// Tag is the git tag the release lives under: "portable-v0.10.4-portable.1". See
	// TagPrefix for why they differ.
	Tag         string
	PublishedAt time.Time
	// AssetURL and ChecksumsURL are where this platform's tarball and the release's
	// checksums.txt live.
	AssetURL     string
	ChecksumsURL string
	AssetName    string
}

// TWO clients, because this package makes two kinds of request with opposite needs —
// and using one for both was a bug that only a real GitHub could expose.
//
// resolveClient must NOT follow redirects: the tag is in the Location header of
// /releases/latest, and following it fetches an HTML page nobody needs.
//
// fetchClient MUST follow them: GitHub serves release assets by redirecting to
// objects.githubusercontent.com, so a non-following client sees 302 and nothing else.
// With one shared non-following client, `--check` worked (it only reads the redirect)
// while every actual download failed with "answered HTTP 302". The end-to-end test did
// not catch it either, because its local server hands assets back directly — a fake that
// is simpler than the real thing in exactly the dimension that mattered.
var (
	resolveClient = &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	fetchClient = &http.Client{Timeout: 2 * time.Minute}
)

// AssetName is the per-platform tarball name, in the same shape cortex's own releases
// use: <name>_<version>_<os>_<arch>.tar.gz.
func AssetName(version string) string {
	return fmt.Sprintf("cortex-portable_%s_%s_%s.tar.gz", version, runtime.GOOS, runtime.GOARCH)
}

// Latest resolves the newest release.
//
// Both sources' failures are REPORTED, not guessed at. An earlier version swallowed them
// and offered "that is usually a rate limit", which was wrong the first time it mattered:
// the real cause was an HTTPS_PROXY left in the shell by `cortex-portable env`, pointing
// at a proxy that was no longer running, so every request failed with connection
// refused. The message named a rate limit and sent the reader in the wrong direction.
// A diagnostic that guesses is worse than one that quotes.
func Latest() (*Release, error) {
	raw, redirectErr := tagFromRedirect()
	if raw == "" {
		var apiErr error
		raw, apiErr = tagFromAPI()
		if apiErr != nil {
			redirectErr = fmt.Errorf("%w; and %w", redirectErr, apiErr)
		}
	}
	_, version := SplitRef(raw)
	if !versionRE.MatchString(version) {
		var b strings.Builder
		fmt.Fprintf(&b, "could not work out the newest release of %s.\n\n", Repo)
		if redirectErr != nil {
			fmt.Fprintf(&b, "  what happened:\n    %v\n\n", redirectErr)
		} else if raw != "" {
			fmt.Fprintf(&b, "  %s answered with the tag %q, which is not a portable release: they\n"+
				"  carry a counter, as vX.Y.Z-portable.N.\n\n", Repo, raw)
		} else {
			fmt.Fprintf(&b, "  Both sources answered, and neither named a release. %s may have none "+
				"yet.\n\n", Repo)
		}
		// The two causes worth naming, because they are the two that actually happen and
		// they need opposite responses.
		if proxy := proxyInEnv(); proxy != "" {
			fmt.Fprintf(&b, "  NOTE: %s is set in this shell. If that proxy is not running, every\n"+
				"  request above failed before reaching GitHub -- `cortex-portable env` sets those\n"+
				"  variables, and they outlive the server. Unset them and try again:\n"+
				"      unset HTTP_PROXY HTTPS_PROXY http_proxy https_proxy\n\n", proxy)
		}
		fmt.Fprintf(&b, "  Otherwise: a rate limit (the API allows 60 requests an hour per IP, shared\n"+
			"  behind a NAT), no network, or no releases yet. Pass --ref vX.Y.Z-portable.N to name\n"+
			"  a release.")
		return nil, errors.New(b.String())
	}
	return Pinned(version)
}

// proxyInEnv names a proxy variable that is set, or "".
//
// Checked because this is the failure that actually happened: `cortex-portable env`
// exports HTTPS_PROXY for the agent's benefit, those variables outlive the server that
// justified them, and every later HTTPS call in that shell then fails with connection
// refused -- including this updater's.
func proxyInEnv() string {
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if v := os.Getenv(k); v != "" {
			return k + "=" + v
		}
	}
	return ""
}

// Pinned builds a Release for a named tag, without resolving anything.
func Pinned(ref string) (*Release, error) {
	tag, version := SplitRef(ref)
	if !versionRE.MatchString(version) {
		return nil, fmt.Errorf("%q does not look like a portable release. They are named after "+
			"the upstream Cortex they carry, with a counter that is always present: "+
			"vX.Y.Z-portable.N (the git tag adds a %q prefix)", ref, TagPrefix)
	}
	base := fmt.Sprintf("%s/%s/releases/download/%s", GitHubBase, Repo, tag)
	r := &Release{
		Version:      version,
		Tag:          tag,
		AssetName:    AssetName(version),
		AssetURL:     base + "/" + AssetName(version),
		ChecksumsURL: base + "/checksums.txt",
	}
	// The publication time comes from checksums.txt's own Last-Modified, which is what
	// cortex's installer uses for the same purpose: it is the moment the release became
	// complete, rather than when the tag was created.
	r.PublishedAt = lastModified(r.ChecksumsURL)
	return r, nil
}

// tagFromRedirect reads the tag off where /releases/latest redirects, and says why when
// it cannot.
func tagFromRedirect() (string, error) {
	url := GitHubBase + "/" + Repo + "/releases/latest"
	resp, err := resolveClient.Get(url) //nolint:noctx // bounded by resolveClient.Timeout
	if err != nil {
		return "", fmt.Errorf("GET %s: %w", url, err)
	}
	defer drain(resp)
	loc := resp.Header.Get("Location")
	if loc == "" {
		return "", fmt.Errorf("GET %s answered HTTP %d with no Location header", url, resp.StatusCode)
	}
	// .../releases/tag/<tag> — and only a tag page counts.
	i := strings.LastIndex(loc, "/releases/tag/")
	if i < 0 {
		return "", fmt.Errorf("GET %s redirected to %s, which is not a tag page (a repository "+
			"with no releases redirects to its releases index)", url, loc)
	}
	return loc[i+len("/releases/tag/"):], nil
}

// tagFromAPI is the fallback, and the one with the rate limit.
func tagFromAPI() (string, error) {
	url := APIBase + "/repos/" + Repo + "/releases/latest"
	resp, err := resolveClient.Get(url) //nolint:noctx // bounded by resolveClient.Timeout
	if err != nil {
		return "", fmt.Errorf("GET %s: %w", url, err)
	}
	defer drain(resp)
	if resp.StatusCode != http.StatusOK {
		// 403 with this header is the rate limit specifically, which is worth naming
		// rather than leaving as a status code.
		if remaining := resp.Header.Get("X-RateLimit-Remaining"); remaining == "0" {
			return "", fmt.Errorf("GET %s answered HTTP %d: the API rate limit is exhausted for "+
				"this IP (resets at %s)", url, resp.StatusCode, resp.Header.Get("X-RateLimit-Reset"))
		}
		return "", fmt.Errorf("GET %s answered HTTP %d", url, resp.StatusCode)
	}
	var body struct {
		TagName string `json:"tag_name"`
	}
	if derr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); derr != nil {
		return "", fmt.Errorf("GET %s returned a body that is not readable as a release: %w", url, derr)
	}
	return body.TagName, nil
}

// lastModified returns the Last-Modified of url, or the zero time.
//
// Zero means "unknown", and callers must treat that as "cannot apply the age rule"
// rather than as "published at the epoch, so old enough" — the second reading would
// turn a missing header into an instant install of a release minutes old.
func lastModified(url string) time.Time {
	req, err := http.NewRequest(http.MethodHead, url, nil) //nolint:noctx // bounded by client.Timeout
	if err != nil {
		return time.Time{}
	}
	resp, err := fetchClient.Do(req)
	if err != nil {
		return time.Time{}
	}
	defer drain(resp)
	t, err := http.ParseTime(resp.Header.Get("Last-Modified"))
	if err != nil {
		return time.Time{}
	}
	return t
}

// Download fetches the release's asset into dir, verifies it against the release's
// checksums.txt, extracts binaryName from it, and returns that file's path.
//
// binaryName is BinaryPortable or BinaryUpdater: one tarball holds both, so updating
// either costs the same single download.
//
// Verify-then-use, in that order and in a staging directory: nothing the caller owns is
// touched until the bytes are known to be the right ones, so a failed or tampered
// download costs nothing.
func (r *Release) Download(dir, binaryName string) (string, error) {
	sums, err := r.fetchChecksums()
	if err != nil {
		return "", err
	}
	want, ok := sums[r.AssetName]
	if !ok {
		return "", fmt.Errorf("%s does not list %s.\n\n"+
			"  That release has no build for %s/%s", r.ChecksumsURL, r.AssetName,
			runtime.GOOS, runtime.GOARCH)
	}

	tgz := filepath.Join(dir, r.AssetName)
	got, err := downloadTo(r.AssetURL, tgz)
	if err != nil {
		return "", err
	}
	if got != want {
		return "", fmt.Errorf("%s does not match its checksum.\n\n"+
			"  expected %s\n  got      %s\n\n"+
			"  Nothing was installed. A retry is worth one attempt (a truncated transfer looks "+
			"exactly like this); a second failure means the release or the network is not to be "+
			"trusted", r.AssetName, want, got)
	}
	return extractBinary(tgz, dir, binaryName)
}

func (r *Release) fetchChecksums() (map[string]string, error) {
	resp, err := fetchClient.Get(r.ChecksumsURL) //nolint:noctx // bounded by client.Timeout
	if err != nil {
		return nil, fmt.Errorf("fetching %s: %w", r.ChecksumsURL, err)
	}
	defer drain(resp)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered HTTP %d; release %s may not exist",
			r.ChecksumsURL, resp.StatusCode, r.Tag)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	// GNU coreutils shape: "<hex>  <name>", two spaces, one per line.
	out := map[string]string{}
	for _, line := range strings.Split(string(body), "\n") {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) == 2 && len(f[0]) == 64 {
			out[f[1]] = f[0]
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s holds no checksums", r.ChecksumsURL)
	}
	return out, nil
}

// downloadTo streams url to path and returns its SHA-256, hashing as it writes so the
// file is never read twice.
func downloadTo(url, path string) (string, error) {
	resp, err := fetchClient.Get(url) //nolint:noctx // bounded by client.Timeout
	if err != nil {
		return "", fmt.Errorf("fetching %s: %w", url, err)
	}
	defer drain(resp)
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s answered HTTP %d", url, resp.StatusCode)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, 1<<30)); err != nil {
		return "", err
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
}
