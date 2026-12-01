package live

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aslom/cortex-portable/internal/livenames"
	"github.com/rossoctl/cortex/core/config"
	_ "github.com/rossoctl/cortex/core/plugins/all"
)

// TestCheckDir_Refusals is the table behind os.RemoveAll. Each row is a catastrophe
// this function exists to prevent, so a row removed from here is a decision, not a
// cleanup.
func TestCheckDir_Refusals(t *testing.T) {
	home := "/Users/someone"
	cwd := "/Users/someone/project"
	cases := []struct {
		name    string
		dir     string
		cwd     string
		home    string // "" means the shared home above
		wantErr string
	}{
		{"the working directory itself", cwd, cwd, "", "the current directory itself"},
		{"home", home, cwd, "", "your home directory"},
		// /Users is caught one rule earlier (top-level), which is also correct; this
		// row exercises the containment rule itself, with a home further down.
		{"a parent of home", "/a/b", cwd, "/a/b/c/home", "contains your home directory"},
		{"the filesystem root", "/", cwd, "", "filesystem root"},
		{"a top-level directory", "/opt", cwd, "", "top-level directory"},
		{"inside ~/.cortex", home + "/.cortex/live", cwd, "", "exists in order not to touch"},
		{"~/.cortex itself", home + "/.cortex", cwd, "", "exists in order not to touch"},
		// Allowed, and this is the sandbox case: $HOME is the workspace, so the default
		// lands under it and there is no project directory to cd to. Refusing this left
		// a sandboxed user with nowhere to run at all.
		{"the default, run from home", home + "/" + livenames.DirName, home, "", ""},
		{"a subdirectory of home", home + "/work/" + livenames.DirName, home + "/work", "", ""},
		// core/config expands ${ENV_VAR} in the file this path is written into, so a
		// "${" fails somewhere else entirely; the quote and backslash break the scalar.
		{"a path with ${", "/tmp/x${HOME}/live", cwd, "", "contains"},
		{"a path with a quote", `/tmp/x"y/live`, cwd, "", "contains"},
		{"a relative path", "relative/live", cwd, "", "not absolute"},
		// Allowed: an explicit --dir is the user's own statement of where to write,
		// and refusing /tmp would break every unattended run.
		{"an explicit path outside cwd", "/tmp/eval/live", cwd, "", ""},
		{"the default under a project", cwd + "/" + livenames.DirName, cwd, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := c.home
			if h == "" {
				h = home
			}
			err := CheckDir(c.dir, c.cwd, h)
			switch {
			case c.wantErr == "" && err != nil:
				t.Fatalf("CheckDir(%q) refused it: %v", c.dir, err)
			case c.wantErr == "":
				return
			case err == nil:
				t.Fatalf("CheckDir(%q) allowed it; it must be refused", c.dir)
			case !strings.Contains(err.Error(), c.wantErr):
				t.Fatalf("CheckDir(%q) said %q, which does not mention %q", c.dir, err, c.wantErr)
			}
		})
	}
}

// loadTemplate writes the generated config into a temp dir and loads it the way the
// server does, so these tests check the config core actually sees.
func loadTemplate(t *testing.T, opt Options) (string, *config.Config) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), livenames.DirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := livenames.ConfigPath(dir)
	if err := os.WriteFile(path, []byte(configYAML(dir, opt)), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("the generated config does not load: %v", err)
	}
	config.ApplyPreset(cfg)
	if err := config.Validate(cfg); err != nil {
		t.Fatalf("the generated config does not validate: %v", err)
	}
	return dir, cfg
}

// TestConfig_WritesNothingOutsideTheDirectory is the first review focus. Every path
// core can be told to write to must be inside the one directory the user approved, and
// the cost ledger is the one that bites: cost_ledger.enabled with no dir: writes to
// ~/.cortex/cost on a machine that never installed Cortex.
func TestConfig_WritesNothingOutsideTheDirectory(t *testing.T) {
	dir, cfg := loadTemplate(t, Options{})
	paths := map[string]string{
		"cost_ledger.dir":     cfg.CostLedger.Dir,
		"session.archive.dir": cfg.Session.Archive.Dir,
		"tls_bridge.ca_dir":   cfg.TLSBridge.CADir,
	}
	for name, p := range paths {
		if p == "" {
			t.Errorf("%s is empty, which means core picks a default -- and every default is "+
				"outside this directory", name)
			continue
		}
		if !filepath.IsAbs(p) {
			t.Errorf("%s = %q is relative; the loader refuses relative paths for some of these and "+
				"resolves others against the process's cwd", name, p)
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || strings.HasPrefix(rel, "..") {
			t.Errorf("%s = %q is NOT inside %q", name, p, dir)
		}
	}
	if cfg.MemoryLimitBytes(false) == 0 {
		t.Error("memory.limit_mb has no effect: the 2048 default applies only to a local install, " +
			"and this is not one")
	}
}

// TestConfig_BindsNoTransparentListener is the second review focus, and the comment in
// configYAML explains why it is not obvious: core's preset REFILLS an empty
// transparent_proxy_addr with ":8082" on every interface, so leaving the key out
// relocates the listener instead of removing it.
func TestConfig_BindsNoTransparentListener(t *testing.T) {
	_, cfg := loadTemplate(t, Options{})
	plan, err := config.ListenerPlan(cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	var names, addrs []string
	for _, p := range plan {
		names = append(names, p.Name)
		addrs = append(addrs, p.Addr)
	}
	slices.Sort(names)
	want := []string{"forward-proxy", "health", "session-api", "stats"}
	if !slices.Equal(names, want) {
		t.Errorf("the plan is %v, want exactly %v", names, want)
	}
	for _, a := range addrs {
		if !strings.HasPrefix(a, "127.0.0.1:") {
			t.Errorf("listener address %q is not on loopback", a)
		}
	}
	// The companion assertion, and the reason this test cannot rot: with the flag
	// false the plan MUST grow a fifth listener. If it does not, the `true` above has
	// stopped meaning anything and this test would keep passing while the bind
	// returned.
	planWithRedirect, err := config.ListenerPlan(cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(planWithRedirect) <= len(plan) {
		t.Errorf("ListenerPlan(cfg, false) planned %d listeners and ListenerPlan(cfg, true) planned "+
			"%d. The argument is what stops the transparent listener binding, so if both are the "+
			"same, this test no longer proves anything", len(planWithRedirect), len(plan))
	}
}

// TestConfig_DoesNotEnableContextGuru guards a write that no config can redirect.
//
// core/plugins/contextguru keeps per-session state in SQLite at a path that is NOT
// configurable (statedb.go, stateDBPath): ~/.cortex on a local install, and
// os.UserCacheDir()/cortex otherwise -- on macOS ~/Library/Caches/cortex. This is not
// a local install, so enabling that plugin writes outside the approved directory on
// the first turn, and it FAILS OPEN to memory, so it would do that silently.
//
// If that plugin ever takes a path setting, point it inside the directory and delete
// this test.
func TestConfig_DoesNotEnableContextGuru(t *testing.T) {
	_, cfg := loadTemplate(t, Options{})
	var names []string
	for _, p := range cfg.Pipeline.Outbound.Plugins {
		names = append(names, p.Name)
	}
	if slices.Contains(names, "context-guru") {
		t.Error("the config enables context-guru, which writes its state database outside the " +
			"approved directory with no way to redirect it (core/plugins/contextguru/statedb.go)")
	}
	want := []string{"inference-parser", "mcp-parser", "a2a-parser"}
	if !slices.Equal(names, want) {
		t.Errorf("outbound plugins are %v, want %v. Adding one is a decision about what this mode "+
			"can read AND about where it writes: check the new plugin for a state file before "+
			"changing this", names, want)
	}
}

// TestConfig_OptionsReachTheConfig covers the two flags the end-to-end test depends on.
func TestConfig_OptionsReachTheConfig(t *testing.T) {
	caFile := filepath.Join(t.TempDir(), "upstream-ca.pem")
	if err := os.WriteFile(caFile, []byte("placeholder\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, cfg := loadTemplate(t, Options{UpstreamCABundle: caFile, BridgePorts: []int{8443, 50000}})
	if cfg.TLSBridge.UpstreamCABundle != caFile {
		t.Errorf("upstream_ca_bundle is %q, want %q", cfg.TLSBridge.UpstreamCABundle, caFile)
	}
	if !slices.Equal(cfg.TLSBridge.Ports, []int{8443, 50000}) {
		t.Errorf("tls_bridge.ports is %v, want [8443 50000]", cfg.TLSBridge.Ports)
	}
}

// TestConfig_SaysItsKeyIsNotOnDisk: the header is the first thing somebody who copies
// this file reads, and it is the only warning such a copy carries.
func TestConfig_SaysItsKeyIsNotOnDisk(t *testing.T) {
	body := configYAML("/tmp/x/"+livenames.DirName, Options{})
	for _, want := range []string{"PUBLIC", "never written anywhere", "copying this file"} {
		if !strings.Contains(body, want) {
			t.Errorf("the config header does not mention %q", want)
		}
	}
	if strings.Contains(body, "tls.key") && !strings.Contains(body, "There is no tls.key") {
		t.Error("the config mentions tls.key other than to say there is none")
	}
}

// TestInspect_RefusesAForeignDirectory is the guard that makes rm safe: a directory
// this tool did not create must not be adopted, because adopting it makes rm delete it.
func TestInspect_RefusesAForeignDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), livenames.DirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "somebody-elses.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := Inspect(dir)
	if a != Refuse || err == nil {
		t.Fatalf("Inspect adopted a non-empty foreign directory (%v, %v)", a, err)
	}
	if !strings.Contains(err.Error(), livenames.DescriptorName) {
		t.Errorf("the refusal does not say what is missing: %v", err)
	}
}

// TestInspect_ReusesOurOwn is the restart case: the session history must survive.
func TestInspect_ReusesOurOwn(t *testing.T) {
	dir := filepath.Join(t.TempDir(), livenames.DirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteDescriptor(dir, "test"); err != nil {
		t.Fatal(err)
	}
	a, err := Inspect(dir)
	if err != nil || a != Reuse {
		t.Fatalf("Inspect(%q) = (%v, %v), want Reuse", dir, a, err)
	}
}

// TestInspect_CallsACopiedDirectoryAMove.
//
// This used to assert a REFUSAL. The behaviour changed deliberately: a descriptor that
// parses, in our schema, proves this tool created the directory, and refusing to adopt
// a copy left people with a directory they could neither run nor delete. What a copy
// needs is its config pointed at where it now is, which is Move and PlanRelocation.
// The authorship check is unchanged — see TestInspect_RefusesAForeignDirectoryStill.
func TestInspect_CallsACopiedDirectoryAMove(t *testing.T) {
	dir := filepath.Join(t.TempDir(), livenames.DirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteDescriptor(dir, "test"); err != nil {
		t.Fatal(err)
	}
	// Move it, which is what a copy looks like from here: the descriptor names the
	// old path.
	moved := filepath.Join(t.TempDir(), livenames.DirName)
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	a, err := Inspect(moved)
	if err != nil {
		t.Fatalf("Inspect(%q): %v", moved, err)
	}
	if a != Move {
		t.Fatalf("Inspect on a directory whose descriptor names another path = %v, want Move", a)
	}
}

// noServerRunning isolates a Setup test from whatever is on this machine's ports. The
// real probes are exercised end to end in test/e2e; here they would only make the test
// fail when the developer has a server of their own running.
func noServerRunning(t *testing.T) {
	t.Helper()
	oldRunning, oldTaken := serverRunning, portTaken
	serverRunning = func() bool { return false }
	portTaken = func(string) bool { return false }
	t.Cleanup(func() { serverRunning, portTaken = oldRunning, oldTaken })
}

// TestSetup_NotApprovedCreatesNothing: the answer "no" must leave the filesystem alone.
func TestSetup_NotApprovedCreatesNothing(t *testing.T) {
	noServerRunning(t)
	old := stdinIsTerminal
	stdinIsTerminal = func() bool { return true }
	t.Cleanup(func() { stdinIsTerminal = old })

	cwd := t.TempDir()
	var out bytes.Buffer
	_, err := Setup(Options{}, cwd, t.TempDir(), &out, strings.NewReader("n\n"))
	var notApproved ExitNotApproved
	if err == nil || !strings.Contains(err.Error(), "not approved") {
		t.Fatalf("Setup returned %v, want a not-approved error", err)
	}
	_ = notApproved
	if _, serr := os.Stat(filepath.Join(cwd, livenames.DirName)); serr == nil {
		t.Error("the directory was created although the answer was no")
	}
	// It listed what it would do BEFORE asking. A prompt with no listing is a prompt
	// nobody can answer honestly.
	// The remove command is spelled with livenames.Self(), so the listing stays
	// pasteable for a binary that is not on the PATH. Asserting the literal bare name
	// here would be asserting the bug.
	for _, want := range []string{"config.yaml", "sessions/", "RAW prompts", livenames.Self() + " rm"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the listing does not mention %q:\n%s", want, out.String())
		}
	}
}

// TestSetup_NoTerminalRefuses: auto-approving on a pipe is the one thing this tool
// must never do.
func TestSetup_NoTerminalRefuses(t *testing.T) {
	noServerRunning(t)
	old := stdinIsTerminal
	stdinIsTerminal = func() bool { return false }
	t.Cleanup(func() { stdinIsTerminal = old })

	cwd := t.TempDir()
	_, err := Setup(Options{}, cwd, t.TempDir(), &bytes.Buffer{}, strings.NewReader(""))
	var noTTY ExitNoTerminal
	if err == nil {
		t.Fatal("Setup proceeded with no terminal and no --yes")
	}
	if !errorsAs(err, &noTTY) {
		t.Fatalf("Setup returned %v, want ExitNoTerminal", err)
	}
	if _, serr := os.Stat(filepath.Join(cwd, livenames.DirName)); serr == nil {
		t.Error("the directory was created without approval")
	}
}

func errorsAs(err error, target *ExitNoTerminal) bool {
	_, ok := err.(ExitNoTerminal)
	if ok {
		*target = ExitNoTerminal{}
	}
	return ok
}

// TestSetup_ListingNamesTheHomeDirectory. Writing under $HOME is allowed -- in a
// sandbox it is the only option -- but somebody who did not expect it should read it
// in the listing, before approving, rather than discover it afterwards.
func TestSetup_ListingNamesTheHomeDirectory(t *testing.T) {
	noServerRunning(t)
	old := stdinIsTerminal
	stdinIsTerminal = func() bool { return true }
	t.Cleanup(func() { stdinIsTerminal = old })

	// $HOME is the working directory, as it is inside a sandbox.
	home := t.TempDir()
	var out bytes.Buffer
	if _, err := Setup(Options{}, home, home, &out, strings.NewReader("n\n")); err == nil {
		t.Fatal("expected the not-approved path")
	}
	got := out.String()
	if !strings.Contains(got, "inside your home directory") {
		t.Errorf("the listing does not say the directory is inside $HOME:\n%s", got)
	}
	if !strings.Contains(got, "sandbox") {
		t.Errorf("the listing does not explain when that is normal:\n%s", got)
	}
	if !strings.Contains(got, filepath.Join(home, livenames.DirName)) {
		t.Errorf("the listing does not name the directory it would create:\n%s", got)
	}
}

// TestSetup_WorksWithHomeAsTheWorkingDirectory is the reported case end to end, short
// of serving: approve, and the directory is created under $HOME.
func TestSetup_WorksWithHomeAsTheWorkingDirectory(t *testing.T) {
	noServerRunning(t)
	old := stdinIsTerminal
	stdinIsTerminal = func() bool { return true }
	t.Cleanup(func() { stdinIsTerminal = old })

	home := t.TempDir()
	dir, err := Setup(Options{}, home, home, &bytes.Buffer{}, strings.NewReader("y\n"))
	if err != nil {
		t.Fatalf("Setup refused to run with $HOME as the working directory: %v", err)
	}
	if want := filepath.Join(home, livenames.DirName); dir != want {
		t.Errorf("Setup created %q, want %q", dir, want)
	}
	for _, f := range []string{livenames.ConfigName, livenames.GitIgnoreName,
		filepath.Join(livenames.TrustDirName, livenames.CACertName)} {
		if _, serr := os.Stat(filepath.Join(dir, f)); serr != nil {
			t.Errorf("%s was not created: %v", f, serr)
		}
	}
	// And $HOME itself still holds nothing but that one directory.
	ents, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.Name() != livenames.DirName {
			t.Errorf("Setup created %q directly in $HOME; only %s may be created",
				e.Name(), livenames.DirName)
		}
	}
}

// TestPrintReady_UsesAPastableCommand. The banner's whole purpose is to be copied into
// ANOTHER shell, so a bare "cortex-portable" is wrong whenever the binary is not on
// the PATH -- which is the normal case for something downloaded and run in place.
func TestPrintReady_UsesAPastableCommand(t *testing.T) {
	var out bytes.Buffer
	printReady(&out, "/tmp/project/"+livenames.DirName)
	got := out.String()

	self := livenames.Self()
	for _, frag := range []string{self + " exec -- claude", "eval \"$(" + self + " env)\"", self + " rm"} {
		if !strings.Contains(got, frag) {
			t.Errorf("the ready banner does not contain %q:\n%s", frag, got)
		}
	}
	// Under `go test` argv[0] is the test binary, so Self is an absolute path and the
	// bare name must not appear as a command at all.
	if strings.Contains(self, string(filepath.Separator)) {
		for _, bad := range []string{"\n      cortex-portable exec", "Then: cortex-portable rm"} {
			if strings.Contains(got, bad) {
				t.Errorf("the banner suggests the bare name %q although this binary is not on the "+
					"PATH; a reader pasting that gets `command not found`", strings.TrimSpace(bad))
			}
		}
	}
}
