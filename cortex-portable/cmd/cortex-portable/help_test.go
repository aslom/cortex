package main

import (
	"strings"
	"testing"

	"github.com/aslom/cortex-portable/internal/livenames"
)

// TestEveryCommandAnswersItsOwnHelp is the regression test for a bug that was absurd on
// sight: `rm --help` printed "unknown flag --help -- did you mean --help?".
//
// --help sat in rm's known-flag list while its parser had no case for it, so the parser
// rejected a flag its own error message advertised. The lists were separate literals in
// different parts of the file. They are one map now, and this asserts the behaviour
// rather than the map, because the map agreeing with itself is not the property that
// matters -- the parser accepting what it advertises is.
func TestEveryCommandAnswersItsOwnHelp(t *testing.T) {
	for _, argv := range [][]string{
		{"run", "--help"}, {"run", "-h"},
		{"env", "--help"}, {"exec", "--help"}, {"export", "--help"},
		{"ca", "--help"}, {"rm", "--help"}, {"rm", "-h"},
		{"observe", "--help"}, {"agentop", "observe", "--help"},
		{"nono", "--help"}, {"nono", "-h"},
		{"update", "--help"}, {"update", "-h"},
		{"help"}, {"--help"}, {"-h"},
		{"help", "run"}, {"help", "exec"}, {"help", "rm"}, {"help", "observe"},
		{"help", "nono"}, {"help", "update"},
		{"help", "--all"},
	} {
		if code := run(argv); code != 0 {
			t.Errorf("run(%q) = %d, want 0", strings.Join(argv, " "), code)
		}
	}
}

// TestHelpTablesAreComplete catches the half of a new command that is easy to forget.
// Adding one to cmdFlags without a description makes `<cmd> --help` print a flag with no
// explanation, which looks like a bug in the help rather than a missing entry.
func TestHelpTablesAreComplete(t *testing.T) {
	for cmd, flags := range cmdFlags {
		if _, ok := cmdSynopsis[cmd]; !ok {
			t.Errorf("cmdFlags has %q but cmdSynopsis does not", cmd)
		}
		if cmdAbout[cmd] == "" {
			t.Errorf("%q has no cmdAbout entry, so its --help shows flags with no context", cmd)
		}
		for _, f := range flags {
			if flagHelp[f] == "" {
				t.Errorf("%q accepts %s but flagHelp has no line for it", cmd, f)
			}
		}
	}
	for _, cmd := range subHelpOrder {
		if cmdBrief[cmd] == "" {
			t.Errorf("%q is in subHelpOrder but has no cmdBrief, so the index lists it blank", cmd)
		}
		if _, ok := cmdFlags[cmd]; !ok {
			t.Errorf("%q is in subHelpOrder but has no cmdFlags entry", cmd)
		}
	}
	// Every command the index lists must have help, and vice versa: a command in one and
	// not the other is how `help <thing the index just printed>` fails.
	if len(subHelpOrder) != len(cmdSynopsis) {
		t.Errorf("subHelpOrder has %d commands, cmdSynopsis has %d; one lists something the "+
			"other does not", len(subHelpOrder), len(cmdSynopsis))
	}
}

// TestTheIndexFitsEightyColumns. The index exists because the full text was too wide and
// too long to read as a list; one that wraps has reintroduced the problem.
//
// SelfShort is pinned for the measurement. Left alone it returns the test binary's path
// under the build cache, so the test would be measuring the environment rather than the
// layout -- it failed on exactly that, and the layout was at fault too: two self paths on
// one line fitted only while the binary was invoked as "./cortex-portable".
//
// The pinned width is a real one. Running it by absolute path is the documented way to
// use it from another shell, so a plausible self is a long one.
func TestTheIndexFitsEightyColumns(t *testing.T) {
	orig := livenames.SelfShort
	defer func() { livenames.SelfShort = orig }()

	for _, self := range []string{
		"cortex-portable",
		"./cortex-portable",
		"/Users/someone/sandbox/cortex-live-distribution2/cortex-portable",
	} {
		livenames.SelfShort = func() string { return self }
		for _, line := range strings.Split(helpIndexString(), "\n") {
			if len(line) > 80 {
				t.Errorf("with self=%q an index line is %d chars, over 80:\n%s", self, len(line), line)
			}
		}
	}
}

// TestHelpTopicAcceptsWhatTheUsageTextOffers. The usage text spells the viewer two ways,
// `agentop observe` and `observe`, so `help` has to accept both -- a reader copying
// either should not be told there is no help for it.
func TestHelpTopicAcceptsWhatTheUsageTextOffers(t *testing.T) {
	for _, in := range []string{"observe", "agentop observe", "agentop", "--observe"} {
		if got := helpTopic(in); got != "observe" {
			t.Errorf("helpTopic(%q) = %q, want observe", in, got)
		}
	}
	if got := helpTopic("remove"); got != "rm" {
		t.Errorf("helpTopic(remove) = %q, want rm", got)
	}
}

// TestEveryCommandsOwnHelpMatchesItsHelpTopic.
//
// `<cmd> --help` and `help <cmd>` are two spellings of one question, and they answered
// differently: `ca --help` and `observe --help` printed the whole 85-line overview while
// `help ca` printed ten focused lines. That is the same shape as the bug that made
// `rm --help` reply "unknown flag --help -- did you mean --help?" -- two literals in
// different parts of the file, one of them wrong -- so it is held the same way.
//
// Compared by LENGTH rather than by content, because the point is not that the text is
// identical but that one spelling does not dump the overview while the other narrows.
func TestEveryCommandsOwnHelpMatchesItsHelpTopic(t *testing.T) {
	overview := len(usageText())
	for _, cmd := range subHelpOrder {
		var focused strings.Builder
		if !printSubHelp(&focused, cmd) {
			t.Errorf("%q has no focused help", cmd)
			continue
		}
		if focused.Len() >= overview {
			t.Errorf("`help %s` is %d bytes and the full overview is %d: a focused help that is "+
				"no shorter than the overview is not focused", cmd, focused.Len(), overview)
		}
	}
}
