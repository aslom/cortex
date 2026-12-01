package live

import (
	"strings"

	"github.com/aslom/cortex-portable/internal/livenames"
)

// configYAML is the config a cortex-portable instance runs.
//
// Three keys here are MANDATORY and each one is a write outside the directory if
// omitted. They were found by reading core, not by reasoning about it:
//
//   - cost_ledger.dir. cost_ledger.enabled: true with no dir: writes to ~/.cortex/cost
//     on a machine that never installed Cortex. CostLedgerConfig.LedgerEnabled honours
//     a key that is merely PRESENT and ignores the caller's default, and the path then
//     falls through to the default cortex directory.
//   - session.archive.dir. Outside ~/.cortex the archive does not run at all unless a
//     directory is named, and without it every restart loses the history.
//   - memory.limit_mb. The 2048 default applies only to a local install.
//
// transparent_proxy_addr is pinned although nothing binds it: core/config's preset
// refills that field with ":8082" when it is absent — every interface, on a port real
// dev servers use — so leaving it out RELOCATES the listener rather than removing it.
// What stops the bind is the noRedirectInFront argument to config.ListenerPlan.
//
// The body is flush-left because indenting a raw string literal would corrupt the YAML
// it holds.
func configYAML(dir string, opt Options) string {
	b := &strings.Builder{}
	b.WriteString(`# Config for: cortex-portable
#
# This whole directory is disposable. Nothing outside it was written, nothing was
# installed, and removing the directory removes every trace:
#
#     cortex-portable rm
#
# The TLS-bridge CA this proxy signs with is BUILT INTO THE BINARY and is identical on
# every machine, which is what lets an agent be configured once and keep working across
# restarts. Its private key is PUBLIC as a result. That is fine for looking at your own
# traffic on your own machine and it must not be trusted for anything else.
#
# The key itself is NOT in this directory and is never written anywhere: the bridge
# loads it from the binary's read-only data. So copying this file somewhere else cannot
# produce a working deployment -- there is no key on any path it names. That is
# deliberate: with a key on disk, such a copy would come up happily and terminate real
# traffic with a published private key.
mode: proxy-sidecar
listener:
  roles: [forward]
  # Every listener binds 127.0.0.1, including any this file does not name.
  bind_loopback_only: true
  # 47800-47804: a hundred away from cortex --live-distribution's 47700s and two
  # hundred from an install's 47600s, so all three can run at once and a port in
  # ` + "`lsof`" + ` says which one it belongs to.
  forward_proxy_addr: ` + livenames.ForwardProxyAddr + `
  session_api_addr: ` + livenames.SessionAPIAddr + `
  health_addr: ` + livenames.HealthAddr + `
  # Pinned, never bound: nothing redirects traffic here with iptables. The number is
  # reserved because leaving the field out does not remove the listener, it moves it
  # to :8082 on every interface.
  transparent_proxy_addr: ` + livenames.TransparentProxyAddr + `
stats:
  address: ` + livenames.StatsAddr + `
tls_bridge:
  mode: enabled
  # Only ca.crt and bundle.crt are published here. There is no tls.key and no
  # tls.crt: see the header above.
  ca_dir: "` + yamlEscape(livenames.TrustDir(dir)) + `"
  # false, and it would be meaningless anyway: nothing on this path is loaded as a
  # signing pair. The CA comes from the binary.
  generate_ca: false
`)
	if opt.UpstreamCABundle != "" {
		b.WriteString(`  # An extra CA the proxy trusts when it re-originates TLS to the upstream. Added
  # by --upstream-ca, for a self-hosted model server with a private CA (and for this
  # project's own end-to-end test, which stands up a stub LLM).
  upstream_ca_bundle: "` + yamlEscape(opt.UpstreamCABundle) + `"
`)
	}
	if len(opt.BridgePorts) > 0 {
		b.WriteString("  # Ports the bridge terminates on. Default is 443 and 8443.\n  ports: [")
		for i, p := range opt.BridgePorts {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(itoa(p))
		}
		b.WriteString("]\n")
	}
	b.WriteString(`cost_ledger:
  enabled: true
  # Absolute, and inside this directory. Without it the ledger writes to
  # ~/.cortex/cost. A relative path is refused by the loader.
  dir: "` + yamlEscape(livenames.CostDir(dir)) + `"
memory:
  # The 2048 default is a local-install default, and this is not one.
  limit_mb: 2048
session:
  client_affinity: true
  id_headers:
    - "X-Claude-Code-Session-Id"
    - "X-Task-Id"
    - "X-Session-Id"
    - "Session-Id"
  archive:
    enabled: true
    # Inside this directory, so a restart keeps the history and rm takes it away
    # with everything else.
    dir: "` + yamlEscape(livenames.SessionsDir(dir)) + `"
    retention_days: 30
    max_bytes: 2147483648
pipeline:
  outbound:
    plugins:
      - name: inference-parser
      - name: mcp-parser
      - name: a2a-parser
      # NO context-guru, although cortex's own built-in config has carried it since
      # #2120. It keeps per-session state in a SQLite file whose path is NOT
      # configurable (core/plugins/contextguru/statedb.go, stateDBPath): ~/.cortex on
      # a local install, and os.UserCacheDir()/cortex otherwise -- on macOS
      # ~/Library/Caches/cortex/context-guru-state.db. This is not a local install, so
      # enabling it would write outside this directory on the first turn and break the
      # one promise this tool makes. It fails open to memory when the file cannot be
      # opened, so it would do that silently.
      #
      # The cost is real and is not hidden: a cortex-portable run does not exercise context
      # compaction, so it does not show the token savings an install would. Closing the
      # gap needs a path setting on that plugin, which is a change to core.
`)
	return b.String()
}

// yamlEscape makes a path safe inside the double-quoted YAML scalars above.
//
// Paths with a backslash or a quote would otherwise produce a config that fails to
// parse at a distance from the cause. A path containing "${" is refused outright by
// CheckDir instead of escaped, because core/config performs ${ENV_VAR} expansion and
// there is no spelling of a literal "${" that survives it.
func yamlEscape(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `"`, `\"`)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
