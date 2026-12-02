# What `cortex-portable` does not do

A feature-by-feature comparison with upstream `cortex` and `agentop`, and for each gap a
verdict on whether it could become an option here.

Verdicts used throughout:

| | |
|---|---|
| **Easy** | additive and write-free: a build tag, a config key or a flag |
| **With care** | doable, but it costs a design decision or weakens a stated guarantee unless scoped |
| **Blocked upstream** | needs a change in `rossoctl/cortex` first |
| **N/A** | meaningless in this shape, not merely unbuilt |

---

## Still not implemented, in one place

Everything below is named in the design; this is the short list so nobody has to assemble
it from three documents.

| Not built | Where it is designed | Cost |
|---|---|---|
| **Anonymous usage stats** — first-run consent, device id, counters, crash capture | §7 of this file, and `internal/stats` (consent record and device id exist; the prompt, the counters and the crash capture do not) | The design decisions are made (opt-**in**, everything inside the portable directory, re-ask only when the field set grows). What is missing is the wiring and, more importantly, somewhere to send to — see below |
| **A place to receive stats** | nothing yet | The open question. A collector means a server, a privacy policy and a host. The local-file-plus-explicit-send shape needs none of those and is the honest first step |

The full design is now written up in [`telemetry-design.md`](telemetry-design.md), against
[rossoctl/cortex#2246](https://github.com/rossoctl/cortex/issues/2246): three states rather
than a boolean (`off` / `local` / `shared`, with `local` the default), everything recorded
on disk from the first run so the consent prompt can *show* data rather than describe it,
flag names without values, buckets instead of counts and timestamps, a closed enumeration
of error causes instead of messages, and a send ledger that makes duplicates impossible
without retries. It also records what was taken from GitHub CLI's telemetry and what was
refused — their 1% default sampling and their opt-out default being the two main
refusals.
| **The upstream conformance test** | design §2.5 | The largest correctness gap: the forward proxy is configured by nine struct-field assignments with usable zero values, so a tenth added upstream compiles here and silently loses a behaviour |
| **The two-sandbox seatbelt suite** | design §8 | `sandbox-exec` is shimmed in the environment this was built in, so the profiles were never run against anything real |
| **`--export-dir`** | design §6.7.3 | The records live in the directory and `rm` deletes them; this is how a trial's measurements outlive it |
| **`tool-prune`, `inference-router`** | design §6.7.1 | Two build tags and two config entries. `tool-prune` also brings back a token-savings story, which `context-guru` cannot provide here |
| **`egress_allow_hosts`** | design §6.7.4 | One config key, and the only item that makes the tool *safer* rather than more capable |
| **`cost`, `pricing`, `pipeline` as subcommands** | design §6.7.2 | Formatted reads of endpoints already served; `curl` works today |
| **`--isolate`** (redirect the child's `$HOME`) | design §6.5 | Would extend the guarantee to the agent, at the cost of a config directory with none of the user's logins in it |
| **`--prune-old` proven against a release** | — | Works locally; the binary `--self-update` installs predates the flag |

Blocked upstream rather than unbuilt: `context-guru`'s unconfigurable state path,
`script`'s hard-coded `~/.cortex/plugins`, `cpex`'s cgo requirement, and the nine
environment-variable names living in `cmd/agentop`'s `main` package.

## What is already here

**The server:** the forward proxy, the TLS bridge, the plugin pipeline, the session store,
the session archive, the cost ledger, the usage aggregator, the session API, the
stats/`/config` endpoint, health, `pprof` on loopback, and the three parsers.

**The client:** `exec` with signal relay and exit-status passthrough, `env` for `eval` or
JSON, per-agent additions, server discovery with an identity check, `export`, and `rm`.

**The viewer:** `agentop observe` — agentop's own TUI, embedded.

**Updating:** `cortex-portable update` — resolve, verify, replace, roll back, restart,
list the published releases, and install any one of them by name. Plus a daily check
inside `run` that offers an update and never installs one unattended. Proven against real
GitHub releases, with a release workflow that publishes four platforms and refuses to ship
if any existing upstream file is modified.

And the directory itself is portable: copy or move it and its config is rewritten to
match.

---

## `cortex` the proxy

### Listeners and deployment shapes

| Missing | Why | Option here? |
|---|---|---|
| Reverse proxy (inbound) | A laptop trial has no inbound agent traffic to terminate | **N/A** — the config sets `roles: [forward]` on purpose |
| Transparent listener (iptables REDIRECT) | Nothing redirects traffic here; the address is pinned and never bound precisely so the preset cannot relocate it to `:8082` | **N/A** |
| Envoy `ext_proc` gRPC (`cmd/cortex-envoy`) | A sidecar shape | **N/A** |
| praxis mode (Rust `cortex-gateway`) | A second binary and a Rust workspace | **N/A** — defeats "one binary" |
| mTLS / SPIFFE | Needs a SPIRE agent and an SVID source | **N/A** on a laptop |
| Supervisor (`--supervise`), service install | There is nothing to install and nothing to keep running | **N/A** by design |

### Traffic handling

| Missing | Why | Option here? |
|---|---|---|
| `listener.egress_allow_hosts` (deny-by-default egress) | Not wired | **Easy** — one config key, write-free, and genuinely useful for a sandboxed trial: an off-list destination is refused 403 by name before any dial |
| `listener.egress_guard` (refuse private/loopback addresses) | Not wired | **Easy** — one config key. Note it would block the hermetic test's loopback stub |
| Process attribution (`fpSrv.Processes`, `ProjectOf`) | Deliberately left unset: it reads other processes' cwd through the kernel, which a sandbox cannot do | **With care** — `core/peerproc` is importable and write-free, but it fails in exactly the environments this tool targets, so it needs a graceful-degradation path |
| `listener.skip_hosts` | Supported by the config, defaulted empty | **Easy** — already reachable by editing `config.yaml` |
| Config hot-reload (`core/reloader`) | Not wired; the config is seconds old and disposable | **Easy** — `core/reloader` is importable. Low value, but it would let an edit to `config.yaml` take effect without a restart |
| Archive replay into the usage ring at boot | Not wired | **Easy** — `usage.Replay` is importable, and it would make `/v1/usage` show history across a restart instead of only the current run |

### Plugins — 3 of 20 are registered

Registered: `inference-parser`, `mcp-parser`, `a2a-parser`.

| Missing | What it does | Option here? |
|---|---|---|
| `tool-prune` | Drops unused tool definitions from the outbound manifest | **Easy** — no writes, no `$HOME`. Was in the live config until #2120 replaced it |
| `inference-router` | Routes each terminal to the server its API key selects | **Easy** — write-free, and arguably the most useful addition for a trial |
| `static-inject` | Injects fixed headers or body fields | **Easy** |
| `session-budget` | Per-session spend cap | **Easy** (the Redis driver is optional) |
| `litellm-budget-track` | Daily spend cap against LiteLLM | **Easy** — it writes a spend file, but the path is **configurable** (`SpendFile`), so it can point inside the directory |
| `opa`, `sparc`, `ibac` | Policy over tool calls and user intent | **Easy** to load, **N/A** in practice: they want a policy bundle, an IdP or inbound A2A traffic a laptop trial does not have |
| `jwt-validation`, `token-exchange`, `token-exchange-aiac`, `token-broker` | The zero-trust auth paths | **N/A** — they need Keycloak/SPIRE, credential files and a routes file |
| `lineage-telemetry` | OTLP spans over gRPC | **With care** — loadable, but it dials a collector, and requiring one to try Cortex is the opposite of this tool's point |
| `evolve` | Prompt evolution | **Easy** to load; untested here |
| `context-guru` | Context compaction — the token-savings story | **Blocked upstream.** Its SQLite state path is not configurable (`statedb.go`, `stateDBPath`): `~/.cortex` or `os.UserCacheDir()`, and it **fails open to memory**, so the write is silent. A path setting would unblock it |
| `script` | Python/shell plugins | **Blocked upstream.** `SlotDir` hard-codes `~/.cortex/plugins` as the root and rejects any absolute path, so there is nowhere inside this directory to put a script |
| `cpex` | CPEX FFI | **Blocked by cgo** — it is the one cgo dependency, so it would end the single static cross-built binary. A separate cgo variant could carry it |

### Everything else

| Missing | Option here? |
|---|---|
| Bundled price-list fetch (`~/.cortex/price-list.json`) | **With care** — the fetch itself is fine, but its cache is a `$HOME` write; it would need the cache pointed inside the directory. Rates from `config.yaml` already work |
| Accounting sink / OTLP metrics push | **Easy** to wire, **N/A** without a collector |
| `POST /v1/import`, `POST /v1/ingest` | **With care** — importers are importable and only *read* `$HOME`, which is not a write; the records would land in the archive inside the directory |
| Translation hub (Anthropic ↔ Responses ↔ Chat) | **Easy** — it is part of the listener and plugins already linked; untested here |

---

## `agentop`

Of 16 subcommands, this binary covers **three** — `exec`, `export` and `observe` — plus
`env`, which is `exec --print`. The viewer is the real one: agentop is not needed and is
not a second executable here.

| Missing | What it does | Option here? |
|---|---|---|
| `observe` (the TUI) | The traffic viewer | **HAVE IT** — `cortex-portable agentop observe`. `cmd/agentop/tui` is importable and the whole viewer is behind `tui.Run`, so this is agentop's real viewer, not a copy. It lives in `internal/view`, outside the write-free closure, and a fourth guard test keeps it there. Preferences go inside the approved directory; the yank key writes under `$HOME` and is disclosed because it cannot be redirected |
| `cost` | Spend by window/agent | **Easy** — a formatted read of `/v1/usage`, which is already served. ~80 lines, write-free |
| `pricing` | The rates in effect | **Easy** — a formatted read of the stats server's pricing handler, already served |
| `pipeline get` | The plugin pipeline in effect | **Easy** — `/v1/pipeline` is already served |
| `export` | Content-free NDJSON | **HAVE IT** — `cortex-portable export [--since D] [--session ID]`, to stdout. No `--out`/`--gzip`: that package writes nothing, and `> file` / `\| gzip` compose. `--export-dir` is still planned |
| `import` | Agent transcripts into the archive | **With care** — see `POST /v1/import` above |
| `tools scan` | Tool-definition costs, writes the prune list into a config | **Easy** — the scan is a read; writing the result into `config.yaml` is a write *inside* the directory, which is allowed |
| `server` | Which inference server new sessions use | **With care** — it edits the proxy config. Here it would be a `run --server URL` flag folded into the generated config, which is a write inside the directory |
| `script` | Install the shipped script plugins | **Blocked upstream** — same `~/.cortex/plugins` root as the plugin |
| `configure <agent>` | Writes an agent's settings file | **N/A by design** — the one thing this tool exists not to do. A `--print-settings` that emits the JSON for you to paste would be **Easy** and write-free |
| `setup`, `doctor`, `uninstall`, `update`, `service` | Install, diagnose, remove, upgrade, run as a service | **N/A** — there is no install to manage. A small `doctor` that checks *this* directory and the running server would be **Easy** and is arguably worth having |

---

## The four real blockers

Everything else is work; these need someone else to move first.

1. **`context-guru`'s state path.** Blocks the feature most likely to impress in a trial —
   the token savings — and the fix is a config key on the plugin.
2. **`script`'s `~/.cortex/plugins` root.** `SlotDir` rejects absolute paths, so there is
   no way to keep script plugins inside a disposable directory.
3. **`cpex` needs cgo.** Not a bug, a trade: one static cross-built binary, or CPEX.
4. **The nine env-var names live in `cmd/agentop` (`package main`).** Not a gap in
   features, a gap in sharing: every consumer copies them. A `core/agentenv` would make
   it one derivation, and would delete the copy in `internal/clientenv`.

## If I were picking next

In order of value per line of code:

1. **`tool-prune` and `inference-router`** — two build tags and two config entries.
2. **`cost`, `pricing`, `pipeline`, `export` as subcommands** — formatted reads of
   endpoints already served, all write-free, a few hundred lines together.
3. **`--export-dir`** — already designed, and it is what makes a trial's measurements
   outlive the directory.
4. **`egress_allow_hosts`** — one config key, and a real safety story for a sandbox.
5. ~~`observe`~~ — **done.** It was the biggest user-visible win, and it is the first
   thing here that can write outside the directory, so it came with a fourth structural
   test rather than a promise.
