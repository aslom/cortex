package updater

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestPruneKeptRemovesTheThreeNamesAndNothingElse.
//
// Three different things keep a previous binary, under three different names, and the
// reason they differ is in livenames.OldBinary: `<target>-old` is meant to be SEEN and
// run, because somebody whose new version misbehaves needs the old one obviously present
// and obviously executable, while `<target>.old` is debris that an update deletes as soon
// as the new binary answers. The third, `<target>-old-<version>`, was written by the
// separate cortex-portable-updater's --self-update, which no longer exists -- and that is
// exactly why it is still matched: a cleanup that ignores the files left by the version
// it replaced is not a cleanup.
//
// The other half of this test is the bystander. Deleting by shape ("anything that looks
// old") next to a binary somebody keeps their own files beside is how a tidy-up becomes
// data loss, so the match is two exact names plus one anchored glob.
func TestPruneKeptRemovesTheThreeNamesAndNothingElse(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "cortex-portable")

	write := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("cortex-portable")
	kept := []string{
		write("cortex-portable-old"),
		write("cortex-portable.old"),
		write("cortex-portable-old-v0.10.4-portable.1"),
		write("cortex-portable-old-v0.10.4-portable.2"),
	}
	survivors := []string{
		// Not ours: a different binary's backups, and a user's own notes. Each one is a
		// file somebody would be upset to lose, and none is named by the two exact names
		// or the anchored glob.
		write("agentop.old"),
		write("cortex-portable-notes.old.txt"),
		write("old-cortex-portable"),
		write("cortex-portable2-old"),
	}
	// NOT tested: a differently-cased "cortex-portable-OLD". It looks like the obvious
	// bystander and it is not one -- on macOS's case-insensitive APFS it IS
	// <target>-old, so os.Lstat finds it under the lower-case name and os.Remove
	// deletes it. That is correct on that filesystem and wrong on Linux, and no code
	// here can tell the two apart, so asserting either way would make this test pass or
	// fail on the environment rather than on the behaviour. (Measured: it failed here
	// first time, which is how the case came up.)

	removed, err := PruneKept(target)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != len(kept) {
		t.Errorf("PruneKept removed %d files (%v), want %d", len(removed), removed, len(kept))
	}
	for _, k := range kept {
		if _, serr := os.Stat(k); serr == nil {
			t.Errorf("%s was left behind", filepath.Base(k))
		}
		if !slices.Contains(removed, k) {
			t.Errorf("%s was not reported as removed", filepath.Base(k))
		}
	}
	for _, s := range survivors {
		if _, serr := os.Stat(s); serr != nil {
			t.Errorf("PruneKept deleted %s, which it does not own", filepath.Base(s))
		}
	}
	// The binary itself is not a kept copy.
	if _, serr := os.Stat(target); serr != nil {
		t.Error("PruneKept deleted the binary it was asked to prune beside")
	}

	// The two exact names come first and in a fixed order, whatever the directory holds,
	// so the output of `update --prune-old` does not reshuffle between runs.
	if len(removed) >= 2 {
		if removed[0] != target+"-old" || removed[1] != target+".old" {
			t.Errorf("the reported order starts %v; the two exact names come first", removed[:2])
		}
	}
}

// TestPruneKeptIsIdempotent: running it twice must not be an error. A cleanup command
// that fails when there is nothing to clean up cannot be put in a script.
func TestPruneKeptIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "cortex-portable")
	if err := os.WriteFile(target, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		removed, err := PruneKept(target)
		if err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
		if len(removed) != 0 {
			t.Errorf("call %d removed %v, want nothing", i+1, removed)
		}
	}
}

// TestPruneKeptLeavesDirectoriesAlone.
//
// A staging directory is named .cortex-portable-update-* and so is not matched, but a
// DIRECTORY called cortex-portable-old is: somebody who keeps an old release unpacked
// beside the new one would have it matched by name. os.Remove would fail on a non-empty
// one and silently succeed on an empty one, and silently removing a directory somebody
// made is the worse of the two.
func TestPruneKeptLeavesDirectoriesAlone(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "cortex-portable")
	if err := os.WriteFile(target, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := filepath.Join(dir, "cortex-portable-old")
	if err := os.Mkdir(d, 0o755); err != nil {
		t.Fatal(err)
	}
	removed, err := PruneKept(target)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 0 {
		t.Errorf("PruneKept removed %v; a directory is not a kept binary", removed)
	}
	if fi, serr := os.Stat(d); serr != nil || !fi.IsDir() {
		t.Error("PruneKept removed a directory named like a kept binary")
	}
}

// TestPruneKeptRefusesAnEmptyTarget: "" would make the glob "-old-*" and the exact names
// "-old" and ".old", matching files in the process's working directory rather than beside
// any binary. An error is the only safe answer.
func TestPruneKeptRefusesAnEmptyTarget(t *testing.T) {
	if _, err := PruneKept(""); err == nil {
		t.Fatal("PruneKept(\"\") succeeded; with no target the patterns match the working directory")
	}
}
