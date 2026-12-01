package live

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aslom/cortex-portable/internal/livenames"
	"github.com/rossoctl/cortex/core/config"
	_ "github.com/rossoctl/cortex/core/plugins/all"
)

// makeDirAt builds a real portable directory at root/<DirName>, as Setup would.
func makeDirAt(t *testing.T, root string) string {
	t.Helper()
	noServerRunning(t)
	old := stdinIsTerminal
	stdinIsTerminal = func() bool { return true }
	t.Cleanup(func() { stdinIsTerminal = old })
	dir, err := Setup(Options{ApproveAll: true, Version: "test"}, root, t.TempDir(), os.Stderr, strings.NewReader(""))
	if err != nil {
		t.Fatalf("Setup in %s: %v", root, err)
	}
	if err := WriteDescriptor(dir, "test"); err != nil {
		t.Fatal(err)
	}
	return dir
}

// copyTree copies src to dst, as `cp -R` would.
func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		return os.WriteFile(target, b, info.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestRelocate_CopiedDirectoryBecomesUsable is the whole point: a directory copied
// somewhere else must end up with a config that points at where it now is, and at
// nothing outside it.
func TestRelocate_CopiedDirectoryBecomesUsable(t *testing.T) {
	origRoot := t.TempDir()
	orig := makeDirAt(t, origRoot)

	// Something in the history, so the test can show it survives the move.
	if err := os.WriteFile(filepath.Join(orig, livenames.SessionsName, "kept.jsonl"),
		[]byte(`{"event":"from before the move"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// And a hand-edit naming the directory, which a field-by-field rewrite would miss.
	cfgPath := livenames.ConfigPath(orig)
	body, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	edited := string(body) + "\n# my own note about " + orig + "\n"
	if err := os.WriteFile(cfgPath, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}

	newRoot := t.TempDir()
	moved := filepath.Join(newRoot, livenames.DirName)
	copyTree(t, orig, moved)

	// Before: the copy's config still points at the original.
	cfg := mustLoad(t, livenames.ConfigPath(moved))
	if !strings.HasPrefix(cfg.CostLedger.Dir, orig) {
		t.Fatalf("precondition failed: the copy's cost_ledger.dir is %q, expected it to still name "+
			"the original %q", cfg.CostLedger.Dir, orig)
	}

	// Inspect must call this a move, not a stranger.
	adoption, err := Inspect(moved)
	if err != nil {
		t.Fatal(err)
	}
	if adoption != Move {
		t.Fatalf("Inspect(copy) = %v, want Move", adoption)
	}

	d, err := livenames.LoadDescriptor(moved)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := PlanRelocation(moved, d)
	if err != nil {
		t.Fatal(err)
	}
	if plan == nil {
		t.Fatal("PlanRelocation found nothing to do for a copied directory")
	}
	if plan.From != filepath.Clean(orig) || plan.To != filepath.Clean(moved) {
		t.Errorf("plan is %s -> %s, want %s -> %s", plan.From, plan.To, orig, moved)
	}
	// Four: the three core paths plus the hand-added comment. A field-by-field rewrite
	// would have left the comment naming a directory that no longer exists.
	if plan.Occurrences < 4 {
		t.Errorf("the plan found %d occurrences of the old path; the three core paths plus a "+
			"hand-added line should be at least 4", plan.Occurrences)
	}

	if err := plan.Apply(moved, d); err != nil {
		t.Fatal(err)
	}

	// After: every path core derives is inside the NEW directory.
	cfg = mustLoad(t, livenames.ConfigPath(moved))
	for name, p := range map[string]string{
		"cost_ledger.dir":     cfg.CostLedger.Dir,
		"session.archive.dir": cfg.Session.Archive.Dir,
		"tls_bridge.ca_dir":   cfg.TLSBridge.CADir,
	} {
		if rel, rerr := filepath.Rel(moved, p); rerr != nil || strings.HasPrefix(rel, "..") {
			t.Errorf("after relocation %s is %q, which is not inside %q", name, p, moved)
		}
		if strings.Contains(p, orig) {
			t.Errorf("after relocation %s still names the ORIGINAL directory: %q", name, p)
		}
	}
	// The hand-edit was carried across, pointed at the new place.
	after, err := os.ReadFile(livenames.ConfigPath(moved))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(after), "my own note about "+moved) {
		t.Error("the hand-added comment was lost or left naming the old directory; the rewrite must " +
			"replace every occurrence and keep the user's edits")
	}
	// The history came with it.
	if _, err := os.Stat(filepath.Join(moved, livenames.SessionsName, "kept.jsonl")); err != nil {
		t.Errorf("the session history did not survive the move: %v", err)
	}
	// And the descriptor records where it was and where it came from.
	d2, err := livenames.LoadDescriptor(moved)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Clean(d2.Dir) != filepath.Clean(moved) {
		t.Errorf("descriptor.Dir is %q, want %q", d2.Dir, moved)
	}
	if filepath.Clean(d2.MovedFrom) != filepath.Clean(orig) {
		t.Errorf("descriptor.MovedFrom is %q, want %q", d2.MovedFrom, orig)
	}
	if d2.MoveCount != 1 {
		t.Errorf("descriptor.MoveCount is %d, want 1", d2.MoveCount)
	}
	if filepath.Clean(d2.Origin()) != filepath.Clean(orig) {
		t.Errorf("descriptor.Origin() is %q, want the original %q", d2.Origin(), orig)
	}

	// Idempotent: a second plan for the same place finds nothing.
	if again, aerr := PlanRelocation(moved, d2); aerr != nil || again != nil {
		t.Errorf("PlanRelocation on an already-relocated directory returned (%v, %v), want (nil, nil)", again, aerr)
	}
	// And Inspect now calls it a plain reuse.
	if a, ierr := Inspect(moved); ierr != nil || a != Reuse {
		t.Errorf("Inspect after relocation = (%v, %v), want Reuse", a, ierr)
	}
}

// TestWriteDescriptor_KeepsTheMoveHistory. Serve writes the descriptor on every boot,
// so without this the record that makes the NEXT relocation possible is erased by the
// first restart after a move.
func TestWriteDescriptor_KeepsTheMoveHistory(t *testing.T) {
	root := t.TempDir()
	dir := makeDirAt(t, root)
	d, err := livenames.LoadDescriptor(dir)
	if err != nil {
		t.Fatal(err)
	}
	d.MovedFrom = "/somewhere/old/.cortex-portable"
	d.MoveCount = 3
	d.OriginalDir = "/the/very/first/.cortex-portable"
	if err := writeDescriptor(dir, d); err != nil {
		t.Fatal(err)
	}
	// A boot.
	if err := WriteDescriptor(dir, "test"); err != nil {
		t.Fatal(err)
	}
	got, err := livenames.LoadDescriptor(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.MoveCount != 3 || got.MovedFrom != "/somewhere/old/.cortex-portable" {
		t.Errorf("a boot erased the move history: MoveCount=%d MovedFrom=%q", got.MoveCount, got.MovedFrom)
	}
	if got.OriginalDir != "/the/very/first/.cortex-portable" {
		t.Errorf("a boot erased OriginalDir: %q", got.OriginalDir)
	}
}

// TestRelocate_RefusesARewriteThatWouldPointOutside is the safety property: the rewrite
// is validated before it is written, and a config that would put core's paths outside
// the directory is refused rather than saved.
func TestRelocate_RefusesARewriteThatWouldPointOutside(t *testing.T) {
	root := t.TempDir()
	dir := makeDirAt(t, root)
	d, err := livenames.LoadDescriptor(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Point the ledger somewhere the rewrite cannot fix, then claim the directory
	// moved. The old prefix is absent from that line, so the rewrite leaves it outside.
	body, err := os.ReadFile(livenames.ConfigPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "elsewhere")
	patched := strings.Replace(string(body), `dir: "`+livenames.CostDir(dir)+`"`, `dir: "`+outside+`"`, 1)
	if patched == string(body) {
		t.Fatal("could not patch the cost ledger dir; the template must have changed")
	}
	if err := os.WriteFile(livenames.ConfigPath(dir), []byte(patched), 0o600); err != nil {
		t.Fatal(err)
	}
	d.Dir = "/pretend/old/.cortex-portable"

	_, err = PlanRelocation(dir, d)
	if err == nil {
		t.Fatal("PlanRelocation accepted a config whose cost ledger points outside the directory")
	}
	if !strings.Contains(err.Error(), "NOT inside") {
		t.Errorf("the refusal does not explain the problem: %v", err)
	}
	// And it wrote nothing: the bad config is still exactly as the test left it.
	after, err := os.ReadFile(livenames.ConfigPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != patched {
		t.Error("PlanRelocation modified the config although it refused the plan")
	}
}

// TestInspect_RefusesAForeignDirectoryStill: relaxing the path check must not relax the
// authorship check. A directory with no usable descriptor is still refused.
func TestInspect_RefusesAForeignDirectoryStill(t *testing.T) {
	dir := filepath.Join(t.TempDir(), livenames.DirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "somebody-elses.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := Inspect(dir)
	if a != Refuse || err == nil {
		t.Fatalf("Inspect adopted a directory with no descriptor (%v, %v)", a, err)
	}
}

func mustLoad(t *testing.T, path string) *config.Config {
	t.Helper()
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("loading %s: %v", path, err)
	}
	config.ApplyPreset(cfg)
	return cfg
}
