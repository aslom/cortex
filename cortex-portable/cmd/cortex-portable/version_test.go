package main

import (
	"bytes"
	"strings"
	"testing"
)

// TestPrintVersion_NamesTheUpstreamCortex. "cortex-portable 0.1.0-dev" on its own says
// nothing about which Cortex is actually serving the traffic, which is the version a
// user filing a bug needs. It is read from the binary's own build info, so this test
// also catches the build info going missing.
func TestPrintVersion_NamesTheUpstreamCortex(t *testing.T) {
	var out bytes.Buffer
	printVersion(&out)
	got := out.String()

	for _, want := range []string{"cortex-portable", "upstream", "core module", "go", "plugins"} {
		if !strings.Contains(got, want) {
			t.Errorf("version output has no %q line:\n%s", want, got)
		}
	}
	// Under `go test` the test binary links core, so the version must resolve rather
	// than falling through to the unknown branch.
	if strings.Contains(got, "carries no build info") || strings.Contains(got, "not linked") {
		t.Errorf("the upstream core version did not resolve:\n%s", got)
	}
	// This binary DOES link core, so the fallback must have produced a real answer
	// rather than the "unknown" that an un-linked build correctly reports.
	if strings.Contains(got, "cortex unknown") {
		t.Errorf("the upstream version is unknown although this binary links core:\n%s", got)
	}
	if !strings.Contains(got, "github.com/rossoctl/cortex/core") && !strings.Contains(got, "v0.0.0-") {
		t.Errorf("the core version does not look like a pinned module version:\n%s", got)
	}
	// A replace directive would mean this was built against a local checkout, which the
	// project forbids — internal/guard fails the build on one. If it ever appears, the
	// version output has to say so rather than reporting a version that is not what ran.
	if strings.Contains(got, "REPLACED") {
		t.Error("this binary was built with a replace directive for core; go.mod must not have one")
	}
}

// TestDescribePseudo turns the pin into something a human can act on. core has no
// release tags, so the pseudo-version IS the answer to "which upstream main is this",
// but only once you know how to read it.
func TestDescribePseudo(t *testing.T) {
	got := describePseudo("v0.0.0-20261130183232-d60597b04c83")
	for _, want := range []string{"d60597b04c83", "2026-11-30", "18:32", "UTC"} {
		if !strings.Contains(got, want) {
			t.Errorf("describePseudo did not render %q: %q", want, got)
		}
	}
	// A real semver tag needs no explanation, and inventing one would be wrong.
	for _, tagged := range []string{"v1.2.3", "v0.10.4", "", "nonsense"} {
		if d := describePseudo(tagged); d != "" {
			t.Errorf("describePseudo(%q) = %q, want empty: only a pseudo-version carries a "+
				"commit and a date", tagged, d)
		}
	}
	// A malformed stamp must not produce a confidently wrong date.
	if d := describePseudo("v0.0.0-notadate-abcdef123456"); d != "" {
		t.Errorf("describePseudo accepted an unparsable timestamp: %q", d)
	}
}

// TestVersionFlagAndSubcommand: both spellings must work.
//
// `--version` used to fail with "run: unknown flag --version", because the subcommand
// split only treats a non-dash first argument as a command, so the flag fell through to
// `run`. The subcommand worked and the flag did not -- and the flag is what most people
// try first, and what release.Executable falls back to when verifying an older binary.
func TestVersionFlagAndSubcommand(t *testing.T) {
	for _, args := range [][]string{{"version"}, {"--version"}, {"-v"}} {
		if code := run(args); code != 0 {
			t.Errorf("run(%v) exited %d, want 0", args, code)
		}
	}
}

// TestEveryVersionSpellingWorks pins all four, because this has now broken twice in two
// different ways and both times on the spelling the user reached for first.
//
// `--version` fell through to `run` and was rejected as an unknown flag while the
// `version` subcommand worked. Then `-V` -- the conventional short form, the one Python,
// curl and every clap-based CLI use -- was missing while `-v` worked.
//
// Asking a program its version is the one question that must never itself fail, so the
// set is pinned rather than left to whichever branch happens to be reached. What is
// asserted is the DISPATCH: printVersion's output has its own test above, and the bug
// both times was that this branch was never reached.
func TestEveryVersionSpellingWorks(t *testing.T) {
	for _, spelling := range []string{"version", "--version", "-V", "-v"} {
		if code := run([]string{spelling}); code != 0 {
			t.Errorf("run(%q) = %d, want 0. That spelling does not reach printVersion", spelling, code)
		}
	}
}
