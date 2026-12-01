package release

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// BinaryPortable is the one file a release tarball holds, and the only entry extracted
// from it by name -- nothing else is unpacked (see extractBinary).
//
// It was two until updating became a subcommand: the tarball also carried a
// cortex-portable-updater, which is the same program by another name now. Releases up to
// and including v0.10.4-portable.5 hold both; later ones hold this binary alone.
//
// That asymmetry is why Download still takes a name: a `--to` pointed at one of those
// older releases is extracting from a two-binary tarball.
const BinaryPortable = "cortex-portable"

// extractBinary pulls the one file this updater cares about out of tgz and returns its
// path. The rest of the archive is ignored rather than unpacked.
//
// # Why only one file, and why the name is checked
//
// A tarball from the network is untrusted input even after its checksum matches: the
// checksum proves the bytes are the ones the release publisher produced, not that the
// publisher produced something sane. Unpacking it wholesale would make this updater
// vulnerable to the oldest archive bug there is — an entry named "../../.ssh/authorized_keys"
// or an absolute path — so it extracts exactly one entry, by name, and writes it to a
// path this code chose.
//
// filepath.Base on the entry name is the second half of that: an entry called
// "../../cortex-portable" has a base of "cortex-portable" and would otherwise match.
// Taking the base means the entry's directory components are discarded rather than
// honoured, so no entry can steer the write.
func extractBinary(tgz, dir, binaryName string) (string, error) {
	f, err := os.Open(tgz)
	if err != nil {
		return "", err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", fmt.Errorf("%s is not gzip: %w", filepath.Base(tgz), err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", fmt.Errorf("reading %s: %w", filepath.Base(tgz), err)
		}
		if h.Typeflag != tar.TypeReg || filepath.Base(h.Name) != binaryName {
			continue
		}
		// A release binary is tens of megabytes; a hundred is a generous ceiling and
		// stops a crafted archive from filling the disk through this path.
		const maxBinary = 512 << 20
		if h.Size > maxBinary {
			return "", fmt.Errorf("%s in %s is %d bytes, which is implausible for this binary",
				binaryName, filepath.Base(tgz), h.Size)
		}
		out := filepath.Join(dir, binaryName)
		w, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
		if err != nil {
			return "", err
		}
		defer w.Close()
		if _, err := io.Copy(w, io.LimitReader(tr, maxBinary)); err != nil {
			return "", err
		}
		if err := w.Sync(); err != nil {
			return "", err
		}
		return out, nil
	}
	return "", fmt.Errorf("%s contains no %s.\n\n"+
		"  Its entries were read and none was a regular file called %q. That is a broken "+
		"release rather than anything you can fix locally",
		filepath.Base(tgz), binaryName, binaryName)
}

// StageDir makes a staging directory, preferring one next to the target so the final
// move is a rename on the same filesystem rather than a copy across one.
//
// # Why not os.MkdirTemp alone
//
// Two reasons, both learned from cortex's installer. A rename across filesystems fails
// with EXDEV, and /tmp is frequently a different filesystem from ~/bin — so staging in
// TMPDIR would turn the one atomic step in this whole sequence into a copy, with a
// window where the target is half-written. And TMPDIR is sometimes mounted noexec, where
// a verified binary cannot be executed to check it works; the installer has a `restage`
// step for exactly that.
//
// So: beside the target first, TMPDIR only as a fallback, and the caller is told which
// it got so it can say so when the rename later fails anyway.
func StageDir(target string) (dir string, besideTarget bool, err error) {
	parent := filepath.Dir(target)
	if d, derr := os.MkdirTemp(parent, ".cortex-portable-update-*"); derr == nil {
		return d, true, nil
	}
	d, derr := os.MkdirTemp("", "cortex-portable-update-*")
	if derr != nil {
		return "", false, fmt.Errorf("no writable place to stage a download: neither %s nor %s: %w",
			parent, os.TempDir(), derr)
	}
	return d, false, nil
}

// Executable reports whether path can actually be run, which is not the same as being
// marked executable: a noexec mount makes exec fail with EACCES on a 0755 file.
//
// Checked by running the staged binary's own `version`, which is the cheapest thing it
// can do and also confirms it is this program rather than some other file of the right
// name.
func Executable(path string) error {
	// BOTH spellings, in this order. `version` is what every current binary answers, and
	// --version is the fallback for an OLD release being installed by --to: the releases
	// up to v0.10.4-portable.3 shipped a second binary that had only the flag, and a
	// check that knew one spelling reported those as unrunnable.
	out, err := runVersion(path, "version")
	if err != nil {
		var ferr error
		out, ferr = runVersion(path, "--version")
		if ferr != nil {
			return fmt.Errorf("the downloaded binary will not run.\n\n"+
				"  `%s version` failed: %v\n  `%s --version` failed: %v\n\n"+
				"  If it was staged under %s, that filesystem may be mounted noexec. Either way the "+
				"update was NOT applied and the existing binary is untouched",
				filepath.Base(path), err, filepath.Base(path), ferr, os.TempDir())
		}
	}
	if !strings.Contains(out, "cortex-portable") {
		return fmt.Errorf("the downloaded binary runs but does not identify itself as "+
			"cortex-portable. It printed:\n%s", out)
	}
	return nil
}

// AssetPlatform is the os/arch this binary would download for, as it appears in an
// asset name. For messages: a release that has no build for this platform is otherwise
// a confusing 404.
func AssetPlatform() string { return runtime.GOOS + "/" + runtime.GOARCH }
