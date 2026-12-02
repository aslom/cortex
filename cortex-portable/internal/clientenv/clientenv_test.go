package clientenv

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aslom/cortex-portable/internal/livenames"
)

// descriptorJSON is the smallest descriptor livenames.LoadDescriptor accepts, built
// from the current schema so a bump does not break these tests.
func descriptorJSON(dir string) string {
	return fmt.Sprintf(`{"schema":%d,"dir":%q}`, livenames.SchemaVersion, dir)
}

// trustDirWithBundle makes the two files a real server publishes, so Derive can check
// that the bundle exists the way it does in production.
func trustDirWithBundle(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), livenames.DirName, livenames.TrustDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{livenames.CACertName, livenames.BundleName} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("-----BEGIN CERTIFICATE-----\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestDerive_AllNineVariables(t *testing.T) {
	trust := trustDirWithBundle(t)
	e, err := Derive(&Target{ForwardProxyAddr: livenames.ForwardProxyAddr, TrustDir: trust}, AgentClaude, Override{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "NODE_EXTRA_CA_CERTS",
		"SSL_CERT_FILE", "GIT_SSL_CAINFO", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE"}
	if got := e.Keys(); !slices.Equal(got, want) {
		t.Errorf("Keys() = %v\nwant %v", got, want)
	}
	// The proxy URL is http:// deliberately: the scheme says how to reach the PROXY,
	// and this one speaks plain HTTP and CONNECT-tunnels TLS, so https:// there would
	// make clients attempt a handshake with the proxy itself.
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		if got := e.Vars[k]; got != "http://"+livenames.ForwardProxyAddr {
			t.Errorf("%s = %q, want http://%s", k, got, livenames.ForwardProxyAddr)
		}
	}
	// The one EXTENDING name gets the bare CA; the four REPLACING names get the
	// bundle. Pointing the latter at ca.crt would leave a child trusting the bridge
	// and nothing else, breaking every host the bridge does not terminate.
	if e.Vars["NODE_EXTRA_CA_CERTS"] != filepath.Join(trust, livenames.CACertName) {
		t.Errorf("NODE_EXTRA_CA_CERTS = %q, want ca.crt", e.Vars["NODE_EXTRA_CA_CERTS"])
	}
	for _, k := range []string{"SSL_CERT_FILE", "GIT_SSL_CAINFO", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE"} {
		if e.Vars[k] != filepath.Join(trust, livenames.BundleName) {
			t.Errorf("%s = %q, want bundle.crt -- these REPLACE a trust store", k, e.Vars[k])
		}
	}
}

// TestDerive_DegradesWhenTheBundleIsMissing.
//
// This used to assert a REFUSAL, and the refusal was wrong twice over: stricter than
// cortex's own agentop, and it blamed a server that was already running. A missing
// bundle must leave the four REPLACING variables unset -- pointing them at a file that
// is not there breaks every https call the child makes, not just bridged ones -- while
// still routing the child through the proxy and still trusting the bridge CA through
// the one ADDITIVE variable.
func TestDerive_DegradesWhenTheBundleIsMissing(t *testing.T) {
	trust := trustDirWithBundle(t)
	if err := os.Remove(filepath.Join(trust, livenames.BundleName)); err != nil {
		t.Fatal(err)
	}
	e, err := Derive(&Target{ForwardProxyAddr: livenames.ForwardProxyAddr, TrustDir: trust}, AgentAny, Override{})
	if err != nil {
		t.Fatalf("Derive refused instead of degrading: %v", err)
	}
	// The proxy still gets set: it needs nothing on disk.
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		if e.Vars[k] == "" {
			t.Errorf("%s is unset; the proxy variables need no files and must always be set", k)
		}
	}
	// The additive one still gets set: ca.crt is there.
	if e.Vars["NODE_EXTRA_CA_CERTS"] == "" {
		t.Error("NODE_EXTRA_CA_CERTS is unset although ca.crt exists; it EXTENDS a trust store, " +
			"so it is safe and is what lets the bridge be verified at all")
	}
	// And the four replacing ones do not.
	for _, k := range []string{"SSL_CERT_FILE", "GIT_SSL_CAINFO", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE"} {
		if got, ok := e.Vars[k]; ok {
			t.Errorf("%s is set to %q with no bundle on disk; that replaces the child's whole trust "+
				"store with a missing file", k, got)
		}
	}
	// And it says so, with the consequence rather than just the fact.
	joined := strings.Join(e.Notes, " ")
	for _, want := range []string{"REPLACE", "bridged", livenames.BundleName} {
		if !strings.Contains(joined, want) {
			t.Errorf("the note does not mention %q: %v", want, e.Notes)
		}
	}
}

// TestDerive_DegradesWhenEverythingIsMissing: never refuse. A child routed through the
// proxy with no CA at all still reaches unbridged hosts, and the alternative -- not
// running the command -- helps nobody.
func TestDerive_DegradesWhenEverythingIsMissing(t *testing.T) {
	trust := filepath.Join(t.TempDir(), "empty-trust")
	if err := os.MkdirAll(trust, 0o700); err != nil {
		t.Fatal(err)
	}
	e, err := Derive(&Target{ForwardProxyAddr: livenames.ForwardProxyAddr, TrustDir: trust}, AgentAny, Override{})
	if err != nil {
		t.Fatalf("Derive refused with an empty trust directory: %v", err)
	}
	if len(e.Vars) != 4 {
		t.Errorf("got %d variables, want only the four proxy spellings: %v", len(e.Vars), e.Vars)
	}
	joined := strings.Join(e.Notes, " ")
	// Both files named, in one note or several -- what matters is that neither is
	// silently skipped.
	for _, want := range []string{livenames.CACertName, livenames.BundleName} {
		if !strings.Contains(joined, want) {
			t.Errorf("%s is not mentioned in the notes: %v", want, e.Notes)
		}
	}
}

// TestDerive_PerAgentNotes: the two limits an environment alone cannot fix are stated,
// not omitted. Leaving them out is how a user concludes the tool does not work.
func TestDerive_PerAgentNotes(t *testing.T) {
	trust := trustDirWithBundle(t)
	for agent, want := range map[Agent]string{
		AgentBob:      "http.systemCertificates",
		AgentPi:       "session header",
		AgentOpenCode: "background service",
	} {
		e, err := Derive(&Target{ForwardProxyAddr: livenames.ForwardProxyAddr, TrustDir: trust}, agent, Override{})
		if err != nil {
			t.Fatal(err)
		}
		if len(e.Notes) == 0 || !strings.Contains(strings.Join(e.Notes, " "), want) {
			t.Errorf("--for %s does not mention %q: %v", agent, want, e.Notes)
		}
		// Every agent still gets all nine: an ignored variable costs nothing, a
		// missing one fails silently.
		if len(e.Vars) != 9 {
			t.Errorf("--for %s got %d variables, want 9", agent, len(e.Vars))
		}
	}
}

func TestApply_ReplacesExistingSpellings(t *testing.T) {
	trust := trustDirWithBundle(t)
	e, err := Derive(&Target{ForwardProxyAddr: livenames.ForwardProxyAddr, TrustDir: trust}, AgentAny, Override{})
	if err != nil {
		t.Fatal(err)
	}
	// A shell that already exports a corporate proxy. Appending instead of replacing
	// would leave which one wins up to each consumer's precedence rules, which differ.
	got := Apply([]string{"HTTPS_PROXY=http://corporate:3128", "PATH=/usr/bin"}, e)
	var proxies []string
	for _, kv := range got {
		if strings.HasPrefix(kv, "HTTPS_PROXY=") {
			proxies = append(proxies, kv)
		}
	}
	if len(proxies) != 1 {
		t.Fatalf("HTTPS_PROXY appears %d times: %v", len(proxies), proxies)
	}
	if proxies[0] != "HTTPS_PROXY=http://"+livenames.ForwardProxyAddr {
		t.Errorf("HTTPS_PROXY = %q, want the live proxy", proxies[0])
	}
	if !slices.Contains(got, "PATH=/usr/bin") {
		t.Error("Apply dropped an unrelated variable")
	}
}

// fakeProxy serves a /config document, so the identity checks can be driven without a
// real server.
func fakeProxy(t *testing.T, forwardAddr, mode, caDir string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"listener":   map[string]any{"forward_proxy_addr": forwardAddr},
			"tls_bridge": map[string]any{"mode": mode, "ca_dir": caDir},
		})
	}))
	t.Cleanup(srv.Close)
	old := httpClient
	httpClient = srv.Client()
	t.Cleanup(func() { httpClient = old })
	// Point Find at the fake instead of the pinned port.
	oldURL := configURL
	configURL = func() string { return srv.URL }
	oldDial := dialable
	dialable = func(string) bool { return true }
	t.Cleanup(func() { configURL = oldURL; dialable = oldDial })
}

// TestFind_RefusesAnInstalledCortex is the no-silent-fallback rule. A session recorded
// somewhere the user did not start is worse than a clear failure.
func TestFind_RefusesAnInstalledCortex(t *testing.T) {
	fakeProxy(t, "127.0.0.1:47600", "enabled", "/Users/me/.cortex/ca")
	_, err := Find(t.TempDir(), t.TempDir())
	if err == nil {
		t.Fatal("Find accepted a proxy whose forward address is an installed Cortex's")
	}
	for _, want := range []string{"47600", livenames.ForwardProxyAddr} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %s: %v", want, err)
		}
	}
}

// TestFind_RefusesADisabledBridge: mode disabled with a ca_dir set is a valid cortex
// config, but the bridge then terminates nothing, so a CA would buy a child nothing
// while breaking its https.
func TestFind_RefusesADisabledBridge(t *testing.T) {
	fakeProxy(t, livenames.ForwardProxyAddr, "disabled", "/tmp/trust")
	if _, err := Find(t.TempDir(), t.TempDir()); err == nil {
		t.Fatal("Find accepted a server with the bridge disabled")
	}
}

// TestFind_RefusesAServerForAnotherDirectory: a cortex-portable started for another project
// must not quietly record this shell's session.
func TestFind_RefusesAServerForAnotherDirectory(t *testing.T) {
	// A descriptor here...
	home := t.TempDir()
	project := filepath.Join(home, "project")
	live := filepath.Join(project, livenames.DirName)
	if err := os.MkdirAll(live, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(livenames.DescriptorPath(live), []byte(descriptorJSON(live)), 0o600); err != nil {
		t.Fatal(err)
	}
	// ...but the server publishes its trust files somewhere else entirely.
	fakeProxy(t, livenames.ForwardProxyAddr, "enabled", "/somewhere/else/trust")
	_, err := Find(project, home)
	if err == nil {
		t.Fatal("Find accepted a server serving a different directory")
	}
	if !strings.Contains(err.Error(), "another project") {
		t.Errorf("the refusal does not explain the risk: %v", err)
	}
}

// TestFind_AcceptsAMatchingServer, including the no-descriptor fallback.
func TestFind_AcceptsAMatchingServer(t *testing.T) {
	home := t.TempDir()
	project := filepath.Join(home, "project")
	live := filepath.Join(project, livenames.DirName)
	if err := os.MkdirAll(live, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(livenames.DescriptorPath(live), []byte(descriptorJSON(live)), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeProxy(t, livenames.ForwardProxyAddr, "enabled", livenames.TrustDir(live))
	tgt, err := Find(project, home)
	if err != nil {
		t.Fatalf("Find refused a matching server: %v", err)
	}
	if tgt.Dir != live {
		t.Errorf("Target.Dir = %q, want %q", tgt.Dir, live)
	}

	// From an unrelated directory there is no descriptor to pin it, which is allowed
	// -- the caller then says which directory it is using.
	//
	// The unrelated directory is INSIDE home, and that is the whole point: Find walks
	// UP, stopping before home, so a sibling of home (which t.TempDir() returns) leaves
	// the walk unbounded. It then escapes $TMPDIR entirely and can find a real
	// .cortex-portable belonging to a server the developer is running -- which is
	// exactly what happened, and the test failed with a message about "another project".
	// Bounding the walk is what makes this test about Find rather than about whatever
	// happens to exist above the temp directory.
	unrelated := filepath.Join(home, "unrelated")
	if err := os.MkdirAll(unrelated, 0o700); err != nil {
		t.Fatal(err)
	}
	tgt, err = Find(unrelated, home)
	if err != nil {
		t.Fatalf("Find refused a server when no descriptor was found: %v", err)
	}
	if tgt.Dir != "" {
		t.Errorf("Target.Dir = %q, want empty so the caller knows to say which server it used", tgt.Dir)
	}
}

// TestErrNotRunning_SaysWhyAnInstalledCortexIsIgnored. The paragraph most likely to be
// cut in review, and the one a confused user needs most.
func TestErrNotRunning_SaysWhyAnInstalledCortexIsIgnored(t *testing.T) {
	msg := ErrNotRunning{SearchedFrom: "/Users/me/project", Reason: "nothing is listening"}.Error()
	for _, want := range []string{
		"no cortex-portable is running",
		"/Users/me/project",
		// Spelled with livenames.Self(), so a binary that is not on the PATH suggests
		// a command that actually runs. Asserting the bare name would assert the bug:
		// a user whose shell answers "command not found" to our own advice.
		livenames.Self() + " run",
		"47600",
		"is NOT",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("the refusal does not mention %q:\n%s", want, msg)
		}
	}
}

func TestParseAgent(t *testing.T) {
	if a, err := ParseAgent(""); err != nil || a != AgentAny {
		t.Errorf(`ParseAgent("") = (%v, %v), want (any, nil)`, a, err)
	}
	if _, err := ParseAgent("emacs"); err == nil {
		t.Error("ParseAgent accepted an unknown agent")
	} else if !strings.Contains(err.Error(), "claude") {
		t.Errorf("the error does not list the accepted values: %v", err)
	}
}
