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

// TestTheEmbeddedCAIsReachableFromOneePlaceOnly keeps the public signing key off every
// path but the one that needs it. A CA that can be reached from anywhere is a CA that
// will eventually be used somewhere it should not be.
func TestTheEmbeddedCAIsReachableFromOnePlaceOnly(t *testing.T) {
	root := repoRoot(t)
	const caPkg = "internal/embedca"
	var offenders []string
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(p, ".go") {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if strings.HasPrefix(rel, caPkg) {
			return nil // the package itself
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		if !strings.Contains(string(b), modulePath+"/"+caPkg) {
			return nil
		}
		// Permitted: the two files that must materialize or validate it.
		switch rel {
		case filepath.Join("internal", "live", "setup.go"), filepath.Join("internal", "live", "serve.go"):
			return nil
		}
		offenders = append(offenders, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(offenders) > 0 {
		t.Errorf("these files import the embedded CA package: %v.\n\n"+
			"Its private key is PUBLIC, and what bounds that is how few places can reach it. "+
			"Only internal/live/setup.go (which publishes the certificate) and "+
			"internal/live/serve.go (which builds the in-memory source and checks the expiry) "+
			"may.", offenders)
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
