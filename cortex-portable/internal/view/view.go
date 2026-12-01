// Package view embeds agentop's traffic viewer.
//
// # Why this package exists separately
//
// It is the one part of cortex-portable that CAN write outside the portable directory,
// so it is kept out of internal/clientenv — the package whose write-freedom is proven
// by an import-graph rule and an AST audit with an empty allowlist (design §3.1). Those
// two checks keep their exact strength because this package is not in that closure, and
// this package is honestly declared as a writer instead of quietly joining one that is
// not.
//
// Two writes exist, and both are a user's deliberate act rather than something the tool
// does on its own:
//
//   - Preferences. The viewer saves column, sort and theme choices as you change them.
//     Here they go to a file INSIDE the portable directory, so `rm` takes them away
//     with everything else — never to ~/.cortex/agentop-config.yaml, which is where
//     agentop itself puts them. With no portable directory in sight, persistence is
//     disabled rather than redirected to a guess: the viewer runs and forgets.
//   - Yanking an event. A keypress in the viewer writes the focused event as JSON under
//     $HOME (cmd/agentop/tui's yankDir). That is outside the portable directory and
//     cannot be redirected from here, so it is DOCUMENTED rather than claimed away —
//     see the note printed before the viewer starts.
//
// # Why embedding it is possible at all
//
// cmd/agentop is `package main` and Go cannot import it, but cmd/agentop/tui is not:
// the whole viewer is reachable through one exported function, tui.Run. So this is
// agentop's actual viewer, not a reimplementation of it — the same panes, the same
// keys, the same rendering — which is the only version worth shipping. A copy would
// drift from the original in exactly the ways a user would notice.
package view

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/aslom/cortex-portable/internal/livenames"
	"github.com/aslom/cortex-portable/internal/version"
	"github.com/rossoctl/cortex/cmd/agentop/tui"
	"gopkg.in/yaml.v3"
)

// PrefsName is the viewer's settings file, inside the portable directory.
//
// An alias: the name itself lives in internal/livenames, because the ready banner names
// this file too and a name with two spellings is a name that will eventually disagree
// with itself.
const PrefsName = livenames.PrefsName

// Options are what `agentop observe` was asked for.
type Options struct {
	// Endpoint is the session API to read. Empty means this machine's portable
	// instance, which is the case worth making effortless.
	Endpoint string
	// Dir is the portable directory, when one was found. It decides where
	// preferences go, and empty means they are not saved at all.
	Dir string
	// Version names this build on the viewer's title bar.
	Version string
	// SavePrefs is false to run without saving preferences even when Dir is known.
	SavePrefs bool
}

// Observe runs the viewer until the user quits.
func Observe(ctx context.Context, opt Options, notice io.Writer) error {
	endpoint := opt.Endpoint
	if endpoint == "" {
		endpoint = livenames.SessionAPIURL()
	}
	run := tui.RunOptions{
		Endpoint: endpoint,
		// Both numbers on the title bar. "cortex-portable 0.1.0-dev" alone says nothing
		// about what is serving the traffic, which is the question somebody looking at
		// this screen actually has. version.Display gives
		// "cortex-portable v0.10.4 · cortex v0.10.4 (d60597b04c83)", and on an
		// unstamped build it names the upstream commit rather than inventing a number.
		Version: version.Display(),
		// Deliberately nil:
		//
		//   Lister, PortForwarder  — the Kubernetes namespace/pod picker. This tool is
		//                            a loopback proxy on one machine; a cluster picker
		//                            here would offer something that cannot work.
		//   LocalEndpoint,
		//   LocalConfigPath,
		//   LocalStatsURL          — they describe the INSTALLED Cortex on this machine,
		//                            which this tool exists not to touch. Leaving them
		//                            empty also disables the viewer's pipeline editor,
		//                            which would write a config outside our directory.
		//   Harvest                — reads a coding agent's own transcripts out of
		//                            $HOME to put names beside sessions. Reading is not
		//                            writing, so this could be offered; it is off
		//                            because reading somebody's ~/.claude by default is
		//                            not what a tool making this promise should do.
		//   UpdateFile,
		//   ServiceInstall         — an installed service's update notice. There is no
		//                            install.
	}
	if opt.Dir != "" && opt.SavePrefs {
		path := filepath.Join(opt.Dir, PrefsName)
		run.Save = func(s tui.UserSettings) error { return savePrefs(path, s) }
		fmt.Fprintf(notice, "viewer settings are saved in %s, and `rm` removes them with the "+
			"directory.\n", path)
	} else {
		// Said rather than silent: somebody who changes a column and finds it reset
		// next time deserves to know it was a choice.
		fmt.Fprintln(notice, "viewer settings are not being saved (no portable directory found, "+
			"or --no-save-prefs).")
	}
	fmt.Fprintf(notice, "note: the viewer's yank key writes the focused event as JSON under your "+
		"home directory.\n      That is the one thing here that writes outside the portable "+
		"directory, and only\n      when you press it.\n\n")

	return tui.Run(ctx, run)
}

// savePrefs writes the viewer's settings atomically.
//
// Atomically because this runs on a keypress while the viewer is up: a half-written
// file would be read back as corrupt on the next launch, and the viewer would then
// start from defaults with no explanation.
func savePrefs(path string, s tui.UserSettings) error {
	body, err := yaml.Marshal(s)
	if err != nil {
		return err
	}
	header := []byte("# cortex-portable: the traffic viewer's own settings (agentop's format).\n" +
		"# Disposable, like everything else in this directory: `cortex-portable rm` removes it.\n")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(header, body...), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
