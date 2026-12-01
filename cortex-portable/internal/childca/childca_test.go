package childca

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testPEM = "-----BEGIN CERTIFICATE-----\nZmFrZQ==\n-----END CERTIFICATE-----\n"

// TestTheFileCanBeReadMoreThanOnce is the regression test for the mechanism this
// package REJECTED, and the reason it is a named test rather than a line in a bigger one.
//
// The first implementation passed the CA as /dev/fd/N backed by an unlinked temp file:
// nothing in any directory, gone even on kill -9. Measured on macOS, opening /dev/fd/N
// does not make an independent file description — it shares the parent's, offset
// included — so the child's FIRST read returned the PEM and its SECOND returned ZERO
// BYTES. A loader that reads a CA file once would have worked; one that reads it twice
// gets an empty trust store and fails every verification with no useful error.
//
// Reading the same path twice and getting the same bytes is therefore the property that
// made a named temp file the answer. It would pass trivially on any correct
// implementation, which is the point: it fails on the clever one.
func TestTheFileCanBeReadMoreThanOnce(t *testing.T) {
	m, err := Materialise([]byte(testPEM), t.TempDir())
	if err != nil {
		t.Fatalf("Materialise: %v", err)
	}
	defer m.Remove()

	for i := 1; i <= 3; i++ {
		got, rerr := os.ReadFile(m.CAPath)
		if rerr != nil {
			t.Fatalf("read %d: %v", i, rerr)
		}
		if string(got) != testPEM {
			t.Fatalf("read %d returned %d bytes (%q), want the whole PEM (%d bytes). "+
				"An offset is being shared between reads -- see this test's doc comment",
				i, len(got), string(got), len(testPEM))
		}
	}
}

// TestRemoveLeavesNothingBehind is the other half of the promise: the file exists for
// the command and not one moment longer.
func TestRemoveLeavesNothingBehind(t *testing.T) {
	dir := t.TempDir()
	m, err := Materialise([]byte(testPEM), dir)
	if err != nil {
		t.Fatalf("Materialise: %v", err)
	}
	if _, serr := os.Stat(m.CAPath); serr != nil {
		t.Fatalf("the CA should exist before Remove: %v", serr)
	}
	m.Remove()

	ents, derr := os.ReadDir(dir)
	if derr != nil {
		t.Fatal(derr)
	}
	for _, e := range ents {
		t.Errorf("%s survived Remove; nothing should", e.Name())
	}
	// Idempotent, so a deferred call after an explicit one is safe.
	m.Remove()
	(*Materialised)(nil).Remove()
}

// TestEmptyDirMeansTmpdirThenTmp pins the behaviour the user asked for by name: $TMPDIR
// when set, /tmp when not. os.TempDir is what implements it; this asserts we actually
// defer to it rather than hardcoding a path.
func TestEmptyDirMeansTmpdirThenTmp(t *testing.T) {
	want := t.TempDir()
	t.Setenv("TMPDIR", want)
	if got := os.TempDir(); filepath.Clean(got) != filepath.Clean(want) {
		t.Fatalf("os.TempDir() = %q with TMPDIR=%q; this test's premise is wrong", got, want)
	}

	m, err := Materialise([]byte(testPEM), "")
	if err != nil {
		t.Fatalf("Materialise: %v", err)
	}
	defer m.Remove()

	if parent := filepath.Dir(m.CAPath); filepath.Clean(parent) != filepath.Clean(want) {
		t.Errorf("CA landed in %s, want it under TMPDIR (%s)", parent, want)
	}
}

// TestPathsAreAbsolute matters because the path is handed to a CHILD, which may have a
// different working directory -- and a relative dir is exactly what the TMPDIR-denied
// fallback passes.
func TestPathsAreAbsolute(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	defer func() { _ = os.Chdir(cwd) }()

	m, merr := Materialise([]byte(testPEM), ".")
	if merr != nil {
		t.Fatalf("Materialise into \".\": %v", merr)
	}
	defer m.Remove()

	if !filepath.IsAbs(m.CAPath) {
		t.Errorf("CAPath = %q, want absolute: the child may run elsewhere", m.CAPath)
	}
	if m.BundlePath != "" && !filepath.IsAbs(m.BundlePath) {
		t.Errorf("BundlePath = %q, want absolute", m.BundlePath)
	}
}

// TestModeIsOwnerOnly: the CA is public, but the bundle is this machine's trust list and
// the directory it lands in may be shared.
func TestModeIsOwnerOnly(t *testing.T) {
	m, err := Materialise([]byte(testPEM), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Remove()
	for _, p := range m.paths {
		st, serr := os.Stat(p)
		if serr != nil {
			t.Fatal(serr)
		}
		if got := st.Mode().Perm(); got != 0o600 {
			t.Errorf("%s has mode %o, want 600", filepath.Base(p), got)
		}
	}
}

// TestBundleLeadsWithTheBridgeCAAndKeepsTheRoots checks the one piece of content logic
// here. Order is not security-relevant for a CA list, but a missing newline between the
// two PEMs is: it would fuse two blocks into one unparseable lump, and every root after
// it would be silently dropped.
func TestBundleLeadsWithTheBridgeCAAndKeepsTheRoots(t *testing.T) {
	roots, rootsFile := readFirst(systemRootFiles)
	m, err := Materialise([]byte(strings.TrimSuffix(testPEM, "\n")), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Remove()

	if roots == nil {
		if m.BundlePath != "" {
			t.Errorf("no readable platform roots, so BundlePath should be empty, got %q", m.BundlePath)
		}
		t.Skip("no readable platform root bundle on this machine; the degradation path is what ran")
	}
	if m.BundlePath == "" {
		t.Fatalf("%s is readable, so a bundle should have been built", rootsFile)
	}
	got, rerr := os.ReadFile(m.BundlePath)
	if rerr != nil {
		t.Fatal(rerr)
	}
	// Fed a PEM with no trailing newline on purpose: that is where fusing would happen.
	if !bytes.HasPrefix(got, []byte(strings.TrimSuffix(testPEM, "\n")+"\n")) {
		t.Errorf("bundle does not start with the bridge CA followed by a newline; first 120 bytes: %q",
			got[:min(120, len(got))])
	}
	if !bytes.Contains(got, roots) {
		t.Errorf("bundle does not contain the platform roots from %s verbatim", rootsFile)
	}
	if m.Roots != rootsFile {
		t.Errorf("Roots = %q, want %q", m.Roots, rootsFile)
	}
}
