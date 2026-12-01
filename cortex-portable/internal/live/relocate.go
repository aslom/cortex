package live

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aslom/cortex-portable/internal/livenames"
	"github.com/rossoctl/cortex/core/config"
)

// Relocation describes a config rewrite that would make a copied or moved directory
// usable where it now is.
type Relocation struct {
	From string // where the config's paths point now
	To   string // where they must point
	// Paths are the absolute paths that will change, for the listing. They are the
	// ones core cares about, not every occurrence.
	Paths []string
	// Occurrences is how many times the old directory appears in config.yaml. More
	// than len(Paths) is normal and fine: a comment or a hand-added key may name it
	// too, and all of them are rewritten.
	Occurrences int
}

// PlanRelocation works out what a directory needs in order to run where it is now.
//
// # Why this exists
//
// core requires ABSOLUTE paths for the cost ledger, the session archive and the trust
// directory (`costLedgerDir` and `SessionArchiveConfig.Validate` refuse relative ones),
// so the generated config carries three of them. Copy or move the directory and all
// three still name the old place: the server would come up reading this directory's
// config and writing its sessions and cost somewhere else entirely — silently, and
// outside the directory the user is standing in, which is the one promise this tool
// makes.
//
// The first version of this program refused such a directory for exactly that reason.
// Refusing is safe and unhelpful: a single binary and a disposable directory are things
// people copy, onto a USB stick, into a container image, to another machine. So the
// directory is now relocatable, and this function is the plan for it.
//
// # Why a textual prefix replacement, rather than rewriting three fields
//
// Because the three fields are not necessarily all of them. A user may hand-add
// `tls_bridge.upstream_ca_bundle`, or a comment naming the path, or a key this version
// of the program does not know about. Replacing the recorded prefix catches every
// occurrence uniformly, where a field-by-field rewrite would leave the rest pointing at
// a directory that may no longer exist. The descriptor's Dir field is what makes this
// safe: it is not a guess at the old location, it is a record of it.
//
// The result is then LOADED AND VALIDATED before it is written, and every path core
// derives from it is asserted to be inside the new directory. A rewrite that produced a
// config pointing anywhere else is refused rather than written.
func PlanRelocation(dir string, d *livenames.Descriptor) (*Relocation, error) {
	from := filepath.Clean(d.Dir)
	to := filepath.Clean(dir)
	if from == to {
		return nil, nil
	}
	cfgPath := livenames.ConfigPath(dir)
	body, err := os.ReadFile(cfgPath)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", cfgPath, err)
	}
	n := strings.Count(string(body), from)
	rel := &Relocation{From: from, To: to, Occurrences: n}

	// What the rewrite will produce, checked before anything is written.
	rewritten := strings.ReplaceAll(string(body), from, to)
	cfg, err := loadConfigBytes(rewritten)
	if err != nil {
		return nil, fmt.Errorf("after pointing this config at %s it no longer loads: %w.\n\n"+
			"This directory records that its paths were written for %s. If you edited %s by hand, "+
			"the edit and the move may have disagreed; fix the paths yourself, or delete "+
			"%s and let it be regenerated", to, err, from, livenames.ConfigName, livenames.ConfigName)
	}
	// The invariant the whole program rests on: after this, nothing points outside the
	// directory the user approved.
	for name, p := range map[string]string{
		"cost_ledger.dir":     cfg.CostLedger.Dir,
		"session.archive.dir": cfg.Session.Archive.Dir,
		"tls_bridge.ca_dir":   cfg.TLSBridge.CADir,
	} {
		if p == "" {
			return nil, fmt.Errorf("after the rewrite %s is empty, which means core would pick a "+
				"default outside this directory. Delete %s and let it be regenerated", name, livenames.ConfigName)
		}
		if !under(p, to) && filepath.Clean(p) != to {
			return nil, fmt.Errorf("after the rewrite %s is %s, which is NOT inside %s. Refusing: a "+
				"config that points outside the directory you approved is the one thing this tool "+
				"must never run. Delete %s and let it be regenerated", name, p, to, livenames.ConfigName)
		}
		rel.Paths = append(rel.Paths, p)
	}
	return rel, nil
}

// loadConfigBytes loads a config from memory, by way of a temp file: core/config has no
// Parse([]byte) entry point, only Load(path). The file goes in os.TempDir rather than
// the portable directory so that a rewrite which fails validation leaves nothing
// behind in a directory this program promises to keep tidy.
func loadConfigBytes(body string) (*config.Config, error) {
	f, err := os.CreateTemp("", "cortex-portable-relocate-*.yaml")
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = f.Close()
		_ = os.Remove(f.Name())
	}()
	if _, err := f.WriteString(body); err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	cfg, err := config.Load(f.Name())
	if err != nil {
		return nil, err
	}
	config.ApplyPreset(cfg)
	if err := config.Validate(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Apply performs the rewrite the plan describes and updates the descriptor.
//
// Order matters: the config is written first, then the descriptor. A crash between the
// two leaves a config that is correct for this directory and a descriptor that still
// names the old one — so the next run plans a relocation whose prefix is no longer
// present, finds nothing to replace, validates the already-correct paths, and
// continues. The other order would leave a descriptor claiming paths that had not been
// rewritten, which is the failure that cannot be recovered from automatically.
func (r *Relocation) Apply(dir string, d *livenames.Descriptor) error {
	cfgPath := livenames.ConfigPath(dir)
	body, err := os.ReadFile(cfgPath)
	if err != nil {
		return err
	}
	rewritten := strings.ReplaceAll(string(body), r.From, r.To)
	if err := writeFileIfDifferent(cfgPath, []byte(rewritten), 0o600); err != nil {
		return err
	}
	now := time.Now().UTC()
	d.MovedFrom = r.From
	d.MoveCount++
	d.MovedAt = &now
	d.Dir = r.To
	d.TrustDir = livenames.TrustDir(r.To)
	return writeDescriptor(dir, d)
}
