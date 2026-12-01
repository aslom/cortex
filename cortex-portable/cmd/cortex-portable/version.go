package main

import (
	"fmt"
	"io"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"time"

	pversion "github.com/aslom/cortex-portable/internal/version"
	"github.com/rossoctl/cortex/core/plugins"
)

// corePath is the upstream module this binary is built from. Everything cortex-portable
// does on the request path is that module's code.
const corePath = "github.com/rossoctl/cortex/core"

// printVersion reports this binary's version AND the upstream Cortex it was built
// against, which is the more useful of the two: "cortex-portable 0.1.0-dev" says
// nothing about which Cortex is actually serving the traffic.
//
// Every field is read from the BINARY'S OWN BUILD INFO (runtime/debug.ReadBuildInfo),
// never from a constant someone has to remember to bump. A hand-maintained version
// string for a dependency is drift waiting to happen: it would be a second claim about
// the same fact, and the two would disagree the first time the pin moved. Here they
// cannot, because there is only one.
//
// The plugin list comes from the registry rather than from the build tags, for the same
// reason: the tags say what was asked for and the registry says what is actually
// linked, and a binary with no plugins registered rejects every config it is handed —
// which is worth seeing here rather than discovering at boot.
func printVersion(w io.Writer) {
	fmt.Fprintf(w, "cortex-portable %s\n", pversion.Portable())
	fmt.Fprintf(w, "  upstream      cortex %s\n", pversion.Upstream())

	bi, ok := debug.ReadBuildInfo()
	if !ok {
		// Possible for a binary built in unusual ways. Say so rather than printing
		// nothing, because the absence of the upstream version is the interesting part.
		fmt.Fprintln(w, "  cortex core   unknown (this binary carries no build info)")
		return
	}

	// The module version straight from the build info, which is the one fact about
	// this binary that no stamp can misreport.
	if mv := pversion.UpstreamModuleVersion(); mv != "" {
		fmt.Fprintf(w, "  core module   %s\n", mv)
	} else {
		fmt.Fprintln(w, "  core module   not linked -- this binary cannot serve anything")
	}

	fmt.Fprintf(w, "  go            %s on %s/%s\n", bi.GoVersion, runtime.GOOS, runtime.GOARCH)

	// cgo off is what makes one static binary per platform possible, so it is a
	// property worth stating rather than assuming.
	for _, s := range bi.Settings {
		if s.Key == "CGO_ENABLED" {
			fmt.Fprintf(w, "  cgo           %s\n", map[string]string{"0": "disabled", "1": "enabled"}[s.Value])
		}
	}

	if names := plugins.RegisteredPlugins(); len(names) > 0 {
		sort.Strings(names)
		fmt.Fprintf(w, "  plugins       %s\n", strings.Join(names, ", "))
	} else {
		fmt.Fprintln(w, "  plugins       NONE registered -- this build rejects every config "+
			"(built without -tags include_plugin_*)")
	}
}

// describePseudo turns a Go pseudo-version into something a human can act on.
//
// core has no release tags, so it is pinned by pseudo-version — v0.0.0-<utc>-<commit>.
// That string IS the answer to "which upstream main is this?", but only once you know
// how to read it, so the commit and the date are spelled out beside it. A real semver
// tag gets nothing added, because it needs nothing.
func describePseudo(v string) string {
	parts := strings.Split(v, "-")
	if len(parts) < 3 {
		return "" // a tagged release, or something unexpected: leave it as it stands
	}
	stamp, commit := parts[len(parts)-2], parts[len(parts)-1]
	t, err := time.Parse("20060102150405", stamp)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("\n                upstream main @ %s, %s UTC", commit, t.Format("2006-01-02 15:04"))
}
