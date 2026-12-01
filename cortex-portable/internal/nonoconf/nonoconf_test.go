package nonoconf

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/aslom/cortex-portable/internal/clientenv"
	"github.com/aslom/cortex-portable/internal/livenames"
)

func both(o Options) []Profile { return Generate(Which{Server: true, Agent: true}, o) }

func opts(dir, home string) Options { return Options{Dir: dir, Home: home} }

// TestNonoCanParseWhatWeGenerate is the weakest useful claim and the one that must never
// fail: these files are consumed by another program's parser, so emitting something that
// only looks like JSON would be found by a user and not by us.
//
// The real validation is `nono profile validate`, which cannot run in a test here (nono
// is not a dependency, and it will not start inside a sandbox). So this checks the part
// that is checkable without it: well-formed JSON with the keys nono's schema names.
func TestNonoCanParseWhatWeGenerate(t *testing.T) {
	for _, p := range both(opts("/tmp/x/.cortex-portable", "")) {
		var into map[string]any
		if err := json.Unmarshal([]byte(p.Body), &into); err != nil {
			t.Fatalf("%s is not valid JSON: %v\n%s", p.Name, err, p.Body)
		}
		if _, ok := into["meta"]; !ok {
			t.Errorf("%s has no meta block", p.Name)
		}
		if _, ok := into["network"]; !ok {
			t.Errorf("%s has no network block", p.Name)
		}
		if !strings.HasSuffix(p.Body, "\n") {
			t.Errorf("%s does not end in a newline", p.Name)
		}
	}
}

// TestThePortRangeCoversEveryPinnedPort is why PortRange is derived rather than written.
//
// A profile that grants 47800-47804 while the server binds a sixth port somewhere else
// is a profile that fails at run time, in a sandbox, with a message about the port and
// not about this file. Deriving the span from the addresses themselves makes that
// impossible; this test is what keeps the derivation honest if a port moves.
func TestThePortRangeCoversEveryPinnedPort(t *testing.T) {
	lo, hi := PortRange()
	if lo == 0 || hi == 0 || lo > hi {
		t.Fatalf("PortRange() = %d-%d, which is not a range", lo, hi)
	}
	for _, addr := range []string{
		livenames.ForwardProxyAddr, livenames.SessionAPIAddr, livenames.StatsAddr,
		livenames.TransparentProxyAddr, livenames.HealthAddr,
	} {
		n := portOf(addr)
		if n == 0 {
			t.Fatalf("%q has no port, so the range cannot be derived from it", addr)
		}
		if n < lo || n > hi {
			t.Errorf("%s (port %d) is outside the granted range %d-%d.\n\n"+
				"The server profile grants a contiguous span. If the pinned ports are no longer "+
				"contiguous, the profile needs one entry per block rather than a wider span -- "+
				"widening it would grant ports nothing here binds.", addr, n, lo, hi)
		}
	}
}

// TestTheAgentProfileSetsEveryCertificateVariableExecDoes is the invariant that keeps two
// unrelated files in step.
//
// internal/clientenv decides which variables an agent needs; this package writes them
// into a file that a DIFFERENT program feeds to the agent. Nothing but a test connects
// the two. Without it, a tenth variable added to Derive would reach `exec` and never
// reach anybody running the agent under nono -- and the symptom would be one tool out of
// several failing its TLS handshake, which is a long way from the cause.
//
// The proxy variables are deliberately excluded: nono sets and then REPLACES those
// itself, so naming them here would be noise at best. TestTheAgentProfileSetsNoProxyVariable
// is the other half of that statement.
func TestTheAgentProfileSetsEveryCertificateVariableExecDoes(t *testing.T) {
	trust := t.TempDir()
	for _, name := range []string{livenames.CACertName, livenames.BundleName} {
		if err := os.WriteFile(filepath.Join(trust, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env, err := clientenv.Derive(&clientenv.Target{
		ForwardProxyAddr: livenames.ForwardProxyAddr,
		TrustDir:         trust,
	}, clientenv.AgentClaude, clientenv.Override{})
	if err != nil {
		t.Fatal(err)
	}

	var wanted []string
	for k := range env.Vars {
		if strings.Contains(k, "PROXY") || strings.Contains(k, "proxy") {
			continue
		}
		wanted = append(wanted, k)
	}
	sort.Strings(wanted)
	if len(wanted) == 0 {
		t.Fatal("clientenv.Derive set no certificate variables, so this test proves nothing")
	}

	agent := Generate(Which{Agent: true}, opts("/srv/.cortex-portable", ""))[0]
	var parsed profileJSON
	if err := json.Unmarshal([]byte(agent.Body), &parsed); err != nil {
		t.Fatal(err)
	}
	for _, k := range wanted {
		if _, ok := parsed.Environment.SetVars[k]; !ok {
			t.Errorf("clientenv.Derive sets %s but the nono agent profile does not.\n\n"+
				"`exec` would configure the agent correctly and nono would not. Add it to "+
				"agentProfile, pointing at ca.crt if it EXTENDS a trust store and at bundle.crt "+
				"if it REPLACES one -- getting that backwards breaks every host the bridge does "+
				"not terminate.", k)
		}
	}
}

// TestTheAgentProfileSetsNoProxyVariable: nono owns those, and says so.
//
// Its docs are explicit that the supervisor "replaces proxy-control environment
// variables immediately before execution". A profile that set HTTPS_PROXY at the bridge
// would therefore be ignored in proxy mode -- and would be obeyed if the profile were
// ever used WITHOUT proxy mode, bypassing nono's filtering entirely. One of those is
// useless and the other is a hole, so neither is written.
func TestTheAgentProfileSetsNoProxyVariable(t *testing.T) {
	agent := Generate(Which{Agent: true}, opts("/srv/.cortex-portable", ""))[0]
	var parsed profileJSON
	if err := json.Unmarshal([]byte(agent.Body), &parsed); err != nil {
		t.Fatal(err)
	}
	for k := range parsed.Environment.SetVars {
		if strings.Contains(strings.ToUpper(k), "PROXY") {
			t.Errorf("the agent profile sets %s.\n\n"+
				"nono replaces proxy variables itself, so this is ignored in proxy mode and is a "+
				"filtering bypass outside it. The chain to the bridge is network.upstream_proxy, "+
				"not an environment variable.", k)
		}
	}
}

// TestTheCertificateVariablesPointAtTheRightFile. Extending takes the CA; replacing takes
// the bundle. Getting this backwards does not fail loudly -- it breaks every https host
// the bridge does not terminate, which looks like a network problem.
func TestTheCertificateVariablesPointAtTheRightFile(t *testing.T) {
	agent := Generate(Which{Agent: true}, opts("/srv/.cortex-portable", ""))[0]
	var parsed profileJSON
	if err := json.Unmarshal([]byte(agent.Body), &parsed); err != nil {
		t.Fatal(err)
	}
	if got := parsed.Environment.SetVars[extendVar]; !strings.HasSuffix(got, livenames.CACertName) {
		t.Errorf("%s = %q, want it to end in %s: it EXTENDS a trust store, so it takes the CA alone",
			extendVar, got, livenames.CACertName)
	}
	for _, k := range []string{"SSL_CERT_FILE", "GIT_SSL_CAINFO", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE"} {
		got := parsed.Environment.SetVars[k]
		if !strings.HasSuffix(got, livenames.BundleName) {
			t.Errorf("%s = %q, want it to end in %s: it REPLACES a trust store, so pointing it at "+
				"the CA alone would break every host the bridge does not terminate", k, got, livenames.BundleName)
		}
	}
}

// TestTheAllowlistIsHostnamesOnly. An entry with a path turns nono into a TLS
// interceptor, which changes which CA the agent must trust and silently breaks the
// chain. The default must not do that, and neither may anything passed in.
func TestTheAllowlistIsHostnamesOnly(t *testing.T) {
	agent := Generate(Which{Agent: true}, Options{
		Dir:         "/srv/.cortex-portable",
		AllowDomain: []string{"api.anthropic.com", "*.example.com"},
	})[0]
	var parsed profileJSON
	if err := json.Unmarshal([]byte(agent.Body), &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Network.AllowDomain) != 2 {
		t.Fatalf("allow_domain = %v, want the two passed in", parsed.Network.AllowDomain)
	}
	for _, d := range append(parsed.Network.AllowDomain, DefaultAllowDomain...) {
		if strings.ContainsAny(d, "/:") {
			t.Errorf("allow_domain holds %q, which has a path or port. nono does layer-7 "+
				"filtering on such an entry, which means it terminates TLS itself and the agent "+
				"must then trust NONO's CA rather than the bridge's.", d)
		}
	}
}

// TestTheAgentChainsToTheForwardProxyAndNothingElse.
func TestTheAgentChainsToTheForwardProxyAndNothingElse(t *testing.T) {
	agent := Generate(Which{Agent: true}, opts("/srv/.cortex-portable", ""))[0]
	var parsed profileJSON
	if err := json.Unmarshal([]byte(agent.Body), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Network.UpstreamProxy != livenames.ForwardProxyAddr {
		t.Errorf("upstream_proxy = %q, want %q (the forward proxy). The installed Cortex is a "+
			"hundred ports below this, and naming it would route the agent through a server this "+
			"tool did not start.", parsed.Network.UpstreamProxy, livenames.ForwardProxyAddr)
	}
	// The agent needs no port grant: nono's proxy makes that hop from its unsandboxed
	// supervisor. Granting one anyway would be cargo cult, and on macOS it would widen
	// bind permissions for nothing.
	if len(parsed.Network.OpenPortRange) != 0 {
		t.Errorf("the agent profile grants %v. It does not need one: nono's proxy runs in its "+
			"unsandboxed supervisor, so the agent never dials the bridge itself.",
			parsed.Network.OpenPortRange)
	}
}

// TestHomeIsSubstitutedOnlyWhenItApplies. $HOME keeps a generated profile shareable; a
// path outside home has nothing honest to substitute and stays absolute.
func TestHomeIsSubstitutedOnlyWhenItApplies(t *testing.T) {
	for _, c := range []struct {
		name, dir, home, want string
	}{
		{"under home", "/Users/me/.cortex-portable", "/Users/me", "$HOME/.cortex-portable"},
		{"deeper", "/Users/me/p/.cortex-portable", "/Users/me", "$HOME/p/.cortex-portable"},
		{"outside home", "/srv/.cortex-portable", "/Users/me", "/srv/.cortex-portable"},
		{"no home known", "/srv/.cortex-portable", "", "/srv/.cortex-portable"},
		{"home itself", "/Users/me", "/Users/me", "$HOME"},
		{"sibling with a shared prefix", "/Users/meeting/x", "/Users/me", "/Users/meeting/x"},
	} {
		if got := display(c.dir, c.home); got != c.want {
			t.Errorf("%s: display(%q, %q) = %q, want %q", c.name, c.dir, c.home, got, c.want)
		}
	}
}

// TestConflictsNamesEveryExistingFile, not just the first: a reader who moves the one
// file named and runs again should not be told about a second one they could have moved
// at the same time.
func TestConflictsNamesEveryExistingFile(t *testing.T) {
	dir := t.TempDir()
	profiles := both(opts(filepath.Join(dir, ".cortex-portable"), ""))
	if err := Conflicts(dir, profiles); err != nil {
		t.Fatalf("an empty directory conflicts with nothing, got %v", err)
	}
	for _, p := range profiles {
		if err := os.WriteFile(filepath.Join(dir, p.Name), []byte("edited by hand"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	err := Conflicts(dir, profiles)
	if err == nil {
		t.Fatal("two existing files conflict, got nil")
	}
	for _, p := range profiles {
		if !strings.Contains(err.Error(), p.Name) {
			t.Errorf("the refusal does not name %s: %v", p.Name, err)
		}
	}
}

// TestWriteCreatesExactlyTheFilesItNamed. This command writes OUTSIDE the one directory
// the rest of the tool confines itself to, so what it creates there is worth pinning.
func TestWriteCreatesExactlyTheFilesItNamed(t *testing.T) {
	dir := t.TempDir()
	profiles := both(opts(filepath.Join(dir, ".cortex-portable"), ""))
	written, err := Write(dir, profiles)
	if err != nil {
		t.Fatal(err)
	}
	if len(written) != len(profiles) {
		t.Fatalf("Write reported %d files for %d profiles", len(written), len(profiles))
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range ents {
		got = append(got, e.Name())
	}
	sort.Strings(got)
	want := []string{AgentFileName, ServerFileName}
	sort.Strings(want)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("the directory holds %v, want exactly %v", got, want)
	}
	// 0644 on purpose: configuration with no secret in it, meant to be read and copied.
	for _, p := range written {
		st, serr := os.Stat(p)
		if serr != nil {
			t.Fatal(serr)
		}
		if st.Mode().Perm() != 0o644 {
			t.Errorf("%s is mode %o, want 644", p, st.Mode().Perm())
		}
	}
}

// TestWhichSelectsWhatWasAsked, including that neither flag is the caller's business
// rather than this package's -- Generate does exactly what it is told.
func TestWhichSelectsWhatWasAsked(t *testing.T) {
	o := opts("/srv/.cortex-portable", "")
	if got := Generate(Which{Server: true}, o); len(got) != 1 || got[0].Name != ServerFileName {
		t.Errorf("Which{Server} gave %d profiles", len(got))
	}
	if got := Generate(Which{Agent: true}, o); len(got) != 1 || got[0].Name != AgentFileName {
		t.Errorf("Which{Agent} gave %d profiles", len(got))
	}
	if got := Generate(Which{}, o); len(got) != 0 {
		t.Errorf("Which{} gave %d profiles, want none: defaulting is the command's job", len(got))
	}
}

// TestTheServerProfileGrantsItsDirectoryAndNothingElse.
func TestTheServerProfileGrantsItsDirectoryAndNothingElse(t *testing.T) {
	srv := Generate(Which{Server: true}, opts("/Users/me/.cortex-portable", "/Users/me"))[0]
	var parsed profileJSON
	if err := json.Unmarshal([]byte(srv.Body), &parsed); err != nil {
		t.Fatal(err)
	}
	if got := parsed.Filesystem.Allow; len(got) != 1 || got[0] != "$HOME/.cortex-portable" {
		t.Errorf("filesystem.allow = %v, want just the one directory", got)
	}
	if len(parsed.Filesystem.ReadFile) != 0 || len(parsed.Filesystem.Deny) != 0 {
		t.Errorf("the server profile should grant one directory and say nothing else, got %+v",
			parsed.Filesystem)
	}
}
