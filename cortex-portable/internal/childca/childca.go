// Package childca materialises the embedded bridge CA for a child process, for the
// lifetime of that child and no longer.
//
// # Why this exists at all
//
// `cortex-portable exec -- claude` has to work in a directory of its own, with the
// server's directory unreachable — a seatbelt sandbox confined to one path, which is
// where this came from. The CA is embedded and byte-identical in every copy of the
// binary, so needing the SERVER's copy was an accident of implementation, not a
// requirement.
//
// What is a requirement: every mechanism an agent has for trusting a CA takes a FILE
// PATH. NODE_EXTRA_CA_CERTS, SSL_CERT_FILE, CURL_CA_BUNDLE, REQUESTS_CA_BUNDLE,
// GIT_SSL_CAINFO — all of them name a file, and none accepts bytes. Claude Code is Node,
// so a path it can open is not negotiable.
//
// # What was tried first, and why it does not work
//
// An unlinked temp file passed as /dev/fd/N. It is the appealing answer: the inode has
// no name from the moment it is created, nothing is visible in any directory, and it
// disappears even on kill -9.
//
// Measured on macOS, it is unsafe. Opening /dev/fd/N does not create an independent file
// description — it shares the parent's, including the file OFFSET. So the child's first
// read returns the PEM and its second returns ZERO BYTES. A loader that reads a CA file
// once works; one that reads it twice gets an empty trust store and fails every
// verification, intermittently and with no useful error. That is a worse failure than
// the problem it solves.
//
// # So: a named temp file, for the child's lifetime
//
// os.CreateTemp, mode 0600, removed as soon as the child exits. Each open() gets its own
// offset, which is the property that matters.
//
// This is a WRITE, and the promise it bends is worth stating exactly rather than
// quietly: `exec` creates no file in any directory you chose and nothing that outlives
// the command. It is not the stronger "writes nothing anywhere" that applies when the
// server's own trust files are readable — which is the normal case, and where this
// package is not used at all.
package childca

import (
	"fmt"
	"os"
	"path/filepath"
)

// systemRootFiles are the concatenated PEM bundles platforms ship, in the order
// crypto/x509 and OpenSSL consult them. Copied deliberately rather than imported:
// core/tlsbridge keeps this list unexported, and the alternative to a copy is a bundle
// that cannot be built without the server's directory, which is the whole problem here.
//
// macOS has no such file for the keychain, but Apple ships LibreSSL's copy at
// /etc/ssl/cert.pem, which is the same list — and the tools that need a bundle (git,
// curl, Python) read files rather than the keychain anyway.
var systemRootFiles = []string{
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/pki/tls/certs/ca-bundle.crt",
	"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
	"/etc/ssl/ca-bundle.pem",
	"/etc/pki/tls/cacert.pem",
	"/etc/ssl/cert.pem",
	"/usr/local/etc/ssl/cert.pem",
}

// Materialised is what a child can be pointed at, plus how to take it away again.
type Materialised struct {
	// CAPath holds the bridge CA alone, for the one ADDITIVE variable.
	CAPath string
	// BundlePath holds the bridge CA plus this machine's roots, for the four that
	// REPLACE a trust store. Empty when no platform roots could be read — a sandbox
	// that denies /etc/ssl/cert.pem — in which case those four stay unset and only
	// bridged hosts fail, rather than every host.
	BundlePath string
	// Roots names the file the platform roots came from, for the note that explains
	// what the child was given.
	Roots string

	paths []string
}

// Remove deletes everything this created. Safe to call twice, and safe to call on a
// zero value, so a deferred call needs no guard.
func (m *Materialised) Remove() {
	if m == nil {
		return
	}
	for _, p := range m.paths {
		_ = os.Remove(p)
	}
	m.paths = nil
}

// Materialise writes the CA, and a bundle where it can build one, into fresh temp files.
//
// dir is where to put them. Empty means os.TempDir(), which on every Unix is $TMPDIR
// when that is set and non-empty, and /tmp when it is not — so the ordinary override
// works with no code here to honour it.
//
// It is a parameter because neither is guaranteed. Measured in the seatbelt sandbox this
// package exists for: /tmp is "operation not permitted" outright, and $TMPDIR, while it
// happened to point inside the sandbox there, is just an environment variable and can
// point anywhere. So the caller may pass a directory it knows it can write — the one it
// is running in — and nothing survives the command either way.
func Materialise(caPEM []byte, dir string) (*Materialised, error) {
	m := &Materialised{}
	ca, err := writeTemp(dir, "cortex-portable-ca-*.crt", caPEM)
	if err != nil {
		return nil, fmt.Errorf("no writable place to put the bridge CA for the child: %w.\n\n"+
			"  Every way an agent can be told to trust a CA names a file, so one has to exist for "+
			"as long as the command runs. Point --ca-file at a copy you make yourself if this "+
			"directory and TMPDIR are both read-only:\n"+
			"      cortex-portable ca > ca.crt", err)
	}
	m.CAPath, m.paths = ca, append(m.paths, ca)

	// The bundle is the CA plus the platform roots. Best effort: without roots, the four
	// replacing variables are left unset by the caller, which degrades to "bridged hosts
	// fail" instead of "everything fails".
	roots, rootsFile := readFirst(systemRootFiles)
	if roots == nil {
		return m, nil
	}
	body := make([]byte, 0, len(caPEM)+len(roots)+1)
	body = append(body, caPEM...)
	if len(caPEM) > 0 && caPEM[len(caPEM)-1] != '\n' {
		body = append(body, '\n')
	}
	body = append(body, roots...)
	bundle, berr := writeTemp(dir, "cortex-portable-bundle-*.crt", body)
	if berr != nil {
		// Not fatal: the CA alone is still useful.
		return m, nil
	}
	m.BundlePath, m.Roots = bundle, rootsFile
	m.paths = append(m.paths, bundle)
	return m, nil
}

func writeTemp(dir, pattern string, body []byte) (string, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	// 0600: the CA is public, but the bundle is this machine's trust list and the
	// directory may be shared.
	if cerr := f.Chmod(0o600); cerr != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return "", cerr
	}
	if _, werr := f.Write(body); werr != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return "", werr
	}
	if cerr := f.Close(); cerr != nil {
		_ = os.Remove(f.Name())
		return "", cerr
	}
	abs, aerr := filepath.Abs(f.Name())
	if aerr != nil {
		return f.Name(), nil
	}
	return abs, nil
}

// readFirst returns the contents of the first readable file, and its name.
func readFirst(paths []string) ([]byte, string) {
	for _, p := range paths {
		if b, err := os.ReadFile(p); err == nil && len(b) > 0 {
			return b, p
		}
	}
	return nil, ""
}
