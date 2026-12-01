// Package version holds cortex-portable's version scheme and how it is displayed.
//
// # The scheme
//
// A release is named after the UPSTREAM Cortex it carries, with a counter that always
// appears:
//
//	v0.10.4-portable.1       the first portable release built from upstream v0.10.4
//	v0.10.4-portable.2       a later portable release of the SAME upstream version
//	v0.10.0-rc.1.portable.1  a portable release of an upstream release candidate
//	main-d60597b04c83        built from upstream main rather than a release tag
//
// This binary adds no semantic behaviour of its own — it packages cortex's own code — so
// a version of its own invention would be a second, misleading number. The counter
// covers the case where the wrapper changes and upstream does not.
//
// # Why the counter is ALWAYS there
//
// An earlier version of this scheme used a bare "v0.10.4" for the first release and
// "v0.10.4-portable.2" for later ones. That is broken, and semver says exactly why:
//
//	"When major, minor, and patch are equal, a pre-release version has lower
//	 precedence than a normal version: 1.0.0-alpha < 1.0.0."
//
// So v0.10.4-portable.2 sorts BELOW v0.10.4 — the opposite of the truth — and every
// standard tool gets it wrong: an updater using a semver library would refuse to move
// from v0.10.4 to v0.10.4-portable.2 and silently leave people on the older build.
//
// With the counter always present there is never a bare upstream version to sort
// against, the releases order correctly among themselves, and the spec's rule that
// "identifiers consisting of only digits are compared numerically" makes
// portable.9 < portable.10 rather than the lexical opposite.
//
// A second benefit fell out of it: v0.10.4-portable.1 does not collide with upstream
// cortex's own v0.10.4 tag, so a fork can carry both and no tag has two meanings.
//
// # Why Compare is still a tuple, not one semver call
//
// One case does not survive a single semver comparison. For an upstream release
// candidate the counter is appended to the existing prerelease — rc.1.portable.1 — and
// semver then compares the first identifier of each: "rc" against "portable". Letters
// compare lexically, 'r' > 'p', so
//
//	v0.10.0-rc.1.portable.1  >  v0.10.0-portable.1     (measured, and wrong)
//
// A portable build of a release candidate would outrank the portable build of the final
// release, and somebody on the RC would never be offered the real thing. So Compare
// splits the version into (upstream, counter), orders the upstream part with
// golang.org/x/mod/semver — canonical, including the numeric-identifier rule — and
// compares the counter only when the upstream parts are equal.
package version

import (
	"fmt"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"

	"golang.org/x/mod/semver"
)

// Stamped by the release build with -ldflags "-X":
//
//	-X …/internal/version.portable=v0.10.4-portable.2
//	-X …/internal/version.upstream=v0.10.4
//	-X …/internal/version.upstreamCommit=d60597b04c83a196a10fb19090d565c06a280584
//
// All three are empty in a plain `go build`, and everything below degrades to what the
// binary's own build info can prove. Nothing here is a constant someone has to remember
// to bump: an unstamped build says "dev" and names the commit it really carries.
var (
	portable       = ""
	upstream       = ""
	upstreamCommit = ""
)

// corePath is the upstream module whose version is the fallback source of truth.
const corePath = "github.com/rossoctl/cortex/core"

// pseudoRE matches a Go pseudo-version's trailing timestamp and commit, which is what a
// pin to upstream main looks like: v0.0.0-20261130183232-d60597b04c83.
var pseudoRE = regexp.MustCompile(`^v0\.0\.0-(\d{14})-([0-9a-f]{12})$`)

// portableRE splits a portable version into its upstream base and its counter.
//
// The counter is REQUIRED (see the package doc): a version without one is not a
// portable release and Compare declines to order it rather than guessing.
//
// Two spellings, because an upstream prerelease already occupies the prerelease field:
//
//	v0.10.4-portable.2        upstream v0.10.4, counter 2
//	v0.10.0-rc.1.portable.1   upstream v0.10.0-rc.1, counter 1
var portableRE = regexp.MustCompile(`^(v\d+\.\d+\.\d+(?:-[0-9A-Za-z.\-]+?)?)[-.]portable\.(\d+)$`)

// Portable is this build's version, for display.
func Portable() string {
	if portable != "" {
		return portable
	}
	// Unstamped: say so rather than inventing a number. The upstream commit below is
	// what actually identifies this binary.
	return "dev"
}

// Upstream describes the Cortex this binary carries: a release tag when the build
// stamped one, otherwise main plus the short commit read from the binary's own build
// info.
//
// The build-info path is the honest fallback and the common one during development:
// core has no release tags, so a pin to main is a pseudo-version, and the commit inside
// it is the only thing that identifies what is linked.
func Upstream() string {
	switch {
	case upstream != "" && upstreamCommit != "":
		return fmt.Sprintf("%s (%s)", upstream, short(upstreamCommit))
	case upstream != "":
		return upstream
	}
	v, commit := fromBuildInfo()
	switch {
	case commit != "":
		return "main-" + commit
	case v != "":
		return v
	}
	return "unknown"
}

// UpstreamCommit is the full commit of the upstream Cortex this binary carries, or "".
func UpstreamCommit() string {
	if upstreamCommit != "" {
		return upstreamCommit
	}
	_, c := fromBuildInfo()
	return c
}

// UpstreamModuleVersion is the exact module version linked, straight from the build
// info — the one fact about this binary that cannot be mis-stamped.
func UpstreamModuleVersion() string {
	v, _ := fromBuildInfo()
	return v
}

// fromBuildInfo reads the core module's version, and the commit when it is a
// pseudo-version.
func fromBuildInfo() (moduleVersion, shortCommit string) {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "", ""
	}
	for _, d := range bi.Deps {
		if d.Path != corePath {
			continue
		}
		v := d.Version
		if d.Replace != nil {
			// A replace means this was built against a local checkout, so the version
			// describes nothing. Say that rather than reporting it as a pin.
			return v + " (replaced)", ""
		}
		if m := pseudoRE.FindStringSubmatch(v); m != nil {
			return v, m[2]
		}
		return v, ""
	}
	return "", ""
}

func short(commit string) string {
	if len(commit) > 12 {
		return commit[:12]
	}
	return commit
}

// Display is the one-line form for a title bar: what this is, and the Cortex inside it.
//
// Both numbers, always. "cortex-portable 0.1.0-dev" on its own tells a user nothing
// about what is serving their traffic, which is the question they have.
func Display() string {
	return fmt.Sprintf("cortex-portable %s · cortex %s", Portable(), Upstream())
}

// Parsed is a version split into the two things that order it.
type Parsed struct {
	// Upstream is the upstream version the release was built from, e.g. "v0.10.4".
	Upstream string
	// Counter is which portable release of that upstream version this is. An absent
	// -portable.N suffix means 1, so a bare v0.10.4 is the first and compares BELOW
	// v0.10.4-portable.2, which is the point of this type.
	Counter int
	// OK is false for anything this scheme does not describe — "dev", a main build, a
	// tag from somewhere else. Compare refuses rather than guessing.
	OK bool
}

// Parse splits a portable version string.
func Parse(v string) Parsed {
	m := portableRE.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return Parsed{}
	}
	n, err := strconv.Atoi(m[2])
	if err != nil || n < 1 {
		return Parsed{}
	}
	if !semver.IsValid(m[1]) {
		return Parsed{}
	}
	return Parsed{Upstream: m[1], Counter: n, OK: true}
}

// Format builds a portable version from an upstream version and a counter.
//
// The separator differs by whether upstream already has a prerelease: appending to one
// uses "." so the result stays a single valid prerelease list, and starting one uses
// "-". Getting this wrong produces a string semver rejects outright.
func Format(upstreamVersion string, counter int) string {
	sep := "-"
	if semver.Prerelease(upstreamVersion) != "" {
		sep = "."
	}
	return fmt.Sprintf("%s%sportable.%d", upstreamVersion, sep, counter)
}

// Compare orders two portable versions: -1 if a is older, 0 if equal, +1 if a is newer.
// ok is false when either side is not a release version, which is the signal for a
// caller to decline rather than to guess.
//
// The upstream parts are compared field by field as integers, so there is no dependency
// on a semver library — and, more to the point, no risk of one applying prerelease
// precedence to the "-portable.N" suffix and inverting the order (see the package doc).
func Compare(a, b string) (int, bool) {
	pa, pb := Parse(a), Parse(b)
	if !pa.OK || !pb.OK {
		return 0, false
	}
	if c := compareUpstream(pa.Upstream, pb.Upstream); c != 0 {
		return c, true
	}
	switch {
	case pa.Counter < pb.Counter:
		return -1, true
	case pa.Counter > pb.Counter:
		return 1, true
	}
	return 0, true
}

// compareUpstream orders two upstream versions with the canonical implementation.
//
// golang.org/x/mod/semver rather than a hand-rolled compare: it implements the spec's
// precedence rules including the two that are easy to get wrong — numeric identifiers
// compared numerically (so rc.9 < rc.10), and a prerelease ranking below its release.
func compareUpstream(a, b string) int { return semver.Compare(a, b) }

// Platform is the os/arch pair, for the release asset name and for diagnostics.
func Platform() string { return runtime.GOOS + "/" + runtime.GOARCH }
