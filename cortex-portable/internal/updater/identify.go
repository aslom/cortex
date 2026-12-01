package updater

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/aslom/cortex-portable/internal/livenames"
)

// FindTarget works out which binary to replace and what, if anything, is running from it.
//
// The binary: an explicit --target, else ./cortex-portable, else whatever is on PATH.
// In that order because the working directory is where a portable binary usually lives,
// and silently updating one on PATH when the user is standing next to another would
// update the wrong thing.
func FindTarget(explicit, cwd, home string) (*Target, error) {
	t := &Target{}
	switch {
	case explicit != "":
		abs, err := filepath.Abs(explicit)
		if err != nil {
			return nil, err
		}
		t.Path = abs
	default:
		local := filepath.Join(cwd, "cortex-portable")
		if _, err := os.Stat(local); err == nil {
			t.Path = local
		} else if p, lerr := exec.LookPath("cortex-portable"); lerr == nil {
			abs, aerr := filepath.Abs(p)
			if aerr != nil {
				return nil, aerr
			}
			t.Path = abs
		} else {
			return nil, fmt.Errorf("no cortex-portable found to update.\n\n"+
				"  Looked for ./cortex-portable in %s, then on your PATH.\n"+
				"  Pass --target /path/to/cortex-portable, or run this from the directory "+
				"holding it", cwd)
		}
	}
	if fi, err := os.Stat(t.Path); err != nil {
		return nil, fmt.Errorf("%s: %w", t.Path, err)
	} else if fi.IsDir() {
		return nil, fmt.Errorf("%s is a directory", t.Path)
	}

	// A running instance is optional: updating a binary nothing is running from is the
	// common case, and a failure to identify one must not stop the replacement.
	if dir, pid, args, err := identify(cwd, home); err == nil {
		t.Dir, t.PID, t.LaunchArgs = dir, pid, args
	}
	return t, nil
}

// identify finds a running instance and proves it is ours before anything is signalled.
//
// THREE independent facts, all of which must agree. The PID alone is not evidence: the
// number in the descriptor was written by a process that may have exited, and PIDs are
// reused, so signalling a stale one means signalling whatever holds that number now.
//
//  1. a descriptor exists, found by walking up from the working directory, and records
//     a PID;
//  2. the pinned stats port answers, and its /config reports the live forward-proxy
//     address with an enabled TLS bridge — the same identity check `exec` uses, so an
//     installed Cortex or another tool cannot pass it;
//  3. that server's tls_bridge.ca_dir is the trust directory inside THIS descriptor's
//     directory, which is what stops an instance serving another project from being
//     stopped by an update run here.
//
// Any disagreement returns an error naming what did not match. Nothing is signalled on
// a maybe.
func identify(cwd, home string) (dir string, pid int, launchArgs []string, err error) {
	dir, d, ferr := livenames.Find(cwd, home)
	if ferr != nil {
		return "", 0, nil, fmt.Errorf("no %s found from %s: %w", livenames.DescriptorName, cwd, ferr)
	}
	if d.PID == 0 {
		return "", 0, nil, fmt.Errorf("%s records no pid", livenames.DescriptorPath(dir))
	}
	if !livenames.Dialable(livenames.StatsAddr) {
		// The descriptor is there but nothing is serving: a previous run that exited.
		// Not an error the caller should print as a problem, but not a running instance
		// either.
		return "", 0, nil, ErrNotRunning
	}
	caDir, fwd, bridge, cerr := runningConfig()
	if cerr != nil {
		return "", 0, nil, cerr
	}
	if fwd != livenames.ForwardProxyAddr || !bridge {
		return "", 0, nil, fmt.Errorf("something answers on %s but its forward proxy is %q with "+
			"bridge-enabled=%v, not %q. That is not a cortex-portable, and this updater will not "+
			"signal it", livenames.StatsAddr, fwd, bridge, livenames.ForwardProxyAddr)
	}
	if filepath.Clean(caDir) != filepath.Clean(livenames.TrustDir(dir)) {
		return "", 0, nil, fmt.Errorf("the cortex-portable on %s publishes its trust files in %s, "+
			"but the directory found from here is %s.\n\n"+
			"  An instance started for another project is running. Stopping it from here would "+
			"interrupt somebody else's work, so this refuses: run the updater in that project, or "+
			"stop that instance yourself",
			livenames.StatsAddr, caDir, livenames.TrustDir(dir))
	}
	return dir, d.PID, d.LaunchArgs, nil
}

// runningConfig reads the three fields of GET /config that identify an instance. They
// are a documented part of cortex's proxy contract, which is why none of this needs a
// new endpoint.
func runningConfig() (caDir, forwardAddr string, bridgeEnabled bool, err error) {
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get(livenames.ConfigURL()) //nolint:noctx // bounded by the client timeout
	if err != nil {
		return "", "", false, fmt.Errorf("reading %s: %w", livenames.ConfigURL(), err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return "", "", false, fmt.Errorf("%s answered HTTP %d", livenames.ConfigURL(), resp.StatusCode)
	}
	var body struct {
		Listener struct {
			ForwardProxyAddr string `json:"forward_proxy_addr"`
		} `json:"listener"`
		TLSBridge struct {
			Mode  string `json:"mode"`
			CADir string `json:"ca_dir"`
		} `json:"tls_bridge"`
	}
	if derr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); derr != nil {
		return "", "", false, fmt.Errorf("%s is not readable as a config: %w", livenames.ConfigURL(), derr)
	}
	return body.TLSBridge.CADir, body.Listener.ForwardProxyAddr, body.TLSBridge.Mode == "enabled", nil
}

// InstalledVersion asks the target binary what it is, which is the only trustworthy
// source: a filename or a state file can be stale, and the binary cannot be.
func InstalledVersion(path string) (string, error) {
	out, err := runVersionOf(path)
	if err != nil {
		return "", err
	}
	// First line: "cortex-portable <version>".
	line := out
	if i := indexByte(out, '\n'); i >= 0 {
		line = out[:i]
	}
	const prefix = "cortex-portable "
	if len(line) <= len(prefix) || line[:len(prefix)] != prefix {
		return "", errors.New("the binary did not report a cortex-portable version")
	}
	return trimSpace(line[len(prefix):]), nil
}

func indexByte(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}

func trimSpace(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\t') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	return s
}
