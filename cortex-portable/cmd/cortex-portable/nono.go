package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aslom/cortex-portable/internal/live"
	"github.com/aslom/cortex-portable/internal/livenames"
	"github.com/aslom/cortex-portable/internal/nonoconf"
)

// cmdNono writes sample nono sandbox profiles into the current directory.
//
// # Why this command writes outside the one approved directory
//
// Every other writing command here puts its files in <dir>/ and nowhere else. This one
// deliberately does not: a nono profile is of no use inside a directory that `rm` will
// delete, and ~/.config/nono/profiles is nono's own and not ours to write into. So it
// writes into the CURRENT directory, and it is held to the same standard the rest of the
// tool is rather than a weaker one:
//
//   - it prints every path before it writes, and what each file is for;
//   - it refuses to overwrite an existing file, because these are samples meant to be
//     edited and a silent second run would discard that work;
//   - it writes nothing else, and it does not touch ~/.config/nono. Installing them is
//     one printed `cp`, left to the user, because where nono looks for profiles is
//     nono's business and a tool that guessed would be wrong on somebody's machine.
//
// --dir is resolved by live.Resolve, the same function `run` and `rm` use, so a path
// this command accepts is one `run` would accept too. That matters more than it looks:
// the generated profile grants write access to that directory, and a profile naming a
// path `run` would refuse is a profile that cannot work.
func cmdNono(args []string) int {
	var (
		which   nonoconf.Which
		opt     = live.Options{Version: version}
		outDir  = "."
		force   bool
		domains []string
	)
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--server":
			which.Server = true
		case a == "--agent":
			which.Agent = true
		case a == "--force":
			force = true
		case a == "--dir" || strings.HasPrefix(a, "--dir="):
			v, ok := valueFor(args, &i, "--dir")
			if !ok {
				return usageErr("--dir needs a path")
			}
			opt.Dir = v
		case a == "--out" || strings.HasPrefix(a, "--out="):
			v, ok := valueFor(args, &i, "--out")
			if !ok {
				return usageErr("--out needs a path")
			}
			outDir = v
		case a == "--allow-domain" || strings.HasPrefix(a, "--allow-domain="):
			v, ok := valueFor(args, &i, "--allow-domain")
			if !ok {
				return usageErr("--allow-domain needs a hostname")
			}
			if strings.ContainsAny(v, "/*:") {
				// Refused rather than passed through, because an entry with a path makes
				// nono intercept TLS itself instead of tunnelling -- which silently
				// changes which CA the agent must trust, and breaks the chain this
				// profile exists to set up. Named in the error so the reason travels.
				return usageErr(fmt.Sprintf("--allow-domain takes a plain hostname, not %q.\n\n"+
					"  An entry with a path or port makes nono do layer-7 filtering, which means it\n"+
					"  terminates TLS itself. The agent would then have to trust NONO's generated CA\n"+
					"  rather than the bridge's, and two interceptors in series is not what this\n"+
					"  profile sets up. Wildcards for subdomains (*.example.com) belong in the file,\n"+
					"  which you can edit.", v))
			}
			domains = append(domains, v)
		case a == "-h" || a == "--help":
			printSubHelp(os.Stdout, "nono")
			return 0
		default:
			return flagErr("nono", a, cmdFlags["nono"])
		}
	}
	// Neither flag means both: somebody running this for the first time wants the pair,
	// and the pair is the only configuration that actually works -- one half of it
	// chains to a server the other half is meant to start.
	if !which.Server && !which.Agent {
		which.Server, which.Agent = true, true
	}

	cwd, home := mustCwd(), homeDir()
	dir, err := live.Resolve(opt, cwd, home)
	if err != nil {
		return fail(err)
	}
	outAbs, err := absDir(outDir)
	if err != nil {
		return fail(err)
	}

	profiles := nonoconf.Generate(which, nonoconf.Options{
		Dir: dir, Home: home, AllowDomain: domains,
	})

	if !force {
		if cerr := nonoconf.Conflicts(outAbs, profiles); cerr != nil {
			fmt.Fprintf(os.Stderr, "cortex-portable: %v\n", cerr)
			return 1
		}
	}
	fmt.Printf("This will create, in %s:\n\n", outAbs)
	for _, p := range profiles {
		fmt.Printf("  %-28s %s\n", p.Name, p.Brief)
	}
	written, werr := nonoconf.Write(outAbs, profiles)
	if werr != nil {
		fmt.Fprintf(os.Stderr, "\ncortex-portable: %v\n", werr)
		return 1
	}
	fmt.Printf("\ncreated %d file%s.\n", len(written), plural(len(written)))
	printNonoNext(profiles, dir)
	return 0
}

// printNonoNext is the half of this command that earns it: the files alone do not tell
// you that the profiles must be installed where nono looks, that the trust files have to
// exist before the agent starts, or that the `claude` base profile is a pack rather than
// a built-in.
func printNonoNext(profiles []nonoconf.Profile, dir string) {
	self := livenames.SelfShort()
	lo, hi := nonoconf.PortRange()

	fmt.Printf("\nnono reads profiles by name from its own directory, so install them there\n")
	fmt.Printf("(nono's, not ours -- this command does not write outside here):\n\n")
	fmt.Printf("    mkdir -p ~/.config/nono/profiles\n")
	for _, p := range profiles {
		fmt.Printf("    cp %s ~/.config/nono/profiles/%s.json\n", p.Name, p.ProfileName)
	}
	fmt.Printf("    nono profile validate %s\n", profiles[0].ProfileName)

	fmt.Printf("\nThen, in one shell -- the server:\n\n")
	fmt.Printf("    nono run -p cortex-portable -- %s run --dir %s\n", livenames.Self(), dir)
	fmt.Printf("\nand in another -- the agent:\n\n")
	fmt.Printf("    nono run -p claude-cortex -- claude\n")

	fmt.Printf("\nBefore the agent starts, %s/ must exist and hold ca.crt and\n", livenames.TrustDir(dir))
	fmt.Printf("bundle.crt: the agent profile names them and nono grants read access to those\n")
	fmt.Printf("paths. `run` writes both. Without a server you can make them yourself, because\n")
	fmt.Printf("the CA is embedded in this binary and identical in every copy:\n\n")
	fmt.Printf("    mkdir -p %s\n", livenames.TrustDir(dir))
	fmt.Printf("    %s ca > %s/%s\n", self, livenames.TrustDir(dir), livenames.CACertName)
	fmt.Printf("    cat %s/%s /etc/ssl/cert.pem > %s/%s\n",
		livenames.TrustDir(dir), livenames.CACertName,
		livenames.TrustDir(dir), livenames.BundleName)

	fmt.Printf("\nThings these files cannot say for themselves:\n\n")
	fmt.Printf("  - `extends` is not set. There is no built-in `claude` profile; it comes from a\n")
	fmt.Printf("    pack -- `nono pull nolabs-ai/claude`, then add \"extends\": [\"nolabs-ai/claude\"].\n")
	fmt.Printf("    Read that pack's own network block first: allow_domain MERGES across extends,\n")
	fmt.Printf("    so an inherited endpoint rule would switch TLS interception on behind you.\n")
	fmt.Printf("  - The agent needs no port grant. nono's proxy runs in its unsandboxed\n")
	fmt.Printf("    supervisor, so the hop to %s is made by nono, not by the agent.\n", livenames.ForwardProxyAddr)
	fmt.Printf("  - On macOS the server's %d-%d range is intent, not enforcement: Seatbelt\n", lo, hi)
	fmt.Printf("    cannot filter outbound by port, and granting any listen port makes it permit\n")
	fmt.Printf("    bind broadly. On Linux it is real, via Landlock V4+ (kernel 6.7+).\n")
	fmt.Printf("  - Go programs ignore SSL_CERT_FILE on macOS (crypto/x509 excludes darwin), so\n")
	fmt.Printf("    Go-based tools inside the agent's sandbox will not trust the bridge whatever\n")
	fmt.Printf("    this file sets.\n")
}

// valueFor reads a flag's argument in either spelling, "--flag V" or "--flag=V".
//
// The rest of this file's commands do this inline, three lines at a time, which is how
// --dir and --dir= came to be handled in different places. One function, used by every
// flag here, cannot support one spelling and forget the other.
func valueFor(args []string, i *int, flag string) (string, bool) {
	a := args[*i]
	if v, ok := strings.CutPrefix(a, flag+"="); ok {
		return v, v != ""
	}
	if a != flag {
		return "", false
	}
	if *i+1 >= len(args) {
		return "", false
	}
	*i++
	return args[*i], true
}

// absDir resolves a directory that must already exist.
//
// Existing, rather than created: this command writes files INTO it, and creating a
// directory because a path was mistyped is how a typo becomes a new directory tree.
func absDir(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("%s: %w", abs, err)
	}
	if !st.IsDir() {
		return "", fmt.Errorf("%s is not a directory", abs)
	}
	return abs, nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
