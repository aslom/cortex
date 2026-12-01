package main

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/aslom/cortex-portable/internal/livenames"
)

// # Why per-command help exists, and what was wrong without it
//
// `--help`, `-h` and `help` all printed the same 85 lines — every command, every flag,
// the port table, the CA warning and the PATH note. That is a reasonable OVERVIEW and a
// poor ANSWER to "what flags does `run` take?", which is the question someone has once
// they know what they want. `run --help` printed those same 85 lines, so the one spelling
// that should narrow the output did nothing.
//
// Worse, `rm --help` printed `unknown flag --help -- did you mean --help?` — it listed
// `--help` among its known flags and then had no case for it. The two lists were separate
// literals in different parts of the file, which is how they disagreed.
//
// So flags live in ONE place here, `cmdFlags`, read by both the unknown-flag error and
// this help. A command whose flag set changes cannot now tell a user one thing in an
// error and another in its help.

// cmdFlags is every subcommand's accepted flags, and the single source of truth for them.
//
// Keep each list in the order a reader wants it — what the command is mainly for first —
// rather than alphabetically; `cliflags.Known` sorts for the error message itself.
var cmdFlags = map[string][]string{
	"run": {"--dir", "--yes", "--upstream-ca", "--bridge-port", "--update-check",
		"--no-update-check", "--help"},
	"env":     {"--for", "--format", "--ca-file", "--bundle-file", "--help"},
	"exec":    {"--for", "--ca-file", "--bundle-file", "--help"},
	"export":  {"--since", "--session", "--with-tool-calls", "--help"},
	"ca":      {"--help"},
	"rm":      {"--dir", "--yes", "--help"},
	"observe": {"--endpoint", "--no-save-prefs", "--help"},
	"nono":    {"--server", "--agent", "--dir", "--out", "--allow-domain", "--force", "--help"},
	"update": {"--check", "--list", "--to", "--latest", "--target", "--restart", "--force",
		"--min-age", "--keep-backup", "--prune-old", "--yes", "--ref", "--help"},
}

// flagArg is the value a flag takes, shown beside it. Without these the flag list said
// "--dir" where the synopsis said "--dir DIR", so the focused help was the one place that
// did not tell you a flag needed an argument.
var flagArg = map[string]string{
	"--dir":          "DIR",
	"--upstream-ca":  "FILE",
	"--bridge-port":  "N",
	"--for":          "AGENT",
	"--format":       "sh|json",
	"--ca-file":      "FILE",
	"--bundle-file":  "FILE",
	"--since":        "D",
	"--session":      "ID",
	"--endpoint":     "URL",
	"--out":          "DIR",
	"--allow-domain": "HOST",
	"--to":           "VERSION",
	"--ref":          "VERSION",
	"--target":       "PATH",
	"--min-age":      "D",
}

// flagHelp is one line per flag. A single map keyed by flag name rather than per command,
// because the same flag means the same thing everywhere it appears — `--dir` in `run` and
// in `rm` had better not diverge, and one entry makes that structural.
var flagHelp = map[string]string{
	"--dir":             "use DIR instead of ./" + livenames.DirName,
	"--yes":             "approve what was printed without asking (for CI)",
	"--upstream-ca":     "additionally trust CA file F when connecting upstream, for a\nself-hosted model server with a private CA",
	"--bridge-port":     "terminate TLS on port N as well (repeatable; default 443, 8443)",
	"--for":             "claude | codex | opencode | bob | pi | any. All nine variables go\nto every agent; --for adds what is specific to one",
	"--format":          "sh (default, shell-quoted for eval) or json",
	"--ca-file":         "use this CA file instead of the server's. Rarely needed: exec\nfalls back to the embedded CA on its own",
	"--bundle-file":     "likewise for the bundle that REPLACES a trust store",
	"--since":           "only records newer than D, e.g. 24h or 7d",
	"--session":         "only this session ID",
	"--with-tool-calls": "include tool-call names (still no prompts or completions)",
	"--endpoint":        "the session API to read, default " + livenames.SessionAPIURL(),
	"--no-save-prefs":   "do not write the viewer's own prefs file",
	"--server":          "only the server profile",
	"--agent":           "only the agent profile. Neither flag means both",
	"--out":             "write into DIR instead of the current directory",
	"--allow-domain":    "a host the agent may reach through the proxy (repeatable).\nHostnames only: a path glob makes nono intercept TLS itself",
	"--force":           "replace the files if they already exist",
	"--update-check":    "look for a newer release now, whatever the daily stamp says,\nand waive the six-hour minimum age",
	"--no-update-check": "skip the daily look for a newer release, network request included",
	"--check":           "resolve and compare only; change nothing. Exit 0 current,\n10 an update is available",
	"--list":            "list the published releases, newest first. Changes nothing",
	"--to":              "install this release, including an older one. Skips the age\nwait, because naming a release is a deliberate act",
	"--ref":             "the same as --to; the spelling the separate updater used",
	"--latest":          "install the newest release whatever is installed now, for a\ndev or main build that cannot be ordered against one",
	"--target":          "the binary to replace. Default ./cortex-portable, then PATH",
	"--restart":         "after replacing, stop the running instance and start the new\nbinary with the flags it was started with",
	"--min-age":         "how old a release must be before an UNATTENDED install takes\nit (default 6h, matching cortex's own update.wait). 0 is off",
	"--keep-backup":     "leave <target>.old in place after a successful update",
	"--prune-old":       "delete the kept copies of previous binaries, and exit",
	"--help":            "this text",
}

// cmdFlagHelp overrides flagHelp for one command, and exists because two flags finally
// broke the premise that a flag means the same thing everywhere it appears.
//
// That premise held for a long time and is still the default -- `--dir` in `run` and in
// `rm` had better not diverge, and one entry makes that structural. But `--force` means
// "overwrite the sample profiles" to `nono` and "SIGKILL the server if SIGINT does not
// stop it" to `update`, and those are not the same flag wearing one description. A single
// entry covering both read as a run-on sentence that was wrong half the time.
//
// So: an override, keyed by command AND flag, with flagHelp as the fallback. The rule
// that matters is unchanged -- there is still exactly one place a given command's
// description of a given flag comes from, and both the help and the unknown-flag error
// read it.
var cmdFlagHelp = map[string]map[string]string{
	"update": {
		"--force": "with --restart: SIGKILL the running instance if SIGINT does\n" +
			"not stop it. That discards up to a minute of cost history,\nwhich is why it is not the default",
		"--yes": "do not ask. The plan still prints, so CI logs show what\nchanged",
	},
}

// cmdSynopsis and cmdAbout are the two lines of context a focused help still needs: how
// the command is spelled, and what it does. @SELF@ is replaced the same way usageText
// does it, so the help shows the spelling that actually works in the reader's shell.
var cmdSynopsis = map[string]string{
	"run":     "@SELF@ run [--dir DIR] [--yes] [flags]",
	"env":     "@SELF@ env [--for AGENT] [--format sh|json]",
	"exec":    "@SELF@ exec [--for AGENT] -- COMMAND [ARG...]",
	"export":  "@SELF@ export [--since D] [--session ID]",
	"ca":      "@SELF@ ca",
	"rm":      "@SELF@ rm [--dir DIR] [--yes]",
	"observe": "@SELF@ agentop observe [--endpoint URL]",
	"nono":    "@SELF@ nono [--server] [--agent] [--dir DIR] [--out DIR]",
	"update":  "@SELF@ update [--check | --list | --to VERSION] [--restart] [--yes]",
}

var cmdAbout = map[string]string{
	"run": "Start the server in the foreground. Writes ONE directory, ./" + livenames.DirName + "/,\n" +
		"after printing every path it will create and asking. Listens on 127.0.0.1 only.\n" +
		"Stop with Ctrl-C; remove with `rm`.",
	"env": "Print the proxy and CA variables as shell exports, for `eval`. Writes nothing.\n" +
		"The paths it prints must outlive the command, so where the server's trust files\n" +
		"cannot be read it says so rather than using a temporary file -- see `ca`.",
	"exec": "Run COMMAND with the proxy and CA variables set. Writes nothing in any directory\n" +
		"you chose, and nothing that outlives the command. Everything after -- is passed\n" +
		"through exactly as typed. Exits with the child's status.\n\n" +
		"In a sandbox that cannot read the server's directory this still works: the bridge\n" +
		"CA is embedded in this binary and identical in every copy, so exec uses its own.",
	"export": "Stream the archive's content-free records (timings, tokens, cost) to stdout.\n" +
		"No --out by design: this command writes nothing, so redirect instead.\n" +
		"The archive lags live traffic by a few seconds, so export BEFORE `rm`.",
	"ca": "Print the embedded bridge CA certificate to stdout. Writes nothing itself --\n" +
		"your shell does the redirect. Useful when a sandbox cannot read the server's copy\n" +
		"and you want a file that persists, which `env` needs and `exec` does not.",
	"rm": "Delete the directory `run` created, after proving this tool created it and asking.\n" +
		"Refuses a directory with no descriptor of ours, or one a server is still using.",
	"observe": "agentop's traffic viewer, built in -- agentop does not need to be installed.",
	"update": "Replace this binary with a published release, after printing what will\n" +
		"change and asking. Verifies a SHA-256 against the release's own checksums.txt,\n" +
		"proves the download runs before installing it, and keeps the previous binary\n" +
		"until it does.\n\n" +
		"This writes OUTSIDE the directory `run` owns -- a binary, where you keep it --\n" +
		"and that is the whole of the difference from the rest of this tool. Nothing\n" +
		"else is touched: not your home directory, not the " + livenames.DirName + " directory.\n\n" +
		"Updating was a second binary through v0.10.4-portable.5. One binary means one\n" +
		"version to keep current, which is one fewer thing that can be stale -- and a\n" +
		"stale updater is the failure that actually happened.",
	"nono": "Write sample nono sandbox profiles -- one to run the server, one to run an agent\nagainst it -- into the current directory, and print how to start both. This is the\none command here that writes outside the directory `run` owns, so it prints every\npath first and refuses to overwrite: the files are samples meant to be edited.\n\nIt does not touch ~/.config/nono. Installing them is one printed `cp`, because\nwhere nono looks for profiles is nono's business, not ours.",
}

// subHelpOrder is the order commands are listed in, which is the order someone meets
// them rather than alphabetical.
var subHelpOrder = []string{"run", "env", "exec", "export", "ca", "observe", "nono", "update", "rm"}

// printSubHelp writes focused help for one command. Returns false if there is none, so
// the caller can fall back rather than print an empty section.
func printSubHelp(w io.Writer, cmd string) bool {
	syn, ok := cmdSynopsis[cmd]
	if !ok {
		return false
	}
	self := livenames.SelfShort()
	fmt.Fprintf(w, "%s\n\n", strings.ReplaceAll(syn, "@SELF@", self))
	if about := cmdAbout[cmd]; about != "" {
		fmt.Fprintf(w, "%s\n\n", about)
	}
	if flags := cmdFlags[cmd]; len(flags) > 0 {
		fmt.Fprintf(w, "Flags:\n")
		width := flagColumn(flags)
		for _, f := range flags {
			printFlagLine(w, f, width, flagDesc(cmd, f))
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "`%s help --all` for everything: ports, the session API, the CA warning.\n", self)
	return true
}

// printFlagLine lays out one flag, continuing any extra lines under the description
// column so a two-line explanation still reads as one entry.
func printFlagLine(w io.Writer, flag string, width int, desc string) {
	spelled := flag
	if arg := flagArg[flag]; arg != "" {
		spelled = flag + " " + arg
	}
	if desc == "" {
		fmt.Fprintf(w, "  %s\n", spelled)
		return
	}
	lines := strings.Split(desc, "\n")
	fmt.Fprintf(w, "  %-*s  %s\n", width, spelled, lines[0])
	for _, extra := range lines[1:] {
		fmt.Fprintf(w, "  %-*s  %s\n", width, "", extra)
	}
}

// flagDesc is the single lookup for "what does this flag do, HERE": the command's own
// override if it has one, and the shared line otherwise. One function so that a second
// reader of these tables cannot forget the override exists.
func flagDesc(cmd, flag string) string {
	if over, ok := cmdFlagHelp[cmd][flag]; ok {
		return over
	}
	return flagHelp[flag]
}

// flagColumn is the width of the widest flag in this set, so a long one does not push
// its own description out of line while the others sit in a column sized for it.
func flagColumn(flags []string) int {
	w := 0
	for _, f := range flags {
		n := len(f)
		if arg := flagArg[f]; arg != "" {
			n += 1 + len(arg)
		}
		if n > w {
			w = n
		}
	}
	return w
}

// cmdBrief is the index's one-liner: short enough that the whole list fits 80 columns.
//
// Separate from cmdAbout rather than truncated from it. The first version of the index
// printed each full synopsis and cut the description to fit, which produced a column of
// "Start the server in the foreground. Writes ONE di..." -- a list that answered neither
// what the command does nor how to spell it.
var cmdBrief = map[string]string{
	"run":     "start the server, writing one directory after asking",
	"env":     "print the proxy and CA variables, for `eval`",
	"exec":    "run a command with those variables set",
	"export":  "stream content-free records to stdout",
	"ca":      "print the embedded bridge CA certificate",
	"observe": "agentop's traffic viewer, built in",
	"nono":    "write sample nono sandbox profiles for both halves",
	"update":  "replace this binary with a published release",
	"rm":      "delete the directory `run` created",
}

// printHelpIndex is `help` with no command: the short list, and how to narrow it.
//
// It exists because "how do I get the list of options?" had no short answer. `--help`,
// `-h` and `help` all printed the same 85 lines -- ports, the session API, the CA
// warning, the PATH note -- which is a fine overview and not a list. On an 80x24 terminal
// the commands scrolled off the top.
func printHelpIndex(w io.Writer) {
	self := livenames.SelfShort()
	fmt.Fprintf(w, "cortex-portable - run Cortex against your own agent traffic, installing nothing\n\n")
	// "COMMAND", not "COMMAND [flags]": with the binary invoked by absolute path the
	// longer form was the one line that still crossed 80. The flags are in each
	// command's own help, which the bottom of this index points at.
	fmt.Fprintf(w, "Usage:\n  %s COMMAND\n\nCommands:\n", self)
	for _, c := range subHelpOrder {
		fmt.Fprintf(w, "  %-9s %s\n", c, cmdBrief[c])
	}
	fmt.Fprintf(w, "  %-9s %s\n", "version", "print versions (also --version, -V, -v)")
	fmt.Fprintf(w, "  %-9s %s\n", "help", "this list")
	// One self path per line. Two of them on one line fitted while `self` was
	// "./cortex-portable" and wrapped the moment someone ran the binary by its absolute
	// path -- which is the documented way to use it from another shell, so the common
	// case, not the exotic one.
	fmt.Fprintf(w, "\nFlags for one command:\n")
	fmt.Fprintf(w, "  %s help run\n", self)
	fmt.Fprintf(w, "  %s run --help\n", self)
	fmt.Fprintf(w, "\nEverything -- ports, the session API, the CA warning:\n")
	fmt.Fprintf(w, "  %s help --all\n", self)
}

// knownCommands is what a mistyped command is matched against. Derived from the same maps
// as the help, so a command that gains help gains a suggestion with it.
func knownCommands() []string {
	out := make([]string, 0, len(cmdSynopsis)+4)
	for c := range cmdSynopsis {
		out = append(out, c)
	}
	out = append(out, "agentop", "version", "help")
	sort.Strings(out)
	return out
}

// helpTopic normalises what a user typed after `help` into a key of the maps above.
//
// It accepts the spellings that actually get typed: a bare command, one written as a
// flag (`help --run`), and `agentop observe` in either of its two forms, since the
// usage text offers both and whichever one a reader copies should work.
func helpTopic(s string) string {
	s = strings.TrimLeft(s, "-")
	switch s {
	case "agentop", "agentop observe", "observe":
		return "observe"
	case "remove":
		return "rm"
	}
	return s
}

// helpIndexString is printHelpIndex as a string, for the places that build a message
// around it rather than writing straight out.
func helpIndexString() string {
	var b strings.Builder
	printHelpIndex(&b)
	return b.String()
}
