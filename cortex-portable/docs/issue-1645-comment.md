## `cortex-portable` — a portable Cortex as a single binary

I've built a working take on this issue and would value feedback on the approach.

It is named after what a *portable application* is — runs without changing anything
else, leaves no trace, keeps its data in its own directory, and can be **copied between
machines with that state intact**. The last part is deliberate and took work; see below.

**`cortex-portable` is one binary you download and run.** No installer, no service,
no settings file, nothing in your home directory. It starts a Cortex, prints every path
it is about to create, asks, and then writes **one directory** where you chose. One
command removes every trace.

```sh
./cortex-portable run                  # one shell, in a directory you pick
~/dl/cortex-portable exec -- claude    # another shell, any directory
curl -s http://127.0.0.1:47801/v1/sessions
~/dl/cortex-portable export > run.ndjson   # content-free records, to keep
./cortex-portable rm                   # nothing left behind
```

### How it addresses the issue

- **Nothing is written outside the directory you approved** — not `~/.claude`, not
  `~/.cortex`, not `~/Library/Caches`, not your shell profile. The listing prints first,
  including under `--yes`, so a CI log shows what was created.
- **`env` and `exec` write nothing at all, anywhere** — checked rather than promised:
  the package that writes is not in their import graph (`go list -deps`), their source
  is scanned for any `os.WriteFile`/`Create`/`Mkdir` with an empty allowlist, and a test
  fingerprints a decoy `$HOME` across a real `exec` run.
- **Nothing to uninstall.** `rm` refuses unless it can prove it created the directory,
  and refuses while a server is still serving there.
- **@esnible's point about `--` holds**: `exec -- <anything>` is the interface, so
  `curl`, `python` or a test suite work exactly like `claude` or `bob`.
- **Loopback only**, `127.0.0.1:47800-47804` — clear of `--live-distribution`'s 47700s
  and an install's 47600s, so all three can run at once.

The one limit, stated wherever it is claimed: **it covers this binary, not the child.**
`exec -- claude` still lets `claude` write its own `~/.claude`.

### Features

- **Embedded TLS-bridge CA**, identical in every copy, so a README command works on
  anyone's laptop and a restart needs no agent reconfiguration. Its key is therefore
  **public** (the CN reads `DO NOT TRUST`) and **never written to disk** —
  `tlsbridge.CASource` is an exported interface, so it stays in the binary's read-only
  data. Useful consequence: a `config.yaml` copied out of the directory *cannot* work,
  rather than quietly serving real traffic with a published CA.
- **`exec`** runs one child with the proxy and CA variables, everything after `--`
  passed through untouched, child's exit status and signals relayed. **`env`** prints
  them for `eval`, or as JSON.
- **`--for claude|codex|opencode|bob|pi|any`** adds what is per-agent, including the two
  limits an environment cannot fix (Bob's `http.systemCertificates`, Pi's missing
  session header) — said out loud rather than left to be discovered.
- **Session API, usage and content-free export** on loopback: `/v1/sessions`,
  `/v1/usage`, `/v1/export`. `agentop observe|export --endpoint …` works against it if
  you have agentop, and is not needed if you don't.
- **The directory is portable.** core needs absolute paths for the cost ledger, the
  archive and the trust dir, so a copied directory would otherwise make the server write
  into the old location. The descriptor records that path, so a copy is *relocated*
  rather than refused: every occurrence is rewritten, and the result is loaded and
  validated — all three paths asserted inside the new directory — before anything is
  written. Copy it to a stick, another machine, an image; your history comes with it.
- **`export`** streams the archive as content-free NDJSON. No `--out` and no `--gzip`,
  refused by name with the reason: that package is the half of the program that writes
  nothing, and `> file` / `| gzip` already exist.
- **agentop's traffic viewer is built in**: `cortex-portable agentop observe`. Nothing
  to install — `cmd/agentop` is `package main` and cannot be imported, but
  `cmd/agentop/tui` is, and the whole viewer is reachable through `tui.Run`, so this is
  the real thing rather than a copy. Its preferences go inside the approved directory
  rather than `~/.cortex`; its yank key writes under `$HOME` and cannot be redirected,
  so that is disclosed before it starts.
- Self-ignoring directory (one `*` line), so `git status` says nothing about your
  prompts. Works with `$HOME` as the working directory, the normal shape in a sandbox.
- **Single static binary, CGO off**: 17–19 MB, for darwin/{arm64,amd64} and
  linux/{amd64,arm64}.

### Zero changes to this repository

It is a **separate module importing `github.com/rossoctl/cortex/core`** — not a fork,
and no `replace` directive. `core` resolves from outside by pseudo-version with no
release tags needed, and the live path builds with `CGO_ENABLED=0`.

That is meant literally and is checkable in one command: on the branch below,
`git diff --diff-filter=M upstream/main` returns **nothing**. Every file is new, under
one directory. It carries its own `go.mod` and sets `GOWORK=off` rather than joining the
repo's `go.work`, because adding itself there would have been an edit to an existing
file.

The cost is worth stating: `cmd/cortex` and `cmd/agentop` are `main` packages Go cannot
import, so the live subset of `main()` (~420 lines against 1,617) and agentop's env
derivation are re-implemented. The forward proxy is configured by **nine struct field
assignments** with usable zero values, so a tenth added here would go missing there
silently — next on my list is a conformance test that parses this repo's pinned
`main.go` and fails on any knob it has not considered.

### Two findings that may interest you anyway

1. **`core/plugins/contextguru`'s state DB path is not configurable**
   (`statedb.go`, `stateDBPath`): `~/.cortex` on a local install, `os.UserCacheDir()`
   otherwise, and it **fails open to memory**, so the write is silent. Since #2120 put
   context-guru in the built-in pipeline, any sandboxed or embedded use must disable the
   plugin to keep a write guarantee — and therefore cannot show the token savings. A
   path setting would fix it.
2. The nine environment-variable names live in `cmd/agentop` (`package main`), so every
   other consumer copies them. A small `core/agentenv` would make it one derivation.

### Keeping it current

`cortex-portable update` is built in, and `run` also offers an update at most once a day
without being asked. It resolves the newest release the way cortex's own installer does —
reading the tag off where `/releases/latest` redirects, *without* following it, because the
API allows 60 unauthenticated requests an hour per IP shared behind a NAT and exhausting it
is what broke the documented one-liner install — verifies the download against the
release's `checksums.txt`, replaces the binary by atomic rename, and keeps the old one
until the new one has proven it starts. `--restart` stops a running instance by SIGINT
(never SIGKILL by default: that discards up to a minute of cost-ledger history) and brings
it back in the same directory with the flags it was started with, which the descriptor
records for that purpose. `--list` shows what has been published and `--to VERSION`
installs any of it, including an older release.

This was a second binary in the tarball through `v0.10.4-portable.5`. One binary means one version to
keep current, and that is not housekeeping: the second one shipped broken in
`v0.10.4-portable.1` — it could not resolve a release at all — so fixing it required the
broken binary to update itself.

Two judgements borrowed from cortex's auto-update and worth keeping: a release is not
installed unattended until it is six hours old, so a bad one has a window in which nobody
has taken it; and a `dev` build is never ordered against a release, because guessing a
position for it is how an updater downgrades somebody's working tree.

Versions are the upstream version plus a mandatory counter — `v0.10.4-portable.1` — and
the counter is mandatory for a reason worth stating: semver ranks a prerelease *below* its
release, so with a bare `v0.10.4` as the first release, `v0.10.4-portable.2` would sort
below it and a stock semver comparison would refuse the update.

### Where it is

Branch **`cortex-live-distribution`** of my fork, in one directory:
<https://github.com/aslom/cortex/tree/cortex-live-distribution/cortex-portable>

`cortex-portable/docs/` has the design (including §0 on why "portable" rather than
"standalone" or "live distribution", and §6.6 answering all sixteen `agentop`
subcommands) and an implementation report that is explicit about what is *not* built.
`scripts/demo.sh` walks through the whole thing against a stub model endpoint, so it
needs no network and no API key.

It grew out of a `cortex --live-distribution` implementation of this issue *inside*
cortex — two flags on `cortex`, one on `agentop exec`, the embedded CA, the approval
prompt, the write audit, `--remove`. I have kept that as a patch rather than on this
branch, because a pair of flags cannot be added without editing `cmd/cortex/main.go`
and `cmd/agentop/cmd_exec.go`, and I wanted the shared branch to be purely additive.
Happy to open it as a PR if the in-cortex shape is the one you would rather have —
it is the same behaviour, reachable as `cortex --live-distribution` instead of a
second binary.

Tested end to end with a simulated agent and a simulated LLM (no network, no
credentials), asserting that the certificate the agent was served was minted by the
embedded CA — i.e. the traffic really was terminated and re-signed, not tunnelled — plus
a negative control that the same request fails without the proxy.

Also designed but not built, and listed with the rest in
`cortex-portable/docs/feature-comparison.md`: anonymous usage stats with first-run
consent (opt-**in**, unlike most tools, because this one's promise is that it writes
nothing you did not approve), a conformance test against this repo's `cmd/cortex/main.go`,
a two-sandbox seatbelt suite, and a handful of plugins and read-only subcommands.

Happy to split this differently, or to turn the two findings above into their own PRs if
they'd be welcome.
