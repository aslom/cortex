// Package stats records anonymous usage counters, with the user's explicit permission,
// and never sends anything by itself.
//
// # Opt-in, which is the opposite of what most tools do
//
// gh's telemetry is instructive as a contrast. Its `ParseTelemetryState` ends in an
// unconditional `return Enabled`; there is no prompt anywhere; a v4 UUID is written to
// the state directory lazily on first need; opting out means knowing to set
// GH_TELEMETRY or DO_NOT_TRACK. That is a defensible choice for a tool people install.
//
// It is not defensible here, and the reason is this program's one promise: it writes
// nothing you did not approve. A persistent identifier written on first run, unasked,
// would break that promise with the binary's first action — and no amount of later
// documentation repairs a first impression like that. So: nothing is recorded until
// somebody says yes, the question is asked separately from the question about the
// directory, and the default is no.
//
// # Everything lives in the portable directory, including this
//
// The tempting design puts the device id in ~/.config or ~/.local/state, as gh does, so
// the question is asked once per machine rather than once per directory. That was
// rejected, and it is worth saying why clearly, because the convenience is real:
//
// A promise with an exception is not a promise. "It writes only the directory you
// approved" is something a person can hold in their head and check. "It writes only
// that directory, unless you agreed to the other thing, in which case there is also a
// file in your home directory" is something nobody remembers the state of. Keeping
// every byte inside the directory means `rm` is genuinely complete, and the guarantee
// needs no footnote.
//
// The cost is that a second directory asks again. That is accepted: most people have
// one, and a question asked twice is a smaller harm than a promise that needs a
// footnote.
//
// # Why a copied directory gets a NEW device id
//
// A device id that travels is not a device id. Because the directory is portable
// (design §5.6), a copy to another machine would otherwise report two machines under
// one identifier, which quietly corrupts exactly the number it exists to provide. So
// relocation resets it — see live.Relocate, which calls Reset.
package stats

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// FileName is the consent record and device id, inside the portable directory.
const FileName = "stats-consent.json"

// EventsName is the local counter file, inside the portable directory.
const EventsName = "stats.json"

// FieldSchema is the set of things that may be recorded. It is a VERSION, and raising
// it is what re-asks for consent.
//
// This is the alternative to a time-based reminder, and a better one: "ask again after
// 30 days" is nagging, because nothing has changed and the answer was already given.
// What genuinely invalidates an old answer is a change to WHAT IS COLLECTED — consent to
// the fields in schema 1 is not consent to a field added in schema 2. So the consent
// record stores the schema it was given under, and the question is asked again only
// when that number grows.
const FieldSchema = 1

// Consent is what the user answered, stored in FileName.
type Consent struct {
	// Schema is FieldSchema as it stood when the answer was given. A newer binary with
	// a higher schema asks again rather than assuming the old yes covers new fields.
	Schema int `json:"schema"`
	// Enabled is the answer.
	Enabled bool `json:"enabled"`
	// AskedAt records when, so `stats` can say "you were asked on …" rather than
	// leaving somebody wondering whether they ever answered.
	AskedAt time.Time `json:"askedAt"`
	// DeviceID is a random identifier for THIS directory, present only with consent.
	// 16 random bytes, hex: a v4 UUID carries four version/variant bits that say
	// nothing here, and a dependency for formatting them is not worth it.
	DeviceID string `json:"deviceId,omitempty"`
	// Version is the binary that asked, for diagnostics only.
	Version string `json:"version,omitempty"`
}

// Path is where the consent record lives for dir.
func Path(dir string) string { return filepath.Join(dir, FileName) }

// EventsPath is where the counters live for dir.
func EventsPath(dir string) string { return filepath.Join(dir, EventsName) }

// Load reads the consent record. A missing file means nobody has been asked, which is
// distinct from having been asked and declined — the first means ask, the second means
// do not.
func Load(dir string) (*Consent, error) {
	b, err := os.ReadFile(Path(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c Consent
	if err := json.Unmarshal(b, &c); err != nil {
		// A corrupt record is treated as no record: ask again rather than guessing, and
		// never guess "yes".
		return nil, nil
	}
	return &c, nil
}

// ShouldAsk reports whether the question needs putting, and why.
//
// It returns false for a decline, permanently. An answer of no is an answer, and a tool
// that asks again next week has not accepted it. `stats on` is how somebody changes
// their mind, and the ready banner names it once.
func ShouldAsk(c *Consent) (ask bool, because string) {
	switch {
	case c == nil:
		return true, "nobody has been asked in this directory yet"
	case c.Schema < FieldSchema && c.Enabled:
		// The one principled re-ask: consent was given for a smaller set of fields than
		// this binary would record.
		return true, fmt.Sprintf("you agreed under schema %d and this build records schema %d, "+
			"which is a different set of fields", c.Schema, FieldSchema)
	default:
		return false, ""
	}
}

// Record writes the answer. Atomic, because it is written while the server is starting
// and a half-written file would be read back as "never asked" on the next run.
func Record(dir string, enabled bool, binVersion string) (*Consent, error) {
	c := &Consent{
		Schema:  FieldSchema,
		Enabled: enabled,
		AskedAt: time.Now().UTC(),
		Version: binVersion,
	}
	if enabled {
		id, err := newID()
		if err != nil {
			return nil, err
		}
		c.DeviceID = id
	}
	return c, write(dir, c)
}

// Reset clears the device id and the counters, keeping the answer.
//
// Called when the directory is relocated: a copy on another machine must not report
// under the original's identifier, and its counters belong to the original's run.
func Reset(dir string) error {
	c, err := Load(dir)
	if err != nil || c == nil {
		return err
	}
	if c.Enabled {
		id, ierr := newID()
		if ierr != nil {
			return ierr
		}
		c.DeviceID = id
	}
	_ = os.Remove(EventsPath(dir))
	return write(dir, c)
}

func write(dir string, c *Consent) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(Path(dir), append(b, '\n'), 0o600)
}

// newID returns 32 hex characters of randomness.
func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("stats: no randomness for a device id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// writeAtomic writes through a temp file in the same directory, then renames.
func writeAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
