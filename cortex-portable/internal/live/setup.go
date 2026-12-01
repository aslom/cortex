package live

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aslom/cortex-portable/internal/embedca"
	"github.com/aslom/cortex-portable/internal/livenames"
)

// ExitNotApproved is returned by Setup when the user was asked and said no.
//
// That exits 0, not a failure code: the user was asked, declined, and nothing
// happened, which is the command working as designed.
type ExitNotApproved struct{}

func (ExitNotApproved) Error() string { return "not approved" }

// ExitNoTerminal is returned when there is nobody to ask and --yes was not given.
//
// Auto-approving on a pipe is exactly what this tool must not do, so this is an error
// (exit 2) rather than a silent yes.
type ExitNoTerminal struct{}

func (ExitNoTerminal) Error() string {
	return "stdin is not a terminal, so there is nobody to ask. Pass --yes to approve the writes listed above"
}

// serverRunning and portTaken are vars for the same reason stdinIsTerminal is: Setup
// probes the pinned ports before it writes anything, so without a seam every unit
// test of the approval flow would depend on those ports being free on the machine
// running the test — and would fail, confusingly, whenever the developer happens to
// have a cortex-portable of their own running. The end-to-end tests exercise the
// real probes; these let the unit tests be about the prompt.
var (
	serverRunning = livenames.Running
	portTaken     = livenames.Dialable
)

// stdinIsTerminal is a var so tests can drive both branches of the prompt.
//
// os.Stdin.Stat() rather than golang.org/x/term: this program has one dependency on
// purpose, and a character-device check is all that is needed.
var stdinIsTerminal = func() bool {
	st, err := os.Stdin.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// Setup resolves, lists, asks, and creates. It returns the absolute directory.
//
// The ORDER is the design, and it is the order a failure is cheapest in:
//
//  1. resolve and check the path (CheckDir) — before anything is printed;
//  2. refuse if a server is already serving here — so the command is safe in a README
//     or a shell alias, where it will be run twice;
//  3. probe every port that will be bound — because a clash discovered during boot
//     would exit AFTER the directory had been created;
//  4. decide create-vs-reuse;
//  5. print the listing and ask;
//  6. write.
func Setup(opt Options, cwd, home string, out io.Writer, in io.Reader) (string, error) {
	dir, err := Resolve(opt, cwd, home)
	if err != nil {
		return "", err
	}
	if serverRunning() {
		if d, lerr := livenames.LoadDescriptor(dir); lerr == nil {
			fmt.Fprintf(out, "cortex-portable is already running here (pid %d, since %s).\n\n"+
				"  Use it from another shell:   %s exec -- claude\n"+
				"  Stop it:                     Ctrl-C in its own shell\n",
				d.PID, d.StartedAt.Format(time.RFC3339), livenames.Self())
			return "", ErrAlreadyRunning
		}
		return "", fmt.Errorf("something is already listening on %s, and it is not a cortex-portable "+
			"started in %s. An installed Cortex uses 47600-47604 and cortex --live-distribution uses "+
			"47700-47704, so this is a third thing; stop it, or run this somewhere it does not clash",
			livenames.StatsAddr, dir)
	}
	for _, a := range []string{livenames.ForwardProxyAddr, livenames.SessionAPIAddr, livenames.StatsAddr, livenames.HealthAddr} {
		if portTaken(a) {
			return "", fmt.Errorf("%s is already in use. cortex-portable needs %s, %s, %s and %s; "+
				"nothing has been created", a, livenames.ForwardProxyAddr, livenames.SessionAPIAddr,
				livenames.StatsAddr, livenames.HealthAddr)
		}
	}
	adoption, err := Inspect(dir)
	if err != nil {
		return "", err
	}
	switch adoption {
	case Reuse:
		fmt.Fprintf(out, "Reusing %s (created by an earlier run; its session history is kept).\n\n", dir)
	case Move:
		// A copied or moved directory: its config still points at the old place, so
		// that has to be fixed before anything serves. This is a rewrite of a file the
		// user may have edited, so it is printed and asked about like any other write.
		d, lerr := livenames.LoadDescriptor(dir)
		if lerr != nil {
			return "", lerr
		}
		plan, perr := PlanRelocation(dir, d)
		if perr != nil {
			return "", perr
		}
		if plan == nil {
			break // nothing to do after all
		}
		printRelocation(out, dir, d, plan)
		if !opt.ApproveAll {
			ok, aerr := ask(out, in)
			if aerr != nil {
				return "", aerr
			}
			if !ok {
				fmt.Fprintln(out, "not approved; nothing was changed")
				return "", ExitNotApproved{}
			}
		} else {
			fmt.Fprintln(out, "--yes: approved without asking.")
		}
		if aerr := plan.Apply(dir, d); aerr != nil {
			return "", aerr
		}
		fmt.Fprintf(out, "pointed %s at this directory.\n\n", livenames.ConfigName)
	default:
		printListing(out, dir, home, opt)
		if !opt.ApproveAll {
			ok, aerr := ask(out, in)
			if aerr != nil {
				return "", aerr
			}
			if !ok {
				fmt.Fprintln(out, "not approved; nothing was created")
				return "", ExitNotApproved{}
			}
		} else {
			fmt.Fprintln(out, "--yes: approved without asking.")
		}
	}
	if err := create(dir, opt); err != nil {
		return "", err
	}
	return dir, nil
}

// ErrAlreadyRunning is not a failure: see Setup step 2.
var ErrAlreadyRunning = fmt.Errorf("already running")

// printListing prints every path that will be created, ALWAYS — including under --yes,
// so an unattended run leaves the same record in its log that an interactive one shows
// its user.
func printListing(out io.Writer, dir, home string, opt Options) {
	fmt.Fprintf(out, "cortex-portable will create this directory and nothing else:\n\n  %s/\n\n", dir)
	rows := [][2]string{
		{livenames.ConfigName, "the proxy config (editable; written once, never rewritten)"},
		{livenames.TrustDirName + "/" + livenames.CACertName, "the bridge CA certificate - PUBLIC, from this binary"},
		{livenames.TrustDirName + "/" + livenames.BundleName, "that CA plus this machine's root certificates"},
		{livenames.SessionsName + "/", "session history: RAW prompts, completions and tool results"},
		{livenames.CostName + "/", "cost history"},
		{livenames.DescriptorName, "what this instance is, so `rm` can prove it owns this directory"},
		{livenames.GitIgnoreName, "only matters in a git repo: stops an accidental commit"},
	}
	for _, r := range rows {
		fmt.Fprintf(out, "    %-24s %s\n", r[0], r[1])
	}
	// "Not your home directory" is true in the usual case and FALSE when the directory
	// is inside $HOME, which a sandbox makes routine. A listing that overclaims is
	// worse than one that says less, so the clause is dropped there and the paragraph
	// below names the home directory instead.
	inHome := insideHome(dir, home)
	notHome := "Not your home directory, not "
	if inHome {
		notHome = "Nothing outside the directory above: not "
	}
	fmt.Fprintf(out, `
Nothing else is written. %s~/.cortex, not any agent's
settings file, not your shell profile. There is no installer and no uninstaller:

    %s rm      removes exactly the directory above

The TLS-bridge CA is built into this binary and its private key is PUBLIC, which is
what makes every copy of this binary interchangeable. The key is never written to
disk. Use it to look at your own traffic; never trust it for anything else.
`, notHome, livenames.Self())
	// A directory inside $HOME is allowed and is the normal case in a sandbox, a
	// container or a VM image, where $HOME is the workspace. It is still worth naming:
	// somebody who did not expect to be writing under their home directory should read
	// it here, before approving, rather than find it afterwards.
	if inHome {
		fmt.Fprintf(out, "\nThat path is inside your home directory:\n\n    %s\n\n"+
			"which is normal where $HOME is the workspace -- a sandbox, a container, a VM\n"+
			"image. Only the one subdirectory above is created, and `%s rm`\n"+
			"removes exactly it.\n", homeOf(home), livenames.Self())
	}
	if opt.UpstreamCABundle != "" {
		fmt.Fprintf(out, "\n--upstream-ca: the proxy will additionally trust %s when it connects upstream.\n",
			opt.UpstreamCABundle)
	}
	fmt.Fprintln(out)
}

// printRelocation says what moved and what will be rewritten, before asking.
func printRelocation(out io.Writer, dir string, d *livenames.Descriptor, r *Relocation) {
	fmt.Fprintf(out, `This directory has moved. Its config still points at where it used to be:

  now at:        %s
  config says:   %s
`, r.To, r.From)
	if o := d.Origin(); o != "" && filepath.Clean(o) != filepath.Clean(r.From) {
		fmt.Fprintf(out, "  created at:    %s\n", o)
	}
	if d.MoveCount > 0 {
		fmt.Fprintf(out, "  moved before:  %d time(s), last from %s\n", d.MoveCount, d.MovedFrom)
	}
	fmt.Fprintf(out, `
core needs absolute paths for the cost ledger, the session archive and the trust
directory, so %s carries three of them and all three name the old place. Left
alone, this server would write its sessions and cost there instead of here.

cortex-portable will rewrite %d path reference(s) in %s so they point at:

`, livenames.ConfigName, r.Occurrences, livenames.ConfigName)
	for _, p := range r.Paths {
		fmt.Fprintf(out, "    %s\n", p)
	}
	fmt.Fprintf(out, `
Nothing else is touched, and your own edits to that file are kept -- only the old
directory path is replaced. Your session history and cost history come with it.
The rewritten config is loaded and checked before it is saved, and refused if any
path would fall outside this directory.

`)
}

func ask(out io.Writer, in io.Reader) (bool, error) {
	if !stdinIsTerminal() {
		return false, ExitNoTerminal{}
	}
	fmt.Fprint(out, "Create it? [y/N] ")
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && line == "" {
		// EOF with nothing typed is not a yes.
		fmt.Fprintln(out)
		return false, nil
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	}
	return false, nil
}

// create writes the directory. Every write in this program is in this function and in
// Serve's bundle publication; nothing else in this package writes.
func create(dir string, opt Options) error {
	for _, d := range []string{dir, livenames.TrustDir(dir), livenames.SessionsDir(dir), livenames.CostDir(dir)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	// The public CA certificate. This is the ONLY certificate file written, and the
	// signing key is deliberately not among them: it stays in the binary's read-only
	// data for its whole life (internal/embedca).
	certPEM, err := embedca.CertPEM()
	if err != nil {
		return err
	}
	if err := writeFileIfDifferent(livenames.CACertPath(dir), certPEM, 0o644); err != nil {
		return err
	}
	// The config is written ONCE and never rewritten, so an edit survives a restart.
	if _, err := os.Stat(livenames.ConfigPath(dir)); os.IsNotExist(err) {
		if err := writeFileIfDifferent(livenames.ConfigPath(dir), []byte(configYAML(dir, opt)), 0o600); err != nil {
			return err
		}
	}
	return writeFileIfDifferent(filepath.Join(dir, livenames.GitIgnoreName), []byte(livenames.GitIgnoreBody), 0o644)
}

// writeFileIfDifferent avoids rewriting a byte-identical file, so a restart does not
// churn mtimes and a reader holding the path sees no flicker.
func writeFileIfDifferent(path string, data []byte, perm os.FileMode) error {
	if old, err := os.ReadFile(path); err == nil && string(old) == string(data) {
		return nil
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// WriteDescriptor records this instance, BEFORE the proxy boots.
//
// That ordering is the whole guard behind `rm`: a start that fails half way still
// leaves a directory whose ownership can be proven, so os.RemoveAll on a $PWD-derived
// path is defensible rather than hopeful.
//
// It PRESERVES the fields that describe where this directory has been — OriginalDir,
// MovedFrom, MoveCount, MovedAt — because it runs on every boot and would otherwise
// erase the history of a directory that has been relocated, which is the one record
// that makes the next relocation possible.
func WriteDescriptor(dir, version string, launchArgs ...string) error {
	d := livenames.Descriptor{
		Schema:      livenames.SchemaVersion,
		Dir:         dir,
		OriginalDir: dir,
		LaunchArgs:  launchArgs,
		TrustDir:    livenames.TrustDir(dir),
		PID:         os.Getpid(),
		Version:     version,
		StartedAt:   time.Now().UTC(),
		ForwardAdr:  livenames.ForwardProxyAddr,
		SessionAdr:  livenames.SessionAPIAddr,
		StatsAdr:    livenames.StatsAddr,
		HealthAdr:   livenames.HealthAddr,
	}
	// Written here, from the same function and the same os.Getpid(), so the pid file and
	// the descriptor's PID field cannot disagree. Two places recording the same fact is
	// how they come to differ.
	if err := livenames.WritePID(dir, d.PID); err != nil {
		return fmt.Errorf("recording the process id in %s: %w", livenames.PIDPath(dir), err)
	}
	if old, err := livenames.LoadDescriptor(dir); err == nil {
		d.OriginalDir = old.Origin()
		// Keep what the last run recorded when this one was given none: a restart with
		// no flags should not erase the flags the instance it replaces was using.
		if len(d.LaunchArgs) == 0 {
			d.LaunchArgs = old.LaunchArgs
		}
		d.MovedFrom = old.MovedFrom
		d.MoveCount = old.MoveCount
		d.MovedAt = old.MovedAt
	}
	return writeDescriptor(dir, &d)
}

// writeDescriptor writes d as it stands, for callers that have already decided what it
// should say — Relocate, in particular.
func writeDescriptor(dir string, d *livenames.Descriptor) error {
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	return writeFileIfDifferent(livenames.DescriptorPath(dir), append(b, '\n'), 0o600)
}

// Remove deletes a portable directory, once ownership is proven.
//
// Deleting is writing, which is why this lives here and not in the client half: an
// os.RemoveAll in internal/clientenv would defeat the audit that proves that package
// cannot write.
func Remove(opt Options, cwd, home string, out io.Writer, in io.Reader) error {
	dir, err := Resolve(opt, cwd, home)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		fmt.Fprintf(out, "%s does not exist; nothing to remove.\n", dir)
		return nil
	}
	d, lerr := livenames.LoadDescriptor(dir)
	if lerr != nil {
		return fmt.Errorf("%s has no usable %s, so cortex-portable cannot show that it created it. "+
			"Refusing to delete a directory that may not be ours: %v", dir, livenames.DescriptorName, lerr)
	}
	// A descriptor that parses, in our schema, is the proof that this tool created the
	// directory — which is what the guard is for. The PATH it names is a different
	// question: a copied or moved directory is still ours, and refusing to remove one
	// left people with a directory they could neither run nor delete. It is worth
	// saying out loud, though, because somebody removing a copy may believe they are
	// removing the original.
	moved := filepath.Clean(d.Dir) != filepath.Clean(dir)
	if serverRunning() {
		return fmt.Errorf("a cortex-portable is still serving on %s. Removing the trust files from "+
			"under a running bridge fails every in-flight agent with no explanation. Stop it (Ctrl-C "+
			"in its shell) and run this again", livenames.StatsAddr)
	}
	fmt.Fprintf(out, "This will delete:\n\n  %s/\n\nincluding its session history (raw prompts and "+
		"completions) and its cost history.\n\n", dir)
	if moved {
		fmt.Fprintf(out, "Note: this directory records that its config was written for %s.\nIt has been "+
			"copied or moved, so that other directory is NOT affected by this.\n\n", d.Dir)
	}
	if !opt.ApproveAll {
		ok, aerr := ask(out, in)
		if aerr != nil {
			return aerr
		}
		if !ok {
			fmt.Fprintln(out, "not approved; nothing was removed")
			return ExitNotApproved{}
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	fmt.Fprintf(out, "removed %s\n", dir)
	return nil
}

// insideHome reports whether dir is under home. Used only to decide what the listing
// says: being under $HOME changes nothing about what is written.
func insideHome(dir, home string) bool {
	if home == "" {
		return false
	}
	abs, err := filepath.Abs(home)
	if err != nil {
		return false
	}
	return under(dir, filepath.Clean(abs))
}

// homeOf is home, cleaned, for printing.
func homeOf(home string) string {
	if abs, err := filepath.Abs(home); err == nil {
		return filepath.Clean(abs)
	}
	return home
}
