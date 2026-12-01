package live

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/aslom/cortex-portable/internal/embedca"
	"github.com/aslom/cortex-portable/internal/livenames"
	"github.com/rossoctl/cortex/core/auth"
	"github.com/rossoctl/cortex/core/bootstrap"
	"github.com/rossoctl/cortex/core/config"
	"github.com/rossoctl/cortex/core/cost/ledger"
	"github.com/rossoctl/cortex/core/cost/pricing"
	"github.com/rossoctl/cortex/core/cost/usage"
	"github.com/rossoctl/cortex/core/listener/forwardproxy"
	"github.com/rossoctl/cortex/core/listener/skiphost"
	"github.com/rossoctl/cortex/core/memstore"
	"github.com/rossoctl/cortex/core/observe"
	"github.com/rossoctl/cortex/core/pipeline"
	"github.com/rossoctl/cortex/core/plugins"
	_ "github.com/rossoctl/cortex/core/plugins/all" // registers the plugins the build's tags selected
	"github.com/rossoctl/cortex/core/session"
	"github.com/rossoctl/cortex/core/session/archive"
	"github.com/rossoctl/cortex/core/sessionapi"
	"github.com/rossoctl/cortex/core/tlsbridge"
)

// Serve runs the proxy until SIGINT or SIGTERM, then stops.
//
// This is the live subset of cortex's own cmd/cortex/main.go, assembled from the same
// core packages. Everything not reachable in this mode is deliberately absent rather
// than disabled, and the absences are the interesting part:
//
//   - No reverse proxy, no transparent listener, no extproc: one forward proxy.
//   - No praxis, no supervisor, no mTLS/SPIFFE: nothing here is a sidecar.
//   - No config hot-reload. cortex watches its config file; this directory is
//     disposable, and a reloader is a goroutine plus a file watcher for a process
//     whose config was written seconds ago.
//   - No plugin store (~/.cortex/plugin-state.json), no bundled price-list fetch
//     (~/.cortex/price-list.json), no update check. Those three are writes into $HOME,
//     and they live in cortex's cmd/ package: this binary does not merely switch them
//     off, it never links them.
//   - No session importers. They read an agent's own history out of $HOME, which is
//     the opposite of what this tool promises.
//
// What it keeps is everything on the path a request takes: the plugin pipeline, the
// TLS bridge, the session store, the archive, the cost ledger, the session API, the
// stats endpoint and health.
func Serve(dir string, opt Options, out io.Writer) error {
	bootstrap.InitLogging("cortex-portable")

	// Before anything is opened: an expired embedded CA loads WITHOUT complaint in
	// tlsbridge (it validates IsCA, key usage and the key match, but not the dates)
	// and then mints leaves that every client rejects, which reaches the user as
	// "my agent cannot verify anything" with nothing pointing at the cause.
	if err := embedca.CheckValid(time.Now()); err != nil {
		return err
	}
	if err := WriteDescriptor(dir, opt.Version, opt.LaunchArgs...); err != nil {
		return fmt.Errorf("writing %s: %w", livenames.DescriptorName, err)
	}

	cfg, err := config.Load(livenames.ConfigPath(dir))
	if err != nil {
		return err
	}
	config.ApplyPreset(cfg)
	if err := config.Validate(cfg); err != nil {
		return err
	}

	// One registry for the life of the process, shared by the plugins, the usage
	// aggregator and the ledger, so they can never read different rate tables.
	pricingRegistry := pricing.NewRegistry(nil)
	if tab, berr := pricing.Build(cfg.Pricing); berr == nil {
		pricingRegistry.Swap(tab)
	} else {
		slog.Warn("pricing table not built; requests will be reported unpriced", "error", berr)
	}

	// LocalInstall is FALSE and must stay false. Seven behaviours in core key on it
	// and this mode wants the non-local answer for every one of them. In particular
	// it is what keeps the context-guru plugin's SQLite state out of ~/.cortex --
	// except that plugin writes to os.UserCacheDir() instead when it is false, which
	// is why configYAML does not enable that plugin at all.
	deps := plugins.Deps{
		Pricing:      pricingRegistry,
		Listener:     forwardproxy.Support(false),
		LocalInstall: false,
	}
	outboundPipeline, err := plugins.BuildWithDeps(cfg.Pipeline.Outbound.Plugins, deps)
	if err != nil {
		return fmt.Errorf("outbound pipeline: %w", err)
	}
	inboundPipeline, err := plugins.BuildWithDeps(nil, plugins.Deps{Pricing: pricingRegistry, LocalInstall: false})
	if err != nil {
		return fmt.Errorf("inbound pipeline: %w", err)
	}

	// Every port before the plugins start and before the ledger and the archive open,
	// so a port someone else holds stops this process before it has touched a file.
	//
	// The `true` is noRedirectInFront and it is load-bearing: nothing redirects
	// traffic here with iptables, and without it the plan includes the transparent
	// listener, which core's preset has already refilled with :8082 on every
	// interface. Dropping this argument does not cost a spare socket, it binds a port
	// real dev servers use.
	plan, err := config.ListenerPlan(cfg, true)
	if err != nil {
		return err
	}
	lns, err := reserve(plan)
	if err != nil {
		return err
	}
	defer lns.closeAll()

	initCtx, initCancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer initCancel()
	if err := outboundPipeline.Start(initCtx); err != nil {
		return fmt.Errorf("outbound pipeline start: %w", err)
	}
	if err := inboundPipeline.Start(initCtx); err != nil {
		return fmt.Errorf("inbound pipeline start: %w", err)
	}
	inboundH := pipeline.NewHolder(inboundPipeline)
	outboundH := pipeline.NewHolder(outboundPipeline)

	if limit := cfg.MemoryLimitBytes(false); limit > 0 {
		debug.SetMemoryLimit(limit)
	}

	// Session store, usage ring, archive, ledger.
	lim, lerr := cfg.Session.Limits()
	if lerr != nil {
		return lerr
	}
	sessions := session.New(lim.TTL, lim.MaxEvents, lim.MaxSessions)
	defer sessions.Close()
	usageAgg := usage.New(usage.WithMaxSessions(lim.MaxSessions), usage.WithPricing(pricingRegistry))
	sessions.AddRecorder(usageAgg)

	retentionDays := 0
	if cfg.CostLedger != nil {
		retentionDays = cfg.CostLedger.RetentionDays
	}
	var costLedger *ledger.Writer
	// The config always names a directory inside this one, so "no place to write" is
	// not reachable here -- but a failure to open is still only a warning: cost
	// history is observability, and refusing to start the proxy over it would trade a
	// nicety for an outage.
	if led, err := ledger.New(livenames.CostDir(dir), ledger.WithRetentionDays(retentionDays),
		ledger.WithPricing(pricingRegistry)); err != nil {
		slog.Warn("cost ledger disabled", "error", err, "effect", "cost history will not survive a restart")
	} else {
		costLedger = led
		sessions.AddRecorder(costLedger)
	}

	var sessArchive *archive.Archive
	ac := cfg.Session.Archive
	if arch, err := archive.Open(livenames.SessionsDir(dir),
		archive.WithRetentionDays(ac.RetentionDays), archive.WithMaxBytes(ac.MaxBytes),
		archive.WithLedgerRetentionDays(retentionDays)); err != nil {
		slog.Warn("session archive disabled", "error", err, "effect", "sessions do not survive a restart")
	} else {
		sessArchive = arch
		sessions.AddRecorder(arch)
	}

	// The TLS bridge, with the CA IN MEMORY.
	//
	// This is the one place where this program is stricter than cortex's own
	// --live-distribution can be: tlsbridge.CASource is an exported interface, so the
	// signing key never leaves the binary's read-only data. cortex's main() calls
	// tlsbridge.EnsureFileSource, which reads a pair from disk and therefore has to
	// put one there.
	src, err := embedca.Source()
	if err != nil {
		return err
	}
	// Only ca.crt and bundle.crt are published. ca.crt was written during setup;
	// EnsureTrustBundle reads it from this directory and writes bundle.crt beside it,
	// which is the machine's platform roots plus this CA and so cannot be embedded.
	//
	// Non-fatal: the bridge works without a bundle, only a client's ability to verify
	// it is affected -- but say so loudly, because the four variables that name that
	// file REPLACE a tool's trust store, so its absence breaks git, curl and Python
	// outright rather than degrading.
	if bundlePath, berr := tlsbridge.EnsureTrustBundle(livenames.TrustDir(dir)); berr != nil {
		slog.Warn("no CA trust bundle written; SSL_CERT_FILE, GIT_SSL_CAINFO, REQUESTS_CA_BUNDLE "+
			"and CURL_CA_BUNDLE have no safe file to point at", "trust_dir", livenames.TrustDir(dir), "error", berr)
	} else {
		slog.Info("trust bundle ready", "path", bundlePath)
	}
	var extraRoots []byte
	if cfg.TLSBridge.UpstreamCABundle != "" {
		if extraRoots, err = os.ReadFile(cfg.TLSBridge.UpstreamCABundle); err != nil {
			return fmt.Errorf("upstream_ca_bundle: %w", err)
		}
	}
	upstream, err := tlsbridge.NewUpstreamClient(extraRoots, cfg.TLSBridge.UpstreamInsecure)
	if err != nil {
		return fmt.Errorf("upstream client: %w", err)
	}
	minter := tlsbridge.NewMinter(src, tlsbridge.MinterOpts{})
	var ports map[int]bool // nil => NewDecision defaults to {443, 8443}
	if len(cfg.TLSBridge.Ports) > 0 {
		ports = make(map[int]bool, len(cfg.TLSBridge.Ports))
		for _, p := range cfg.TLSBridge.Ports {
			ports[p] = true
		}
	}
	decision, err := tlsbridge.NewDecision(tlsbridge.DecisionOpts{
		Ports: ports, SkipHosts: cfg.TLSBridge.PassthroughHosts, FailClosed: cfg.TLSBridge.FailClosed,
	})
	if err != nil {
		return fmt.Errorf("tls-bridge: %w", err)
	}
	bridge := &tlsbridge.Engine{
		Decision:   decision,
		Term:       tlsbridge.NewTerminator(minter),
		Skip:       tlsbridge.NewSkipSet(),
		Programs:   tlsbridge.NewProgramSkipSet(),
		Trust:      tlsbridge.NewClientTrust(minter),
		Unread:     tlsbridge.NewUnreadLog(),
		Upstream:   upstream,
		CAPEM:      src.CACertPEM(),
		CAFile:     livenames.CACertPath(dir),
		FailClosed: cfg.TLSBridge.FailClosed,
	}

	// Arm the signal handler before anything serves, so a SIGTERM between the first
	// listener opening and the ready banner still takes the shutdown path that
	// flushes the ledger and the archive.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)

	sharedStore := memstore.New()
	defer sharedStore.Close()

	fpSrv, err := forwardproxy.NewServer(outboundH, sessions, nil)
	if err != nil {
		return fmt.Errorf("forward proxy: %w", err)
	}
	skipHosts, err := skiphost.New(cfg.Listener.SkipHosts)
	if err != nil {
		return fmt.Errorf("listener.skip_hosts: %w", err)
	}
	// Every field cortex's main() sets on this server, in the same order. Each one is
	// a plain struct field with a usable zero value, so a field that upstream adds and
	// this list does not is a BEHAVIOUR that silently goes missing, with nothing
	// failing to compile. internal/guard's conformance test is what makes that loud.
	fpSrv.SkipHosts = skipHosts
	fpSrv.TLSBridge = bridge
	fpSrv.Shared = sharedStore
	fpSrv.ResponsesWebSockets = cfg.Listener.ResponsesWebSocketsMode()
	fpSrv.SessionIDHeaders = cfg.Session.SessionIDHeadersFor(cfg.Listener.BindLoopbackOnly)
	fpSrv.ClientAffinity = cfg.Session.ClientAffinityEnabled()
	// NOT SET, deliberately: EgressAllow (no allow list in this mode), Processes and
	// ProjectOf (process attribution reads other processes' cwd through the kernel,
	// which a sandboxed run cannot do and which this mode does not need).

	var httpServers []*http.Server
	httpServers = append(httpServers, bootstrap.ServeHTTPServer("forward-proxy", fpSrv.Handler(),
		lns.take("forward-proxy"), bootstrap.WithConnContext(fpSrv.ConnContext)))

	statsProvider := func() *auth.Stats {
		sources := plugins.CollectStats(inboundH.Load())
		sources = append(sources, plugins.CollectStats(outboundH.Load())...)
		return auth.MergeStats(sources...)
	}
	// A captured pointer, which is exactly what observe.ConfigProvider's own doc
	// prescribes for a host without hot-reload. This is the endpoint the client half
	// reads: forward_proxy_addr, tls_bridge.mode and tls_bridge.ca_dir.
	statSrv := bootstrap.ServeStatServer(func() *config.Config { return cfg }, statsProvider,
		nil, pricingRegistry.Handler(), lns.take("stats"),
		observe.WithTLSBridgeUnread(bridge.UnreadHandler()),
		observe.WithPprof(cfg.Listener.BindLoopbackOnly),
		observe.WithLoopbackOnly(cfg.Listener.BindLoopbackOnly))

	sessionAPISrv := sessionapi.New(cfg.Listener.SessionAPIAddr, sessions,
		sessionapi.WithPipelines(inboundH, outboundH),
		sessionapi.WithCatalog(sessionapi.PluginsCatalog),
		sessionapi.WithUsage(usageAgg),
		sessionapi.WithCostLedger(costLedger),
		sessionapi.WithArchive(sessArchive),
		sessionapi.WithClearAllowed(cfg.Listener.BindLoopbackOnly),
		sessionapi.WithLoopbackOnly(cfg.Listener.BindLoopbackOnly),
		// No WithImport: POST /v1/import reads an agent's own history out of $HOME.
	)
	sessionLn := lns.take("session-api")
	go func() {
		if err := sessionAPISrv.Server().Serve(sessionLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("session API", "error", err)
		}
	}()

	healthSrv := bootstrap.ServeHealthServer(inboundH, outboundH, lns.take("health"))
	if err := lns.claimed(); err != nil {
		return err
	}

	printReady(out, dir)

	sig := <-sigCh
	// No drain, and for a sharper reason than a local install's: this is a FOREGROUND
	// process stopped with Ctrl-C. Draining would wait out the longest open request,
	// and one SSE stream that never ends would hold the full deadline and make the
	// keystroke look broken.
	slog.Info("shutting down", "signal", sig)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, s := range httpServers {
		_ = s.Shutdown(shutdownCtx)
	}
	_ = sessionAPISrv.Server().Shutdown(shutdownCtx)
	_ = statSrv.Shutdown(shutdownCtx)
	_ = healthSrv.Shutdown(shutdownCtx)
	outboundPipeline.Stop(shutdownCtx)
	inboundPipeline.Stop(shutdownCtx)
	// The archive and the ledger last, and in this order: both flush on Close, and
	// their content is the thing a user came for.
	if sessArchive != nil {
		if err := sessArchive.Close(); err != nil {
			slog.Warn("session archive: final flush failed", "error", err)
		}
	}
	if costLedger != nil {
		if err := costLedger.Close(); err != nil {
			slog.Warn("cost ledger: final flush failed", "error", err)
		}
	}
	// The pid file goes last, and only on a clean stop. A stale one naming a dead
	// process -- or a pid the OS has since reused -- misleads worse than no file does.
	if err := livenames.RemovePID(dir); err != nil {
		slog.Warn("could not remove the pid file", "path", livenames.PIDPath(dir), "error", err)
	}
	printStopped(out, dir)
	return nil
}

func printReady(out io.Writer, dir string) {
	// livenames.Self, not the bare name: these commands are for ANOTHER shell, and a
	// binary that was run in place is not on the PATH there (or here).
	self := livenames.Self()
	api := livenames.SessionAPIURL()
	fmt.Fprintf(out, `
cortex-portable is running. It writes only into %s

  1. Point an agent at it, from any other shell or directory:

      %s exec -- claude
      %s exec -- curl -sv https://api.anthropic.com/v1/messages
      eval "$(%s env)"      # or set the variables in that shell

  2. See what it recorded. Nothing else to install:

      curl -s %s/v1/sessions        # one row per session
      curl -s %s/v1/sessions/ID     # every event in one of them
      curl -s %s/v1/usage           # tokens and cost
      docs: %s

  3. Or watch it live in agentop's traffic viewer, which IS built into this
     binary -- agentop does not need to be installed:

      %s observe
      %s agentop observe --endpoint %s
      docs: %s

     The viewer keeps its own settings in %s inside the
     directory above, written only if you save them with the yank key. Nothing
     goes to ~/.cortex.

  4. Export the records, to keep after this directory is gone. Content-free:
     timings, token counts, cost, models and hosts; never prompts or replies:

      %s export > records.ndjson
      %s export --since 1h > recent.ndjson
      curl -s %s/v1/export > records.ndjson
      docs: %s

     Export serves the ARCHIVE, which lags live traffic by a few seconds, so a
     request made a moment ago may not be in it yet. Everything is inside the
     directory above, so export BEFORE you remove it.

  The bridge CA is PUBLIC and built into this binary; its key is not on disk.
  Stop with Ctrl-C. Then: %s rm

  From another shell, or a sandbox where ps cannot see this process:

      kill -INT "$(cat %s)"

`, dir,
		self, self, self,
		api, api, api, livenames.DocsSessionAPI,
		self, self, api, livenames.DocsAgentop, livenames.PrefsName,
		self, self, api, livenames.DocsSessionExport,
		self, livenames.PIDPath(dir))
}

func printStopped(out io.Writer, dir string) {
	self := livenames.Self()
	fmt.Fprintf(out, "\nstopped. %s is still here:\n\n"+
		"  start again:  %s run\n"+
		"  remove it:    %s rm\n\n"+
		// Said here and not only in the ready banner: this is the moment the records
		// are about to be deleted, and the server is down, so the session API cannot
		// be read any more. Exporting needs the server up, which is the one thing
		// somebody about to run `rm` no longer has.
		"  To keep the measurements, start it again and export BEFORE removing:\n"+
		"      %s export > records.ndjson\n"+
		"      docs: %s\n",
		dir, self, self, self, livenames.DocsSessionExport)
}

// listeners holds the sockets the plan reserved, so every port is taken before
// anything starts serving and a clash cannot half-start the process.
type listeners struct {
	m map[string]net.Listener
}

func reserve(plan []config.PlannedListener) (*listeners, error) {
	ls := &listeners{m: map[string]net.Listener{}}
	for _, p := range plan {
		ln, err := net.Listen("tcp", p.Addr)
		if err != nil {
			ls.closeAll()
			return nil, fmt.Errorf("cannot listen on %s for %s: %w. An installed Cortex uses "+
				"47600-47604 and cortex --live-distribution uses 47700-47704; something else holds "+
				"this one", p.Addr, p.Name, err)
		}
		ls.m[p.Name] = ln
	}
	return ls, nil
}

func (l *listeners) take(name string) net.Listener {
	ln := l.m[name]
	delete(l.m, name)
	return ln
}

// claimed reports any listener the plan opened that nothing took, which means this
// program planned a listener it does not serve -- a bug, and a silent open port.
func (l *listeners) claimed() error {
	for name, ln := range l.m {
		addr := ln.Addr().String()
		l.closeAll()
		return fmt.Errorf("internal error: listener %q on %s was reserved and never served", name, addr)
	}
	return nil
}

func (l *listeners) closeAll() {
	for _, ln := range l.m {
		_ = ln.Close()
	}
	l.m = map[string]net.Listener{}
}
