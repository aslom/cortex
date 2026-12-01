// Package clientenv is the client half of cortex-portable: it finds a running
// server, derives the environment an AI coding agent needs, prints it, or runs a child
// process with it.
//
// # This package writes nothing, and that is checked rather than promised
//
// Three mechanisms hold it:
//
//  1. It does not import internal/live, the package that writes. That is a structural
//     fact the Go toolchain reports, and internal/guard asserts it with `go list
//     -deps`, so no comment can waive it.
//  2. An AST audit over this package's files fails on any os.WriteFile, Create,
//     OpenFile, Mkdir*, Remove*, Rename, Chmod, Symlink, Truncate or WriteString, with
//     an empty allowlist — so a future write has to be argued for, not slipped in.
//  3. A test fingerprints a decoy $HOME and the server's own directory across a real
//     Exec run, and fails if any byte moved.
//
// Its dependencies are stdlib only. /config is read as JSON into the three fields
// cortex's proxy contract documents, rather than through core/config, which keeps this
// package's closure small enough for (1) to stay obvious.
//
// # The limit of the guarantee, stated where it is claimed
//
// It covers this binary, not the child. `cortex-portable exec -- claude` still lets
// claude write its own ~/.claude. Nothing here changes that, and the usage text says so.
package clientenv

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/aslom/cortex-portable/internal/livenames"
)

// Agent selects the per-agent additions to the environment.
type Agent string

const (
	AgentClaude   Agent = "claude"
	AgentCodex    Agent = "codex"
	AgentOpenCode Agent = "opencode"
	AgentBob      Agent = "bob"
	AgentPi       Agent = "pi"
	AgentAny      Agent = "any"
)

// Agents lists the accepted --for values, for usage text and validation.
func Agents() []string {
	return []string{string(AgentClaude), string(AgentCodex), string(AgentOpenCode),
		string(AgentBob), string(AgentPi), string(AgentAny)}
}

// ParseAgent validates a --for value.
func ParseAgent(s string) (Agent, error) {
	if s == "" {
		return AgentAny, nil
	}
	for _, a := range Agents() {
		if strings.EqualFold(s, a) {
			return Agent(a), nil
		}
	}
	return "", fmt.Errorf("unknown agent %q; --for takes one of: %s", s, strings.Join(Agents(), ", "))
}

// The variable names. These are a copy of what cortex's agentop injects, because
// agentop is `package main` and Go cannot import one. The reasoning behind the split
// lives in core/tlsbridge/bundle.go, next to the bundle it describes; only the names
// are duplicated here. internal/guard's conformance test compares this list against
// agentop's own source at the pinned version, so the copy cannot drift silently.
var (
	// proxyVars all get the forward proxy URL. Four spellings because there is no
	// agreed one: Go and most Unix tools read the lowercase pair, Node the uppercase,
	// libcurl either. A tool that reads only the spelling we left out would bypass the
	// proxy invisibly -- invisible because it keeps working.
	proxyVars = []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"}

	// extendVar EXTENDS a trust store, so it takes the bare CA.
	extendVar = "NODE_EXTRA_CA_CERTS"

	// replaceVars REPLACE a trust store with whatever file they name, so they take the
	// bundle. Pointing them at ca.crt would leave the child trusting the bridge and
	// nothing else, breaking every host the bridge does not terminate. (SSL_CERT_FILE
	// does nothing at all on macOS, where Go reads the keychain; it is set anyway,
	// because the same command has to work on Linux and in CI.)
	replaceVars = []string{"SSL_CERT_FILE", "GIT_SSL_CAINFO", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE"}
)

// Target is a running server that passed the identity check.
type Target struct {
	// Dir is the directory a descriptor was found in, or "" if discovery fell back to
	// probing the pinned port.
	Dir string
	// ForwardProxyAddr, TrustDir are what the server itself reported over /config.
	ForwardProxyAddr string
	TrustDir         string
}

// proxyConfig is the subset of GET /config this program reads. Those three fields are
// cortex's documented proxy contract (docs/proxy-contract.md), which is why none of
// this needs a new server route.
type proxyConfig struct {
	Listener struct {
		ForwardProxyAddr string `json:"forward_proxy_addr"`
	} `json:"listener"`
	TLSBridge struct {
		Mode  string `json:"mode"`
		CADir string `json:"ca_dir"`
	} `json:"tls_bridge"`
}

// ErrNotRunning is the refusal when no cortex-portable server answers. It carries the whole
// explanation, including the paragraph most likely to be cut in review and the one
// that matters most: why an installed Cortex is being ignored.
type ErrNotRunning struct {
	SearchedFrom string
	Reason       string
}

func (e ErrNotRunning) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "no cortex-portable is running.\n")
	fmt.Fprintf(&b, "  Nothing usable answered at %s", livenames.ConfigURL())
	if e.Reason != "" {
		fmt.Fprintf(&b, " (%s)", e.Reason)
	}
	fmt.Fprintf(&b, ",\n  and no %s/%s was found in %s or any directory above it.\n\n",
		livenames.DirName, livenames.DescriptorName, e.SearchedFrom)
	b.WriteString("  Start one in its own shell, in the directory you want it to write into:\n\n")
	fmt.Fprintf(&b, "      %s run\n\n", livenames.Self())
	fmt.Fprintf(&b, "  It asks before it creates anything, writes only into ./%s/, and stops with\n"+
		"  Ctrl-C. Then run this command again.\n\n", livenames.DirName)
	b.WriteString("  (An installed Cortex on 47600, or cortex --live-distribution on 47700, is NOT\n" +
		"  used here. cortex-portable means this server or nothing, so that a session is\n" +
		"  never recorded somewhere you did not start.)\n")
	return b.String()
}

// These three are vars so tests can drive Find against a fake /config instead of a
// real proxy on the pinned port. The same package-var seam cortex's own agentop uses.
var (
	httpClient = &http.Client{Timeout: 2 * time.Second}
	configURL  = livenames.ConfigURL
	dialable   = func(addr string) bool { return livenames.Dialable(addr) }
)

// Find locates a running server and checks its identity.
//
// Three steps, and the identity check is the one that matters: a descriptor says where
// a server was started, and /config says what is actually listening. Requiring both to
// agree is what stops a cortex-portable started for another project from quietly recording
// this shell's session, and it costs no server-side change at all.
func Find(cwd, home string) (*Target, error) {
	dir, _, derr := livenames.Find(cwd, home)
	if derr != nil && !errors.Is(derr, livenames.ErrNoDescriptor) {
		return nil, derr
	}
	if !dialable(livenames.StatsAddr) {
		return nil, ErrNotRunning{SearchedFrom: cwd, Reason: "nothing is listening"}
	}
	resp, err := httpClient.Get(configURL())
	if err != nil {
		return nil, ErrNotRunning{SearchedFrom: cwd, Reason: err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, ErrNotRunning{SearchedFrom: cwd, Reason: fmt.Sprintf("it answered HTTP %d", resp.StatusCode)}
	}
	var pc proxyConfig
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&pc); err != nil {
		return nil, ErrNotRunning{SearchedFrom: cwd, Reason: "its /config is not readable: " + err.Error()}
	}
	if pc.Listener.ForwardProxyAddr != livenames.ForwardProxyAddr {
		return nil, fmt.Errorf("something answers on %s but its forward proxy is %s, not %s. That is "+
			"not a cortex-portable, and this command will not use it: a session recorded somewhere "+
			"you did not start is worse than a clear failure.\n\nDrop to plain cortex if you meant to "+
			"use an installed one", livenames.StatsAddr, pc.Listener.ForwardProxyAddr, livenames.ForwardProxyAddr)
	}
	if pc.TLSBridge.Mode != "enabled" || pc.TLSBridge.CADir == "" {
		return nil, fmt.Errorf("the server on %s has no enabled TLS bridge, so it can read nothing and "+
			"a CA would buy a child nothing while breaking its https", livenames.StatsAddr)
	}
	if dir != "" && filepath.Clean(pc.TLSBridge.CADir) != filepath.Clean(livenames.TrustDir(dir)) {
		return nil, fmt.Errorf("the cortex-portable running on %s publishes its trust files in %s, "+
			"but the directory found from here is %s. A server started for another project is running; "+
			"using it would record this shell's session there.\n\nEither cd to that project, or stop "+
			"that server and start one here", livenames.StatsAddr, pc.TLSBridge.CADir, livenames.TrustDir(dir))
	}
	return &Target{Dir: dir, ForwardProxyAddr: pc.Listener.ForwardProxyAddr, TrustDir: pc.TLSBridge.CADir}, nil
}

// Env is the environment for an agent, plus any notes that are not variables.
type Env struct {
	Vars map[string]string
	// Notes are the things an environment cannot fix, said plainly rather than
	// omitted. They go to stderr, never into the variables.
	Notes []string
}

// Keys returns Vars' names in a stable order: the proxy spellings, the extending CA
// name, then the replacing ones. Stable so `eval` output and tests do not churn.
func (e Env) Keys() []string {
	ordered := append(append([]string{}, proxyVars...), extendVar)
	ordered = append(ordered, replaceVars...)
	seen := map[string]bool{}
	out := make([]string, 0, len(e.Vars))
	for _, k := range ordered {
		if _, ok := e.Vars[k]; ok {
			out = append(out, k)
			seen[k] = true
		}
	}
	var rest []string
	for k := range e.Vars {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// Derive builds the environment from a target.
//
// Every agent gets all nine variables, which is deliberately NOT the narrower
// per-agent set `agentop configure <agent> enable` writes into a settings file. That
// set is narrow for a good reason — a settings file is shared by every session on the
// machine, so a needless key in it is a liability — and the reason does not apply to a
// process environment that lasts for one command. Here the asymmetry runs the other
// way: a variable an agent ignores costs nothing, and a missing one fails silently.
// Override points the CA variables at files the caller supplies instead of the
// server's. For a client that cannot read the server's directory -- a sandbox -- after
// `cortex-portable ca > ca.crt` has put the embedded CA somewhere reachable.
type Override struct {
	CA     string
	Bundle string
}

func Derive(t *Target, agent Agent, over Override) (Env, error) {
	caPath := filepath.Join(t.TrustDir, livenames.CACertName)
	bundlePath := filepath.Join(t.TrustDir, livenames.BundleName)
	if over.CA != "" {
		if abs, err := filepath.Abs(over.CA); err == nil {
			caPath = abs
		}
	}
	if over.Bundle != "" {
		if abs, err := filepath.Abs(over.Bundle); err == nil {
			bundlePath = abs
		}
	}
	// The proxy URL is http:// deliberately. The scheme in a *_PROXY variable says how
	// to reach the PROXY, not what the proxied request is; this forward proxy speaks
	// plain HTTP and CONNECT-tunnels TLS, so https:// there would make clients attempt
	// a TLS handshake with the proxy itself and fail.
	proxyURL := "http://" + t.ForwardProxyAddr

	e := Env{Vars: map[string]string{}}
	// Always set: the proxy variables need nothing on disk, and routing the child
	// through the proxy is the half that cannot fail for want of a file.
	for _, k := range proxyVars {
		e.Vars[k] = proxyURL
	}

	// The CA variables are set only for files this process can actually read, and a
	// file it cannot is a NOTE, not a refusal.
	//
	// Three things were wrong with refusing here. It was stricter than cortex's own
	// agentop, which runs the command and leaves the four replacing variables unset.
	// It conflated "does not exist" with "cannot be read" -- a sandboxed client cannot
	// open a server directory outside its own sandbox, and the file is there. And on
	// that evidence it told the user to start a server that was already running, which
	// is worse than unhelpful: it was false.
	//
	// What stays true is the reason the four replacing variables are handled carefully:
	// they hand a tool its ENTIRE trust store, so naming an unreadable file breaks every
	// https call it makes rather than only the bridged ones. The remedy is to leave them
	// unset, not to refuse to run.
	caState := readable(caPath)
	bundleState := readable(bundlePath)
	if caState == fileOK {
		e.Vars[extendVar] = caPath
	}
	if bundleState == fileOK {
		for _, k := range replaceVars {
			e.Vars[k] = bundlePath
		}
	}
	if caState != fileOK || bundleState != fileOK {
		e.Notes = append(e.Notes, trustNote(caPath, bundlePath, caState, bundleState))
	}

	switch agent {
	case AgentOpenCode:
		e.Notes = append(e.Notes, "OpenCode's model traffic leaves its background service, not this "+
			"child process. A service that is already running keeps its own environment: restart it, or "+
			"its requests will not appear.")
	case AgentBob:
		e.Notes = append(e.Notes, "IBM Bob needs one thing that is not an environment variable: "+
			"\"http.systemCertificates\": false in its settings. VS Code's proxy layer hands the "+
			"extension host an explicit CA list whenever that setting is on, and an explicit list "+
			"REPLACES Node's store, dropping NODE_EXTRA_CA_CERTS with it. Writing that setting is a "+
			"write to your configuration, which cortex-portable does not do -- so Bob's own model "+
			"calls will not be read until you change it yourself. `agentop configure bob enable` is the "+
			"command that writes it, as part of a real install.")
	case AgentPi:
		e.Notes = append(e.Notes, "Pi sends no session header of its own, so every Pi conversation "+
			"lands in one bucket here. Separating them needs an extension file in Pi's agent "+
			"directory, which is a write outside this tool's directory.")
	}
	return e, nil
}

// PrintSh writes shell-quoted export lines, for `eval "$(cortex-portable env)"`.
//
// It emits paths only and creates nothing: both files are written by the server, so
// the exported paths keep resolving long after this process exits, which is what makes
// the eval form usable at all.
func PrintSh(w io.Writer, e Env) {
	for _, k := range e.Keys() {
		fmt.Fprintf(w, "export %s=%s\n", k, livenames.ShellQuote(e.Vars[k]))
	}
}

// PrintJSON writes the variables as a JSON object, for a script.
func PrintJSON(w io.Writer, e Env) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(e.Vars)
}

// PrintNotes writes the non-variable notes, if any.
func PrintNotes(w io.Writer, e Env) {
	for _, n := range e.Notes {
		fmt.Fprintf(w, "\nnote: %s\n", n)
	}
}

// ExitNotFound and ExitSignalBase follow the shell's convention, so this command is
// safe in a pipeline or a Makefile.
const (
	ExitNotFound   = 127
	ExitSignalBase = 128
)

// Exec runs argv with the environment layered over the current one and returns the
// child's exit code.
//
// Signals: the child shares this process's group, so Ctrl-C reaches it directly. A
// signal aimed at THIS process instead — `timeout 30 cortex-portable exec -- …`, a
// CI runner, systemd — is relayed, so the child is never left orphaned holding an
// injected environment.
func Exec(argv []string, e Env, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if len(argv) == 0 {
		return 2, errors.New("exec needs a command after --")
	}
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return ExitNotFound, fmt.Errorf("%s: command not found", argv[0])
	}
	cmd := exec.Command(path, argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	cmd.Env = Apply(os.Environ(), e)

	if err := cmd.Start(); err != nil {
		return 1, err
	}
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT)
	defer signal.Stop(sigCh)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case s := <-sigCh:
				if cmd.Process != nil {
					_ = cmd.Process.Signal(s)
				}
			case <-done:
				return
			}
		}
	}()
	werr := cmd.Wait()
	close(done)

	if werr == nil {
		return 0, nil
	}
	var ee *exec.ExitError
	if errors.As(werr, &ee) {
		if st, ok := ee.Sys().(syscall.WaitStatus); ok && st.Signaled() {
			return ExitSignalBase + int(st.Signal()), nil
		}
		return ee.ExitCode(), nil
	}
	return 1, werr
}

// Apply layers e over env, replacing any existing spelling of the same name.
//
// Replacing rather than appending matters: a shell that already exports HTTPS_PROXY
// for a corporate proxy would otherwise win or lose depending on the consumer's own
// precedence rules, which differ.
func Apply(env []string, e Env) []string {
	out := make([]string, 0, len(env)+len(e.Vars))
	for _, kv := range env {
		name, _, ok := strings.Cut(kv, "=")
		if ok {
			if _, shadowed := e.Vars[name]; shadowed {
				continue
			}
		}
		out = append(out, kv)
	}
	for _, k := range e.Keys() {
		out = append(out, k+"="+e.Vars[k])
	}
	return out
}

// fileState is why a trust file is or is not usable. The distinction matters because the
// three cases need different advice, and an earlier version gave the wrong one for two
// of them.
type fileState int

const (
	fileOK      fileState = iota
	fileMissing           // not there: the server has not written it
	fileDenied            // there, or maybe there, but this process may not look
)

// TrustReadable reports whether this process can read the server's OWN trust files.
//
// It exists so a caller can decide, before deriving anything, whether the CA has to come
// from somewhere else. False is not an error and not unusual: a client confined to its
// own directory by a sandbox cannot open the server's, even though both files are there
// and perfectly valid. The caller's answer to that is cmd/cortex-portable's, because the
// answer involves a write and this package may not make one.
//
// This reads; it creates nothing, which is why it may live here.
func TrustReadable(t *Target) bool {
	if t == nil || t.TrustDir == "" {
		return false
	}
	return readable(filepath.Join(t.TrustDir, livenames.CACertName)) == fileOK &&
		readable(filepath.Join(t.TrustDir, livenames.BundleName)) == fileOK
}

func readable(path string) fileState {
	f, err := os.Open(path) //nolint:gosec // a path this program composed from the server's own /config
	if err == nil {
		_ = f.Close()
		return fileOK
	}
	if errors.Is(err, os.ErrPermission) {
		return fileDenied
	}
	return fileMissing
}

// trustNote explains what is unusable, what follows from it, and what to do -- which
// differs completely between "missing" and "denied".
func trustNote(caPath, bundlePath string, ca, bundle fileState) string {
	var b strings.Builder
	b.WriteString("this command is running without the bridge CA on hand:\n")
	if ca != fileOK {
		fmt.Fprintf(&b, "        %-18s %s\n", extendVar+":", describe(caPath, ca))
	}
	if bundle != fileOK {
		fmt.Fprintf(&b, "        %-18s %s\n", "the four bundle vars:", describe(bundlePath, bundle))
	}
	b.WriteString("\n      Those four REPLACE a tool's whole trust store, so they are left unset rather\n" +
		"      than pointed at a file that cannot be read -- the child keeps its own roots, and\n" +
		"      unbridged hosts keep working while bridged ones fail verification.\n")
	if ca == fileDenied || bundle == fileDenied {
		// The sandbox case, and the one worth answering properly: the CA is embedded and
		// identical in every copy of this binary, so it does not have to come from the
		// server's directory at all.
		b.WriteString("\n      PERMISSION DENIED, not missing. The server's directory is outside what this\n" +
			"      process may read -- a sandbox, most likely. The bridge CA is EMBEDDED in this\n" +
			"      binary and is byte-identical in every copy, so you do not need the server's:\n\n" +
			"          " + livenames.Self() + " ca > ca.crt\n" +
			"          " + livenames.Self() + " exec --ca-file ./ca.crt -- <command>\n\n" +
			"      `ca` writes nothing itself; your shell does the redirect, somewhere you can\n" +
			"      write. Or allow the server's trust directory in the sandbox profile.")
	} else {
		fmt.Fprintf(&b, "\n      The server writes both files when it starts. If it is running, look for a\n"+
			"      warning in its output: the bundle is built from this machine's root\n"+
			"      certificates and that step is non-fatal by design.\n\n"+
			"          %s run", livenames.Self())
	}
	return b.String()
}

func describe(path string, st fileState) string {
	switch st {
	case fileDenied:
		return path + " (permission denied)"
	default:
		return path + " (not there)"
	}
}
