package release

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"time"
)

// Listed is one published release, as `update --list` shows it.
//
// It embeds Release so that a row can be handed straight to Download without a second
// resolution step, and adds the two facts that only matter when you are looking at a
// LIST rather than at one release: whether GitHub marked it a prerelease, and whether it
// actually carries a build for the machine asking.
type Listed struct {
	Release
	// Prerelease is GitHub's own flag. Nothing here publishes prereleases today, so a
	// true means somebody did it by hand and the reader should know.
	Prerelease bool
	// HasAsset says a tarball for THIS os/arch is attached.
	//
	// Worth a column of its own because the failure it predicts is otherwise baffling:
	// `--to` a release built before this platform was in the matrix resolves fine, 404s
	// on the asset, and reads as a network problem.
	HasAsset bool
}

// List resolves the published releases, newest first.
//
// # Why this has ONE source where Latest has two
//
// Latest reads the tag off /releases/latest's redirect specifically to stay off the API,
// whose limit is 60 unauthenticated requests an hour PER IP, shared by everyone behind
// one NAT — exhausting it is what broke cortex's documented one-liner install. There is
// no equivalent trick for a list: the redirect names exactly one tag, and the page
// behind it is HTML to scrape rather than a contract to read.
//
// So this is API-only, and that is acceptable for one reason: nothing calls it
// automatically. It is behind a flag a person types, once, when they want to see what
// exists. Putting it on the daily check would spend the whole rate limit on a question
// nobody asked.
//
// # Why the publication times come from a different place than Pinned's
//
// Pinned HEADs the release's checksums.txt and uses its Last-Modified, because that is
// the moment the release became COMPLETE rather than when its tag was made — which is
// the honest input to an age rule that exists to let a bad release be withdrawn. Doing
// that here would mean one HEAD request per row, so the list uses the API's
// published_at instead.
//
// The two can differ by the length of a release build. That is fine for a list someone
// is reading and NOT fine for the age rule, which is why the age rule never reads these:
// `--to` re-resolves through Pinned, and gets the stricter number.
func List(limit int) ([]Listed, error) {
	if limit <= 0 {
		limit = 30
	}
	url := fmt.Sprintf("%s/repos/%s/releases?per_page=%d", APIBase, Repo, limit)
	resp, err := resolveClient.Get(url) //nolint:noctx // bounded by resolveClient.Timeout
	if err != nil {
		return nil, listErr(url, fmt.Sprintf("%v", err))
	}
	defer drain(resp)
	if resp.StatusCode != http.StatusOK {
		if resp.Header.Get("X-RateLimit-Remaining") == "0" {
			return nil, listErr(url, fmt.Sprintf("HTTP %d: the API rate limit is exhausted for "+
				"this IP (it allows 60 requests an hour, shared behind a NAT; resets at %s)",
				resp.StatusCode, resp.Header.Get("X-RateLimit-Reset")))
		}
		return nil, listErr(url, fmt.Sprintf("HTTP %d", resp.StatusCode))
	}

	var body []struct {
		TagName     string    `json:"tag_name"`
		PublishedAt time.Time `json:"published_at"`
		Draft       bool      `json:"draft"`
		Prerelease  bool      `json:"prerelease"`
		Assets      []struct {
			Name string `json:"name"`
		} `json:"assets"`
	}
	if derr := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&body); derr != nil {
		return nil, listErr(url, fmt.Sprintf("the answer is not readable as a list of releases: %v", derr))
	}

	out := make([]Listed, 0, len(body))
	for _, r := range body {
		if r.Draft {
			// A draft has no downloadable assets and is not visible to anyone but its
			// author, so listing it would offer something `--to` cannot install.
			continue
		}
		_, version := SplitRef(r.TagName)
		if !versionRE.MatchString(version) {
			// Upstream cortex's own tags live in this same repository, because
			// cortex-portable is a directory inside a fork rather than a repository of
			// its own. They are not portable releases and `--to` would refuse them, so
			// they are not listed either.
			continue
		}
		want := AssetName(version)
		l := Listed{
			Release: Release{
				Version:      version,
				Tag:          r.TagName,
				PublishedAt:  r.PublishedAt,
				AssetName:    want,
				AssetURL:     fmt.Sprintf("%s/%s/releases/download/%s/%s", GitHubBase, Repo, r.TagName, want),
				ChecksumsURL: fmt.Sprintf("%s/%s/releases/download/%s/checksums.txt", GitHubBase, Repo, r.TagName),
			},
			Prerelease: r.Prerelease,
		}
		for _, a := range r.Assets {
			if a.Name == want {
				l.HasAsset = true
				break
			}
		}
		out = append(out, l)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s has no portable releases.\n\n"+
			"  %d tag(s) were returned and none was named vX.Y.Z-portable.N. Upstream cortex's "+
			"own tags live in this repository too; they are not listed because this cannot "+
			"install them", Repo, len(body))
	}
	// GitHub returns newest first already, and this does not re-sort: the API's order is
	// by creation and version.Compare cannot order a list containing a tag it does not
	// understand. If that assumption ever breaks, the dates in the output show it.
	return out, nil
}

// listErr is the one refusal this file produces, and it names the way around itself.
//
// A list is a convenience; being unable to see one must not leave somebody stuck,
// because every version it would have shown can be read off the releases page and typed
// into --to. Saying that here is the difference between a dead end and a detour.
func listErr(url, what string) error {
	return fmt.Errorf("could not list the releases of %s.\n\n"+
		"  GET %s\n    %s\n\n"+
		"  This is the one thing here that needs GitHub's API rather than a plain download,\n"+
		"  so a rate limit stops it while `update` and `update --to` keep working. The same\n"+
		"  list is on the web:\n\n"+
		"      %s/%s/releases\n\n"+
		"  Then install one by name:\n\n"+
		"      update --to vX.Y.Z-portable.N\n\n"+
		"  (This machine is %s/%s, so look for %s.)",
		Repo, url, what, GitHubBase, Repo, runtime.GOOS, runtime.GOARCH,
		AssetName("vX.Y.Z-portable.N"))
}
