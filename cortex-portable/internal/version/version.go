// Package version holds cortex-portable's version scheme and how it is displayed.
//
// # The scheme
//
// A cortex-portable release is named after the UPSTREAM Cortex it carries, because that
// is the number that decides what the thing actually does. This binary adds no semantic
// behaviour of its own — it packages cortex's own code — so a version of its own
// invention would be a second, misleading number.
//
//	v0.10.4               the first portable release built from upstream v0.10.4
//	v0.10.4-portable.2    a later portable release of the SAME upstream version
//	main-d60597b0         built from upstream main rather than a release tag
//
// The suffix appears only when there is more than one portable release for one upstream
// version — a fix in the portable wrapper, say, with no upstream change.
//
// # Why ordering needs a tuple compare, not semver
//
// This is the trap in the scheme and the reason this package exists rather than a
// string constant. Under semver precedence a PRERELEASE sorts BELOW its release, so
//
//	v0.10.4-portable.2  <  v0.10.4
//
// which is the opposite of the truth: portable.2 came second. An updater comparing with
// a stock semver library — as gh's does, with hashicorp/go-version — would therefore
// refuse to move from v0.10.4 to v0.10.4-portable.2 and silently leave people on the
// older build.
//
// So Compare parses a version into (upstream, portableCounter) and compares the pair,
// with an absent suffix meaning counter 1. Never compare these strings with a plain
// semver call.
package version

import (
	"fmt"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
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
var portableRE = regexp.MustCompile(`^(v?\d+\.\d+\.\d+(?:-rc\.\d+)?)(?:-portable\.(\d+))?$`)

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
	p := Parsed{Upstream: m[1], Counter: 1, OK: true}
	if m[2] != "" {
		n, err := strconv.Atoi(m[2])
		if err != nil || n < 1 {
			return Parsed{}
		}
		p.Counter = n
	}
	return p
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

// compareUpstream orders two upstream versions, treating an -rc.N as older than the
// release it leads to — which is semver's rule, and the one case where this scheme and
// semver agree.
func compareUpstream(a, b string) int {
	an, arc := splitRC(a)
	bn, brc := splitRC(b)
	for i := 0; i < 3; i++ {
		if an[i] != bn[i] {
			if an[i] < bn[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	// 0 means "not a release candidate", which sorts ABOVE any rc of the same version.
	case arc == brc:
		return 0
	case arc == 0:
		return 1
	case brc == 0:
		return -1
	case arc < brc:
		return -1
	}
	return 1
}

// splitRC turns "v0.10.4-rc.2" into ([0 10 4], 2), and "v0.10.4" into ([0 10 4], 0).
func splitRC(v string) (parts [3]int, rc int) {
	v = strings.TrimPrefix(v, "v")
	if base, suffix, found := strings.Cut(v, "-rc."); found {
		v = base
		rc, _ = strconv.Atoi(suffix)
	}
	for i, f := range strings.SplitN(v, ".", 3) {
		if i > 2 {
			break
		}
		parts[i], _ = strconv.Atoi(f)
	}
	return parts, rc
}

// Platform is the os/arch pair, for the release asset name and for diagnostics.
func Platform() string { return runtime.GOOS + "/" + runtime.GOARCH }
