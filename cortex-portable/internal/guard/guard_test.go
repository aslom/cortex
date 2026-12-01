// Package guard holds the tests that make this program's safety claims checkable
// rather than stated. They live in a package of their own because they are about the
// SHAPE of the code, not about what any one function returns.
package guard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The package that writes, and the packages that must not be able to.
const (
	modulePath = "github.com/aslom/cortex-portable"
	writerPkg  = modulePath + "/internal/live"
	clientPkg  = modulePath + "/internal/clientenv"
)

// TestClientPathCannotLinkTheWriter is the strongest guarantee here, because the Go
// toolchain reports it and no comment can waive it.
//
// cortex's own live-distribution design got this for free: agentop is a different
// binary, so the code that writes could not be linked into the code that must not.
// One binary gives that up, and this test is what replaces it -- the writer is not in
// the client half's transitive imports, so there is no write call it could reach even
// by accident.
func TestClientPathCannotLinkTheWriter(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", clientPkg).Output()
	if err != nil {
		t.Fatalf("go list -deps %s: %v", clientPkg, err)
	}
	for _, dep := range strings.Fields(string(out)) {
		if dep == writerPkg {
			t.Fatalf("%s imports %s (directly or through another package).\n\n"+
				"The client half of this program is the half that promises to write nothing, and "+
				"this import graph is how that promise is kept: the package that creates, writes "+
				"and removes files must not be reachable from it. If the client genuinely needs "+
				"something from there, move that thing to internal/livenames, which holds only "+
				"names and reads.", clientPkg, writerPkg)
		}
	}
}

// TestClientPathCannotLinkTheViewer keeps the write-free closure write-free now that a
// viewer is embedded.
//
// internal/view wraps agentop's TUI, which writes: preferences as you change them, and
// the focused event under $HOME when you press the yank key. That is fine — both are a
// user's deliberate act — but it means `view` is a writer, and the whole value of §3.1's
// guarantee is that the packages behind `env` and `exec` cannot reach one.
//
// Without this test, `observe` could be wired into clientenv by someone reaching for
// clientenv.Find, and the two existing rules would not notice: the import-graph rule
// names internal/live, and the AST audit scans only clientenv's own files.
func TestClientPathCannotLinkTheViewer(t *testing.T) {
	const viewPkg = modulePath + "/internal/view"
	out, err := exec.Command("go", "list", "-deps", clientPkg).Output()
	if err != nil {
		t.Fatalf("go list -deps %s: %v", clientPkg, err)
	}
	for _, dep := range strings.Fields(string(out)) {
		if dep == viewPkg {
			t.Fatalf("%s imports %s.\n\n"+
				"internal/view embeds agentop's viewer, which writes (preferences, and the yank "+
				"key's event dump under $HOME). The client half promises to write nothing, and "+
				"that promise is kept by this import graph. If `observe` needs something from "+
				"clientenv, let the COMMAND call both rather than letting one import the other.",
				clientPkg, viewPkg)
		}
	}
}

// writeFuncs are the calls that put bytes on a filesystem. No file on the client path
// may contain one, and the allowlist is EMPTY on purpose: a future write has to be
// argued for in a review, not slipped in under a comment.
var writeFuncs = []string{
	"WriteFile", "Create", "CreateTemp", "OpenFile", "Mkdir", "MkdirAll", "MkdirTemp",
	"Remove", "RemoveAll", "Rename", "Chmod", "Chown", "Symlink", "Link", "Truncate",
	"WriteString", "Copy", "Append",
}

// TestClientPathContainsNoWriteCall is the second layer: the import graph proves the
// client cannot reach OUR writer, and this proves it does not write directly either.
func TestClientPathContainsNoWriteCall(t *testing.T) {
	root := repoRoot(t)
	dir := filepath.Join(root, "internal", "clientenv")
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, dir, nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range pkgs {
		for name, file := range pkg.Files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				recv, ok := sel.X.(*ast.Ident)
				if !ok {
					return true
				}
				// Only calls through a package qualifier that could be a filesystem:
				// os, io/ioutil, filepath. A method named Create on something else is
				// not what this rule is about.
				switch recv.Name {
				case "os", "ioutil":
				default:
					return true
				}
				if slices.Contains(writeFuncs, sel.Sel.Name) {
					t.Errorf("%s calls %s.%s.\n\n"+
						"internal/clientenv is the half of this program that writes nothing at all, "+
						"and the allowlist for this rule is deliberately empty. If this call is "+
						"genuinely needed, it belongs in internal/live, and the reason belongs in a "+
						"review.", fset.Position(call.Pos()), recv.Name, sel.Sel.Name)
				}
				return true
			})
		}
	}
}

// TestTheEmbeddedSigningKeyIsReachableFromOnePlaceOnly.
//
// This used to forbid IMPORTING internal/embedca outside two files, which conflated two
// very different things. The package exposes the public CERTIFICATE and the private KEY,
// and only the second needs guarding: the certificate is published to disk for every
// agent to read, and `cortex-portable ca` prints it to stdout on purpose, because a
// sandboxed client cannot reach the server's copy and the bytes are identical anyway.
//
// So the rule is now about the symbols that yield the KEY. That is the thing whose blast
// radius is "anyone who can reach it can mint a certificate for any host a trusting
// process will accept", and what bounds it is how few places can call these.
func TestTheEmbeddedSigningKeyIsReachableFromOnePlaceOnly(t *testing.T) {
	root := repoRoot(t)
	keySymbols := []string{"embedca.KeyPEM", "embedca.PrivateKey", "embedca.Source"}
	allowed := map[string]bool{
		filepath.Join("internal", "live", "setup.go"): true,
		filepath.Join("internal", "live", "serve.go"): true,
	}
	var offenders []string
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(p, ".go") {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		// Skip the package that OWNS the key, and this package, which names these
		// symbols as string literals in order to forbid them. A rule that matches its
		// own statement reports itself, which is true and useless.
		if strings.HasPrefix(rel, filepath.Join("internal", "embedca")) ||
			strings.HasPrefix(rel, filepath.Join("internal", "guard")) || allowed[rel] {
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		for _, sym := range keySymbols {
			if strings.Contains(string(b), sym) {
				offenders = append(offenders, rel+" calls "+sym)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(offenders) > 0 {
		t.Errorf("the embedded CA's PRIVATE KEY is reachable from more than the two places that "+
			"need it: %v.\n\nIts key is public, and what bounds that is how few places can reach "+
			"it. Only internal/live/setup.go and internal/live/serve.go may. The public certificate "+
			"-- embedca.CertPEM -- is fine anywhere, and `cortex-portable ca` prints it "+
			"deliberately.", offenders)
	}
}

// TestNoRawPEMFileIsCommitted: the CA is stored as marked base64 precisely so that
// nobody -- human or scanner -- has to judge whether a PEM private key in this tree is
// a leak. A raw .pem or .key reappearing would undo that.
func TestNoRawPEMFileIsCommitted(t *testing.T) {
	root := repoRoot(t)
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			if info.Name() == ".git" || info.Name() == "bin" {
				return filepath.SkipDir
			}
			return nil
		}
		switch filepath.Ext(p) {
		case ".pem", ".key", ".crt":
			rel, _ := filepath.Rel(root, p)
			t.Errorf("%s is a raw certificate or key file. The embedded CA is stored as "+
				"ca.crt.b64 / ca.key.b64, base64 under a header that says in words that the "+
				"material is public test material and not a secret. Keep it that way.", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestModuleHasNoReplaceDirective: a replace pointing at a local cortex checkout would
// make this build depend on one, and would hide the question this whole project exists
// to answer -- whether core's exported API is still enough.
func TestModuleHasNoReplaceDirective(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "replace ") {
			t.Errorf("go.mod has a replace directive: %q.\n\n"+
				"cortex is a dependency of this module, not a fork of it. A replace makes the "+
				"build depend on a local checkout and hides whether core's exported API is still "+
				"sufficient, which is the one thing this project must keep checking.", line)
		}
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}").Output()
	if err != nil {
		t.Fatalf("locating the module root: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// TestTheWriterOfSampleProfilesIsUnreachableFromTheClientPath.
//
// internal/nonoconf writes files into the CURRENT directory -- the only place in this
// program that writes outside the one directory `run` owns. That is deliberate (a nono
// profile is useless inside a directory `rm` deletes) and it is exactly why it must stay
// behind the same import boundary as every other writer: `env`, `exec` and `export`
// promise they write nothing anywhere, and a path from clientenv to a package that calls
// os.WriteFile would end that promise without failing the AST audit, which only reads
// clientenv's own files.
//
// nonoconf importing clientenv is fine and happens in its tests: the direction that
// matters is the one this forbids.
func TestTheWriterOfSampleProfilesIsUnreachableFromTheClientPath(t *testing.T) {
	const nonoconf = modulePath + "/internal/nonoconf"
	out, err := exec.Command("go", "list", "-deps", clientPkg).Output()
	if err != nil {
		t.Fatalf("go list -deps %s: %v", clientPkg, err)
	}
	for _, dep := range strings.Fields(string(out)) {
		if dep == nonoconf {
			t.Fatalf("%s imports %s (directly or through another package).\n\n"+
				"nonoconf WRITES files, and into the current directory rather than the one "+
				"approved directory. %s promises it writes nothing at all. Generating sample "+
				"profiles belongs in cmd/cortex-portable, which is where writes are allowed and "+
				"visible.", clientPkg, nonoconf, clientPkg)
		}
	}
}

// TestTheWriterOfTransientFilesIsUnreachableFromTheClientPath keeps the no-write
// guarantee STRUCTURAL after internal/childca was added.
//
// childca materialises the embedded CA in a temp file so `exec` works where the server's
// trust directory cannot be read. That is a write, and it is deliberate -- but it must
// stay in cmd, where writes are allowed and visible, rather than migrating into
// clientenv, whose whole claim is that it writes nothing. The AST audit over clientenv's
// own files would NOT catch that: a call to childca.Materialise contains no os.Create of
// its own, so the audit would pass while the guarantee quietly died.
//
// This closes that gap the way the original rules do: with the import graph, which no
// comment can waive.
func TestTheWriterOfTransientFilesIsUnreachableFromTheClientPath(t *testing.T) {
	const childca = "github.com/aslom/cortex-portable/internal/childca"
	out, err := exec.Command("go", "list", "-deps", clientPkg).Output()
	if err != nil {
		t.Fatalf("go list -deps %s: %v", clientPkg, err)
	}
	for _, dep := range strings.Fields(string(out)) {
		if dep == childca {
			t.Fatalf("%s imports %s (directly or through another package).\n\n"+
				"childca WRITES a file -- a temporary one, for a child's lifetime. %s promises it "+
				"writes nothing, and that promise is kept by childca not being reachable from it. "+
				"Materialising belongs in cmd/cortex-portable, which passes the paths in as "+
				"clientenv.Override.", clientPkg, childca, clientPkg)
		}
	}
}

// TestTheUpdatePathIsUnreachableFromTheClientPath.
//
// This rule exists BECAUSE of the merge. While updating was a separate binary, no import
// graph could connect it to `env`/`exec`/`export`: the Go toolchain gave that for free,
// because the two were different programs. One binary gives it up, and this replaces it.
//
// internal/release downloads from the network and writes files; internal/updater
// replaces binaries, signals processes and starts new ones. Both write OUTSIDE the one
// approved directory, which is the widest write in this program -- and `env`, `exec` and
// `export` promise they write nothing, anywhere.
//
// Neither existing rule would catch a path from clientenv to these. The import-graph
// rules name internal/live, internal/view, internal/childca and internal/nonoconf by
// hand, and the AST audit reads only clientenv's own files -- so a call to
// updater.Replace would contain no os.Rename of its own and the audit would pass while
// the guarantee quietly died. That is the same gap internal/childca opened, closed the
// same way.
func TestTheUpdatePathIsUnreachableFromTheClientPath(t *testing.T) {
	forbidden := map[string]string{
		modulePath + "/internal/release": "downloads from the network and writes files into a " +
			"staging directory",
		modulePath + "/internal/updater": "replaces binaries, signals processes and starts new ones",
	}
	out, err := exec.Command("go", "list", "-deps", clientPkg).Output()
	if err != nil {
		t.Fatalf("go list -deps %s: %v", clientPkg, err)
	}
	for _, dep := range strings.Fields(string(out)) {
		if what, bad := forbidden[dep]; bad {
			t.Fatalf("%s imports %s (directly or through another package).\n\n"+
				"%s %s, which is the widest write this program performs -- outside the one "+
				"directory `run` approved. %s promises it writes nothing at all, anywhere.\n\n"+
				"While updating was a separate BINARY the Go toolchain gave this for free. It is "+
				"one binary now, so this test is what replaces that. Updating belongs in "+
				"cmd/cortex-portable, where writes are allowed and visible.",
				clientPkg, dep, dep, what, clientPkg)
		}
	}
}

// TestThereIsExactlyOneCommandBinary is the merge, stated as a property.
//
// cortex-portable shipped two executables in one tarball: itself and a
// cortex-portable-updater that resolved releases, replaced binaries and could update
// itself. Merging them removed a second version to keep current -- which is a second
// thing that can be STALE, and it was: the updater shipped in v0.10.4-portable.1 could
// not download anything, and fixing it required the broken binary to update itself.
//
// So this is not tidiness. A second main package reintroduces a second version number, a
// second thing in the tarball, and a second answer to "is anything out of date". If one
// is ever genuinely needed, this test is where the argument for it goes.
func TestThereIsExactlyOneCommandBinary(t *testing.T) {
	root := repoRoot(t)
	cmdDir := filepath.Join(root, "cmd")
	entries, err := os.ReadDir(cmdDir)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, e := range entries {
		if e.IsDir() {
			found = append(found, e.Name())
		}
	}
	if len(found) != 1 || found[0] != "cortex-portable" {
		t.Errorf("cmd/ holds %v, want exactly [cortex-portable].\n\n"+
			"Updating used to be a second binary and is a subcommand now, because a second "+
			"executable is a second version to keep current -- and the one that shipped in "+
			"v0.10.4-portable.5's predecessor could not download anything, so fixing it needed "+
			"the broken binary to fix itself. If a second binary is genuinely needed, say why "+
			"here.", found)
	}
}
