// Package nonoconf generates sample nono sandbox profiles for running cortex-portable
// and for running an agent against it.
//
// # Why this is in the binary rather than in the README
//
// The two profiles have to agree with each other and with this build on four things that
// a copied README snippet gets wrong: the five pinned ports, the directory name, the
// TRUST subdirectory, and which CA variable extends a trust store versus replaces it.
// Every one of those is already a constant here, so generating the files from those
// constants makes a wrong pair impossible rather than merely documented.
//
// The first draft of these profiles -- written by hand, against nono's docs -- had three
// errors that this approach rules out by construction: port 47600 (the INSTALLED cortex's
// forward proxy, a hundred below ours), a `ca/` subdirectory (ours is `trust/`, named so
// that nobody reads it as a certificate authority living there), and $HOME/.cortex as the
// base (which cortex-portable refuses outright).
//
// # What these profiles assume, which is the part worth reading
//
// nono's filtering proxy runs in its UNSANDBOXED supervisor, and `upstream_proxy` chains
// CONNECT to another proxy rather than terminating it. Both facts are load-bearing:
//
//   - The hop to the forward proxy is made by nono's own parent process, so the AGENT's
//     sandbox needs no port grant for it at all. A first draft granted the agent
//     open_port for 47800-47804; it was unnecessary, and on macOS it would have been
//     close to meaningless anyway (see below).
//   - Because nono chains the CONNECT rather than terminating it, TLS stays end-to-end
//     from the agent to whatever terminates it -- which is cortex-portable's bridge. So
//     the agent trusts OUR CA, and nono never sees plaintext.
//
// That second property holds only while every allow_domain entry is a plain hostname.
// nono's docs are explicit: "Plain host allowlisting tunnels CONNECT traffic without
// interception, so no CA is used." Add a path glob, an endpoint rule or a credential
// route and nono must terminate TLS itself to see the request -- at which point there
// are two interceptors in series, nono's generated CA is what the agent must trust, and
// nono's own documentation does not say whether that even works through an upstream
// proxy. Hence allow_domain here is hostnames only, and the generated file says so.
//
// # The macOS caveat that the profile cannot express
//
// open_port_range is real enforcement on Linux (Landlock V4+, kernel 6.7+) and close to
// documentation on macOS: Seatbelt "cannot filter outbound by destination port", and
// nono's docs add that granting any listen port makes Seatbelt "permit bind/inbound
// broadly because it cannot restrict those operations by port number". The range is
// still worth writing -- it is enforced where it can be, and it states the intent where
// it cannot -- but a reader who thinks it confines the server on a Mac is wrong, so the
// printed summary says this rather than leaving it to be discovered.
package nonoconf

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/aslom/cortex-portable/internal/livenames"
)

// File names. Prefixed, because these land in a directory the user chose for their own
// work and an unprefixed "claude.json" there would be anybody's guess.
const (
	ServerFileName = "nono-cortex-portable.json"
	AgentFileName  = "nono-claude-cortex.json"
)

// Profile is one generated file.
type Profile struct {
	// Name is the file name, Body its contents, and Brief one line for the summary.
	Name  string
	Body  string
	Brief string
	// ProfileName is nono's own name for it: what `nono run -p NAME` takes.
	ProfileName string
}

// Which profiles to generate.
type Which struct {
	Server, Agent bool
}

// Options is what the generated pair should refer to.
type Options struct {
	// Dir is the cortex-portable directory the server will use, absolute. The agent
	// profile reads its trust files from here.
	Dir string
	// Home, when the directory sits under it, is substituted as $HOME so the generated
	// file is not pinned to one user's path. nono expands $HOME, $WORKDIR, $TMPDIR and
	// $XDG_* in set_vars values and in filesystem paths.
	Home string
	// AllowDomain is the agent's hostname allowlist. Hostnames only -- see the package
	// comment for why a path glob here changes the TLS story entirely.
	AllowDomain []string
}

// DefaultAllowDomain is the smallest allowlist that lets Claude Code work.
//
// Deliberately short. Each entry is a host the agent may reach THROUGH the proxy, so a
// generous default here would quietly undo the reason someone reached for nono.
var DefaultAllowDomain = []string{"api.anthropic.com"}

// Generate builds the requested profiles. It writes nothing; see Write.
func Generate(w Which, o Options) []Profile {
	var out []Profile
	if w.Server {
		out = append(out, serverProfile(o))
	}
	if w.Agent {
		out = append(out, agentProfile(o))
	}
	return out
}

// Conflicts is the refusal to overwrite, separated from Write so a caller can ask
// BEFORE it announces a plan.
//
// Write used to do this check itself, which read badly: the command printed "This will
// create ..." and then said it would not. A plan that is not going to happen should
// never be printed as one.
//
// Refusing at all, rather than overwriting, is because these are editable samples: a
// second run that silently replaced them would discard the edits that made them useful.
// Every clashing file is named in one message rather than stopping at the first -- a
// half-written pair is worse than none.
func Conflicts(outDir string, profiles []Profile) error {
	var clash []string
	for _, p := range profiles {
		if _, err := os.Stat(filepath.Join(outDir, p.Name)); err == nil {
			clash = append(clash, p.Name)
		}
	}
	if len(clash) == 0 {
		return nil
	}
	return fmt.Errorf("%s already exist%s here. These files are meant to be "+
		"edited, so this will not overwrite them.\n\n"+
		"  Look at them first, then pass --force to replace them, or move them aside",
		strings.Join(clash, " and "), plural(len(clash)))
}

// Write creates the files in outDir. Call Conflicts first unless the user asked to
// replace them: Write itself does not check.
func Write(outDir string, profiles []Profile) ([]string, error) {
	var written []string
	for _, p := range profiles {
		path := filepath.Join(outDir, p.Name)
		// 0644, not 0600: a profile is configuration with no secret in it, and the
		// whole point is that it can be read, copied and committed.
		if err := os.WriteFile(path, []byte(p.Body), 0o644); err != nil {
			return written, err
		}
		written = append(written, path)
	}
	return written, nil
}

func plural(n int) string {
	if n == 1 {
		return "s"
	}
	return ""
}

// --- the profiles themselves -------------------------------------------------------

func serverProfile(o Options) Profile {
	lo, hi := PortRange()
	p := profileJSON{
		Meta: metaJSON{
			Name: "cortex-portable",
			Description: fmt.Sprintf("Run cortex-portable's server. Binds %d-%d on loopback so an "+
				"agent in another sandbox can reach the forward proxy. On macOS the port range is "+
				"intent, not enforcement: Seatbelt cannot filter by port.", lo, hi),
		},
		Network: networkJSON{OpenPortRange: [][2]int{{lo, hi}}},
		Filesystem: &filesystemJSON{
			Allow: []string{display(o.Dir, o.Home)},
		},
	}
	return Profile{
		Name:        ServerFileName,
		Body:        encode(p),
		ProfileName: "cortex-portable",
		Brief:       fmt.Sprintf("the server: loopback %d-%d, and write access to its one directory", lo, hi),
	}
}

func agentProfile(o Options) Profile {
	trust := livenames.TrustDir(o.Dir)
	ca := display(filepath.Join(trust, livenames.CACertName), o.Home)
	bundle := display(filepath.Join(trust, livenames.BundleName), o.Home)
	allow := o.AllowDomain
	if len(allow) == 0 {
		allow = DefaultAllowDomain
	}

	vars := map[string]string{
		// NODE_EXTRA_CA_CERTS EXTENDS Node's trust store, so it takes the CA alone.
		extendVar: ca,
		// These four REPLACE a trust store wholesale, so they must have the bundle --
		// CA plus this machine's roots. Pointing them at ca.crt would break every host
		// the bridge does not terminate, which is most of them.
		"SSL_CERT_FILE":      bundle,
		"GIT_SSL_CAINFO":     bundle,
		"REQUESTS_CA_BUNDLE": bundle,
		"CURL_CA_BUNDLE":     bundle,
		// Not a cortex variable: it keeps Claude Code's own telemetry out of what you
		// are trying to read. Drop it if you want to see that traffic too.
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
	}

	p := profileJSON{
		Meta: metaJSON{
			Name: "claude-cortex",
			Description: "Run Claude Code through cortex-portable. nono's proxy chains CONNECT to " +
				"the forward proxy, so TLS terminates at cortex-portable's bridge and the agent " +
				"trusts ITS CA. Keep allow_domain to plain hostnames: a path glob or endpoint rule " +
				"makes nono intercept TLS itself, and then there are two interceptors in series. " +
				"No proxy variables here on purpose -- nono sets and replaces those itself.",
		},
		Network: networkJSON{
			AllowDomain:   allow,
			UpstreamProxy: livenames.ForwardProxyAddr,
		},
		Environment: &environmentJSON{SetVars: vars},
		Filesystem: &filesystemJSON{
			ReadFile: []string{ca, bundle},
			// The config names the upstream model endpoint and the pipeline; the agent
			// has no use for it and reading it is not part of being proxied.
			Deny: []string{display(filepath.Join(o.Dir, livenames.ConfigName), o.Home)},
		},
	}
	return Profile{
		Name:        AgentFileName,
		Body:        encode(p),
		ProfileName: "claude-cortex",
		Brief:       "the agent: chains to the forward proxy, trusts the bridge CA, reads two files",
	}
}

// extendVar is NODE_EXTRA_CA_CERTS, named here rather than inlined so the test that
// cross-checks this profile against clientenv.Derive has something to compare.
const extendVar = "NODE_EXTRA_CA_CERTS"

// PortRange is the span of the pinned ports, derived from the addresses themselves.
//
// Derived rather than written as 47800 and 47804, so that moving a port cannot leave the
// generated profile granting the wrong range. A test asserts the span covers every one.
func PortRange() (lo, hi int) {
	for _, addr := range []string{
		livenames.ForwardProxyAddr, livenames.SessionAPIAddr, livenames.StatsAddr,
		livenames.TransparentProxyAddr, livenames.HealthAddr,
	} {
		n := portOf(addr)
		if n == 0 {
			continue
		}
		if lo == 0 || n < lo {
			lo = n
		}
		if n > hi {
			hi = n
		}
	}
	return lo, hi
}

func portOf(addr string) int {
	i := strings.LastIndex(addr, ":")
	if i < 0 {
		return 0
	}
	n, err := strconv.Atoi(addr[i+1:])
	if err != nil {
		return 0
	}
	return n
}

// display writes a path as $HOME/... when it is under home.
//
// nono expands $HOME in both set_vars values and filesystem paths, so this keeps a
// generated profile shareable between machines instead of pinning it to one username.
// A path outside home is left absolute, because there is nothing honest to substitute.
func display(path, home string) string {
	if home == "" {
		return path
	}
	homeAbs, err := filepath.Abs(home)
	if err != nil {
		return path
	}
	homeAbs = filepath.Clean(homeAbs)
	clean := filepath.Clean(path)
	if clean == homeAbs {
		return "$HOME"
	}
	if rel, rerr := filepath.Rel(homeAbs, clean); rerr == nil &&
		rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "$HOME/" + filepath.ToSlash(rel)
	}
	return clean
}

// --- JSON shape --------------------------------------------------------------------
//
// Structs rather than a text template, for one reason that was paid for elsewhere in
// this project: a template produces something that LOOKS like JSON, and the first time
// anybody finds out otherwise is when nono refuses to parse it. Marshalling cannot emit
// invalid JSON, and field order here is the order a reader wants it.

type profileJSON struct {
	Meta        metaJSON         `json:"meta"`
	Network     networkJSON      `json:"network"`
	Environment *environmentJSON `json:"environment,omitempty"`
	Filesystem  *filesystemJSON  `json:"filesystem,omitempty"`
}

type metaJSON struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type networkJSON struct {
	AllowDomain   []string `json:"allow_domain,omitempty"`
	UpstreamProxy string   `json:"upstream_proxy,omitempty"`
	OpenPortRange [][2]int `json:"open_port_range,omitempty"`
}

type environmentJSON struct {
	SetVars map[string]string `json:"set_vars"`
}

type filesystemJSON struct {
	Allow    []string `json:"allow,omitempty"`
	ReadFile []string `json:"read_file,omitempty"`
	Deny     []string `json:"deny,omitempty"`
}

// encode marshals with two-space indentation and a trailing newline, which is what a
// file somebody will open in an editor should look like.
func encode(p profileJSON) string {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		// Unreachable: every field above is a string, slice or map of strings. Panicking
		// rather than returning an error keeps the signature honest for callers.
		panic("nonoconf: " + err.Error())
	}
	return string(b) + "\n"
}

// CAVars are the certificate variables the agent profile sets, sorted.
//
// Exported for the test that compares them against what clientenv.Derive emits: if a
// tenth variable is ever added there, the generated nono profile must gain it too, and a
// test is the only thing that will say so.
func CAVars(p Profile) []string {
	var parsed profileJSON
	if err := json.Unmarshal([]byte(p.Body), &parsed); err != nil || parsed.Environment == nil {
		return nil
	}
	out := make([]string, 0, len(parsed.Environment.SetVars))
	for k := range parsed.Environment.SetVars {
		if strings.Contains(k, "CA") || strings.Contains(k, "CERT") {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
