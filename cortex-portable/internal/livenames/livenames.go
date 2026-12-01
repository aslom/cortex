// Package livenames holds every name, port and on-disk shape that both halves of
// cortex-portable must agree on: the server that writes, and the client subcommands
// that write nothing.
//
// It is deliberately tiny and deliberately dependency-free (stdlib only). The import
// graph is part of this program's safety argument — internal/clientenv may import this
// package and must NOT import internal/live, the package that writes — so anything
// shared has to live somewhere that cannot drag a writer in. See internal/guard.
//
// Note what is here and what is not: writing a descriptor is in internal/live, while
// FINDING and DECODING one is here. Reading is not writing.
package livenames

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DirName is the directory cortex-portable creates in the working directory.
//
// Not ".config": that name is already taken (XDG, and some projects' own), so a
// "remove" pointed at it would be one typo from a catastrophe, and it says nothing
// about who created it. Hidden and prefixed, to parallel ~/.cortex. Mode 0700 because
// sessions/ holds raw prompts.
const DirName = ".cortex-portable"

// File and subdirectory names inside DirName.
const (
	ConfigName = "config.yaml"
	// TrustDirName is "trust", not "ca": a directory called "ca" claims a certificate
	// authority lives there, and this one holds two PUBLIC files. The signing key is
	// in the binary and is never written (see internal/embedca).
	TrustDirName   = "trust"
	CACertName     = "ca.crt"
	BundleName     = "bundle.crt"
	SessionsName   = "sessions"
	CostName       = "cost"
	DescriptorName = "portable.json"
	// UpdateStampName records when an update was last looked for, so `run` checks at
	// most once a day instead of on every start. Inside the directory, like everything
	// else this writes -- the one file of the update feature that is NOT beside the
	// binary, and the reason the daily check itself needs no new approval.
	UpdateStampName = "last-time-update-check"
	// PrefsName is the built-in traffic viewer's settings file, inside the directory.
	//
	// Named for agentop because that is whose format it is, and prefixed with nothing
	// clever: somebody who finds it should be able to guess what wrote it. It lives here
	// rather than in internal/view because the ready banner names it too, and this
	// package exists so that a name has exactly one spelling.
	PrefsName = "agentop-prefs.yaml"
	// PIDName holds the running server's process id, one line, nothing else.
	//
	// The descriptor already carries the PID, and this file is still worth having,
	// because of where this runs. Inside a macOS seatbelt sandbox a process cannot see
	// processes outside it: `ps` lists nothing while the ports are plainly bound, so
	// "find the server and stop it" has no answer from the process table. Measured
	// here -- an orphaned test server held 47800-47804 with `ps -A` showing not one
	// cortex-portable, and the pid recorded on disk was the only way to reach it.
	//
	// A plain file rather than only the JSON field, because the thing a person needs at
	// that moment is one command:
	//
	//	kill -INT "$(cat .cortex-portable/cortex-portable.pid)"
	//
	// Named cortex-portable.pid, not .pid: it is greppable, it says what it belongs to
	// if it is ever seen on its own, and a second dotfile inside a dot-directory is a
	// file people stop seeing.
	PIDName       = "cortex-portable.pid"
	GitIgnoreName = ".gitignore"
)

// The pinned loopback addresses.
//
// 47800-47804 mirrors a local install's 47600-47604 and cortex --live-distribution's
// 47700-47704, two hundred and one hundred away respectively, so all three can run at
// once and a port in `lsof` says which instance it belongs to. The offset is uniform
// on purpose, and 47805/47806 (praxis) stay free in every layout.
//
// TransparentProxyAddr is PINNED AND NEVER BOUND. Leaving the key empty does not
// remove that listener — core/config's preset refills it with ":8082", on every
// interface, a port real dev servers use — so it has to be named here and excluded by
// the listener plan. That correction came from the code, not from reasoning about it.
const (
	ForwardProxyAddr     = "127.0.0.1:47800"
	SessionAPIAddr       = "127.0.0.1:47801"
	StatsAddr            = "127.0.0.1:47802"
	TransparentProxyAddr = "127.0.0.1:47803"
	HealthAddr           = "127.0.0.1:47804"
)

// StatsURL is where a client subcommand asks a running server what it is serving.
func StatsURL() string { return "http://" + StatsAddr }

// ConfigURL is the endpoint whose fields the client half reads: forward_proxy_addr,
// tls_bridge.mode and tls_bridge.ca_dir. It is a documented part of cortex's proxy
// contract, which is why nothing here needs a new server route.
func ConfigURL() string { return StatsURL() + "/config" }

// SessionAPIURL is the base URL of the session API, for a human with curl.
func SessionAPIURL() string { return "http://" + SessionAPIAddr }

// Documentation for the endpoints this binary serves. They describe cortex's session
// API and export format, which is exactly what runs here: this binary imports those
// packages rather than reimplementing them, so the upstream docs are the right ones
// and there is no second copy to go stale.
const (
	DocsSessionAPI    = "https://github.com/rossoctl/cortex/blob/main/docs/session-api.md"
	DocsSessionExport = "https://github.com/rossoctl/cortex/blob/main/docs/session-export.md"
	DocsAgentop       = "https://github.com/rossoctl/cortex/blob/main/docs/using-agentop.md"
)

// HealthURL answers once every listener is up.
func HealthURL() string { return "http://" + HealthAddr + "/healthz" }

// Paths inside a resolved portable directory.
func ConfigPath(dir string) string   { return filepath.Join(dir, ConfigName) }
func TrustDir(dir string) string     { return filepath.Join(dir, TrustDirName) }
func CACertPath(dir string) string   { return filepath.Join(TrustDir(dir), CACertName) }
func BundlePath(dir string) string   { return filepath.Join(TrustDir(dir), BundleName) }
func SessionsDir(dir string) string  { return filepath.Join(dir, SessionsName) }
func CostDir(dir string) string      { return filepath.Join(dir, CostName) }
func DescriptorPath(d string) string { return filepath.Join(d, DescriptorName) }

// UpdateStampPath is where the daily update check records its last attempt.
func UpdateStampPath(d string) string { return filepath.Join(d, UpdateStampName) }

// PIDPath is the running server's pid file.
func PIDPath(d string) string { return filepath.Join(d, PIDName) }

// WritePID records this process as the server for dir.
func WritePID(dir string, pid int) error {
	return os.WriteFile(PIDPath(dir), []byte(strconv.Itoa(pid)+"\n"), 0o600)
}

// ReadPID returns the recorded pid, or 0 when there is none to read.
//
// A missing, empty or unparseable file reads as 0 rather than an error: every caller's
// next question is "is something running?", and 0 answers it without a special case.
func ReadPID(dir string) int {
	b, err := os.ReadFile(PIDPath(dir))
	if err != nil {
		return 0
	}
	pid, perr := strconv.Atoi(strings.TrimSpace(string(b)))
	if perr != nil || pid <= 0 {
		return 0
	}
	return pid
}

// RemovePID deletes the pid file, for a clean shutdown.
//
// Stale pid files are the standard failure of this pattern: a file naming a dead
// process, or worse a pid the OS has since reused, is more misleading than no file at
// all. So it is removed when the server stops normally, and every reader treats it as a
// HINT to be checked rather than as proof -- see Running, which asks the port.
func RemovePID(dir string) error {
	err := os.Remove(PIDPath(dir))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// OldBinary is where the previous binary is kept when `run` updates itself in place.
//
// "<self>-old", not "<self>.old": this one is meant to be seen and run. A user who
// updates and finds the new version misbehaving needs the old one to be obviously
// present and obviously executable, and a dotted suffix reads as debris to be cleaned
// up. (cortex-portable-updater keeps "<target>.old" for the opposite reason: it deletes
// that copy once the new binary answers, so it is debris by design.)
func OldBinary(self string) string { return self + "-old" }

// SchemaVersion is the descriptor's format. A client that meets a newer one refuses
// rather than guessing, because every field below is used to decide whether an
// os.RemoveAll is safe.
//
// 2 added Dir's new job (see below) plus OriginalDir, MovedFrom and MoveCount, so a
// directory that has been copied or moved can rewrite its own config.
// 3 added LaunchArgs, so an updater restarting this instance can reproduce it rather
// than silently starting a different server (see the field).
const SchemaVersion = 3

// Descriptor is what a running server records about itself, in DescriptorName.
//
// It is written BEFORE the proxy boots. That ordering is the point: a start that fails
// still leaves a directory whose ownership "remove" can prove, and that proof is what
// makes an os.RemoveAll of a path derived from $PWD defensible.
type Descriptor struct {
	Schema int `json:"schema"`

	// Dir is the absolute directory the CONFIG'S PATHS CURRENTLY POINT AT, which is
	// not the same claim as "where this file is". core requires absolute paths for the
	// cost ledger, the session archive and the trust directory, so a config carries
	// three of them; when the directory is copied or moved they all still name the old
	// place. Dir is what makes fixing that a two-line operation instead of a parse:
	// it is the exact prefix to replace. See live.Relocate.
	Dir string `json:"dir"`

	// OriginalDir is where this directory was first created and never changes. It is
	// not used for any decision — it is there so that a directory which has travelled
	// can still say where it came from, which is the first question anybody asks of
	// one.
	OriginalDir string `json:"originalDir,omitempty"`

	// MovedFrom is the previous value of Dir, set on each relocation, and MoveCount is
	// how many relocations there have been. Both are diagnostics: a directory that
	// turns out to have moved five times is worth knowing about when its archive looks
	// odd.
	MovedFrom string     `json:"movedFrom,omitempty"`
	MoveCount int        `json:"moveCount,omitempty"`
	MovedAt   *time.Time `json:"movedAt,omitempty"`

	// LaunchArgs are the arguments `run` was given, beyond `run` itself and --yes.
	//
	// Recorded because a restart has to be FAITHFUL. A server started with
	// --bridge-port 8443 --upstream-ca ./ca.pem terminates different ports and trusts a
	// different upstream than a bare `run`; an updater that restarted it without these
	// would leave the user watching traffic that is now being tunnelled, with nothing on
	// screen to say so. Where they are missing -- a descriptor from an older binary --
	// the updater says which flags it could not recover rather than claiming the restart
	// reproduced the server.
	LaunchArgs []string `json:"launchArgs,omitempty"`

	TrustDir   string    `json:"trustDir"`
	PID        int       `json:"pid"`
	Version    string    `json:"version"`
	StartedAt  time.Time `json:"startedAt"`
	ForwardAdr string    `json:"forwardProxyAddr"`
	SessionAdr string    `json:"sessionApiAddr"`
	StatsAdr   string    `json:"statsAddr"`
	HealthAdr  string    `json:"healthAddr"`
}

// Origin returns where this directory was first created, falling back to Dir for a
// descriptor written before OriginalDir existed.
func (d *Descriptor) Origin() string {
	if d.OriginalDir != "" {
		return d.OriginalDir
	}
	return d.Dir
}

// ErrNoDescriptor means the file is absent, which is never an error on its own: a
// client falls back to probing, and "remove" treats it as "not ours".
var ErrNoDescriptor = errors.New("livenames: no descriptor")

// LoadDescriptor reads and validates the descriptor in dir.
func LoadDescriptor(dir string) (*Descriptor, error) {
	b, err := os.ReadFile(DescriptorPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoDescriptor
	}
	if err != nil {
		return nil, err
	}
	var d Descriptor
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("livenames: %s is not readable as a descriptor: %w", DescriptorPath(dir), err)
	}
	if d.Schema != SchemaVersion {
		return nil, fmt.Errorf("livenames: %s has schema %d, this binary understands %d. A newer "+
			"cortex-portable wrote it; use that one, or remove the directory by hand",
			DescriptorPath(dir), d.Schema, SchemaVersion)
	}
	if d.Dir == "" {
		return nil, fmt.Errorf("livenames: %s names no directory", DescriptorPath(dir))
	}
	return &d, nil
}

// Find walks up from startDir looking for a directory that holds a descriptor.
//
// It stops BEFORE $HOME and before the filesystem root, so a stray descriptor in a
// home directory cannot capture every project below it. A miss is not an error: the
// caller still probes the pinned port, and a server started with --dir elsewhere is
// reachable that way.
func Find(startDir, home string) (dir string, d *Descriptor, err error) {
	abs, err := filepath.Abs(startDir)
	if err != nil {
		return "", nil, err
	}
	homeAbs := ""
	if home != "" {
		if h, herr := filepath.Abs(home); herr == nil {
			homeAbs = filepath.Clean(h)
		}
	}
	start := filepath.Clean(abs)
	for cur := start; ; {
		// Stop AT the home directory rather than before it, but only look for a
		// descriptor there when the walk STARTED there.
		//
		// Both halves matter. A descriptor in $HOME must not be found from a project
		// below it, or one stray directory would capture every project on the machine
		// and quietly record their sessions together. But when $HOME is itself the
		// working directory — which is what a sandbox, a container or a VM image gives
		// you — its descriptor is the right one and the only one, and refusing to see
		// it would send `exec` to the port probe with a note saying nothing was found.
		if homeAbs != "" && cur == homeAbs && cur != start {
			return "", nil, ErrNoDescriptor
		}
		cand := filepath.Join(cur, DirName)
		if got, lerr := LoadDescriptor(cand); lerr == nil {
			return cand, got, nil
		} else if lerr != nil && !errors.Is(lerr, ErrNoDescriptor) {
			// A descriptor that exists but cannot be understood stops the walk and is
			// reported. Walking past it would silently use a different server than the
			// directory the user is standing in, which is the confusion this whole
			// mechanism exists to prevent.
			return cand, nil, lerr
		}
		parent := filepath.Dir(cur)
		if parent == cur || (homeAbs != "" && cur == homeAbs) {
			// Never above $HOME: a descriptor in /Users or / is not this user's.
			return "", nil, ErrNoDescriptor
		}
		cur = parent
	}
}

// Dialable reports whether something is accepting connections on addr.
//
// 400ms, not a request timeout: "nothing is running" is the common answer and it
// should come back instantly, before any HTTP round trip is attempted.
func Dialable(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 400*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// Running reports whether a server appears to be serving in dir, by probing the
// pinned stats port. It deliberately does not test the PID in the descriptor: a PID
// can be reused, and what a caller needs to know is whether the port answers.
func Running() bool { return Dialable(StatsAddr) }

// GitIgnoreBody is written into the directory so git says nothing about it.
//
// It MATTERS ONLY INSIDE A GIT REPOSITORY, and there it matters a lot: without it
// `git status` reports this directory and `git add -A` stages every file in it,
// sessions/ included -- which holds raw prompts, completions and tool results. Running
// the tool in a project directory is the common case, so that accident is a likely
// one. Outside a repository the file does nothing whatsoever.
//
// The single "*" ignores every file in this directory INCLUDING .gitignore itself, so
// git descends, finds nothing unignored, and `git status` prints nothing at all. A
// narrower pattern would leave this very file showing as untracked. Editing the
// repository's own .gitignore would be a write outside the approved directory, which
// is exactly what this program promises not to do.
const GitIgnoreBody = `# Written by cortex-portable.
#
# This file is only needed when this directory sits inside a git repository. There, it
# stops an accidental commit of Cortex's own files: without it, "git status" reports
# them and "git add -A" would stage every one, including sessions/ -- which holds the
# raw prompts, completions and tool results of whatever you ran. Outside a git
# repository this file does nothing at all.
#
# The "*" below ignores every file in this directory, including this one, so git
# descends and finds nothing to report. cortex-portable never edits your
# repository's own .gitignore -- that would be a write outside this directory.
#
# "git add -f" still works, if you deliberately want to commit something from here.
*
`

// Self is how to spell this binary in a command a user can paste, worked out from how
// it was actually invoked.
//
// It exists because this tool is downloaded and run in place, so "cortex-portable"
// is frequently NOT on the PATH -- and printing it anyway produces
// "zsh: command not found" from our own suggested command, which is a bad first
// five minutes.
//
// An argv[0] with no separator was resolved through the PATH, so the bare name will
// resolve again, anywhere. Anything else is turned into an ABSOLUTE path rather than
// echoed as typed: "./cortex-portable" works only in the directory it was typed in,
// and almost every command this program suggests is meant for another shell, usually
// in another directory. An absolute path is correct in both.
var Self = sync.OnceValue(func() string {
	argv0 := ""
	if len(os.Args) > 0 {
		argv0 = os.Args[0]
	}
	return selfFrom(argv0, os.Executable)
})

// selfFrom is Self's logic, with its two inputs passed in so it can be tested. Self
// itself is a sync.OnceValue over the real process, which a test cannot vary.
func selfFrom(argv0 string, executable func() (string, error)) string {
	if argv0 == "" || !strings.ContainsRune(argv0, os.PathSeparator) {
		// Empty, or resolved through the PATH: the bare name resolves again, anywhere.
		return "cortex-portable"
	}
	// os.Executable resolves the real file, which is what a reader needs: it survives
	// a relative argv[0] and a $PWD that has since changed.
	if exe, err := executable(); err == nil && exe != "" {
		if abs, aerr := filepath.Abs(exe); aerr == nil {
			return abs
		}
	}
	if abs, err := filepath.Abs(argv0); err == nil {
		return abs
	}
	return argv0
}

// SelfShort is how to spell this binary in a command meant for the shell the user is
// standing in right now -- a usage synopsis, an error about the command just typed.
//
// It is argv[0] AS TYPED, so a binary run in place reads back as "./cortex-portable",
// which is both what the user typed and what works there. Self is the one to use for
// anything meant to be pasted into another shell; an absolute path is correct there and
// unreadable here, where it would push every synopsis line past the width of a
// terminal.
var SelfShort = sync.OnceValue(func() string {
	if len(os.Args) == 0 || os.Args[0] == "" {
		return "cortex-portable"
	}
	return os.Args[0]
})

// ShellQuote renders s for a POSIX shell, so `eval "$(cortex-portable env)"` is safe
// for a path with a space or a quote in it.
func ShellQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n\"'$`\\*?[]()&|;<>#~=") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
