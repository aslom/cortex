# AGENTS.md — working on cortex-portable

Notes for an agent or a person picking this up. The design is in
[`docs/design.md`](docs/design.md) and what is actually built is in
[`docs/implementation-report.md`](docs/implementation-report.md); this file is the
working knowledge that is not obvious from either, and the rules that look like
preferences but are load-bearing.

## What this is, in one paragraph

A single binary that runs Cortex against your own agent traffic, writes only inside one
directory you approve, listens on loopback only, carries its own TLS-bridge CA, and
removes every trace with one command. It is **not a fork of cortex**: it imports
`github.com/rossoctl/cortex/core` as a dependency and re-implements the parts of
`cmd/cortex` and `cmd/agentop` that Go cannot import, because those are `package main`.
Issue: [rossoctl/cortex#1645](https://github.com/rossoctl/cortex/issues/1645).

## The four rules that are not negotiable

Break any of these and the project loses the thing that makes it worth having.

1. **No existing file of the cortex repository is modified.** Check it against the
   **recorded base commit**, from the repository root, and it must return nothing:

   ```sh
   git diff --diff-filter=MD --name-only "$(cat cortex-portable/.upstream-base)"
   ```

   **Do not check against `upstream/main`.** It has already caused a false alarm: upstream
   keeps committing, so *its* later changes to files nobody here has touched — three
   workflow files, last time — come back as differences. The commit this branch forked
   from is recorded in `.upstream-base` so that the question "did we change anything" has
   an answer that does not drift. The only thing added outside `cortex-portable/` is the
   release workflow, and that is checkable too:

   ```sh
   git diff --diff-filter=A --name-only "$(cat cortex-portable/.upstream-base)" \
     -- . ':(exclude)cortex-portable'
   # must print exactly: .github/workflows/cortex-portable-release.yml
   ```

   This is why the module sets `GOWORK=off` instead of adding itself to the repo's
   `go.work`, and why there is **no `replace` directive** — a test fails the build if
   `go.mod` gains one, because a replace would make the build depend on a local checkout
   and hide whether `core`'s exported API is still sufficient.

2. **`run` writes only inside the directory it printed and the user approved.** Three
   config keys are mandatory because core's defaults are all outside it:
   `cost_ledger.dir`, `session.archive.dir`, `memory.limit_mb`. A test loads the
   generated config and asserts every derived path is inside.

3. **`env`, `exec` and `export` write nothing, anywhere.** Held by three kinds of check,
   not by intent: `internal/clientenv` must not import **any** of the six packages that
   write (`go list -deps`), its source is scanned for 18 write calls with an **empty**
   allowlist, and a test fingerprints a decoy `$HOME` across a real `exec`.

   The six, each with its own named rule in `internal/guard`, because a list in a comment
   drifts and a failing test does not:

   | Package | What it writes |
   |---|---|
   | `internal/live` | the approved directory — config, trust files, descriptor, pid |
   | `internal/view` | the viewer's prefs, and the yank key's dump under `$HOME` |
   | `internal/nonoconf` | sample profiles, into the current directory |
   | `internal/childca` | a temp CA file for a child's lifetime |
   | `internal/release` | a staging directory, from the network |
   | `internal/updater` | **a binary**, wherever you keep it |

   The last two arrived with the merge in §7 of the design: while updating was a separate
   binary the Go toolchain gave this for free, and one binary gives that up. Do not add a
   seventh without adding its rule.

   `internal/childca` is the subtle one. `exec` needs the CA as a *file*, because every
   trust mechanism takes a path and none takes bytes, and in a sandbox that cannot read
   the server's trust directory the only source is the embedded copy — so something must
   write a temporary file. That write is deliberate and it lives in `cmd`, which passes
   the paths down as a `clientenv.Override`. The source scan would **not** have caught a
   migration into `clientenv`: a call to `childca.Materialise` contains no `os.Create` of
   its own, so the audit would pass while the guarantee quietly died. Hence the third
   import-graph rule.

4. **Everything listed in the approval prompt is everything that exists in the
   directory.** Add a file, add a line.

## Build and test

```sh
./scripts/local-build.sh                      # THIS machine: bin/cortex-portable
./scripts/local-build.sh v0.10.4-portable.7   # ...stamped as a version
./scripts/local-build.sh dev ~/bin/cp         # ...and written elsewhere
./scripts/release.sh                          # check + build 4 platforms. Pushes nothing
./scripts/release.sh --yes                    # ...then tag and push
make build / check / test-e2e / release       # the same, when make is really make
./scripts/demo.sh     # a guided walkthrough with a stub model endpoint
```

**Use the scripts, not `make`.** They need nothing exported and no `go` on `PATH`, work
from any directory, and set everything the Makefile exports — which is the point, because
running the `go build` line by hand went wrong three ways in one session: `GOWORK=off`
dropped, `CGO_ENABLED=0` dropped (which silently produces a binary whose `version` says
cgo **enabled**, unlike every release), and the tags passed as one shell word.

| | |
|---|---|
| `scripts/goenv.sh` | **sourced, not run.** Finds a toolchain and a usable module cache, exports what the Makefile exports. One copy, because two would drift silently |
| `scripts/local-build.sh` | host only, which is what the name says. Named `build.sh` once, which did not |
| `scripts/release.sh` | the whole release: upstream-version check, the five preconditions, gofmt/vet/tidy/tests, all four platforms with tarballs and checksums, then the plan. **Pushes only with `--yes`**, because pushing the tag publishes a release. `--watch` follows a build to its published assets, over plain `curl` |

`release.sh`'s local build is a **rehearsal** — CI rebuilds from the tag and that is what
ships. Building first means a wrong version or a missing platform shows up before the tag
exists, rather than leaving a tag with no release under it.

- **`GOWORK=off` is required** for every `go` command here. The Makefile exports it.
- **Build tags are required.** They live in `.build-tags`, read by the Makefile. A build
  with no tags registers no plugins and **rejects every config it is handed** — `version`
  says so rather than letting you find out at boot.
- **The e2e tests bind fixed ports** and skip, with a message, when something holds them.
  A skipped suite looks like a passing one in the summary line: check for `SKIP`.
- **`make` on macOS may be an Xcode shim, and in this sandbox it always is.** It fails
  with `xcode-select: error: unable to read data link at '/var/select/developer_dir'`
  before reading a line of the Makefile. `scripts/build.sh` exists for exactly this; for
  the check targets, run the `go` commands directly. Two details are easy to drop when
  doing that by hand:

  ```sh
  TAGS=(-tags "$(cat .build-tags)")          # an ARRAY -- see the zsh note below
  gofmt -l ./cmd ./internal ./test
  go vet "${TAGS[@]}" ./...
  go mod tidy -diff
  go test "${TAGS[@]}" -p 1 -count=1 ./...   # -p 1 because the e2e suite binds fixed ports
  ```

  `-p 1` is in the Makefile for a reason: without it the port-bound packages can run
  concurrently and take each other's ports. `-count=1` defeats the test cache, which
  otherwise reports `(cached)` for a package whose inputs you only *think* you changed.
- `make ca` regenerates the embedded CA. Read `scripts/gen-ca.sh` before you do:
  rotating it re-points every client configured against the old one, and every
  already-downloaded binary keeps the old one anyway.

## The things that have already gone wrong

Each of these cost real time. They are in the code as comments too, but they are the
list to read before changing anything nearby.

| Trap | What happens |
|---|---|
| **`context-guru` writes outside the directory** | Its SQLite state path is not configurable (`core/plugins/contextguru/statedb.go`): `~/.cortex`, or `os.UserCacheDir()` otherwise. It **fails open to memory**, so the write is silent either way. The config deliberately does not enable it, and a test asserts the plugin list |
| **Go never proxies a loopback host** | `golang.org/x/net/http/httpproxy`'s `useProxy` refuses, with no override — not `NO_PROXY`, not an empty one. A Go client aimed at a stub LLM on `127.0.0.1` connects **direct**, and the failure reads as `x509: certificate signed by unknown authority`, i.e. exactly like a broken bridge. `test/agentsim` honours `HTTPS_PROXY` itself for this reason |
| **Omitting `transparent_proxy_addr` does not remove that listener** | core's preset refills it with `:8082`, on every interface. The address is pinned and the `noRedirectInFront=true` argument to `ListenerPlan` is what stops the bind. A companion assertion checks the `false` case would plan a fifth listener, so the test cannot rot |
| **`cost_ledger.enabled: true` with no `dir:`** | Writes `~/.cortex/cost` on a machine that never installed Cortex. `LedgerEnabled` honours a key that is merely *present* and ignores the caller's default |
| **The forward proxy is configured by struct fields, not constructor args** | Nine `fpSrv.X = …` assignments with usable zero values. A tenth added upstream compiles here and silently loses a behaviour. The conformance test that would catch it is **not built** — this is the largest known gap |
| **`/v1/export` lags live traffic** | It serves the archive. Measured: three events in `/v1/sessions` immediately, in `/v1/export` ~20s later. A run that exports at once can legitimately get nothing |
| **`SSL_CERT_FILE` is inert on macOS for Go** | `crypto/x509`'s `root_unix.go` excludes darwin. A Go program wanting the bridge CA must load it in process, which `test/agentsim` does and documents |
| **The bridge tunnels Go clients on macOS** | By design upstream (`ClientTrust`), because a Go binary cannot be pointed at a CA file by environment there. Their requests are recorded as tunnels; bodies are not read |
| **`ps` sees nothing inside a macOS seatbelt sandbox** | Measured: `ps -A` prints no rows and `ps -p <pid>` answers `operation not permitted`, while the ports are plainly bound. An orphaned server held 47800–47804 invisibly and failed a neighbouring test. This is why `run` records `<dir>/cortex-portable.pid` — in a sandbox it is the only way to reach the process |
| **`/dev/fd/N` is not a private copy of the file on macOS** | It shares the parent's file description, offset included, so a child's **second** read returns 0 bytes. An unlinked temp file passed as `/dev/fd/N` looked like the perfect no-trace CA and is unusable; `childca` writes a real file and removes it. The regression test is named after the failure |
| **A case-insensitive filesystem makes two names one file** | macOS APFS is case-insensitive by default, so `<target>-old` and `<target>-OLD` are the SAME file: `os.Lstat` on the lower-case name finds the upper-case one and `os.Remove` deletes it. A `PruneKept` test asserting that a differently-cased neighbour survives therefore passes on Linux and fails here, which is a test measuring the environment rather than the behaviour. No code can tell the two apart; the test says so instead of asserting either way |
| **A release tag for the commit you are documenting may already exist** | Five statements were written saying the updater merge "ships in v0.10.4-portable.5" — and `.5` had already been tagged and released from the *previous* commit, with both binaries still in it. `git tag -l 'portable-v*' \| sort -V` before writing "from version N on", and remember the tag can be pushed between one session and the next |
| **The module cache can report a missing module that is NOT missing** | `no required module provides package github.com/go-jose/go-jose/v4; to add it: go get …` — while that module is in `go.mod` as an indirect requirement and in `go.sum`. Following the advice would edit `go.mod` to fix something else. Seen twice, from different causes: a `GOPATH` the seatbelt denies (downloads succeed, reads fail), and a developer's own readable cache that produced it with **no downloads at all** while a fresh cache at another path built the same tree cleanly. The second was never diagnosed — the cache was unreadable from the sandbox — and did not need to be: `scripts/build.sh` now prefers a cache beside the checkout and **prints which one it used**, so the build is reproducible and never silent about where its dependencies came from. Two sub-traps: a denied path makes `[ -d … ]` **false**, so a guard requiring it skips the case it exists for (test `mkdir -p && ls`); and the first run downloads ~50 modules, so "it downloaded things" is not evidence the cache works |
| **`/usr/bin/python3` is an Xcode shim as well** | So is `/usr/bin/git`, `/usr/bin/make` and `/bin/sh` — four of them. A script that reaches for `python3` to parse JSON works for whoever has Homebrew's and fails for everybody else, with the `xcode-select` error rather than anything about Python. `scripts/release.sh` uses `jq` when present (macOS ships it at `/usr/bin/jq`) and `sed` otherwise, and both branches are tested against the same captured response |
| **`gh` needs more than being installed** | The release hints used to print `gh run watch …` and failed three ways at once: `gh` must run **inside** the repository, needs `gh repo set-default` when there is more than one remote (this fork has `origin` and `upstream`), and looks a workflow up by its **display name**, so `--workflow 'cortex-portable release'` answered "could not find any workflows named". `release.sh --watch` uses the REST API over unauthenticated `curl` instead, addressing the workflow by its stable **file name** |
| **`/usr/bin/git` and `/bin/sh` are Xcode shims too** | The same `xcode-select` denial as `make`, and both bite indirectly. `go build` shells out to `git` to stamp VCS info, so a build with only `/usr/bin` on `PATH` fails with **`error obtaining VCS status: exit status 1`** — which says nothing about git being a shim. And a `#!/bin/sh` script cannot start at all, because `/bin/sh` resolves through `/private/var/select/sh`; every script here uses `#!/usr/bin/env bash`. `scripts/build.sh` passes `-buildvcs=false`, which is safe because nothing in this program reads `vcs.*` |
| **`release.Repo` is stamped by the workflow, not by the source** | The release build passes `-X …/internal/release.Repo=${{ github.repository }}`. A binary built locally resolves updates against the source default instead, so `update --check` from `make build` reports on whatever that constant says — not on your fork. It was on the updater's build only until the merge, which would have left the merged binary looking in the wrong place |
| **`os.Stdin.Stat()` cannot tell a terminal from `/dev/null`** | Both are character devices, so `ModeCharDevice` answers yes to `cmd < /dev/null` and the prompt is printed to nobody. Only an `ioctl` distinguishes them, and that means `x/term`, which `go mod tidy -diff` gates against. So do not *detect* an answerer — **observe whether an answer arrived**, which is what `ask()` returns |

## Layout, and why the boundaries exist

```
cmd/cortex-portable/     every subcommand (the list is help.go's subHelpOrder), flag
                         parsing, exit codes, and help.go's one flag table.
                         THE ONLY main package -- a guard test says so
internal/livenames/      names, five pinned ports, the descriptor, the pid file.
                         Stdlib only
internal/embedca/        the embedded CA + an in-memory tlsbridge.CASource
internal/live/           THE WRITER: dir checks, approval, config, trust files,
                         descriptor, pid file, relocation, rm, the daily update
                         check, and the live subset of main()
internal/clientenv/      WRITES NOTHING: discovery, identity checks, env, exec, export
internal/childca/        a temp CA file for a child's lifetime. WRITES, from cmd only
internal/view/           THE VIEWER: agentop's TUI. Writes, and says so
internal/release/        resolving, downloading and verifying a published release,
                         and listing what exists. WRITES (a staging dir)
internal/updater/        identifying a running instance and swapping a binary.
                         WRITES, outside the approved directory -- the widest
                         write here, and the reason `update` prints a plan
internal/version/        the version scheme and its ordering
internal/cliflags/       an unknown flag turned into a useful message
internal/stats/          opt-in anonymous counters. Nothing imports it yet.
                         The design is docs/telemetry-design.md (issue #2246);
                         it adds a WRITER and a network client, so read §8 of
                         that file -- it names the guard rules it needs -- before
                         wiring any of it up
internal/guard/          tests only: the structural guarantees
test/agentsim/           a simulated agent — reads only its environment
test/fakebin/            a stand-in binary, so a handoff can be proven
test/e2e/                a simulated LLM with its own CA, and the suite
```

The package split **is** the guarantee. `internal/clientenv` may import
`internal/livenames` (names and reads) and must never import any of the six writers in
rule 3. If the client half needs something from a writer, let the **command** call both
rather than letting one import the other.

## `run` can replace its own binary, which changes what you are testing

`run` checks for a newer official release at most once a day, stamped in
`<dir>/last-time-update-check`, and if it finds one it offers to install it, keeps the
old executable as `<self>-old`, and **`syscall.Exec`s the new one with the same
arguments**. One PID throughout, so the terminal and the signals carry over and the
shell keeps waiting on the same job. Two orderings in there are load-bearing:

- **The stamp is written BEFORE the network request**, not after a successful one.
  Otherwise a *declined* update loops — offer, decline, re-exec, offer — because the new
  process reaches the same check with the same answer. A test reads the stamp from inside
  the release resolver to hold this.
- **It never installs unattended.** `--yes` approves the *directory listing*; a CI job
  that agreed to a directory did not agree to have its executable replaced. `run --yes`
  prints a note and installs nothing, and `--no-update-check` skips even the request.

The check sits between setup and serve, which is why it can `exec` at all: nothing is
bound yet, so there is nothing to unwind. Replacing a **serving** instance is a different
problem — it holds five pinned ports — and that is `update --restart`'s job, run from
another shell, with the pid file.

**`update` is the same code, reached deliberately.** It was a second binary,
`cmd/cortex-portable-updater`, through v0.10.4-portable.5; the merge rationale is design.md
§7.2 and the short version is that a second executable meant a second version to keep
current, which was stale exactly once and needed the broken binary to fix itself. Both
paths share `internal/release` and `internal/updater`, so there is one implementation of
every decision and two ways in. If you are tempted to add a second main package, read
`TestThereIsExactlyOneCommandBinary` first — that is where the argument has to go.

Known wart, named rather than fixed: **`--yes` answers two different questions** (approve
this directory / approve replacing the binary). Splitting them is the obvious fix. It
also means an e2e test cannot reach an interactive update in a *fresh* directory, because
`live.Setup` wants a real terminal for the directory question and a pipe is not one; the
tests create the directory in a first run and reuse it.

## Things that look like they need upstream changes and do not

- **An in-memory CA.** `tlsbridge.CASource` is an exported *interface*, so twelve lines
  give a CA that never touches disk. `cmd/cortex` cannot do this, because its `main.go`
  loads the pair with `EnsureFileSource`.
- **The viewer.** `cmd/agentop` is `package main`, but `cmd/agentop/tui` is not, and the
  whole TUI is behind `tui.Run`. `RunOptions.Save` is a callback, and nil disables
  persistence, so the caller decides whether and where it writes.
- **Reading `core` at all.** It has no release tags; a pseudo-version from a commit
  resolves fine, and `core/go.mod` has no replace directives of its own.

## Things that genuinely do need upstream changes

1. `context-guru`: a path setting for its state DB. Blocks the token-savings story.
2. `script`: `SlotDir` hard-codes `~/.cortex/plugins` and rejects absolute paths.
3. `cpex`: needs cgo, which would end the single static cross-built binary.
4. The nine environment-variable names live in `cmd/agentop` (`package main`), so every
   consumer copies them. A `core/agentenv` would make it one derivation.

## Conventions

- **Comments explain *why*, including what was tried and rejected.** Several comments
  here are the only record of a trap above; do not trim them to make a diff smaller.
- **A test states an invariant, and its failure message says what to do.** Where a test
  encodes a deliberate difference from upstream (the omitted plugin), it subtracts that
  one thing so any *other* difference still fails.
- **Refusals name what was probed, where it looked, and the command that fixes it** —
  including why an installed Cortex is deliberately not used.
- **One table, read by both the help and the error.** `rm --help` once answered
  `unknown flag --help -- did you mean --help?`, because the flag was in the command's
  known list and its parser had no case for it: two literals, one of them a lie. Flags
  now live in `cmd/cortex-portable/help.go`'s `cmdFlags`, which both sides read, and a
  test walks every command's own `--help`. The path a developer uses is not the path a
  user takes, so the obvious spellings are the untested ones — `--version`, `-V`, `-v`
  and `version` all answer. (This said "in both binaries" until updating became a
  subcommand; `release.Executable` still tries `--version` as a fallback, because
  `update --to` can be pointed at a release that only knew the flag.)
- **A diagnostic that guesses is worse than one that quotes.** An empty `export` printed
  nothing at all while `clientenv.ExportLag`, written to explain exactly that, was
  referenced by nothing. If a refusal or an empty result has a known cause, print it.
- **Backticks cannot appear inside a backtick raw string.** This broke the build twice in
  one session, both times while quoting a command name in help text. Use the usage text's
  own quoting, or concatenate.
- `livenames.Self()` for commands meant for another shell (absolute);
  `livenames.SelfShort()` for the shell you are in (as typed). The binary is usually not
  on `PATH`, so printing a bare name produces `command not found` from our own advice.
- Commits: `git commit -s` (DCO), and `Assisted-By: Claude (Anthropic AI)
  <noreply@anthropic.com>` — never `Co-Authored-By`, per the cortex repo's own rule.

## Editing the documents

They have no compiler, which is the whole hazard: every code mistake here was caught by
`go build` or a test within seconds, and a documentation mistake is caught by somebody
reading it later. One has already happened — a slice between two anchors that were not in
document order deleted four sections of `docs/design.md`, and the line count went *up*,
so nothing looked wrong (report, finding i).

So: after any structural edit to a doc, compare the heading list before and after.

```sh
grep -n '^## ' docs/design.md        # before and after; diff them
```

Delete by matching the block you mean, never by slicing between two found positions
unless you have checked their order.

## Before claiming something works

The sandbox this was built in blocks several things, and each one has produced a false
conclusion at least once:

- `/dev/tty` — the viewer cannot render here. It reaches bubbletea's terminal setup and
  fails; that verifies wiring, not rendering.
- `lsof`, `pgrep`, `ps` — "nothing listens off loopback" is held by the listener-plan
  test, not by observation, and a process you started is **not** visible to `ps` here
  (traps table). Read `<dir>/cortex-portable.pid` instead, and stop with
  `kill -INT "$(cat <dir>/cortex-portable.pid)"`.
- `/tmp` — denied. `os.TempDir()` answers `$TMPDIR` first, which is why `childca` falls
  back to the live directory when the temp directory cannot be written.
- `~/.ssh` — commits cannot be SSH-signed here, so commit with
  `git -c commit.gpgsign=false commit -s`. Unsigned is accepted for this project; keep
  `-s`, which is the DCO sign-off and unrelated to cryptographic signing.
- **Process substitution is denied.** `diff <(a) <(b)` fails with
  `/dev/fd/11: Operation not permitted`, which reads like a `diff` problem and is not one.
  Write both sides to files under `.tmp/` and diff those. (Different cause from the
  `/dev/fd/N` row in the traps table, same surprise.)
- A running instance elsewhere holds 47800–47804, which **skips** the port-bound tests.

Say which of these applied. A summary line of `ok` next to a skipped suite is the easiest
way to mislead everybody, including yourself.

And two ways the shell itself has produced a wrong answer here:

- **`$?` after a pipe is the pipe's status**, not the command's. This has cost time three
  times in this project. Measure without pipes, or use `${pipestatus[1]}`.
- **zsh does not word-split an unquoted parameter expansion**, unlike bash. Hit four
  times now, most recently as `TAGS="-tags $(cat .build-tags)"; go vet $TAGS ./...`, which
  fails with **`flag provided but not defined: -tags include_plugin_…`** — an error that
  names the flag and never hints that the whole string arrived as one argument. Use an
  array: `TAGS=(-tags "$(cat .build-tags)")` then `"${TAGS[@]}"`. The first time, `$cmd
  $args` passed `"--latest --check"` as **one** argument and produced a convincing but
  entirely fake exit 2.

Finally: **two observations taken at different times are not a comparison.** `export` was
nearly reported as broken because the `curl` that "disproved" it ran after the archive had
flushed. If timing could explain a difference, remove the timing before drawing the
conclusion.
