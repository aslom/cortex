package livenames

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// descriptorJSON is the smallest descriptor LoadDescriptor accepts, built from the
// current SchemaVersion so a bump does not break every test that needs one.
func descriptorJSON(dir string) string {
	return fmt.Sprintf(`{"schema":%d,"dir":%q}`, SchemaVersion, dir)
}

func TestDescriptorRoundTrip(t *testing.T) {
	dir := t.TempDir()
	want := Descriptor{Schema: SchemaVersion, Dir: dir, TrustDir: TrustDir(dir), PID: 4242, Version: "v1"}
	b := fmt.Sprintf(`{"schema":%d,"dir":%q,"trustDir":%q,"pid":4242,"version":"v1"}`,
		SchemaVersion, dir, TrustDir(dir))
	if err := os.WriteFile(DescriptorPath(dir), []byte(b), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := LoadDescriptor(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Dir != want.Dir || got.PID != want.PID || got.Version != want.Version {
		t.Errorf("round trip lost something: %+v", got)
	}
}

// TestLoadDescriptor_RefusesAnUnknownSchema: every field in this file is used to decide
// whether an os.RemoveAll is safe, so a format this binary does not understand must
// stop rather than be guessed at.
func TestLoadDescriptor_RefusesAnUnknownSchema(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(DescriptorPath(dir), []byte(`{"schema":99,"dir":"`+dir+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := LoadDescriptor(dir)
	if err == nil {
		t.Fatal("LoadDescriptor accepted schema 99")
	}
	if !strings.Contains(err.Error(), "newer cortex-portable") {
		t.Errorf("the refusal does not explain who wrote it: %v", err)
	}
}

func TestFind_WalksUpAndStopsAtHome(t *testing.T) {
	home := t.TempDir()
	project := filepath.Join(home, "work", "project")
	deep := filepath.Join(project, "a", "b")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(project, DirName)
	if err := os.MkdirAll(live, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(DescriptorPath(live), []byte(descriptorJSON(live)), 0o600); err != nil {
		t.Fatal(err)
	}
	gotDir, d, err := Find(deep, home)
	if err != nil {
		t.Fatalf("Find from two levels below: %v", err)
	}
	if gotDir != live || d.Dir != live {
		t.Errorf("Find found %q, want %q", gotDir, live)
	}

	// A descriptor IN the home directory must not be found: one stray directory there
	// would otherwise capture every project on the machine.
	homeLive := filepath.Join(home, DirName)
	if err := os.MkdirAll(homeLive, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(DescriptorPath(homeLive), []byte(descriptorJSON(homeLive)), 0o600); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(home, "other")
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Find(sibling, home); err == nil {
		t.Error("Find returned the descriptor in $HOME; the walk must stop before it")
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/plain/path":     "/plain/path",
		"/with a space/x": `'/with a space/x'`,
		"/with'quote":     `'/with'\''quote'`,
		"/with$dollar":    `'/with$dollar'`,
	} {
		if got := ShellQuote(in); got != want {
			t.Errorf("ShellQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestGitIgnoreIgnoresItself is the mechanism that keeps `git status` silent: a single
// "*" ignores every file in the directory INCLUDING .gitignore, so git descends and
// finds nothing to report. An exception for itself would make the directory show up.
func TestGitIgnoreIgnoresItself(t *testing.T) {
	if !strings.Contains(GitIgnoreBody, "\n*\n") {
		t.Error("the .gitignore body has no bare * line")
	}
	if strings.Contains(GitIgnoreBody, "!") {
		t.Error("the .gitignore body has a negation, which would make some file visible to git")
	}
}

// TestPortsAreDistinctAndLoopback: the whole point of the 47800 block is that an
// installed Cortex (47600) and cortex --live-distribution (47700) can run at the same
// time and never be mistaken for this one.
func TestPortsAreDistinctAndLoopback(t *testing.T) {
	addrs := []string{ForwardProxyAddr, SessionAPIAddr, StatsAddr, TransparentProxyAddr, HealthAddr}
	seen := map[string]bool{}
	for _, a := range addrs {
		if !strings.HasPrefix(a, "127.0.0.1:") {
			t.Errorf("%s is not on loopback", a)
		}
		if seen[a] {
			t.Errorf("%s is used twice", a)
		}
		seen[a] = true
		for _, taken := range []string{":476", ":477"} {
			if strings.Contains(a, taken) {
				t.Errorf("%s is in a block another Cortex uses (%s…)", a, taken)
			}
		}
	}
}

// TestFind_FindsADescriptorWhenHomeIsTheWorkingDirectory is the sandbox case: $HOME is
// the workspace, so the server's directory is $HOME/.cortex-portable and `exec` runs
// from $HOME. Stopping the walk BEFORE $HOME sent that to the port probe with a note
// saying nothing was found, which is both wrong and misleading.
func TestFind_FindsADescriptorWhenHomeIsTheWorkingDirectory(t *testing.T) {
	home := t.TempDir()
	live := filepath.Join(home, DirName)
	if err := os.MkdirAll(live, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(DescriptorPath(live), []byte(descriptorJSON(live)), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, d, err := Find(home, home)
	if err != nil {
		t.Fatalf("Find from $HOME itself: %v", err)
	}
	if dir != live || d.Dir != live {
		t.Errorf("Find found %q, want %q", dir, live)
	}

	// ...and a project BELOW $HOME still must not pick it up: one stray directory
	// there would otherwise capture every project on the machine.
	project := filepath.Join(home, "work", "project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Find(project, home); err == nil {
		t.Error("Find climbed into $HOME's descriptor from a project below it")
	}
}

// TestSelfFrom covers the spelling this program uses for its own name in every command
// it prints. It matters because the tool is downloaded and run in place, so
// "cortex-portable" is often NOT on the PATH -- and suggesting it anyway produces
// "command not found" from our own advice.
func TestSelfFrom(t *testing.T) {
	cases := []struct {
		name   string
		argv0  string
		exe    string
		exeErr error
		want   string
	}{
		{"resolved through the PATH", "cortex-portable", "/opt/bin/cortex-portable", nil, "cortex-portable"},
		{"no argv0 at all", "", "", nil, "cortex-portable"},
		// Run in place. The printed form is ABSOLUTE, not "./cortex-portable": the
		// commands it appears in are meant for another shell, usually in another
		// directory, where "./" names nothing.
		{"run in place", "./cortex-portable", "/home/me/cortex-portable", nil, "/home/me/cortex-portable"},
		{"by relative path", "../dl/cortex-portable", "/home/me/dl/cortex-portable", nil, "/home/me/dl/cortex-portable"},
		{"by absolute path", "/usr/local/bin/cs", "/usr/local/bin/cs", nil, "/usr/local/bin/cs"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := selfFrom(c.argv0, func() (string, error) { return c.exe, c.exeErr })
			if got != c.want {
				t.Errorf("selfFrom(%q) = %q, want %q", c.argv0, got, c.want)
			}
		})
	}

	// With os.Executable failing, it still must not print something unusable.
	got := selfFrom("./cortex-portable", func() (string, error) { return "", os.ErrNotExist })
	if !filepath.IsAbs(got) {
		t.Errorf("selfFrom fell back to %q, which is not absolute; a relative path in a command "+
			"meant for another shell names nothing there", got)
	}
}
