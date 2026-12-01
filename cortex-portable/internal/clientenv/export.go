package clientenv

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aslom/cortex-portable/internal/livenames"
)

// ExportOptions are what `cortex-portable export` was asked for.
type ExportOptions struct {
	// Since bounds the records by age: a duration like "168h", or a day count like
	// "7d". Empty means every archived event.
	Since string
	// Sessions limits the export to these session ids. Empty means all of them.
	Sessions []string
	// WithToolCalls adds one record per tool call paired with its result — still
	// content-free: durations and sizes, never arguments or output.
	WithToolCalls bool
}

// exportTimeout is generous because the archive can be large and this is a one-shot
// command a human is waiting on, not a request on a hot path.
const exportTimeout = 2 * time.Minute

// Export streams the archive's content-free records to w.
//
// # Why there is no --out flag
//
// agentop's export has one; this does not, and the omission is the design rather than
// an oversight. `internal/clientenv` is the half of this program that writes nothing at
// all — a property held by an import-graph rule and an AST audit with an empty
// allowlist (§3.1), not by a promise. An `--out FILE` would be this package writing a
// file at a path the user named, which would mean either moving export out of here or
// deleting the rule that makes the guarantee checkable.
//
// Shell redirection costs the user four characters and keeps the write theirs:
//
//	cortex-portable export > records.ndjson
//	cortex-portable export --since 24h | gzip > records.ndjson.gz
//
// That is also why there is no --gzip: `| gzip` already exists and composes.
//
// # What is in it
//
// Exactly what GET /v1/export serves, byte for byte: one NDJSON line per archived
// event, reduced to content-free scalars — timings, token counts, cost, model and host
// names, outcomes. Never prompts, completions, tool arguments or results, no bodies, no
// headers, no URL paths. Those are never copied IN, rather than removed afterwards,
// which is what makes a file like this shareable where the session API's own responses
// are not.
//
// Not anonymous, though, and the documentation has to say so rather than stopping at
// "content-free": session ids are client-asserted and copied through, request ids are
// uncapped, and hosts, models and timestamps remain.
func Export(t *Target, opt ExportOptions, w io.Writer) error {
	u, err := url.Parse(livenames.SessionAPIURL() + "/v1/export")
	if err != nil {
		return err
	}
	q := u.Query()
	if opt.Since != "" {
		q.Set("since", opt.Since)
	}
	for _, id := range opt.Sessions {
		if s := strings.TrimSpace(id); s != "" {
			q.Add("session", s)
		}
	}
	if opt.WithToolCalls {
		q.Set("with_tool_calls", "true")
	}
	u.RawQuery = q.Encode()

	client := &http.Client{Timeout: exportTimeout}
	resp, err := client.Get(u.String()) //nolint:noctx // one-shot CLI read, bounded by the client timeout
	if err != nil {
		return fmt.Errorf("reading %s: %w", u, err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		// A server with no archive. Not reachable through `run`, which always configures
		// one, but a hand-edited config can turn it off and the message should say which
		// of the two problems this is.
		return fmt.Errorf("%s has no session archive, so there are no records to export. "+
			"session.archive in %s/%s must name a directory", livenames.SessionAPIURL(),
			t.Dir, livenames.ConfigName)
	case http.StatusBadRequest:
		// The archive rejects a filter it cannot parse, and a bare "HTTP 400" leaves the
		// user guessing which of their three flags it objected to. Measured: a --session
		// naming no existing session answers 400, not an empty 200.
		return fmt.Errorf("the archive rejected these filters (HTTP 400). Check --since, which takes "+
			"a duration like 24h or a day count like 7d, and --session, which takes a session id that "+
			"exists.\n\n  The ids currently recorded:\n      curl -s %s/v1/sessions\n",
			livenames.SessionAPIURL())
	default:
		return fmt.Errorf("%s answered HTTP %d", u, resp.StatusCode)
	}
	if _, err := io.Copy(w, resp.Body); err != nil {
		return fmt.Errorf("writing the export: %w", err)
	}
	return nil
}

// ExportLag is what to tell a user who exported and got less than they expected.
//
// /v1/export serves the ARCHIVE, which lags the live store by its own flush interval.
// Measured on this project: three events visible in /v1/sessions immediately and in
// /v1/export about twenty seconds later. A run that makes one request and exports at
// once can legitimately produce nothing, which reads as a bug and is not one.
const ExportLag = "note: export reads the session archive, which lags live traffic by a few seconds. " +
	"If a request you just made is missing, wait a moment and run it again."
