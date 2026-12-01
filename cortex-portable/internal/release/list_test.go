package release

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// listServer stands in for the API, and takes the body verbatim so a test can state the
// exact shape it is about.
func listServer(t *testing.T, status int, body string, headers map[string]string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/repos/owner/repo/releases") {
			http.NotFound(w, r)
			return
		}
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)

	oldAPI, oldGH, oldRepo := APIBase, GitHubBase, Repo
	APIBase, GitHubBase, Repo = srv.URL, "https://example.invalid", "owner/repo"
	t.Cleanup(func() { APIBase, GitHubBase, Repo = oldAPI, oldGH, oldRepo })
}

// TestListKeepsOnlyWhatCanActuallyBeInstalled.
//
// The repository holds more than portable releases, and that is not an edge case: this
// project is a DIRECTORY inside a fork of rossoctl/cortex, which is what lets it add no
// file outside itself -- so upstream's own tags are published alongside ours. A list that
// offered one would be offering something `--to` refuses by design.
func TestListKeepsOnlyWhatCanActuallyBeInstalled(t *testing.T) {
	asset := AssetName("v0.10.5-portable.2")
	listServer(t, http.StatusOK, `[
	  {"tag_name":"portable-v0.10.5-portable.2","published_at":"2026-11-30T10:00:00Z",
	   "draft":false,"prerelease":false,
	   "assets":[{"name":"`+asset+`"},{"name":"checksums.txt"}]},
	  {"tag_name":"portable-v0.10.5-portable.1","published_at":"2026-11-29T10:00:00Z",
	   "draft":false,"prerelease":true,"assets":[{"name":"checksums.txt"}]},
	  {"tag_name":"v0.11.0","published_at":"2026-11-28T10:00:00Z",
	   "draft":false,"prerelease":false,"assets":[{"name":"cortex_0.11.0_darwin_arm64.tar.gz"}]},
	  {"tag_name":"portable-v9.9.9-portable.1","published_at":null,
	   "draft":true,"prerelease":false,"assets":[]}
	]`, nil)

	got, err := List(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		var names []string
		for _, g := range got {
			names = append(names, g.Version)
		}
		t.Fatalf("List returned %d releases (%v), want 2: upstream's own v0.11.0 is not a "+
			"portable release and the draft has nothing to download", len(got), names)
	}

	// Newest first, as the API returns them. Not re-sorted, because version.Compare
	// cannot order a list that may contain a tag it does not understand.
	if got[0].Version != "v0.10.5-portable.2" {
		t.Errorf("the first row is %s, want v0.10.5-portable.2 (newest first)", got[0].Version)
	}
	// The tag keeps its prefix and the version does not: the prefix answers GitHub's tag
	// filters so upstream's `tags: ['v*']` workflows stay asleep, and the version is what
	// orders releases. They are deliberately not the same string.
	if got[0].Tag != "portable-v0.10.5-portable.2" {
		t.Errorf("Tag = %q, want the portable- prefix kept", got[0].Tag)
	}
	if got[0].PublishedAt.IsZero() {
		t.Error("published_at was not decoded, so --list would print no dates")
	}

	// HasAsset is the column that predicts an otherwise baffling failure: a release
	// built before this platform was in the matrix resolves fine, 404s on the asset, and
	// reads as a network problem.
	if !got[0].HasAsset {
		t.Errorf("HasAsset is false although %s is attached", asset)
	}
	if got[1].HasAsset {
		t.Errorf("HasAsset is true for a release carrying only checksums.txt, so --list would "+
			"not warn that there is no build for %s", AssetPlatform())
	}
	if !got[1].Prerelease {
		t.Error("Prerelease was not decoded")
	}

	// The URLs must be built from the TAG, not the version, or every download 404s.
	if !strings.Contains(got[0].AssetURL, "/releases/download/portable-v0.10.5-portable.2/") {
		t.Errorf("AssetURL does not use the prefixed tag: %s", got[0].AssetURL)
	}
	if !strings.HasSuffix(got[0].ChecksumsURL, "/checksums.txt") {
		t.Errorf("ChecksumsURL = %s", got[0].ChecksumsURL)
	}
}

// TestListSaysHowToGetOnWithoutIt.
//
// --list is the one thing here that needs the API, whose limit is 60 requests an hour per
// IP shared behind a NAT. So a rate limit must not read as "updating is broken": every
// version the list would have shown can be read off the web page and typed into --to, and
// the refusal has to say so. A dead end here would send somebody to download a tarball by
// hand for no reason.
func TestListSaysHowToGetOnWithoutIt(t *testing.T) {
	listServer(t, http.StatusForbidden, `{"message":"API rate limit exceeded"}`,
		map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1764600000"})

	_, err := List(0)
	if err == nil {
		t.Fatal("List accepted a 403 rate-limit answer")
	}
	msg := err.Error()
	for _, want := range []string{"rate limit", "--to", "/releases", "owner/repo"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the refusal does not mention %q, so it is a dead end:\n%s", want, msg)
		}
	}
	// It must also name the platform, because the next thing the reader does is pick an
	// asset off that page by hand.
	if !strings.Contains(msg, AssetPlatform()) {
		t.Errorf("the refusal does not say which platform to look for:\n%s", msg)
	}
}

// TestListRefusesARepositoryWithNoPortableReleases: an empty answer and an answer full of
// tags this cannot install are the same outcome for the user, and both must be an error
// rather than an empty list printed as though it were the truth.
func TestListRefusesARepositoryWithNoPortableReleases(t *testing.T) {
	listServer(t, http.StatusOK, `[
	  {"tag_name":"v0.11.0","draft":false,"prerelease":false,"assets":[]},
	  {"tag_name":"v0.10.4","draft":false,"prerelease":false,"assets":[]}
	]`, nil)
	if _, err := List(0); err == nil {
		t.Fatal("List succeeded with no portable releases; an empty list would print as fact")
	} else if !strings.Contains(err.Error(), "portable.N") {
		t.Errorf("the refusal does not say what a portable release is named:\n%v", err)
	}
}

// TestListRejectsABodyThatIsNotAList covers the shape check. A rate-limit body, an error
// page or a schema change must fail rather than produce rows built out of garbage -- the
// same reason Latest has a regexp backstop.
func TestListRejectsABodyThatIsNotAList(t *testing.T) {
	for _, body := range []string{`{"message":"Not Found"}`, `<html>nope</html>`, ``} {
		listServer(t, http.StatusOK, body, nil)
		if _, err := List(0); err == nil {
			t.Errorf("List accepted a body that is not a list of releases: %q", body)
		}
	}
}
