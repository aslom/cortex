package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestTheUpdateParserAcceptsEveryFlagItAdvertises.
//
// The `rm --help` bug, applied to the command with the most flags. `--help` once sat in
// rm's advertised list with no case in its parser, so the parser rejected a flag its own
// error message named -- two literals, one of them a lie. `update` has thirteen flags and
// three of them take values, which is three more chances for the same mistake.
//
// This asserts the PARSER, not the tables: TestHelpTablesAreComplete already checks that
// every advertised flag has a description, and a table agreeing with itself is not the
// property that matters.
func TestTheUpdateParserAcceptsEveryFlagItAdvertises(t *testing.T) {
	// A usable value per flag that needs one. Deliberately not read from flagArg: that
	// map holds the placeholder to PRINT ("VERSION"), and a parser handed its own
	// placeholder would be tested against a value no user would type.
	values := map[string]string{
		"--to":      "v0.10.4-portable.1",
		"--ref":     "v0.10.4-portable.1",
		"--target":  "./cortex-portable",
		"--min-age": "6h",
	}
	for _, f := range cmdFlags["update"] {
		switch f {
		case "--help":
			// Answered by printing, which returns 0 rather than -1, and is covered by
			// TestEveryCommandAnswersItsOwnHelp.
			continue
		}
		argv := []string{f}
		if v, ok := values[f]; ok {
			argv = append(argv, v)
		}
		// --check keeps every one of these from reaching the network: parse returns the
		// options and the caller decides, and this never calls the caller.
		if _, code := parseUpdateFlags(argv); code != -1 {
			t.Errorf("update advertises %s and its parser answered %d for %q.\n"+
				"Every flag in cmdFlags[\"update\"] needs a case in parseUpdateFlags.",
				f, code, strings.Join(argv, " "))
		}
		// And in the --flag=VALUE spelling, which is the one that gets forgotten: the
		// two forms were handled in different places in this file once, which is how
		// --dir and --dir= came to disagree.
		if v, ok := values[f]; ok {
			if _, code := parseUpdateFlags([]string{f + "=" + v}); code != -1 {
				t.Errorf("update accepts %s %s but not %s=%s", f, v, f, v)
			}
		}
	}
}

// TestUpdateRefusesFlagsThatContradictEachOther.
//
// Each of these pairs asks for two different things, and in each case resolving it by
// precedence would make one flag look as though it had been honoured. The refusals are
// what make that impossible, so they are worth stating as a table.
func TestUpdateRefusesFlagsThatContradictEachOther(t *testing.T) {
	for _, c := range []struct {
		argv []string
		why  string
	}{
		{[]string{"--latest", "--to", "v0.10.4-portable.1"},
			"--latest takes the newest release and --to takes the one you name"},
		{[]string{"--check", "--yes"},
			"--check changes nothing, so there is nothing for --yes to approve"},
		{[]string{"--check", "--restart"},
			"--check changes nothing, so there is nothing to restart"},
		{[]string{"--list", "--keep-backup"},
			"--list changes nothing, so there is no backup to keep"},
		{[]string{"--check", "--list"},
			"--check compares one release; --list shows all of them"},
	} {
		if _, code := parseUpdateFlags(c.argv); code != 2 {
			t.Errorf("parseUpdateFlags(%q) = %d, want 2: %s",
				strings.Join(c.argv, " "), code, c.why)
		}
	}

	// And the combinations that are NOT contradictions, because a refusal that is too
	// eager is as bad as one that is missing. --to with --restart is the normal way to
	// put a serving instance onto a named release.
	for _, argv := range [][]string{
		{"--to", "v0.10.4-portable.1", "--restart"},
		{"--latest", "--yes", "--restart", "--force"},
		{"--check"},
		{"--list"},
		{"--min-age", "0", "--yes"},
		{"--prune-old"},
	} {
		if _, code := parseUpdateFlags(argv); code != -1 {
			t.Errorf("parseUpdateFlags(%q) = %d, want -1: these flags do not contradict "+
				"each other", strings.Join(argv, " "), code)
		}
	}
}

// TestUpdateDefaultsToTheSixHourWait pins the number and the reason it exists: a release
// that turns out to be broken gets a window in which no unattended machine has taken it.
// Matching cortex's own update.wait is the point, so a change here is a change to that
// agreement rather than a tweak.
func TestUpdateDefaultsToTheSixHourWait(t *testing.T) {
	o, code := parseUpdateFlags(nil)
	if code != -1 {
		t.Fatalf("a bare `update` is a usage error (%d)", code)
	}
	if o.minAge != 6*time.Hour {
		t.Errorf("the default --min-age is %s, want 6h -- the same number and the same reason "+
			"as cortex's own update.wait", o.minAge)
	}
}

func TestParseAge(t *testing.T) {
	for _, c := range []struct {
		in   string
		want time.Duration
	}{
		{"0", 0},
		{"6h", 6 * time.Hour},
		{"90m", 90 * time.Minute},
		// A bare day count, because "2d" is what people type for this and
		// time.ParseDuration has no day unit -- it answers "unknown unit d".
		{"2d", 48 * time.Hour},
		{"0d", 0},
	} {
		got, err := parseAge(c.in)
		if err != nil {
			t.Errorf("parseAge(%q): %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("parseAge(%q) = %s, want %s", c.in, got, c.want)
		}
	}
	for _, bad := range []string{"soon", "6 hours", "d", "-", ""} {
		if _, err := parseAge(bad); err == nil {
			t.Errorf("parseAge(%q) succeeded; a duration this command cannot read must be a "+
				"usage error rather than a silent zero", bad)
		}
	}
}

// TestSameFileRecognisesTwoSpellingsOfOneBinary.
//
// This is what decides whether `update` says "(this binary)" and whether it warns that
// the process is still running the old code. Both are notes rather than behaviour, which
// is exactly why the check must not produce a FALSE positive: telling somebody they just
// replaced the binary they are running, when they did not, sends them looking for a
// problem that is not there.
func TestSameFileRecognisesTwoSpellingsOfOneBinary(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "cortex-portable")
	if err := os.WriteFile(a, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "cortex-portable-old")
	if err := os.WriteFile(other, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	// The same file by an unclean path.
	if !sameFile(a, filepath.Join(dir, ".", "cortex-portable")) {
		t.Error("sameFile missed two spellings of one path")
	}
	// The same file through a symlink, which is the case os.Executable's EvalSymlinks
	// exists for.
	link := filepath.Join(dir, "linked")
	if err := os.Symlink(a, link); err == nil && !sameFile(a, link) {
		t.Error("sameFile missed a symlink to the same file")
	}
	// Byte-identical contents are NOT the same file. This is the false positive worth
	// guarding: these two differ only in name.
	if sameFile(a, other) {
		t.Error("sameFile says two different files with identical contents are one file")
	}
	// A path that does not exist is not the same as anything, including itself being
	// empty -- "" is what selfBinary() returns when it cannot answer.
	if sameFile(a, "") || sameFile("", a) || sameFile("", "") {
		t.Error("sameFile treated an unknown path as a match")
	}
	if sameFile(a, filepath.Join(dir, "absent")) {
		t.Error("sameFile matched a path that does not exist")
	}
}

// TestAgeReadsAsSomethingAPersonCanAct0n: the age is printed next to a question about
// whether to install, so "20m0s" and "3d4h0m0s" are useful and "488h13m52.4s" is not.
func TestAgeReadsAsSomethingAPersonCanActOn(t *testing.T) {
	for _, c := range []struct {
		ago  time.Duration
		want string
	}{
		{20 * time.Minute, "20m0s"},
		{90 * time.Minute, "1h30m0s"},
		{3*24*time.Hour + 4*time.Hour, "3d4h0m0s"},
	} {
		if got := age(time.Now().Add(-c.ago)); got != c.want {
			t.Errorf("age(%s ago) = %q, want %q", c.ago, got, c.want)
		}
	}
	// Seconds are rounded away under a day: the age rule is in hours, and a number that
	// changes between two reads of the same screen reads as noise.
	if got := age(time.Now().Add(-(20*time.Minute + 29*time.Second))); got != "20m0s" {
		t.Errorf("age did not round seconds away: %q", got)
	}
}
