# cortex-portable — implementation report

What was built from [`design.md`](design.md), what it was verified to do, what was left
out, and the five things the implementation found that the design got wrong or did not
know.

**Where it is:** this directory — a Go module, `github.com/aslom/cortex-portable`,
2226 lines of production code and 1832 lines of test and test harness, across 45 tests.

**Changes to existing files of `rossoctl/cortex`: zero.** The target was met, and it is
checkable in one command: `git diff --diff-filter=M upstream/main` on this branch
returns nothing. This whole directory is additive, which is why it carries its own
`go.mod` and sets `GOWORK=off` rather than joining the repo's `go.work`. `go.mod` requires
`github.com/rossoctl/cortex/core v0.0.0-20261130183232-d60597b04c83` and has **no
`replace` directive** — a test fails the build if one appears, because a replace would
make this depend on a local checkout and hide the one question the project exists to
keep asking.

---

## 1. Status at a glance

| Design section | State |
|---|---|
| §2 Zero changes upstream | **Done**, and verified by building |
| §3 One binary, two roles; the import-graph guarantee | **Done** |
| §4 Embedded CA, in memory, marked base64 | **Done** |
| §5 One directory, approval, refusals, loopback only | **Done** |
| §6.1–6.4 `run` / `env` / `exec` / `rm`, discovery, per-agent | **Done** |
| §6.5 `--isolate`, TUI, `--generate-ca` | **Not built** (out of scope in the design) |
| §7 `cortex-portable update` | **Built and proven against real GitHub releases.** Resolve, verify, replace, roll back, restart, `--list`, and `--to` any published release. A daily check in `run` offers one and never installs unattended. Merged from a second binary — see finding q |
| §8 release workflow | **Built**: `.github/workflows/cortex-portable-release.yml`, three jobs, 4-way matrix, caching, and a gate that fails the release if any existing upstream file is modified |
| Version scheme (`internal/version`) | **Built**: upstream version plus a mandatory `-portable.N` counter, ordered as a tuple |
| §6.7.1 `tool-prune` / `inference-router`, §6.7.3 `--export-dir`, §6.7.4 `egress_allow_hosts`, §6.7.5 `observe` | **Not built** — designed, ordered by value in §6.7 |
| §7 The two-sandbox seatbelt suite | **Not built** — replaced by a hermetic in-process suite; see §6 |
| §8 Build and release | **Done**; `make` itself unverified here, see §7 |
| §2.5 The upstream conformance test | **Not built** (T9) — the most important omission; see §5 |

---

## 2. What was built

```
cortex-portable/                        code  tests
  cmd/cortex-portable/                            THE ONLY main package
    main.go                            910        dispatch, run, env, exec, export, ca, rm
    update.go                          604        resolve, verify, replace, restart, list
    help.go                            328        one flag table, read by help AND errors
    nono.go                            219        sample nono sandbox profiles
    version.go                          90        read from debug.ReadBuildInfo, not a const
  internal/live/                      1785   1014 THE WRITER: the approved directory
    serve.go                           470        the live subset of cortex's main()
    setup.go                           427        approval, create, descriptor, pid
    selfupdate.go                      377        the daily check inside `run`
    dir.go                             189        Resolve, CheckDir refusals, Inspect
    config.go                          166        the config template
  internal/release/                    717    158 resolve, download, verify, extract, list
  internal/clientenv/                  633    321 WRITES NOTHING: discovery, env, exec, export
  internal/updater/                    492    148 identify a running instance, swap a binary
  internal/livenames/                  440    206 names, five pinned ports, descriptor, Find
  internal/nonoconf/                   372    329 the two nono profiles
  internal/version/                    261    154 the version scheme and its ordering
  internal/embedca/                    220    139 the embedded CA + in-memory CASource
    ca.crt.b64, ca.key.b64                         base64 under a required marker
  internal/stats/                      197      0 opt-in counters. Nothing imports it yet
  internal/childca/                    176    172 a temp CA file for a child's lifetime
  internal/view/                       137    101 THE VIEWER: agentop's TUI
  internal/cliflags/                    88     56 an unknown flag made useful
  internal/guard/                        0    377 (tests only) the structural guarantees
  test/e2e/                            148   1559 a simulated LLM with its own CA + the suite
  test/agentsim/                       157      0 a simulated agent: reads only its environment
  test/fakebin/                         37      0 a stand-in binary, so a handoff is provable
  scripts/gen-ca.sh, scripts/demo.sh              regenerate the CA; a guided walkthrough
  Makefile                                        build, release (4 platforms), check
                                    ------  -----
                                      7769   4299
```

**One main package, and a test says so.** Updating shipped as a second binary for four
releases and is `cortex-portable update` now; finding q has the cost of the split and what
replaced the guarantee the Go toolchain used to give for free.

`internal/live/serve.go` is the interesting file: it is cortex's `cmd/cortex/main.go`
reduced to the live path, 417 lines against 1,617, assembled entirely from `core/`
packages. What is absent is absent rather than disabled — no reverse proxy, no
transparent listener, no praxis, no supervisor, no mTLS/SPIFFE, no config hot-reload,
no session importers, and none of the three `$HOME` write paths (the plugin store, the
bundled price-list cache, the update check), which live in cortex's `cmd/` package and
are therefore never linked.

---

## 3. Verified behaviour

Everything below was executed. The end-to-end suite is hermetic — no network, no
credentials — and runs in about 7 seconds.

### The headline test: an agent reaching a simulated LLM through the proxy

`TestAgentReachesTheSimulatedLLMThroughTheProxy` does what was asked for: starts the
server in a fresh directory under `$TMPDIR`, then uses it **from a different
directory** through a simulated agent, against a simulated model endpoint.

| Component | What it is |
|---|---|
| The simulated LLM | `test/e2e/simllm.go`: an HTTPS server with its own freshly minted CA and a leaf for `localhost`, answering in the Anthropic Messages shape with real `usage` numbers, on an ephemeral port |
| The simulated agent | `test/agentsim/main.go`: a separate program that reads **only** its environment — no flags, no ports, no knowledge of cortex-portable — makes one HTTPS POST, and reports the status, the issuer of the certificate it was served, and the body |
| The run | `cortex-portable run --yes --bridge-port <llm> --upstream-ca <ca>` in `t.TempDir()`, then `cortex-portable exec -- agentsim <url>` from a second, unrelated `t.TempDir()` |

What it asserts, and why each one is there:

| Assertion | What it rules out |
|---|---|
| `proxy=http://127.0.0.1:47800` | the agent connecting direct, which would make everything else pass vacuously |
| `status=200`, body relayed, `model=sim-model-1` | an error page standing in for a real request/response pair |
| `issuer=cortex-portable PUBLIC TEST CA - DO NOT TRUST` | **the single assertion that proves TLS was terminated and re-signed** rather than tunnelled; without the bridge the issuer would be the model's own CA |
| the simulated LLM saw exactly 1 request, with `x-api-key` intact | the proxy swallowing it, or rewriting the agent's credentials |
| a negative control: the same agent, same bundle, no proxy variables, **must fail** | the 200 above having come from a direct connection |
| `/v1/sessions` holds it, under `agentsim-session`, host `localhost…` | the request passing through unrecorded, and the session header being ignored |
| exec said which directory it was recording into | silence about using a server found only by probing |
| a decoy `$HOME` and the agent's own directory are byte-identical before and after | `exec` writing anything |
| no file under the directory contains `PRIVATE KEY` | the signing CA reaching the disk |

The decoy `$HOME` is populated with the five files a real install writes
(`.claude/settings.json`, `.cortex/config.yaml`, `.cortex/agentop-config.yaml`,
`.codex/.env`, `.zshrc`) plus `Library/Caches/cortex/`, and compared by mode, size and
content. An empty `$HOME` would have passed a weaker test: what has to be shown is that
these files are not *changed*, not merely that nothing was created.

### The rest of the suite

| Test | Holds |
|---|---|
| `TestServerWritesOnlyItsOwnDirectory` | the working directory is fingerprinted around the run; only `.cortex-portable/**` may differ, and every file the approval listing promised is present |
| `TestEnvRefusesWhenNothingIsRunning` | exit 1 (not 2 — nothing is wrong with the command), and the message names the start command and says an installed Cortex is deliberately not used |
| `TestRemoveRefusesADirectoryItDoesNotOwn` | `rm` on a same-named directory with a stranger's file in it refuses, explains that there is no descriptor, and the file survives |
| `TestRunRefusesWhenThereIsNobodyToAsk` | no terminal and no `--yes` exits 2 and creates nothing |
| `TestClientPathCannotLinkTheWriter` | `go list -deps internal/clientenv` does not contain `internal/live` |
| `TestClientPathContainsNoWriteCall` | an AST scan of the client half for 18 write calls, allowlist empty |
| `TestTheEmbeddedCAIsReachableFromOnePlaceOnly` | only `live/setup.go` and `live/serve.go` import `internal/embedca` |
| `TestNoRawPEMFileIsCommitted`, `TestModuleHasNoReplaceDirective` | the storage form and the dependency boundary |
| `TestConfig_WritesNothingOutsideTheDirectory` | `cost_ledger.dir`, `session.archive.dir`, `tls_bridge.ca_dir` all absolute and inside; `memory.limit_mb` effective |
| `TestConfig_BindsNoTransparentListener` | the plan is exactly four loopback listeners — **plus a companion assertion that the `false` case would plan a fifth**, so the test cannot keep passing if the argument that stops the bind is dropped |
| `TestConfig_DoesNotEnableContextGuru` | the plugin list is exactly the three parsers (see §5) |
| `TestCheckDir_Refusals` | 15 rows: `$PWD` itself, `$HOME`, a parent of `$HOME`, `/`, a top-level directory, `~/.cortex` and inside it, `${`, a quote, a relative path — and the four cases that must be **allowed**, including the default when `$HOME` is the working directory (§5e) |
| `TestEmbeddedFilesCarryTheMarker`, `…CommonNameWarns`, `CheckValid_RefusesAnExpiredCA`, `TestCAHasYearsLeft`, `…RefusesTheWrongPEMType` | the CA's marking, its warning name, the expiry check cortex itself does not do, and the swapped-files guard |
| `TestDerive_*`, `TestApply_*`, `TestFind_*` | nine variables with the extend/replace split correct, per-agent notes present, an existing `HTTPS_PROXY` replaced rather than appended, and three refusals: an installed Cortex on 47600, a disabled bridge, a server serving another directory |

### Measured by hand, with the real binary

| | |
|---|---|
| Real HTTPS through the bridge to `api.anthropic.com` | **401** with a junk key — the full chain against a real provider |
| Request recorded | 3 events, `inferenceHost=api.anthropic.com`; with the simulated LLM, `promptTokens=11 completionTokens=7` read off the wire |
| SIGINT to process exit | **353 ms** |
| Files in the directory after a run | 7, listed below. No `tls.key`, no `tls.crt`, nothing matching `PRIVATE KEY` |
| `rm` | refused while serving; after Ctrl-C, removed the directory and left an empty parent |
| Binary size, stripped | 18 MB darwin/arm64, 19 MB darwin/amd64, 18 MB linux/amd64, 17 MB linux/arm64 |
| Cross-compile | all four built, `CGO_ENABLED=0`, Linux statically linked |

```
.cortex-portable/config.yaml
.cortex-portable/portable.json
.cortex-portable/.gitignore
.cortex-portable/trust/ca.crt
.cortex-portable/trust/bundle.crt
.cortex-portable/sessions/data/<hash>/session.json
.cortex-portable/sessions/data/<hash>/<ts>.jsonl.zst
```

---

## 4. The design claim that turned out to be free

§4.2 predicted that the in-memory CA — the thing cortex's own `--live-distribution`
branch cannot have without an upstream change — would cost nothing here, because
`tlsbridge.CASource` is an exported *interface*. It is twelve lines:

```go
type source struct{ cert *x509.Certificate; key crypto.Signer; pem []byte }
func (s source) Issuer() (*x509.Certificate, crypto.Signer) { return s.cert, s.key }
func (s source) CACertPEM() []byte                          { return s.pem }
```

`tlsbridge.EnsureFileSource` is never called, no `ca_source:` config sentinel is needed
(this binary's `main` supplies the source, and nothing else can), and the config stays
a plain, path-shaped, valid cortex config that any `/config` reader can consume. The
signing key exists in exactly one place on the machine: the binary's read-only data.

The consequence is the one that matters: **a `config.yaml` copied out of the directory
cannot be made to work.** There is no key on any path it names, so it fails to start
rather than coming up and serving real traffic with a published private key — which is
what the file-based version does.

---

## 5. Four things the implementation found

### a. `context-guru` writes outside the directory, and nothing can stop it

Found while writing the design, confirmed here. `core/plugins/contextguru/statedb.go`
keeps per-session state in SQLite at a path that is **not configurable**: `~/.cortex`
on a local install, `os.UserCacheDir()/cortex` otherwise — on macOS
`~/Library/Caches/cortex/context-guru-state.db`. It **fails open to memory**, so the
write is silent either way and its absence proves nothing.

cortex made that plugin part of its built-in pipeline in #2120, so "mirror the built-in
pipeline" and "write only inside one directory" are now in direct conflict. The
cortex-portable's pipeline is the three parsers and not `context-guru`;
`TestConfig_DoesNotEnableContextGuru` records the subtraction so that any *other*
difference still fails. **The cost is real and is not hidden: a cortex-portable run does not
exercise context compaction, so it does not show the token savings an install would.**

This is also the clearest argument for the design's §3.2: config, import graph and
fingerprint tests are all promises about code we control. Only a sandbox profile holds
against a dependency that writes somewhere new.

### b. Go's `net/http` never proxies a loopback host

This cost the most time and is worth recording for anyone writing a test like this.
`golang.org/x/net/http/httpproxy`'s `useProxy` refuses to proxy a **loopback** host
unconditionally — not overridable through `NO_PROXY`, not through an empty `NO_PROXY`.
The simulated LLM listens on `127.0.0.1`, so `http.ProxyFromEnvironment` connected
straight to it, and the failure presented as `x509: certificate signed by unknown
authority` — which reads exactly like a broken bridge when nothing was wrong with the
bridge at all. `curl` has no such bypass, which is why curl worked and Go did not, side
by side, against the same proxy.

`agentsim` therefore honours `HTTPS_PROXY` whenever it is set. That changes nothing
about what is tested — a real model endpoint is not loopback, so Go would proxy it
anyway — and the reason is written out in the file, because the next person to simulate
a local model will hit this.

### c. `--upstream-ca` and `--bridge-port` are not test hooks

The design's §7.5 assumed a hermetic test would need `tls_bridge.upstream_ca_bundle`.
It does, and two things followed. First, `tlsbridge.NewUpstreamClient` **appends** to
`x509.SystemCertPool`, so `--upstream-ca` extends rather than replaces and public
endpoints keep working — which makes it a genuine feature for a self-hosted model
server with a private CA, not a test affordance. Second, `tlsbridge.NewDecision`
defaults to ports **443 and 8443**, so a model server anywhere else is tunnelled
silently; `--bridge-port` is equally genuine. `upstream_insecure` is deliberately
*not* used anywhere: skipping verification would hide a bridge that re-originates TLS
incorrectly, which is part of what the test is for.

### d. The drift surface is real, and the test that would catch it is not written

§2.5 of the design priced zero-changes in drift: `cmd/cortex/main.go` changed 79 times
in 60 days, and the dangerous part is that the forward proxy is configured by **nine
struct field assignments**, not constructor arguments. `serve.go` sets six of them
(`SkipHosts`, `TLSBridge`, `Shared`, `ResponsesWebSockets`, `SessionIDHeaders`,
`ClientAffinity`) and deliberately leaves three (`EgressAllow`, `Processes`,
`ProjectOf`), with the reasons in comments.

**The conformance test that reads upstream's pinned `main.go` and fails on a tenth
field is the design's T9, and it is not built.** Until it is, a field cortex adds will
silently go missing here: it will still compile and these 45 tests will still pass.
That is the single largest gap in this report, and it should land before any `core`
version bump.

### e. Refusing to run in `$HOME` broke the sandbox case entirely

Reported after the first build, and it was two defects rather than one.

`CheckDir` refused the default `~/.cortex-portable` when the working directory was
`$HOME`, on the reasoning that a home directory is not a place for disposable state.
Under a sandbox, a container or a VM image **`$HOME` is the workspace** — so the advice
the refusal gave ("cd to a project directory") named a directory that does not exist,
and the tool could not be run at all:

```
aslom@m5 ~ % ./cortex-portable
cortex-portable: this is your home directory, so the default would be
/Users/aslom/sandbox/cortex-live-distribution2/.cortex-portable. ... cd to a project
directory, or pass --dir explicitly
```

Behind it was a second defect that would have bitten immediately afterwards:
`livenames.Find` stopped the descriptor walk **before** `$HOME`, so even with `run`
working there, `exec` from the same directory would not have found the descriptor. It
would have fallen back to probing the port and printed "no `.cortex-portable` was
found from here" — working, but with the directory-pinning identity check skipped and a
misleading note.

Fixed together: the refusal is gone (nothing about being inside `$HOME` weakens any
invariant — one named subdirectory, an approved listing, ownership proven before
deletion), and `Find` now stops **at** `$HOME` and looks there only when the walk
*started* there, which keeps a descriptor in `$HOME` from capturing projects below it.
The listing names the home case rather than letting it be a surprise, and the fixed
"Not your home directory" clause is dropped there instead of overclaiming. Verified end
to end with `HOME` and `$PWD` the same directory: approve, serve, `exec` from that same
`$HOME` (401 through the bridge, 3 events recorded, **no fallback note**), `rm`, nothing
left behind. Three new tests cover it.

### h. agentop's viewer is a library, so it could be embedded rather than required

The readme used to say "agentop is not part of this binary and is not needed", with
`curl` as the answer for anybody who wanted a viewer. That was an assumption about the
user — that they either had agentop or did not want a UI — and it was wrong: the whole
premise of this tool is that you have installed nothing.

`cmd/agentop` is `package main` and cannot be imported, but **`cmd/agentop/tui` is not**,
and the entire viewer is reachable through one exported function, `tui.Run(ctx,
RunOptions)`. So `cortex-portable agentop observe` is agentop's actual viewer — same
panes, same keys, same rendering — not a reimplementation that would drift from it in
exactly the ways a user notices. Cost: **3 MB** (18 → 21 MB) and one new module
dependency, `cmd/agentop`, pinned at the same commit as `core`.

Two findings in the embedding:

- **`RunOptions.Save` is a callback, and nil disables persistence.** The viewer therefore
  does not have to write at all, and when it does the caller decides where — which is how
  the preferences file lands at `<dir>/agentop-prefs.yaml`, inside the approved directory,
  instead of `~/.cortex/agentop-config.yaml`.
- **The yank key cannot be redirected.** `cmd/agentop/tui`'s `yankDir` is
  `os.UserHomeDir()` plus a fixed subdirectory, with no option, so pressing it writes the
  focused event as JSON under `$HOME`. It is a keypress rather than something the tool
  does on its own, and it is **disclosed** before the viewer starts rather than claimed
  away. It is the only thing in this program that writes outside the directory without a
  flag having been typed.

What is deliberately left off: the Kubernetes picker (no cluster), the pipeline editor
(it writes a config outside the directory), the installed-Cortex panes, and session-name
harvesting (it reads the agent's own transcripts out of `$HOME`; reading is not writing,
so this one is a choice rather than a constraint).

A fourth structural check came with it: `TestClientPathCannotLinkTheViewer` asserts
`internal/view` is absent from `internal/clientenv`'s closure. Without it, someone
reaching for `clientenv.Find` from the viewer would put a writer into the closure §3.1
proves write-free, and neither existing rule would have noticed.

### f. The directory was not portable, and the name was wrong because of it

The first build **refused** a directory whose descriptor named another path, on the
grounds that it looked like a copy of somebody else's instance. The refusal was correct
about the danger and wrong about the remedy.

The danger is real: core requires absolute paths for the cost ledger, the session archive
and the trust directory, so the generated config carries three of them, and a copied
directory still names the old place. Left alone, a server started in the new directory
would write its sessions and cost into the old one — silently, outside the directory the
user is standing in.

The remedy is to rewrite them, which the descriptor makes cheap because it *records* the
prefix rather than leaving it to be guessed. `Inspect` now returns `Move`,
`PlanRelocation` replaces every occurrence of the recorded path, and the result is loaded
and validated — with all three core paths asserted to be inside the new directory —
before anything is written. Textual prefix replacement rather than three field rewrites,
because the three fields are not necessarily all of them: a hand-added
`upstream_ca_bundle`, or a comment, or a key this version does not know about. Config is
written before descriptor, so a crash between them is self-healing.

`rm` was relaxed to match: a descriptor that parses in this schema is the proof of
authorship the guard is for, and the path it names is a different question. What is still
refused is a non-empty directory with **no** usable descriptor; a test states exactly
that, so relaxing one check did not relax the other.

Verified with a real `cp -R`, including a hand-added comment naming the old path, history
surviving the move, idempotency on a second run, and the refusal when a rewrite would put
a path outside the directory.

This is also what renamed the project. "Standalone" was the honest name while the
directory could not move; "portable" became accurate the moment it could, and §0 of the
design now sets the three candidate names against each other.

### g. `export` has no `--out`, and that is the guarantee shaping the CLI

`agentop export` has `--out FILE` and `--gzip`. This one has neither, and refuses them by
name with the reason rather than as unknown flags.

`internal/clientenv` is the half of the program that writes nothing at all, held by an
import-graph rule and an AST audit with an empty allowlist. An `--out` would be that
package writing a file at a path the user named, which means either moving `export` out
of it or deleting the rule that makes the guarantee checkable. `> records.ndjson` and
`| gzip` already exist, compose, and keep the write the user's own.

It is a small thing that illustrates the general one: where a guarantee and a convenience
collide here, the guarantee wins and the convenience is left to the shell.

---

## 6. What was not built, and why

| Not built | Why, and what it would take |
|---|---|
| **T9, the upstream conformance test** | §5d. Not a scope question — it should be next. `go.mod` can `require` `cmd/cortex` (a `main` module can be required, just not imported), and the test parses its `main.go` from the module cache. ~180 lines |
| **The two-sandbox seatbelt suite (§7)** | `sandbox-exec` is shimmed inside this environment and nesting silently no-ops, so the profiles could not be written against anything real. The hermetic in-process suite covers every assertion in the design's table except the two that need the kernel: "a path missed in a profile is refused" and "the agent cannot reach the internet directly" (which the negative control covers in a weaker form). The profiles in §7.3–7.4 of the design are still the right next step, on a developer machine or a CI runner |
| **`--export-dir` (§6.6)** | Second-release work. Everything it needs — `sessionexport.Walk`, the archive — is already imported. ~200 lines, plus the measured archive-lag constraint the design records |
| **`--isolate`, the TUI, `--generate-ca`** | Out of scope in the design, for the reasons it gives. The TUI additionally writes `~/.cortex/agentop-config.yaml`, which would put a writer into the closure `internal/guard` proves is write-free |
| **A session export or an `observe` command** | `curl http://127.0.0.1:47801/v1/sessions` is the honest answer for now, and the readme says so |

---

### i. A section reorder silently deleted four sections of the design

Recorded because it is the kind of failure that is invisible in a summary line.

Appending §6.6 and §6.7 put them at the END of `design.md`, after §10. A later tidy-up
computed "the text between the old §6.6 and the new §6.7" as a single slice and removed
it — which spanned §7 (test plan), §8 (build and release), §9 (implementation plan) and
§10 (open questions). Nothing failed: Markdown has no compiler, the file still rendered,
and the line count went *up* because the appended sections were longer than what was lost.
It surfaced only when a later edit could not find its anchor.

Recovered from a pre-rename copy of the document that happened to still exist at the
sandbox root, then brought forward: the rename applied, the old flag name removed, and the
sections renumbered to 8–11 to make room for §7.

Two lessons worth keeping:

- **A slice between two anchors assumes they are in document order.** They were not, and
  nothing checked. Delete by matching the block, or verify the heading list before and
  after.
- **Prose has no build.** Every code change here was caught by `go build`, `go vet` or a
  test within seconds. The only check on the documents was reading them, and the one
  mechanical check that would have caught this — compare `grep '^## '` before and after —
  costs nothing and was not being run.

### j. The updater was proven end to end, and four of its assumptions were wrong

`.1`, `.2` and `.3` were published from the workflow and the whole chain was exercised
against real GitHub, not a fake:

| | |
|---|---|
| resolution | `/releases/latest` → 302 → tag, read without following the redirect |
| ordering | `v0.10.4-portable.2` → `.3` reported as an update, exit 10 |
| the age rule | refused a release two minutes old; `--min-age 0` installed it |
| download | asset fetched, SHA-256 matched the published `checksums.txt` by hand |
| replace | atomic rename, old binary kept until the new one answered |
| self-update | replaced the running updater, kept `…-old-v0.10.4-portable.1`, which still runs. *Since removed with the second binary — finding q* |

Four assumptions failed in ways no local test could have shown, and each is a class:

1. **One HTTP client for two jobs.** Resolution must not follow redirects; downloads must.
   `--check` worked and every download failed with `HTTP 302`. The fake served assets
   directly, which is how it passed — *a fake easier than the real thing tests less than
   it appears to*. It now redirects, with a test guarding that it still does.
2. **A tag matching upstream's filters.** `v0.10.4-portable.1` matches `tags: ['v*']`, so
   it triggered cortex's whole release machinery and not the portable workflow. Hence the
   `portable-` prefix.
3. **A gate diffed against upstream HEAD** rather than the recorded base, so upstream's
   own later commits read as ours. `.upstream-base` fixed it.
4. **`release.Executable` ran `<binary> version`**, and the updater had only `--version`.
   It declared the freshly downloaded updater unrunnable and guessed at a `noexec` mount.
   Nothing was installed — the fail-safe worked — but self-update was impossible.

A fifth was a misdiagnosis of mine rather than a bug: a `--check` failure I attributed to
a stale binary and then to a leftover `HTTPS_PROXY` turned out, on the evidence, to be
GitHub's own CDN lag — `/releases` returned empty while both releases existed. The
durable fix was not a code change but making the error quote what it observed.

### k. "The client must read the server's trust files" was never true

The sandbox case came back a third time, and the third report was the one that found the
real mistake. `exec` in a seatbelt sandbox confined to one directory, server running
elsewhere: all five CA variables unset, note reading "permission denied", advice
`ca > ca.crt`. Accurate, and still wrong, because the requirement was **no new files in
that directory**. The user's question was the whole diagnosis: *why would I need to write
`ca.crt`? just use embedded `ca.crt` then call exec?*

Two statements had been welded together, and only the first is true:

1. Every mechanism for trusting a CA names a **file** — `NODE_EXTRA_CA_CERTS`,
   `SSL_CERT_FILE`, `CURL_CA_BUNDLE`, `REQUESTS_CA_BUNDLE`, `GIT_SSL_CAINFO`. None takes
   bytes. Claude Code is Node, so this is not negotiable.
2. Therefore the client must read the **server's** `trust/`. **No.** The CA is embedded
   and byte-identical in every copy of the binary. (1) says a file must exist; it says
   nothing about whose, where, or for how long.

Every earlier fix had improved the *message* about an unreadable directory — distinguishing
denied from missing, degrading instead of refusing, adding `ca` and `--ca-file`. All of it
was work on the symptom. The constraint had been treated as immovable without being
checked, which is the class of error worth naming: **a limitation inherited from an
implementation detail reads exactly like a limitation of the problem.**

**The clever mechanism failed, and measurement is the only reason that is known.** First
attempt: a temp file, `unlink`ed while keeping the fd, handed to the child as `/dev/fd/3`.
Nothing named in any directory, gone even on `kill -9`. On macOS:

```
read 1 ok: 71 bytes, starts "-----BEGIN CERTIFICATE-----"
read 2 ok: 0 bytes
```

Opening `/dev/fd/N` shares the parent's file description, **offset included**. A loader
that reads the CA once works; one that reads it twice gets an empty trust store and fails
every verification with no useful error. Shipping that would have produced a bug reported
as "TLS sometimes fails" and chased for days. `TestTheFileCanBeReadMoreThanOnce` is named
after it.

What shipped is dull and correct: `os.CreateTemp` in `$TMPDIR` (else `/tmp`, else the
current directory — **`/tmp` is denied in this very sandbox**, measured), 0600, removed
when the child exits. `exec` only; `env` prints paths a shell keeps, so a disappearing one
would be worse than an unset variable.

Verified against the real thing rather than a fixture — a cortex-portable running in
another sandbox whose `trust/` this process genuinely could not `ls`:

```
HTTP 401  via-proxy=1  ssl_verify=0
```

`ssl_verify=0` is OpenSSL confirming verification succeeded against the embedded CA; `401`
is Anthropic answering. The directory was empty before and after.

**The promise moved, and it is written down rather than glossed.** `exec` creates no file
in any directory you chose and nothing that outlives the command — weaker than "writes
nothing anywhere", which still holds whenever the server's files are readable. The
alternative was `exec` not working in a sandbox at all.

The guarantee stays structural, via a gap the existing audit could not see: the AST audit
over `clientenv` would **not** catch materialising moving into it, because
`childca.Materialise` contains no `os.Create` of its own. So the import graph carries it
(`TestTheWriterOfTransientFilesIsUnreachableFromTheClientPath`), mutation-checked by
pointing the rule at a package `clientenv` really does import and confirming it fails.

### l. Three CLI questions, each broken in the spelling people try first

Not one bug but a class, and the class is the finding: **the path a developer uses is not
the path a user takes, so the obvious spellings are the untested ones.** All three of these
were found by the user typing them, not by any test.

| typed | what happened |
|---|---|
| `cortex-portable --version` | `run: unknown flag --version` — the `version` subcommand worked, the flag reached `run` |
| `cortex-portable -V` | unknown flag, while `-v` worked |
| `cortex-portable rm --help` | **`unknown flag --help -- did you mean --help?`** |
| `cortex-portable run --help` | the full 85-line overview, identical to `--help` |
| `cortex-portable export` | documented nowhere in the ready banner, which recommended `agentop export` instead |

The `rm --help` one is the sharpest: `--help` was in its known-flag list and had no case in
its parser, so it rejected a flag its own error message advertised. Two separate literals
in different parts of one file. They are one map now, read by both the help and the error.

On `-V`: Python (`-V`/`-VV`), curl and every clap-based CLI use `-V` for version and leave
`-v` for *verbose*; GNU coreutils gives version no short form at all for the same reason.
All four spellings now answer — and that is not cosmetic, because `release.Executable`
verifies a download by running `<binary> version`, which is how a release that knew only
`--version` once declared itself unrunnable and blocked updating altogether. (Written when
there were two binaries that both had to agree about this; there is one now — finding q.)

**The test for it caught a panic on its first run**: bare `help` did `args[1:]` on a slice
the dispatch had already sliced. A crash in the one command a confused user reaches for.

**And the 80-column test failed for the right reason.** It first failed under `go test`,
where the self path is the build cache's — which looked like a test artifact and was not:
running the binary by absolute path is the *documented* way to use it from another shell,
so a 64-character self is the common case, and two of them on one line wrapped.

### m. "The client must read the server's trust files" — and `/dev/fd` could not fix it

Covered in finding k; recorded here as the second half, because the mechanism that failed
is the reusable lesson. An unlinked temp file passed as `/dev/fd/N` leaves nothing in any
directory and dies with the process — and on macOS it **shares the parent's file offset**,
so a child's second read returns zero bytes and its trust store is silently empty. A
loader that reads once works; one that reads twice fails every verification with no useful
error. Shipping it would have produced "TLS sometimes fails", chased for days.

`os.CreateTemp` + `defer Remove` is dull and correct. `TestTheFileCanBeReadMoreThanOnce` is
named after the failure and would pass trivially on any correct implementation — which is
the point: it fails on the clever one.

### n. A refusal is a poor default, three rewrites in

Updating a `dev` build refused to act, because a dev version cannot be ordered against a
release. The message was rewritten twice — first to name the version it
already knew, then to offer `--latest` so no string needed copying — and all three versions
still **refused by default**. The user's correction was the whole diagnosis: *make it always
want to update to the latest official version; if the current version is dev then ask, but
provide the option to do it.*

A dev build is the case where somebody most wants to land on a release. The original
caution was sound — a build from `main` can be newer, so installing may be a downgrade — so
it became a **disclosure and a question**, not a refusal. `--check` now answers exit 10
rather than 0, which was simply false for a dev build.

**And "is anybody there?" cannot be detected by `Stat`.** The first version guessed with
`os.Stdin.Stat()` and `os.ModeCharDevice`. Measured: `updater < /dev/null` printed the plan
and asked, because **`/dev/null` is a character device too**. Only an `ioctl` distinguishes
them, and that is a dependency this module does not have. So nothing is detected — `ask()`
reports whether an answer *arrived*, which needs no device test and is right for pipes,
closed stdin and `/dev/null` alike. EOF had been read as "no", printing *not approved* with
exit 0, as though somebody had considered the plan and declined it.

### o. `ps` is blind in a seatbelt sandbox, so the pid belongs on disk

The user's observation, and it was already biting this session. An orphaned test server
held 47800-47804 while `ps -A | grep cortex-portable` printed **nothing** and `ps -p <pid>`
answered *operation not permitted*. The ports are pinned, so a stray server is not
cosmetic: it blocked the next start, and it failed a neighbouring test with "something is
already listening".

The pid in `portable.json` was the only way to reach it. `<dir>/cortex-portable.pid` makes
that one command — `kill -INT "$(cat …)"` — printed in the ready banner, since the moment
somebody needs it they are not in a position to go looking. Written by `WriteDescriptor`
from the same `os.Getpid()` as the descriptor field (verified: both read 93355), removed on
clean shutdown, and trusted as a hint rather than proof — `Running` asks the port.

### p. My test leaked a daemon, and the harness hid two measurements from me

Three process-level mistakes in one feature, all mine.

1. **A test that hung for the full timeout and left a server running.** The unattended case
   calls `CombinedOutput()` on a process that goes on to serve. I had written the comment
   *"it is killed once the note has been seen"* and never killed it. It then failed the
   other test in the file. Now it reads until the note and signals; `stop()` waits for the
   ports to be released, because with pinned ports a test that moves on early breaks its
   neighbour.
2. **`$?` after a pipe reads the pipe's status.** Reported exit codes that were `tail`'s.
   Third time in this project.
3. **zsh does not word-split unquoted expansions.** `$U $args` passed `"--latest --check"`
   as one argument, so I measured exit 2 — a usage error — and briefly believed `--check`
   was broken.

The pattern across all three: *the harness is part of the measurement.* A reading taken
through a pipe, a shell idiom borrowed from bash, or a comment describing cleanup that the
code does not do, all produce confident numbers about something other than the thing under
test.

A fourth, same shape: I called `export` broken when it printed nothing, having compared it
against a `curl` that ran **after** it, once the archive had flushed. *Two observations
taken at different times are not a comparison.*

### q. Two binaries was one binary's worth of function and two versions' worth of risk

Updating shipped as a second executable, `cortex-portable-updater`, in the same tarball,
for five releases, `.1` through `.5`. The argument for it is in design.md §7.2 and it was
not silly: a
serving instance holds five pinned ports, so it must stop listening before a replacement
can bind, and a process that has exited cannot report that the restart failed. Something
outside has to hold that sequence.

**The error was in the next step.** "Something outside" is a *process*, not a *program*.
`cortex-portable update --restart` runs in its own process from its own shell, exactly as
the separate binary did; being built from the same source changes nothing about who holds
the sequence. The mechanical fact both depend on — renaming a running binary's file is
fine on Unix, because the process keeps its open inode — was already documented in the
separate binary's own comments.

What the split cost, in the order the costs showed up:

| | |
|---|---|
| a second version to keep current | the updater shipped in `v0.10.4-portable.1` could not resolve a release **at all**, so fixing it required the broken binary to update itself |
| `--self-update`, ~80 lines | existed *only* because there were two binaries, and had a weaker verification story: a server proves itself by answering `/healthz`, an updater can only be asked its version — which a broken build answers correctly |
| `--prune-old` | existed only because `--self-update` kept `-old-<version>` copies it could not safely delete |
| two answers to one question | `--check` had to report on both binaries, because "is anything out of date" means both. Having to know to ask twice is how a stale updater survives for months |
| a second name to discover | `cortex-portable update` is guessable; a second executable has to be told to you, and the tarball carried it either way |

Against that, merging costs one thing — a network path and a write outside the approved
directory now sit in the binary that makes the §5 guarantee — and `run`'s daily check had
already spent it. The merge put the whole of it in one place instead of splitting it
across a boundary that implied a separation the code no longer had.

**What the toolchain used to prove, a test now proves.** While they were separate
programs, no import graph could connect the update path to the half of the binary that
promises to write nothing. `internal/guard.TestTheUpdatePathIsUnreachableFromTheClientPath`
replaces that: `internal/clientenv` must not reach `internal/release` or
`internal/updater` through any import path. Neither existing rule would have caught it —
the other import-graph rules name packages by hand, and the AST audit reads only
`clientenv`'s own files, so a call to `updater.Replace` contains no `os.Rename` of its own
and would have passed while the guarantee quietly died. Mutation-checked: making
`clientenv` import `internal/updater` fails it by name.

**Three things the merge turned up that were not about the merge.**

1. **The release workflow stamped `release.Repo` on the updater only.** `-X
   $rpkg.Repo=${{ github.repository }}` tells a binary where it was published so a build
   from any fork looks for updates in the right place. It was never on the
   `cortex-portable` build, because that binary never resolved a release. Merging moved
   the resolution there, and without moving the ldflag `update` would have resolved
   against whatever the source happens to default to.
2. **`cortex-portable-updater`'s own `ask()` still had the `os.Stdin.Stat()` check** that
   `internal/live` had already removed — /dev/null is a character device too, so `Stat`
   cannot tell it from a terminal. Two copies of a subtle decision, and the second had not
   learned. It is one exported `live.AskYesNo` now, with the reason in its doc comment.
3. **A test named in a comment did not exist.** `TestUpdate_TwoReleases` explained that the
   fixture dates its releases in 2006, so the age rule is satisfied rather than exercised
   there, and pointed at `TestUpdater_RefusesWhenPublicationIsUnknown` for the absence
   case. There was no such test. It is written now, and it found that the age rule was
   gating *interactive* runs too — which contradicts the flag's own documented meaning
   ("before an **unattended** install takes it") and the comment sitting above it. The rule
   now applies where it says it applies.

## 7. Known limitations of this verification

Stated so nothing here is read as stronger than it is.

- **`make` was never run.** On this machine `make` is an Xcode shim and the sandbox
  blocks the developer directory, so even `make --version` fails. Every command the
  Makefile contains was run directly (`go build` for all four platforms, `gofmt`,
  `go vet`, `go mod tidy -diff`, `go test`) and all pass; the Makefile's own syntax is
  unexercised.
- **Only darwin/arm64 was executed.** The other three were compiled, not run. The one
  platform difference that matters is known and documented rather than tested: on
  Linux `SSL_CERT_FILE` works for Go programs and on macOS it is inert, which is why
  the bridge tunnels Go clients on macOS and why `agentsim` loads its CA in process.
- **`lsof` is blocked here**, so "nothing listens off loopback" is held by the listener
  plan test and the config rather than by an observation of the process. The seatbelt
  profile in the design is where that becomes a kernel-level fact.
- **The end-to-end tests bind fixed ports** (47800–47804) and skip, with a message,
  when something already holds them. They cannot run in parallel with each other; the
  Makefile uses `-p 1`. During the last rounds of this work a cortex-portable was
  running on this machine, so the port-bound tests **skipped** rather than ran; they
  were green before it started and the code they cover has not changed since, but a
  clean run on a free port block is the thing to do first in a fresh sandbox:
  `make test-e2e`.
- **`scripts/demo.sh` has not been executed end to end** for the same reason. Its shell
  parses (`bash -n`) and every command in it was run by hand at some point, but the
  script as a whole is unproven.
- **One real external call was made by hand**, not in the suite: `api.anthropic.com`
  with a junk key, returning 401. The suite itself touches no network.
- **`--prune-old` is untested against a release**, because the binary `--self-update`
  installs is `v0.10.4-portable.3`, which predates that flag. Proven only locally.
- **The embedded viewer was not seen rendering.** It launches, prints its notices and
  reaches bubbletea's terminal setup, then fails with `could not open a new TTY: open
  /dev/tty: device not configured` — this sandbox has no terminal. The wiring is
  therefore verified and the rendering is not; `cortex-portable agentop observe` in a
  real terminal is the first thing to try in a fresh sandbox.
- **`agentop` interop was verified, narrowly.** An `agentop` built from this checkout
  (`cmd/agentop`, `local` profile) ran `export --endpoint http://127.0.0.1:47801`
  against a running cortex-portable and returned well-formed content-free records —
  field names only were inspected, deliberately, rather than the operator's own session
  data. `agentop observe` was **not** run: it is an interactive TUI, and it writes
  `~/.cortex/agentop-config.yaml` unless pointed elsewhere with `--prefs`.
- **45 tests is not coverage.** `cmd/cortex-portable/main.go`'s flag parsing is
  exercised only through the end-to-end tests, and `serve.go`'s error paths (a failed
  ledger open, a failed archive open, a missing trust bundle) are warned-and-continued
  by design and are untested.

---

## 8. If this moves forward

In order:

1. **T9**, the conformance test (§5d). Everything else can wait; this cannot, because
   the drift starts accruing at the first `core` bump.
2. The **seatbelt suite** on a real machine, which turns three of this document's
   promises into kernel-enforced facts.
3. The two **upstream PRs** the design recommends (§2.6): a path setting for
   `context-guru`'s state DB, which would let the cortex-portable enable it and remove §5a
   entirely; and a shared `core/agentenv` holding the nine environment-variable names,
   which would delete the silent copy in `internal/clientenv`. Both are improvements to
   cortex on its own terms, and each deletes a named risk from this report.
4. `--export-dir`, then `--isolate`.

The five open questions in §10 of the design are all still open. The two that the
implementation now has an opinion about: the **47800 port block** worked cleanly
alongside everything else and should stay; and **`context-guru`'s absence** is a bigger
loss than it looked on paper, because it is the plugin that demonstrates the savings a
real install would deliver — which argues for making that upstream PR a blocker rather
than a follow-up.
