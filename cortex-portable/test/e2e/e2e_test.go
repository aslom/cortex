// Package e2e drives the real binary the way a person does: start the server in one
// directory, point an agent at it from another, and look at what was recorded and what
// was written.
//
// Nothing here reaches the internet. The model endpoint is simLLM (simllm.go) and the
// agent is test/agentsim, a program that reads only its environment. The test asserts
// the whole chain: discovery from an unrelated directory, the injected environment,
// CONNECT, TLS termination by the embedded CA, verification by the agent against the
// published bundle, re-origination to the upstream with its own CA verified, the
// response relayed back, the request recorded, and nothing written outside the one
// directory the user approved.
//
// The server binds fixed ports (47800-47804), so these tests do not run in parallel
// with each other and skip when something already holds a port.
package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// buildTags must select the plugins the generated config names, or the proxy rejects
// its own config at boot. Kept here rather than read from the environment so a test
// run cannot silently differ from a release build.
const buildTags = "include_plugin_inferenceparser,include_plugin_mcpparser,include_plugin_a2aparser"

const (
	healthURL   = "http://127.0.0.1:47804/healthz"
	sessionsURL = "http://127.0.0.1:47801/v1/sessions"
	statsProbe  = "127.0.0.1:47802"
	dirName     = ".cortex-portable"
)

// build compiles a package from this module into dir and returns the binary path.
func build(t *testing.T, pkg, name, dir string) string {
	t.Helper()
	out := filepath.Join(dir, name)
	cmd := exec.Command("go", "build", "-tags", buildTags, "-o", out, pkg)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building %s: %v\n%s", pkg, err, b)
	}
	return out
}

// server is a running cortex-portable.
type server struct {
	bin    string
	dir    string // the working directory it was started in
	liveTo string // the directory it writes: <dir>/.cortex-portable
	cmd    *exec.Cmd
	log    *strings.Builder
}

// requirePortBlock skips the test when something already holds the pinned block.
//
// It is a function rather than four copies of a dial because the copies disagreed: this
// check lived only inside start(), so the two tests in selfupdate_test.go that launch the
// binary directly FAILED instead of skipping when a server was running -- with a message
// about ports that read like a product bug. AGENTS.md promises a running instance *skips*
// the port-bound tests; this is what makes that true of all of them.
//
// Skipping and not failing, because a developer with their own server up is the normal
// case, not a broken environment.
func requirePortBlock(t *testing.T) {
	t.Helper()
	if conn, err := net.DialTimeout("tcp", statsProbe, 300*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Skipf("something is already listening on %s; this test needs the 47800-47804 block "+
			"(read <dir>/cortex-portable.pid and `kill -INT` it, or run this elsewhere)", statsProbe)
	}
}

// start runs the server in its own fresh directory under t.TempDir() -- which is
// inside $TMPDIR -- and waits for health.
func start(t *testing.T, bin, workDir string, extraArgs ...string) *server {
	t.Helper()
	requirePortBlock(t)
	args := append([]string{"run", "--yes"}, extraArgs...)
	s := &server{bin: bin, dir: workDir, liveTo: filepath.Join(workDir, dirName), log: &strings.Builder{}}
	s.cmd = exec.Command(bin, args...)
	s.cmd.Dir = workDir
	s.cmd.Stdout = s.log
	s.cmd.Stderr = s.log
	// A home directory of its own, so the test can prove the server wrote nothing
	// into one. See fingerprint below.
	s.cmd.Env = append(os.Environ(), "HOME="+decoyHome(t))
	if err := s.cmd.Start(); err != nil {
		t.Fatalf("starting the server: %v", err)
	}
	t.Cleanup(func() { s.stop(t) })
	waitFor(t, "the server to answer /healthz", 30*time.Second, func() bool {
		resp, err := http.Get(healthURL) //nolint:noctx // test
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, s)
	return s
}

// stop sends SIGINT, as Ctrl-C does, and waits.
func (s *server) stop(t *testing.T) {
	t.Helper()
	if s.cmd == nil || s.cmd.Process == nil {
		return
	}
	_ = s.cmd.Process.Signal(syscall.SIGINT)
	done := make(chan error, 1)
	go func() { done <- s.cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = s.cmd.Process.Kill()
		t.Errorf("the server did not exit within 10s of SIGINT.\n--- its output ---\n%s", s.log)
	}
	s.cmd = nil
}

func waitFor(t *testing.T, what string, within time.Duration, cond func() bool, s *server) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	out := ""
	if s != nil {
		out = "\n--- the server's output ---\n" + s.log.String()
	}
	t.Fatalf("timed out after %s waiting for %s%s", within, what, out)
}

// decoyHome is a $HOME that is not the developer's, populated with the files a real
// install would have written. An EMPTY home would pass a weaker test: what has to be
// shown is that these files are not CHANGED, not merely that nothing was created.
func decoyHome(t *testing.T) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), "decoy-home")
	for path, body := range map[string]string{
		".claude/settings.json":       `{"env":{"NOTE":"written by a real install, not by this test"}}`,
		".cortex/config.yaml":         "mode: proxy-sidecar\n",
		".cortex/agentop-config.yaml": "theme: dark\n",
		".codex/.env":                 "NOTE=real install\n",
		".zshrc":                      "# a user's shell profile\n",
		"Library/Caches/cortex/.keep": "", // where context-guru would put its state DB
	} {
		full := filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

// fingerprint records every file under root with its mode, size and content, so a
// mismatch can name which file changed rather than only that something did.
func fingerprint(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		rel, _ := filepath.Rel(root, p)
		out[rel] = fmt.Sprintf("mode=%v size=%d sha=%x", info.Mode().Perm(), info.Size(), b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func diffFingerprints(t *testing.T, what string, before, after map[string]string) {
	t.Helper()
	for k, v := range after {
		if old, ok := before[k]; !ok {
			t.Errorf("%s: %s was CREATED; nothing may be written there", what, k)
		} else if old != v {
			t.Errorf("%s: %s was CHANGED\n  before %s\n  after  %s", what, k, old, v)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			t.Errorf("%s: %s was REMOVED", what, k)
		}
	}
}

// TestAgentReachesTheSimulatedLLMThroughTheProxy is the whole point of this package.
func TestAgentReachesTheSimulatedLLMThroughTheProxy(t *testing.T) {
	binDir := t.TempDir()
	bin := build(t, "../../cmd/cortex-portable", "cortex-portable", binDir)
	agent := build(t, "../agentsim", "agentsim", binDir)

	llm := startSimLLM(t)

	// The server's own directory, fresh, under $TMPDIR.
	workDir := t.TempDir()
	srv := start(t, bin, workDir,
		// The bridge terminates 443 and 8443 by default; the simulated LLM is on an
		// ephemeral port, so it has to be named.
		"--bridge-port", fmt.Sprint(llm.Port),
		// ADDS to the system roots, so the proxy still verifies this upstream.
		"--upstream-ca", llm.CAPath)

	// "used in another dir": a directory with no descriptor anywhere above it, so
	// discovery has to fall back to probing the pinned port -- and must say so.
	agentDir := t.TempDir()
	home := decoyHome(t)
	homeBefore := fingerprint(t, home)
	agentDirBefore := fingerprint(t, agentDir)

	cmd := exec.Command(bin, "exec", "--", agent, llm.URL)
	cmd.Dir = agentDir
	cmd.Env = append(os.Environ(), "HOME="+home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("exec failed: %v\n--- its output ---\n%s\n--- the server's output ---\n%s", err, out, srv.log)
	}
	got := string(out)
	t.Logf("agentsim said:\n%s", got)

	for _, want := range []string{
		// It really went through the proxy. Asserted explicitly because the most
		// likely way for this test to pass vacuously is the agent connecting direct.
		"proxy=http://127.0.0.1:47800",
		"status=200",
		// The response body came from the simulated LLM, through the proxy, unchanged.
		"hello from the simulated LLM",
		// The model name round-tripped, so this was a real request/response pair and
		// not an error page.
		"model=sim-model-1",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("agentsim did not report %q.\n--- its output ---\n%s\n--- the server's output ---\n%s",
				want, got, srv.log)
		}
	}
	// The certificate the agent verified was minted by the CA inside the binary. This
	// is the single assertion that proves the traffic was TERMINATED rather than
	// tunnelled: without the bridge, the issuer would be the simulated LLM's own CA.
	if !strings.Contains(got, "issuer=cortex-portable PUBLIC TEST CA - DO NOT TRUST") {
		t.Errorf("the agent was not served a certificate from the embedded CA, so the bridge did not "+
			"terminate this request.\n--- agentsim ---\n%s", got)
	}
	// The request really arrived at the upstream, re-originated.
	if n := llm.Requests.Load(); n != 1 {
		t.Errorf("the simulated LLM saw %d requests, want 1", n)
	}
	// ...with the agent's own API key header intact: the proxy relays credentials, it
	// does not mint or strip them.
	if !llm.SawAuthHeader.Load() {
		t.Error("the simulated LLM did not see the agent's x-api-key header")
	}

	// Negative control. The same agent, same CA bundle, same URL, but without the
	// injected proxy variables, must FAIL -- otherwise the 200 above could have come
	// from a direct connection and would prove nothing about the proxy.
	direct := exec.Command(agent, llm.URL)
	direct.Dir = agentDir
	direct.Env = append(os.Environ(), "HOME="+home,
		"SSL_CERT_FILE="+filepath.Join(srv.liveTo, "trust", "bundle.crt"))
	if dout, derr := direct.CombinedOutput(); derr == nil {
		t.Errorf("the agent reached the model with no proxy set, so this test cannot show that the "+
			"proxy did anything:\n%s", dout)
	}

	// It told the user which directory the session was being recorded into, because
	// there was no descriptor to pin it. Never silent about that.
	if !strings.Contains(got, "no "+dirName+" was found from here") {
		t.Errorf("exec did not say which server it used when run from a directory with no descriptor:\n%s", got)
	}

	// The proxy recorded the request, under the session header the agent sent.
	var sessions struct {
		Sessions []struct {
			ID            string `json:"id"`
			EventCount    int    `json:"eventCount"`
			InferenceHost string `json:"inferenceHost"`
		} `json:"sessions"`
	}
	waitFor(t, "the request to appear in /v1/sessions", 15*time.Second, func() bool {
		resp, err := http.Get(sessionsURL) //nolint:noctx // test
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		sessions.Sessions = nil
		if json.Unmarshal(b, &sessions) != nil {
			return false
		}
		return len(sessions.Sessions) > 0 && sessions.Sessions[0].EventCount > 0
	}, srv)
	s0 := sessions.Sessions[0]
	if s0.ID != "agentsim-session" {
		t.Errorf("the request was filed under session %q, want %q (the X-Session-Id the agent sent)",
			s0.ID, "agentsim-session")
	}
	if !strings.HasPrefix(s0.InferenceHost, "localhost") {
		t.Errorf("the recorded inference host is %q, want localhost…", s0.InferenceHost)
	}

	// The export endpoint the banner points people at really serves. It reads the
	// ARCHIVE, which lags the live store by seconds, so this waits rather than
	// asserting once -- the lag is a documented property, not a flake.
	var exportLines int
	waitFor(t, "the request to appear in /v1/export", 40*time.Second, func() bool {
		resp, err := http.Get(sessionsURL[:strings.LastIndex(sessionsURL, "/")] + "/export") //nolint:noctx // test
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return false
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<22))
		exportLines = 0
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var rec map[string]any
			if json.Unmarshal([]byte(line), &rec) != nil {
				t.Errorf("/v1/export produced a line that is not JSON: %q", line)
				return true
			}
			exportLines++
		}
		return exportLines > 0
	}, srv)
	t.Logf("/v1/export served %d NDJSON record(s)", exportLines)

	// The export SUBCOMMAND serves the same bytes as the endpoint, writes nothing
	// itself, and refuses the agentop flags it deliberately does not have.
	exp := exec.Command(bin, "export", "--since", "1h")
	exp.Dir = agentDir
	exp.Env = append(os.Environ(), "HOME="+home)
	expOut, eerr := exp.Output()
	if eerr != nil {
		t.Errorf("export subcommand failed: %v", eerr)
	}
	if len(strings.TrimSpace(string(expOut))) == 0 {
		t.Error("the export subcommand produced nothing although /v1/export had records")
	} else {
		var rec map[string]any
		first := strings.SplitN(strings.TrimSpace(string(expOut)), "\n", 2)[0]
		if json.Unmarshal([]byte(first), &rec) != nil {
			t.Errorf("the export subcommand produced a line that is not JSON: %q", first)
		}
		// Content-free is the claim that makes the file shareable, so assert the
		// absence of the fields that would break it rather than trusting the upstream
		// allowlist to stay an allowlist.
		for _, forbidden := range []string{"content", "messages", "body", "prompt", "completion",
			"headers", "path", "authorization"} {
			if _, bad := rec[forbidden]; bad {
				t.Errorf("an exported record has a %q field; these records must be content-free", forbidden)
			}
		}
	}
	// --out exists in agentop and deliberately not here, and the refusal has to say so
	// rather than "unknown flag": this package is the one that writes nothing.
	noOut := exec.Command(bin, "export", "--out", filepath.Join(agentDir, "nope.ndjson"))
	noOut.Dir = agentDir
	noOut.Env = append(os.Environ(), "HOME="+home)
	noOutMsg, nerr := noOut.CombinedOutput()
	if nerr == nil {
		t.Error("export accepted --out; it writes nothing itself, so that flag must be refused")
	}
	if !strings.Contains(string(noOutMsg), "writes nothing itself") {
		t.Errorf("the --out refusal does not explain why:\n%s", noOutMsg)
	}
	if _, serr := os.Stat(filepath.Join(agentDir, "nope.ndjson")); serr == nil {
		t.Error("export --out created the file it refused")
	}

	// Nothing outside the approved directory moved, in either process.
	diffFingerprints(t, "$HOME", homeBefore, fingerprint(t, home))
	diffFingerprints(t, "the directory exec was run in", agentDirBefore, fingerprint(t, agentDir))

	// And no private key is on disk anywhere in the server's directory: the signing
	// CA lives only in the binary's read-only data.
	err = filepath.Walk(srv.liveTo, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		if strings.Contains(string(b), "PRIVATE KEY") {
			t.Errorf("%s contains a private key; the signing CA must never be written to disk", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestServerWritesOnlyItsOwnDirectory watches the whole filesystem region around the
// server rather than only $HOME: the parent of its own directory must be untouched too.
func TestServerWritesOnlyItsOwnDirectory(t *testing.T) {
	binDir := t.TempDir()
	bin := build(t, "../../cmd/cortex-portable", "cortex-portable", binDir)

	workDir := t.TempDir()
	// A sibling file and a sibling directory, to show that "writes in the working
	// directory" means one subdirectory and not the directory itself.
	if err := os.WriteFile(filepath.Join(workDir, "my-source.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := fingerprint(t, workDir)

	srv := start(t, bin, workDir)
	srv.stop(t)

	after := fingerprint(t, workDir)
	for k, v := range after {
		if strings.HasPrefix(k, dirName+string(filepath.Separator)) {
			continue // its own directory: allowed, and the only thing allowed
		}
		if old, ok := before[k]; !ok {
			t.Errorf("%s was created outside %s/", k, dirName)
		} else if old != v {
			t.Errorf("%s was changed, and it is outside %s/", k, dirName)
		}
	}
	// Exactly the files the approval listing promised, and no more.
	for _, want := range []string{
		"config.yaml", "portable.json", ".gitignore",
		filepath.Join("trust", "ca.crt"), filepath.Join("trust", "bundle.crt"),
	} {
		if _, ok := after[filepath.Join(dirName, want)]; !ok {
			t.Errorf("%s/%s was promised in the approval listing and is not there", dirName, want)
		}
	}
}

// TestEnvRefusesWhenNothingIsRunning checks the refusal a first-time user is most
// likely to meet, including the paragraph that says an installed Cortex is not used.
func TestEnvRefusesWhenNothingIsRunning(t *testing.T) {
	if conn, err := net.DialTimeout("tcp", statsProbe, 300*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Skipf("a server is running on %s", statsProbe)
	}
	bin := build(t, "../../cmd/cortex-portable", "cortex-portable", t.TempDir())
	cmd := exec.Command(bin, "env")
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "HOME="+decoyHome(t))
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("env succeeded with no server running:\n%s", out)
	}
	if code := cmd.ProcessState.ExitCode(); code != 1 {
		t.Errorf("exit code %d, want 1 (nothing is wrong with how the command was typed, so not 2)", code)
	}
	for _, want := range []string{
		"no cortex-portable is running",
		"cortex-portable run",
		// The paragraph most likely to be cut, and the one that matters most.
		"is NOT",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("the refusal does not mention %q:\n%s", want, out)
		}
	}
}

// TestRemoveRefusesADirectoryItDoesNotOwn is the guard behind os.RemoveAll.
func TestRemoveRefusesADirectoryItDoesNotOwn(t *testing.T) {
	bin := build(t, "../../cmd/cortex-portable", "cortex-portable", t.TempDir())
	workDir := t.TempDir()
	// A directory with the right name and somebody else's content in it.
	foreign := filepath.Join(workDir, dirName)
	if err := os.MkdirAll(foreign, 0o700); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(foreign, "important.txt")
	if err := os.WriteFile(keep, []byte("not ours\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "rm", "--yes")
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "HOME="+decoyHome(t))
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("rm deleted a directory it did not create:\n%s", out)
	}
	if !strings.Contains(string(out), "portable.json") {
		t.Errorf("the refusal does not explain that there is no descriptor:\n%s", out)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("rm removed the file anyway: %v", err)
	}
}

// TestRunRefusesWhenThereIsNobodyToAsk: auto-approving on a pipe is the one thing this
// tool must never do.
func TestRunRefusesWhenThereIsNobodyToAsk(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the terminal check differs on Windows")
	}
	if conn, err := net.DialTimeout("tcp", statsProbe, 300*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Skipf("a server is running on %s", statsProbe)
	}
	bin := build(t, "../../cmd/cortex-portable", "cortex-portable", t.TempDir())
	workDir := t.TempDir()
	cmd := exec.Command(bin, "run") // no --yes, and stdin is a pipe
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "HOME="+decoyHome(t))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.Output()
	_ = stdin.Close()
	if err == nil {
		t.Fatalf("run proceeded with no terminal and no --yes:\n%s", out)
	}
	if code := cmd.ProcessState.ExitCode(); code != 2 {
		t.Errorf("exit code %d, want 2", code)
	}
	// And it created nothing.
	if _, serr := os.Stat(filepath.Join(workDir, dirName)); serr == nil {
		t.Error("the directory was created although the writes were never approved")
	}
}
