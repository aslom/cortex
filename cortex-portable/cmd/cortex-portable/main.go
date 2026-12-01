// cortex-portable is one binary that runs Cortex against your own agent traffic and
// writes only into one directory you approve.
//
// It contains what it needs of cortex (as a library, from github.com/rossoctl/cortex/core)
// and of agentop (re-implemented, because that one is package main and Go cannot import
// a main package). There is no installer, no service, no settings file and nothing in
// your home directory.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/aslom/cortex-portable/internal/childca"
	"github.com/aslom/cortex-portable/internal/clientenv"
	"github.com/aslom/cortex-portable/internal/cliflags"
	"github.com/aslom/cortex-portable/internal/embedca"
	"github.com/aslom/cortex-portable/internal/live"
	"github.com/aslom/cortex-portable/internal/livenames"
	"github.com/aslom/cortex-portable/internal/view"
)

// version is set by the linker: -ldflags "-X main.version=…".
var version = "dev"

// usageText is built per call rather than being a const, so every command it shows is
// one the reader can actually paste: see livenames.Self. A downloaded binary is
// usually not on the PATH, and printing "cortex-portable exec …" at somebody whose
// shell answers "command not found" wastes their first five minutes.
func usageText() string {
	// SelfShort, not Self: a synopsis is read in the shell it was typed in, where
	// "./cortex-portable" is both what the user typed and what works. The absolute
	// path belongs in the ready banner, whose commands are for another shell.
	self := livenames.SelfShort()
	hint := ""
	if strings.ContainsRune(self, os.PathSeparator) {
		hint = "\nThis binary is not on your PATH, so every command above is spelled `" + self + "`,\n" +
			"the way you invoked it. That only works from this directory. For the commands that\n" +
			"run in ANOTHER shell -- exec, env, rm -- use its full path:\n\n    " +
			livenames.Self() + " exec -- claude\n\n" +
			"Or put it on your PATH once and drop the path everywhere:\n\n" +
			"    mkdir -p ~/bin && mv " + self + " ~/bin/cortex-portable\n" +
			"    export PATH=\"$HOME/bin:$PATH\"\n"
	}
	body := strings.ReplaceAll(`cortex-portable - run Cortex against your own agent traffic, installing nothing

Usage:
  @SELF@ run [--dir DIR] [--yes] [flags]   start the server (foreground)
  @SELF@ env [--for AGENT] [--format sh|json]
  @SELF@ exec [--for AGENT] -- COMMAND [ARG...]
  @SELF@ export [--since D] [--session ID]       content-free records, to stdout
  @SELF@ ca                                      the embedded bridge CA, to stdout
  @SELF@ agentop observe [--endpoint URL]        agentop's traffic viewer, built in
  @SELF@ rm  [--dir DIR] [--yes]           delete the directory
  @SELF@ version                                 also --version, -V or -v

run writes ONE directory, ./`+livenames.DirName+`/, after printing every path it will
create and asking. It listens on 127.0.0.1 only, on `+livenames.ForwardProxyAddr+` and four
neighbouring ports. Stop it with Ctrl-C; remove it with rm. Nothing else on your
machine is touched: not your home directory, not ~/.cortex, not any agent's settings
file, not your shell profile.

env and exec write nothing at all, anywhere. They find the running server by walking
up from this directory for `+livenames.DirName+`/`+livenames.DescriptorName+` and probing
`+livenames.StatsAddr+`, and they refuse to use an installed Cortex instead.

  THE LIMIT: that covers this binary, not the child. "exec -- claude" still lets
  claude write its own ~/.claude. What is guaranteed is that cortex-portable
  changes nothing.

Flags for run:
  --dir DIR         use DIR instead of ./`+livenames.DirName+`
  --yes             approve the printed listing without asking (for CI)
  --upstream-ca F   additionally trust CA file F when connecting upstream, for a
                    self-hosted model server with a private CA
  --bridge-port N   terminate TLS on port N as well (repeatable; default 443, 8443)

Flags for env and exec:
  --for AGENT       `+strings.Join(clientenv.Agents(), " | ")+`
                    All nine variables go to every agent; --for adds what is specific,
                    including the two limits an environment alone cannot fix (bob, pi).
  --format sh|json  env only; sh is the default and is shell-quoted for eval
  --ca-file PATH    use this CA file instead of the server's. For a sandboxed client
                    that cannot read the server's directory: run the ca command first
  --bundle-file PATH  likewise for the trust bundle (CA + this machine's roots)

Reading and exporting what it records (the session API is on `+livenames.SessionAPIURL()+`):

  curl -s @API@/v1/sessions          one row per session; /ID for its events
  curl -s @API@/v1/usage             tokens and cost
  curl -s @API@/v1/export            content-free records: timings, tokens, cost
  agentop observe --endpoint @API@   the TUI, if you have agentop installed
  agentop export  --endpoint @API@ --out records.ndjson

  docs  session API:    `+livenames.DocsSessionAPI+`
        export format:  `+livenames.DocsSessionExport+`
        agentop:        `+livenames.DocsAgentop+`

agentop is NOT part of this binary and is not needed: the curl commands above need
nothing installed. If you do have it, it keeps its own settings in
~/.cortex/agentop-config.yaml unless you pass --prefs FILE -- that is agentop
writing, not this binary.

Export serves the ARCHIVE, which lags live traffic by a few seconds. Everything lives
in the directory above, so export BEFORE you remove it.

Examples:
  @SELF@ run                             # in one shell
  @SELF@ exec -- claude                  # in another
  @SELF@ exec -- curl -sv https://api.anthropic.com/v1/messages
  eval "$(@SELF@ env)"                   # this shell only
  curl -s `+livenames.SessionAPIURL()+`/v1/sessions         # what it recorded
  @SELF@ rm                              # nothing left behind

The TLS-bridge CA is built into this binary, identical in every copy, and its private
key is therefore PUBLIC. That is what lets an agent be configured once and keep
working. The key is never written to disk. Use it to look at your own traffic on your
own machine; never trust it for anything else.
`+hint, "@SELF@", self)
	return strings.ReplaceAll(body, "@API@", livenames.SessionAPIURL())
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	// The version and help FLAGS are handled before the subcommand split, because that
	// split only treats a non-dash first argument as a command -- so `--version` fell
	// through to `run`, which rejected it as an unknown flag. The `version` subcommand
	// worked and the flag did not, which is the spelling most people try first.
	//
	// All four spellings work, because asking a program its version is the one question
	// that should never itself fail:
	//
	//	--version   universal, and the first thing most people try
	//	-V          the conventional short form. Capital for a reason: Python, curl and
	//	            every clap-based CLI use -V for version and leave -v for verbose
	//	-v          accepted too, because node and docker spell it this way and plenty of
	//	            people have the habit
	//	version     a subcommand, as go, git and gh also offer
	//
	// Accepting both -v and -V does spend -v, so verbosity, if it is ever wanted, gets
	// `--verbose` with no short form -- which is what GNU coreutils does anyway. That
	// trade is deliberate: a version query that fails is a worse outcome than a long-only
	// verbose flag.
	if len(args) == 1 {
		switch args[0] {
		case "--version", "-V", "-v":
			printVersion(os.Stdout)
			return 0
		case "-h", "--help":
			// The concise index, not the 85-line text. Someone typing --help wants to
			// know what the commands and flags ARE; the full text is an overview, and it
			// scrolled the list off the top of the terminal. `help --all` still has it.
			printHelpIndex(os.Stdout)
			return 0
		}
	}
	cmd := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "", "run":
		return cmdRun(args)
	case "env":
		return cmdEnv(args)
	case "exec":
		return cmdExec(args)
	case "ca":
		return cmdCA(args)
	case "export":
		return cmdExport(args)
	case "agentop":
		return cmdAgentop(args)
	case "observe":
		// `agentop observe` is the spelling people will type, because it is agentop's.
		// This shorter one works too rather than being a usage error.
		return cmdObserve(args)
	case "nono":
		return cmdNono(args)
	case "update":
		return cmdUpdate(args)
	case "rm", "remove":
		return cmdRm(args)
	case "version", "--version", "-V", "-v":
		printVersion(os.Stdout)
		return 0
	case "help", "-h", "--help":
		// args is already the tail: the dispatch above did `cmd, args = args[0], args[1:]`.
		// Slicing again panicked on a bare `help`, which the help test caught on its first
		// run -- a crash in the one command a confused user reaches for.
		rest := args
		switch {
		case len(rest) == 0:
			printHelpIndex(os.Stdout)
		case rest[0] == "--all" || rest[0] == "all":
			fmt.Print(usageText())
		case printSubHelp(os.Stdout, helpTopic(rest[0])):
			// printed
		default:
			fmt.Fprintf(os.Stderr, "cortex-portable: no help for %q.\n\n", rest[0])
			printHelpIndex(os.Stderr)
			return 2
		}
		return 0
	default:
		// A mistyped COMMAND still prints the usage, because the command list is short
		// and is the thing a reader needs; a mistyped FLAG does not, because the flag
		// list is long and buries the error.
		fmt.Fprintf(os.Stderr, "cortex-portable: %s\n\n%s",
			cliflags.Suggest(cmd, knownCommands()), helpIndexString())
		return 2
	}
}

// parseRunFlags is hand-rolled rather than flag.FlagSet for one reason: exec must pass
// everything after -- through untouched, and a FlagSet that has already consumed the
// "--" makes that fiddly. Doing it by hand keeps "exec -- claude --print" working,
// where --print belongs to claude.
func cmdRun(args []string) int {
	opt := live.Options{Version: version}
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--yes" || a == "-y":
			opt.ApproveAll = true
		case a == "--dir":
			if i+1 >= len(args) {
				return usageErr("--dir needs a path")
			}
			i++
			opt.Dir = args[i]
		case strings.HasPrefix(a, "--dir="):
			opt.Dir = strings.TrimPrefix(a, "--dir=")
		case a == "--upstream-ca":
			if i+1 >= len(args) {
				return usageErr("--upstream-ca needs a file")
			}
			i++
			opt.UpstreamCABundle = args[i]
		case strings.HasPrefix(a, "--upstream-ca="):
			opt.UpstreamCABundle = strings.TrimPrefix(a, "--upstream-ca=")
		case a == "--bridge-port" || strings.HasPrefix(a, "--bridge-port="):
			v := strings.TrimPrefix(a, "--bridge-port=")
			if v == a {
				if i+1 >= len(args) {
					return usageErr("--bridge-port needs a number")
				}
				i++
				v = args[i]
			}
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 || n > 65535 {
				return usageErr("--bridge-port takes a port number, got " + v)
			}
			opt.BridgePorts = append(opt.BridgePorts, n)
		case a == "--no-update-check":
			opt.NoUpdateCheck = true
		case a == "--update-check":
			opt.ForceUpdateCheck = true
		case a == "-h" || a == "--help":
			printSubHelp(os.Stdout, "run")
			return 0
		default:
			return flagErr("run", a, cmdFlags["run"])
		}
	}
	// Two spellings of opposite intentions. Refusing beats picking one, because either
	// choice would make the other flag look as though it had been honoured.
	if opt.NoUpdateCheck && opt.ForceUpdateCheck {
		return usageErr("--update-check and --no-update-check contradict each other. One asks for " +
			"the\n  check now, the other turns it off. Pass one.")
	}
	// Recorded in the descriptor so `update --restart` reproduces this server
	// rather than a default one. --yes is not among them: approval is not a property
	// of the instance, and a restart by a tool is unattended by definition.
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--yes" || a == "-y":
		// --update-check is deliberately NOT recorded. It says "look now, this once";
		// recording it would make every restart force a check, including the restart
		// that an accepted update performs -- which is the one run guaranteed to find
		// itself current.
		case a == "--update-check":
		case a == "--no-update-check":
			opt.LaunchArgs = append(opt.LaunchArgs, a)
		case a == "--dir" || a == "--upstream-ca" || a == "--bridge-port":
			if i+1 < len(args) {
				opt.LaunchArgs = append(opt.LaunchArgs, a, args[i+1])
				i++
			}
		case strings.HasPrefix(a, "--dir=") || strings.HasPrefix(a, "--upstream-ca=") ||
			strings.HasPrefix(a, "--bridge-port="):
			opt.LaunchArgs = append(opt.LaunchArgs, a)
		}
	}
	if opt.UpstreamCABundle != "" {
		abs, err := absExisting(opt.UpstreamCABundle)
		if err != nil {
			return fail(err)
		}
		opt.UpstreamCABundle = abs
	}
	cwd, home := mustCwd(), homeDir()
	dir, err := live.Setup(opt, cwd, home, os.Stdout, os.Stdin)
	switch {
	case errors.Is(err, live.ErrAlreadyRunning):
		return 0
	case err != nil:
		var notApproved live.ExitNotApproved
		var noTTY live.ExitNoTerminal
		switch {
		case errors.As(err, &notApproved):
			return 0 // asked, declined, nothing happened: that is success
		case errors.As(err, &noTTY):
			fmt.Fprintf(os.Stderr, "cortex-portable: %v\n", err)
			return 2
		}
		return fail(err)
	}
	// The daily update check sits HERE, between setup and serve, and the position is the
	// design:
	//
	//   - after setup, because the stamp that rate-limits it lives in the directory, so
	//     the directory has to exist and be ours;
	//   - before serve, because serve binds five ports and blocks. Replacing the binary
	//     under a running server and restarting it would mean stopping listeners,
	//     draining sessions and racing the ports on the way back up -- all of which
	//     `update --restart` already does, from another shell, with the pid file, for
	//     the case where somebody ELSE is the running server. Doing the update before
	//     anything is bound makes the restart a plain exec with nothing to unwind.
	if restart, rerr := live.MaybeOffer(dir, opt, os.Stdout, os.Stdin); rerr != nil {
		return fail(rerr)
	} else if restart != nil {
		fmt.Print(restart.RestartNote())
		return reexec(restart.Self)
	}
	if err := live.Serve(dir, opt, os.Stdout); err != nil {
		return fail(err)
	}
	return 0
}

// reexec hands this process over to the binary that just replaced it.
//
// syscall.Exec, not a child process: it REPLACES this process image, so there is one PID
// throughout, the terminal and signal handling carry over untouched, and the shell that
// ran `cortex-portable run` keeps waiting on the same job rather than on a parent that
// has to babysit a child and forward its signals. For a foreground server started by
// hand -- which is how this is meant to be run -- that is the difference between a
// restart the user never notices and one that leaves them with Ctrl-C going to the wrong
// process.
//
// It is reached only after the update succeeded and before any port is bound, so there
// is nothing to close and nothing to drain.
func reexec(self string) int {
	// os.Args, not the reconstructed LaunchArgs: "the same arguments" means literally the
	// ones this process was given, including any the descriptor deliberately omits (--yes
	// is not recorded there, because approval is not a property of the instance -- but on
	// a restart the user HAS already approved, and dropping it would stop to ask again).
	argv := make([]string, len(os.Args))
	copy(argv, os.Args)
	argv[0] = self
	if err := syscall.Exec(self, argv, os.Environ()); err != nil {
		// Exec only returns on failure. The new binary is in place, so the recovery is to
		// run it again rather than anything clever.
		fmt.Fprintf(os.Stderr, "cortex-portable: the update is installed but handing over to it "+
			"failed: %v\n\n  Run it again:\n      %s\n", err, strings.Join(argv, " "))
		return 1
	}
	return 0 // unreachable
}

func cmdEnv(args []string) int {
	agent, format, rest, code := parseClientFlags(args, true)
	if code >= 0 {
		return code
	}
	if len(rest) > 0 {
		return usageErr("env takes no command; use `exec -- " + strings.Join(rest, " ") + "` to run one")
	}
	// transient:false. `env` prints paths for a shell to keep -- `eval "$(... env)"`
	// outlives this process -- so a file that disappears when this command exits would
	// hand the shell a dangling path, which is worse than an unset variable. Where the
	// server's own files cannot be read, `env` says so and names `ca > ca.crt`.
	e, _, code := derive(agent, false)
	if code != 0 {
		return code
	}
	if format == "json" {
		if err := clientenv.PrintJSON(os.Stdout, e); err != nil {
			return fail(err)
		}
	} else {
		clientenv.PrintSh(os.Stdout, e)
	}
	clientenv.PrintNotes(os.Stderr, e)
	return 0
}

func cmdExec(args []string) int {
	agent, _, argv, code := parseClientFlags(args, false)
	if code >= 0 {
		return code
	}
	if len(argv) == 0 {
		return usageErr("exec needs a command, for example: " + livenames.Self() + " exec -- claude")
	}
	// transient:true. `exec` owns the child's whole lifetime, so a file that lives
	// exactly that long is enough -- and it is what makes this command work in a
	// directory with no access to the server's.
	e, cleanup, code := derive(agent, true)
	defer cleanup()
	if code != 0 {
		return code
	}
	clientenv.PrintNotes(os.Stderr, e)
	status, err := clientenv.Exec(argv, e, os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cortex-portable: %v\n", err)
	}
	return status
}

// cmdExport streams the archive's content-free records to stdout.
//
// Deliberately no --out and no --gzip: this command lives in the half of the program
// that writes nothing, and `> file` / `| gzip` already exist. See clientenv.Export.
// cmdCA prints the embedded bridge CA certificate to stdout.
//
// # Why this exists
//
// The CA is compiled into this binary and is byte-identical in every copy, so needing
// the SERVER's copy of it was an accident of implementation rather than a requirement.
// It became visible in a sandbox: a client confined to its own directory cannot open the
// server's trust directory at all, and `exec` then had no CA to offer a child even
// though the bytes were sitting in its own read-only data.
//
// # Why stdout, and not a file
//
// Because `env`, `exec`, `export` and this command write nothing -- a property held by
// an import-graph rule and an AST audit with an empty allowlist, not by intent. Printing
// to stdout keeps that true and hands the decision to the shell:
//
//	cortex-portable ca > ca.crt
//	cortex-portable exec --ca-file ./ca.crt -- claude
//
// The redirect is the user's write, in a place they chose and can reach. That is the
// same reasoning as `export` having no --out.
//
// It needs no running server, which is the other half of the point.
func cmdCA(args []string) int {
	for _, a := range args {
		switch a {
		case "-h", "--help":
			// printSubHelp, not usageText: `ca --help` printed the whole 85-line overview
			// while `help ca` printed ten focused lines, so the two spellings of one
			// question gave different answers -- the same disagreement that made
			// `rm --help` answer "unknown flag --help".
			printSubHelp(os.Stdout, "ca")
			return 0
		default:
			return flagErr("ca", a, cmdFlags["ca"])
		}
	}
	pem, err := embedca.CertPEM()
	if err != nil {
		return fail(err)
	}
	if _, err := os.Stdout.Write(pem); err != nil {
		return fail(err)
	}
	return 0
}

func cmdExport(args []string) int {
	var opt clientenv.ExportOptions
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--since" || strings.HasPrefix(a, "--since="):
			v := strings.TrimPrefix(a, "--since=")
			if v == a {
				if i+1 >= len(args) {
					return usageErr("--since needs a duration such as 24h or a day count such as 7d")
				}
				i++
				v = args[i]
			}
			opt.Since = v
		case a == "--session" || strings.HasPrefix(a, "--session="):
			v := strings.TrimPrefix(a, "--session=")
			if v == a {
				if i+1 >= len(args) {
					return usageErr("--session needs a session id")
				}
				i++
				v = args[i]
			}
			opt.Sessions = append(opt.Sessions, strings.Split(v, ",")...)
		case a == "--with-tool-calls":
			opt.WithToolCalls = true
		case a == "--out" || strings.HasPrefix(a, "--out=") || a == "--gzip":
			// Said explicitly rather than "unknown flag": somebody who knows agentop
			// will reach for these, and the reason they are absent is worth one line.
			return usageErr("there is no " + strings.SplitN(a, "=", 2)[0] + " here. This command writes " +
				"nothing itself -- that is a checked property of it -- so redirect instead:\n" +
				"      " + livenames.SelfShort() + " export > records.ndjson\n" +
				"      " + livenames.SelfShort() + " export --since 24h | gzip > records.ndjson.gz")
		case a == "-h" || a == "--help":
			printSubHelp(os.Stdout, "export")
			return 0
		default:
			return flagErr("export", a, cmdFlags["export"])
		}
	}
	t, err := clientenv.Find(mustCwd(), homeDir())
	if err != nil {
		fmt.Fprintf(os.Stderr, "cortex-portable: %v\n", err)
		return 1
	}
	// Counted, so an empty export can say WHY it is empty.
	//
	// Without this the command printed nothing and exited 0, which is indistinguishable
	// from a failure -- and the first thing it is likely to be is the archive lag, since
	// exporting right after making a request is the obvious thing to try. clientenv
	// carried the explanation as an unused constant the whole time; the note existed and
	// nothing printed it. (Verified by making one request and exporting immediately: zero
	// records, then three about twenty seconds later.)
	counted := &countingWriter{w: os.Stdout}
	if err := clientenv.Export(t, opt, counted); err != nil {
		fmt.Fprintf(os.Stderr, "cortex-portable: %v\n", err)
		return 1
	}
	if counted.n == 0 {
		fmt.Fprintf(os.Stderr, "no records matched")
		if opt.Since != "" {
			fmt.Fprintf(os.Stderr, " --since %s", opt.Since)
		}
		if len(opt.Sessions) > 0 {
			fmt.Fprintf(os.Stderr, " --session %s", strings.Join(opt.Sessions, " --session "))
		}
		fmt.Fprintf(os.Stderr, ".\n%s\n", clientenv.ExportLag)
	}
	return 0
}

// countingWriter counts what passed through, so the caller can tell "nothing to export"
// from "exported nothing". It deliberately does not buffer: export streams an archive
// that can be large, and holding it to count it would defeat that.
type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// cmdAgentop dispatches the agentop subcommands this binary carries.
//
// agentop is NOT bundled as a second executable and is not needed separately: its
// viewer is a library (cmd/agentop/tui), so `agentop observe` is the real thing rather
// than a copy of it. The commands that manage an INSTALL have no meaning here, and the
// ones that are plain reads are better spelled without the prefix, so each is answered
// individually instead of falling through to "unknown command".
func cmdAgentop(args []string) int {
	sub := ""
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "observe", "":
		return cmdObserve(args)
	case "export":
		// Same records, same endpoint; this binary's own flag set.
		fmt.Fprintf(os.Stderr, "note: use `%s export` -- same records, same endpoint.\n\n",
			livenames.SelfShort())
		return cmdExport(args)
	case "cost", "pricing", "pipeline", "tools", "import", "server", "script":
		fmt.Fprintf(os.Stderr, "cortex-portable: `agentop %s` is not built in yet.\n\n"+
			"  Everything it reads is already served over HTTP on loopback, so until then:\n"+
			"      curl -s %s/v1/usage        # what `agentop cost` formats\n"+
			"      curl -s %s/v1/pipeline     # what `agentop pipeline get` shows\n"+
			"      curl -s %s/config          # the rates and the config in effect\n\n"+
			"  Or point a real agentop at this server: agentop %s --endpoint %s\n",
			sub, livenames.SessionAPIURL(), livenames.SessionAPIURL(), livenames.StatsURL(),
			sub, livenames.SessionAPIURL())
		return 1
	case "setup", "doctor", "uninstall", "update", "service", "configure":
		fmt.Fprintf(os.Stderr, "cortex-portable: `agentop %s` manages an installed Cortex, and "+
			"there is no install here.\n\n"+
			"  That is the point of this binary: `run` is the whole of setup, it asks before it\n"+
			"  creates anything, and `rm` is the whole of uninstall.\n", sub)
		return 1
	case "-h", "--help", "help":
		fmt.Print(usageText())
		return 0
	default:
		fmt.Fprintf(os.Stderr, "cortex-portable: unknown agentop subcommand %q. Built in: observe.\n", sub)
		return 2
	}
}

// cmdObserve runs the embedded viewer.
func cmdObserve(args []string) int {
	opt := view.Options{Version: version, SavePrefs: true}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--endpoint" || strings.HasPrefix(a, "--endpoint="):
			v := strings.TrimPrefix(a, "--endpoint=")
			if v == a {
				if i+1 >= len(args) {
					return usageErr("--endpoint needs a session API URL")
				}
				i++
				v = args[i]
			}
			opt.Endpoint = v
		case a == "--no-save-prefs":
			opt.SavePrefs = false
		case a == "-h" || a == "--help":
			printSubHelp(os.Stdout, "observe")
			return 0
		default:
			return flagErr("observe", a, cmdFlags["observe"])
		}
	}
	// Find the portable directory for the preferences file. A failure is not fatal:
	// with --endpoint the user may be watching a server elsewhere entirely, and the
	// viewer then simply does not save settings.
	if t, err := clientenv.Find(mustCwd(), homeDir()); err == nil {
		opt.Dir = t.Dir
	} else if opt.Endpoint == "" {
		// No endpoint AND no server: that is the refusal the user needs, with the
		// command to start one.
		fmt.Fprintf(os.Stderr, "cortex-portable: %v\n", err)
		return 1
	}
	if err := view.Observe(context.Background(), opt, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "cortex-portable: %v\n", err)
		return 1
	}
	return 0
}

func cmdRm(args []string) int {
	opt := live.Options{Version: version}
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--yes" || a == "-y":
			opt.ApproveAll = true
		case a == "--dir":
			if i+1 >= len(args) {
				return usageErr("--dir needs a path")
			}
			i++
			opt.Dir = args[i]
		case strings.HasPrefix(a, "--dir="):
			opt.Dir = strings.TrimPrefix(a, "--dir=")
		case a == "-h" || a == "--help":
			// This case was MISSING while --help sat in the known-flag list below, so
			// `rm --help` answered "unknown flag --help -- did you mean --help?". The
			// lists are now one map, which is what stops that recurring.
			printSubHelp(os.Stdout, "rm")
			return 0
		default:
			return flagErr("rm", a, cmdFlags["rm"])
		}
	}
	err := live.Remove(opt, mustCwd(), homeDir(), os.Stdout, os.Stdin)
	var notApproved live.ExitNotApproved
	var noTTY live.ExitNoTerminal
	switch {
	case err == nil:
		return 0
	case errors.As(err, &notApproved):
		return 0
	case errors.As(err, &noTTY):
		fmt.Fprintf(os.Stderr, "cortex-portable: %v\n", err)
		return 2
	}
	return fail(err)
}

// parseClientFlags handles --for/--format and returns whatever followed "--".
// code is -1 when parsing succeeded.
func parseClientFlags(args []string, allowFormat bool) (agent clientenv.Agent, format string, rest []string, code int) {
	format = "sh"
	forVal := ""
	caFile, bundleFile := "", ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = args[i+1:]
			break
		}
		switch {
		case a == "--for" || strings.HasPrefix(a, "--for="):
			v := strings.TrimPrefix(a, "--for=")
			if v == a {
				if i+1 >= len(args) {
					return "", "", nil, usageErr("--for needs an agent")
				}
				i++
				v = args[i]
			}
			forVal = v
		case allowFormat && (a == "--format" || strings.HasPrefix(a, "--format=")):
			v := strings.TrimPrefix(a, "--format=")
			if v == a {
				if i+1 >= len(args) {
					return "", "", nil, usageErr("--format needs sh or json")
				}
				i++
				v = args[i]
			}
			if v != "sh" && v != "json" {
				return "", "", nil, usageErr("--format takes sh or json, got " + v)
			}
			format = v
		case a == "--ca-file" || strings.HasPrefix(a, "--ca-file="):
			v := strings.TrimPrefix(a, "--ca-file=")
			if v == a {
				if i+1 >= len(args) {
					return "", "", nil, usageErr("--ca-file needs a path")
				}
				i++
				v = args[i]
			}
			caFile = v
		case a == "--bundle-file" || strings.HasPrefix(a, "--bundle-file="):
			v := strings.TrimPrefix(a, "--bundle-file=")
			if v == a {
				if i+1 >= len(args) {
					return "", "", nil, usageErr("--bundle-file needs a path")
				}
				i++
				v = args[i]
			}
			bundleFile = v
		case a == "-h" || a == "--help":
			// allowFormat is what distinguishes the two callers, so it also picks which
			// help to show: --format is env-only, and showing it under `exec --help`
			// would advertise a flag exec rejects.
			if allowFormat {
				printSubHelp(os.Stdout, "env")
			} else {
				printSubHelp(os.Stdout, "exec")
			}
			return "", "", nil, 0
		default:
			// Not a flag we know and not after --: for exec this is the command the
			// user forgot to put after --, which is worth saying exactly.
			return "", "", nil, usageErr("unknown flag " + a + "; a command goes after --")
		}
	}
	a, err := clientenv.ParseAgent(forVal)
	if err != nil {
		return "", "", nil, usageErr(err.Error())
	}
	// Stashed for derive(), which is the only caller: threading two more return values
	// through would make the signature worse than a package-level pair used in one place.
	overrideCA, overrideBundle = caFile, bundleFile
	return a, format, rest, -1
}

// overrideCA and overrideBundle are --ca-file and --bundle-file, for the case where the
// server's trust directory cannot be read -- a sandboxed client -- and the user has
// materialised the CA themselves with `ca`.
var overrideCA, overrideBundle string

// derive finds the server and builds the environment.
//
// transient says whether the caller can accept a CA file that lives only as long as the
// command: true for `exec`, which runs the child itself, false for `env`, whose output a
// shell keeps. It is a parameter rather than a global because the two answers are
// genuinely different and both are right.
//
// The returned func undoes anything that was materialised. It is never nil, so a
// deferred call needs no guard.
func derive(agent clientenv.Agent, transient bool) (clientenv.Env, func(), int) {
	noop := func() {}
	t, err := clientenv.Find(mustCwd(), homeDir())
	if err != nil {
		fmt.Fprintf(os.Stderr, "cortex-portable: %v\n", err)
		// 1, not 2: nothing is wrong with how the command was typed.
		return clientenv.Env{}, noop, 1
	}

	over := clientenv.Override{CA: overrideCA, Bundle: overrideBundle}
	cleanup := noop

	// The sandbox case, answered instead of merely reported.
	//
	// The CA is EMBEDDED in this binary and byte-identical in every copy, so needing the
	// server's copy of it was an accident of implementation. What is not negotiable is
	// that every mechanism for trusting a CA -- NODE_EXTRA_CA_CERTS and the four that
	// replace a trust store -- names a FILE, and none takes bytes. So for the child's
	// lifetime, one exists.
	//
	// Only when all three hold: the caller can accept a transient file, the server's own
	// files are unreadable, and the user did not already name their own with --ca-file.
	if transient && over.CA == "" && over.Bundle == "" && !clientenv.TrustReadable(t) {
		// TMPDIR first; the directory we are running in if a sandbox denies even that,
		// since it is the one place we are certainly allowed to write. Nothing survives
		// the command either way.
		pem, perr := embedca.CertPEM()
		m, merr := (*childca.Materialised)(nil), perr
		if perr == nil {
			// "" means childca's own default: $TMPDIR, or /tmp when it is unset.
			m, merr = childca.Materialise(pem, "")
			if merr != nil {
				// A sandbox that denies TMPDIR too. The directory we are running in is
				// the one place we are certainly allowed to write.
				m, merr = childca.Materialise(pem, ".")
			}
		}
		switch {
		case merr != nil:
			fmt.Fprintf(os.Stderr, "note: %v\n", merr)
		default:
			cleanup = m.Remove
			over.CA, over.Bundle = m.CAPath, m.BundlePath
			fmt.Fprintf(os.Stderr, "note: %s cannot be read from here, so the EMBEDDED bridge CA was "+
				"used instead.\n", t.TrustDir)
			fmt.Fprintf(os.Stderr, "      It is byte-identical to the server's, so nothing is lost. "+
				"Written to a temporary\n      file for this command only, and removed when the child "+
				"exits:\n          %s\n", m.CAPath)
			if m.BundlePath == "" {
				fmt.Fprintf(os.Stderr, "      No readable root-certificate bundle on this machine, so the four "+
					"variables that\n      REPLACE a trust store are left unset; unbridged https keeps "+
					"working.\n")
			} else {
				fmt.Fprintf(os.Stderr, "      Bundled with this machine's roots from %s.\n", m.Roots)
			}
		}
	}

	e, err := clientenv.Derive(t, agent, over)
	if err != nil {
		cleanup()
		fmt.Fprintf(os.Stderr, "cortex-portable: %v\n", err)
		return clientenv.Env{}, noop, 1
	}
	if t.Dir == "" {
		// Never silent about which directory a session is being recorded into.
		fmt.Fprintf(os.Stderr, "note: no %s was found from here; using the server listening on %s, "+
			"which publishes its trust files in %s\n", livenames.DirName, livenames.StatsAddr, t.TrustDir)
	}
	return e, cleanup, 0
}

func absExisting(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(abs); err != nil {
		return "", fmt.Errorf("--upstream-ca %s: %w", p, err)
	}
	return abs, nil
}

func usageErr(msg string) int {
	fmt.Fprintf(os.Stderr, "cortex-portable: %s\n\nRun `%s help` for usage.\n", msg, livenames.Self())
	return 2
}

// flagErr is usageErr for an unrecognised flag, with a suggestion when one is close.
// Separate from usageErr because a typo and a misuse want different answers: a typo
// wants the nearest flag, and a misuse wants the explanation usageErr's caller wrote.
func flagErr(where, flag string, known []string) int {
	return usageErr(where + ": " + cliflags.Suggest(flag, known) + "\n  flags: " + cliflags.Known(known))
}

func fail(err error) int {
	fmt.Fprintf(os.Stderr, "cortex-portable: %v\n", err)
	return 1
}

func mustCwd() string {
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "cortex-portable: cannot determine the working directory: %v\n", err)
		os.Exit(1)
	}
	return cwd
}

// homeDir returns $HOME or "". An empty home is not an error: it only means the checks
// that protect a home directory have nothing to protect.
func homeDir() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return h
}
