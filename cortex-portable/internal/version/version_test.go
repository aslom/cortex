package version

import (
	"strings"
	"testing"
)

// TestCompare_PortableSuffixSortsABOVEThePlainVersion is the trap this package exists
// for. Under semver precedence a prerelease sorts BELOW its release, so a stock semver
// library makes v0.10.4-portable.2 older than v0.10.4 — the opposite of the truth, and
// an updater using one would leave people on the older build.
func TestCompare_PortableSuffixSortsAboveThePlainVersion(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v0.10.4-portable.1", "v0.10.4-portable.2", -1},
		// Numerically, not lexically: the spec says digit-only identifiers compare as
		// numbers, and "9" > "10" as strings.
		{"v0.10.4-portable.9", "v0.10.4-portable.10", -1},
		{"v0.10.4-portable.2", "v0.10.4-portable.2", 0},

		// Upstream ordering dominates the counter.
		{"v0.11.0-portable.1", "v0.10.4-portable.9", 1},
		{"v0.10.4-portable.1", "v0.9.5-portable.9", 1},
		{"v1.0.0-portable.1", "v0.99.99-portable.1", 1},
		{"v0.10.4-portable.1", "v0.10.10-portable.1", -1},

		// An upstream release candidate: its portable build is older than the portable
		// build of the release it leads to. THIS is the case a single semver comparison
		// gets wrong -- "rc" > "portable" lexically -- and the reason Compare splits the
		// version into (upstream, counter).
		{"v0.10.0-rc.1.portable.1", "v0.10.0-portable.1", -1},
		{"v0.10.0-rc.1.portable.9", "v0.10.0-portable.1", -1},
		{"v0.10.0-rc.1.portable.1", "v0.10.0-rc.2.portable.1", -1},
		{"v0.10.0-rc.1.portable.1", "v0.9.9-portable.1", 1},
	}
	for _, c := range cases {
		got, ok := Compare(c.a, c.b)
		if !ok {
			t.Errorf("Compare(%q, %q) refused to compare two release versions", c.a, c.b)
			continue
		}
		if got != c.want {
			t.Errorf("Compare(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

// TestCompare_DeclinesWhatItCannotOrder. A dev or main build has no position in this
// scheme, and guessing one is how an updater downgrades somebody's working tree — the
// failure gh's own checker avoids by normalising git-describe builds upward.
func TestCompare_DeclinesWhatItCannotOrder(t *testing.T) {
	for _, v := range []string{"dev", "main-d60597b04c83", "", "v0.10", "0.10.4.2",
		"v0.10.4-portable.0", "v0.10.4-portable.x", "latest",
		// A bare upstream version is NOT a portable release: the counter is always
		// present, and ordering one against a portable release is the ambiguity the
		// scheme exists to remove.
		"v0.10.4", "v0.10.0-rc.1"} {
		if _, ok := Compare(v, "v0.10.4"); ok {
			t.Errorf("Compare(%q, …) claimed to order an unorderable version", v)
		}
		if _, ok := Compare("v0.10.4", v); ok {
			t.Errorf("Compare(…, %q) claimed to order an unorderable version", v)
		}
	}
}

func TestParse(t *testing.T) {
	for in, want := range map[string]Parsed{
		"v0.10.4-portable.1":      {Upstream: "v0.10.4", Counter: 1, OK: true},
		"v0.10.4-portable.2":      {Upstream: "v0.10.4", Counter: 2, OK: true},
		"v0.10.0-rc.1.portable.3": {Upstream: "v0.10.0-rc.1", Counter: 3, OK: true},
		"v0.10.4":                 {},
		"dev":                     {},
	} {
		if got := Parse(in); got != want {
			t.Errorf("Parse(%q) = %+v, want %+v", in, got, want)
		}
	}
}

// TestUpstream_UnstampedBuildNamesTheCommit. An unstamped build must not invent a
// version: the commit of the core module it links is the only thing that identifies it,
// and it comes from the binary's own build info.
//
// Note what this test CANNOT assert here, because it is a real property of
// debug.ReadBuildInfo rather than a gap: Deps lists the modules actually LINKED into
// the running binary, and this package does not import core — only internal/live does.
// So in this package's own test binary there is no core dependency to read, and
// Upstream() correctly reports "unknown". The behaviour is covered where it is real:
// cmd/cortex-portable's test asserts the resolved version in a binary that links core.
func TestUpstream_UnstampedBuildNamesTheCommit(t *testing.T) {
	if portable != "" || upstream != "" {
		t.Skip("this binary was stamped; the fallback is what this test is about")
	}
	if got := Portable(); got != "dev" {
		t.Errorf("Portable() = %q on an unstamped build, want \"dev\"", got)
	}
	got := Upstream()
	if mv := UpstreamModuleVersion(); mv == "" {
		// core is not linked into this test binary: the only correct answer is one that
		// claims nothing.
		if got != "unknown" {
			t.Errorf("Upstream() = %q with no core dependency in the build info; it must not "+
				"invent a version", got)
		}
		return
	}
	if !strings.HasPrefix(got, "main-") && !strings.HasPrefix(got, "v") {
		t.Errorf("Upstream() = %q, want main-<commit> or a version", got)
	}
	if c := UpstreamCommit(); c != "" && len(c) < 12 {
		t.Errorf("UpstreamCommit() = %q, want a short commit or nothing", c)
	}
}

// TestDisplay_CarriesBothNumbers. The title bar and `version` both use this, and one
// number alone does not answer the question a reader has.
func TestDisplay_CarriesBothNumbers(t *testing.T) {
	got := Display()
	if !strings.Contains(got, "cortex-portable") || !strings.Contains(got, "cortex ") {
		t.Errorf("Display() = %q, want both this binary's version and the upstream one", got)
	}
	if !strings.Contains(got, Portable()) || !strings.Contains(got, Upstream()) {
		t.Errorf("Display() = %q, which does not contain Portable()=%q and Upstream()=%q",
			got, Portable(), Upstream())
	}
}

// TestFormat round-trips with Parse, and gets the separator right for an upstream
// prerelease: appending to one needs ".", starting one needs "-", and the wrong choice
// produces a string semver rejects.
func TestFormat(t *testing.T) {
	for _, c := range []struct {
		upstream string
		n        int
		want     string
	}{
		{"v0.10.4", 1, "v0.10.4-portable.1"},
		{"v0.10.4", 12, "v0.10.4-portable.12"},
		{"v0.10.0-rc.1", 1, "v0.10.0-rc.1.portable.1"},
	} {
		got := Format(c.upstream, c.n)
		if got != c.want {
			t.Errorf("Format(%q, %d) = %q, want %q", c.upstream, c.n, got, c.want)
			continue
		}
		p := Parse(got)
		if !p.OK || p.Upstream != c.upstream || p.Counter != c.n {
			t.Errorf("Parse(Format(%q, %d)) = %+v, which does not round-trip", c.upstream, c.n, p)
		}
	}
}
