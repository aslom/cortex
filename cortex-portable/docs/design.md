# cortex-portable — design

One binary that contains the parts of Cortex and agentop it needs, writes only inside
one directory you approve, listens only on loopback, carries its own certificates, and
hands an AI coding agent its environment — built with **zero changes to existing files
in `rossoctl/cortex`**.

**Status.** Every claim marked *verified* was executed against `rossoctl/cortex` at
`d60597b0` (2026-11-30) and its command and output are quoted. What was actually built,
what was measured and what is still missing is in
[`implementation-report.md`](implementation-report.md); where the two disagree, the
report is the current truth.

---

## 0. The name

It is **cortex-portable**. Two other names were in play — *standalone*, which this was
called until §5.6 landed, and *live distribution*, the in-repo original — and the
comparison is worth writing down, because each of the three is a different claim about
what the tool does and only one of them is the claim that matters.

### The term has a precise meaning

Wikipedia's definition of a *portable application* reads almost as a specification of
this program:

> A portable application (portable app), sometimes also called standalone software, is a
> computer program designed to operate **without changing other files or requiring other
> software to be installed**. In this way, it can be easily added to, run, and removed
> from any compatible computer **without setup or side-effects**. In practical terms, a
> portable application often stores user-created data and configuration settings **in the
> same directory it resides in**. This makes it easier to **transfer the program with the
> user's preferences and data between different computers.**

Every clause is a requirement this design carries: no installation, nothing outside one
directory changed, nothing to uninstall, state and config in that directory, and — since
§5.6 — the directory travels with you.

The precedent is the Windows ecosystem, where "portable" is both what vendors ship and
what users search for. **PortableApps.com** has distributed portable builds designed to
run from a USB stick since 2004 and maintains a directory of them; **Portapps** publishes
portable builds of common desktop applications. In that world the word means exactly the
two things above: no installer, and the app plus its settings move together. A reader who
has met a portable app on Windows already knows what to expect from this one, including
the part people find surprising — that you can copy the whole thing.

### The three candidates

| | What the name promises | Where it is right | Where it misleads |
|---|---|---|---|
| **standalone** | runs by itself: no runtime, no service, no dependencies | True, and cheap — it is one static binary with CGO off | Says nothing about the machine. A sidecar built from `cmd/cortex` is standalone too, and is the opposite of what this is. `core/tlsbridge` already uses the word for "standalone/demo use" of a generated CA, so it is taken |
| **live distribution** | boot it, use it, reboot, the machine is untouched | **The best metaphor of the three for the core promise.** A Linux live CD is the canonical "try it with no side effects", which is exactly what this offers, and it is where the idea came from | A live distro *replaces your session* and boots from removable media; this is one process running beside everything else. "Distribution" already means a packaged release, so "a cortex distribution" reads as "a build of cortex". Live media are ephemeral by default, while this deliberately keeps a directory of history. And it is long: `cortex --live-distribution` is 24 characters to type before any argument, `cortex-live-distribution` worse as a binary name |
| **portable** | no installation, no side-effects, **and it travels — binary and state together** | This is the property the whole design exists to provide, the one a reader has to be told about, and the one §5.6 made true. Short to type. Collides with nothing in this repository | Mildly overloaded in Go, where "portable" can mean cross-platform source. Context disambiguates: nobody reads "a portable app" as "it compiles elsewhere" |

### Why portable wins

The deciding argument is not aesthetics, it is that **the three names make different
promises, and portable makes the strongest one that is actually true.**

- *Standalone* is true of the binary and says nothing about its effect on your machine,
  which is the entire point.
- *Live distribution* describes the effect correctly — try it, nothing persists, nothing
  to undo — and was the right instinct. It fails on two counts: the metaphor imports a
  boot-from-media model that is not what happens, and the name is long enough that people
  shorten it, which means the project ends up with two names anyway.
- *Portable* covers both: no side-effects **and** "copy it anywhere". Before §5.6 that
  second half was false — the directory held absolute paths and refused to be moved — so
  "standalone" was the honest name at the time. Making the directory relocatable is what
  earned the rename, rather than the other way round.

The Linux connection is worth keeping even though the name is not: §1's contract is a
restatement of what a live CD gives you, and the approval prompt exists because a live
CD does not need one and a program running on your real machine does.

## 1. The brief, as a contract

| Requirement | How it is met | Where |
|---|---|---|
| One binary, `cortex-portable` | a single `main` with four subcommands | §6 |
| Cross-built: darwin/arm64, darwin/amd64, linux/amd64, linux/arm64 | `CGO_ENABLED=0`, static, no cpex — **verified** | §8 |
| Contains all the cortex and agentop code it needs | imports `core/…`; re-implements two `main` packages' live subset | §2 |
| Same behaviour as a real Cortex, on your own traffic | same pipeline, same bridge, same env contract | §5, §6 |
| Never writes outside the initial setup directory | one approved directory; four core write paths neutralised; a sandbox over the top | §5 |
| Listens on 127.0.0.1 only | config, listener plan, and the sandbox profile | §5.5 |
| Embedded certs and private key | `go:embed`, and an **in-memory** `CASource` | §4 |
| Easy way to run it in a directory | `cortex-portable run` in that directory | §6.1 |
| The directory is portable: copy or move it and it still runs | the config is rewritten from the path the descriptor records | §5.6 |
| Print env vars, or exec an agent | `env` (for `eval`) and `exec -- CMD` | §6.2, §6.3 |
| A UI, with nothing else installed | agentop's viewer is embedded: `agentop observe` | §6.7.5 |
| Keep the measurements after `rm` | `export`, content-free records to stdout | §6.7.2 |
| Zero changes to the cortex repo | achieved, with a named cost | §2.4, §2.5 |

---

## 2. The hard constraint: zero changes upstream

### 2.1 What "zero changes" can mean in Go

It means every line the cortex-portable needs is either in its own repository or reachable
through `require` + `import`. Go sets one boundary that no amount of design can move:

> **A `main` package cannot be imported.**

That single rule decides the whole shape of this project, because the two files that most
directly do what the cortex-portable must do — `cmd/cortex/main.go` (1617 lines) and
`cmd/agentop`'s exec and env code — are both `package main`. Nothing can import them, now
or ever, without an upstream change.

So the question is not "can we reuse cortex?" but "how much of what we need is in a
non-`main` package?". Measured:

```
$ # every non-main package under cmd/, i.e. everything there an outsider could import
apiclient  checklist  cluster  edit  money  servers  toolscan  tui  updatestatus
$ # main packages
cmd/cortex   cmd/agentop   cmd/cortex-envoy
```

### 2.2 Verified: `core` is importable from outside, with no tags and no release

`core` is a nested module (`github.com/rossoctl/cortex/core`) and the repository carries
**no `core/vX.Y.Z` tags** — only root `vX.Y.Z` ones, which do not name a submodule. That
looks like a blocker and is not: a nested module resolves by pseudo-version from a commit.

```
$ go get github.com/rossoctl/cortex/core@d60597b04c83a196a10fb19090d565c06a280584
go: downloading github.com/rossoctl/cortex/core v0.0.0-20261130183232-d60597b04c83
go: added github.com/rossoctl/cortex/core v0.0.0-20261130183232-d60597b04c83
```

`core/go.mod` has **no `replace` directives** (the ones in `cmd/*/go.mod` point at
`../../core` and are ignored outside their own module, as Go specifies), so nothing has to
be rewritten to consume it. `CLAUDE.md` already states that `core` is consumed outside
this repo and that removing exported API there is a cross-repo change — this design relies
on exactly that promise, and adds one more consumer to it.

`cmd/agentop` resolves the same way, which makes `cmd/agentop/tui` and
`cmd/agentop/apiclient` available too. §6.5 says why the TUI is still out of scope.

### 2.3 Verified: the live symbol set builds from outside, CGO off

A probe module in a scratch directory, requiring only `core` at the pseudo-version above,
referencing every symbol the live path needs, built with the `local` plugin profile's
tags:

```
$ go -C scripts/profile-tags run . local
include_plugin_a2aparser,include_plugin_contextguru,include_plugin_inferenceparser,
include_plugin_mcpparser,include_plugin_script,include_plugin_toolprune

$ CGO_ENABLED=0 go build -tags "$TAGS" -o probe .      # darwin/arm64
$ ./probe
ok bundle.crt
$ CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -tags "$TAGS" -o probe-linux-arm64 .
$ file probe-linux-arm64
ELF 64-bit LSB executable, ARM aarch64, statically linked
```

The symbols: `config.Load`, `config.ListenerPlan`, `config.ApplyPreset`,
`bootstrap.{InitLogging,ServeHealthServer,ServeStatServer,ServeHTTPServer}`,
`forwardproxy.NewServer`, `tlsbridge.{EnsureTrustBundle,NewMinter,NewTerminator,
NewEphemeralSource,FingerprintSHA256}`, `memstore.New`, `sessionapi.New`,
`archive.Open`, `ledger.New`, `pipeline.NewHolder`, `observe.StatServer`. All resolved.

`cmd/cortex/main.go` imports 36 `rossoctl` packages and **every one of them is
`core/…`** — no `cmd`-local package is in its import list. That is the strongest single
piece of evidence that the wiring is reproducible from outside: cortex's own proxy is
assembled entirely from importable parts.

### 2.4 The two gaps, and their true size

| Gap | Lives in | What the cortex-portable must write | Size |
|---|---|---|---|
| **The proxy wiring** — flags, config, listeners, bridge, store, archive, ledger, session API, stats, health, shutdown | `cmd/cortex` (`main`) | the *live subset* only: one forward proxy, session API, stats, health, bridge enabled. No reverse proxy, no transparent listener, no extproc, no praxis, no supervisor, no mTLS/SPIFFE, no hot-reload, no update check, no price-list fetch, no plugin store, no importers | ~350–450 lines |
| **The client half** — env derivation and child exec | `cmd/agentop` (`main`) | the four proxy spellings, `NODE_EXTRA_CA_CERTS`, the four bundle names, the per-agent additions, `exec` with signal relay and exit-status passthrough | ~250 lines |

The client half is worth looking at closely, because a comment in `cmd_exec.go` says
*"core owns that split"* and it is only half true. The **reasoning** is in core, next to
the bundle it describes (`tlsbridge.TrustBundleName`, and the long comment in
`core/tlsbridge/bundle.go` explaining extend-vs-replace and why `SSL_CERT_FILE` is inert
on macOS). The **names** are not:

```
cmd/agentop/cmd_claudecode.go:34:  envProxy   = "HTTPS_PROXY"
cmd/agentop/cmd_claudecode.go:35:  envCACerts = "NODE_EXTRA_CA_CERTS"
cmd/agentop/cmd_claudecode.go:359: var bundleKeys = []string{envSSLCert, envGitCA, envRequestsCA, envCurlCA}
cmd/agentop/cmd_exec.go:45:        var execProxyVars = []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"}
```

Nine string constants in `package main`. Re-declaring them is trivial and that is the
danger: it is a *silent* copy of a contract that is maintained elsewhere. §2.5 says what
to do about it.

### 2.5 The drift bill, measured — and the test that makes it loud

This is the cost of zero changes, and it should be read before the design is accepted.

```
$ git log --since='60 days ago' --oneline -- cmd/cortex/main.go | wc -l
79
```

`main.go` changed 79 times in 60 days. Most of that is irrelevant to a live subset. The
dangerous part is not the volume but the *shape* of the wiring:

```
$ grep -o 'fpSrv\.[A-Z][A-Za-z]* =' cmd/cortex/main.go | sort -u
fpSrv.ClientAffinity =  fpSrv.EgressAllow =  fpSrv.Processes =  fpSrv.ProjectOf =
fpSrv.ResponsesWebSockets =  fpSrv.SessionIDHeaders =  fpSrv.Shared =  fpSrv.SkipHosts =
fpSrv.TLSBridge =
```

Nine **struct field assignments**, not constructor arguments. When upstream adds a tenth —
as it did with `ResponsesWebSockets`, which is what makes Codex's WebSocket transport
parse — the cortex-portable keeps compiling, keeps passing its tests, and quietly loses a
behaviour. A zero-value field is indistinguishable from a deliberate choice. Eight
`sessionapi.With*` options have the same property.

The mitigation is a **conformance test in the cortex-portable repo that reads upstream's own
source** and fails when upstream grows a knob the cortex-portable has not considered:

- `go.mod` keeps a `require github.com/rossoctl/cortex/cmd/cortex <pinned>`. A module
  whose root package is `main` can be *required* even though it cannot be imported, so the
  pinned source lands in the module cache.
- The test parses `main.go` from that cache with `go/ast`, collects every
  `fpSrv.<Field> =` and `sessionapi.With<Name>(` it finds, and compares the set against a
  checked-in list with a reason per entry: *handled here*, *deliberately not applicable
  (cluster only)*, or *deliberately omitted (writes outside the directory — §5.4)*.
- A new name upstream fails the test with that name in the message. A bump of the pin is
  therefore a small, mechanical review rather than a hope.

This does not remove the drift. It converts it from silent behavioural divergence into a
failing test with a file and a line number, which is the most a zero-change design can do.

### 2.6 The honest alternative: four small upstream PRs

Zero is the target and it is achievable. It is worth writing down what it costs, so the
choice is informed rather than assumed:

| If upstream added | cortex-portable deletes | Lines upstream |
|---|---|---|
| `tlsbridge.NewStaticSource(certPEM, keyPEM) (CASource, error)` | ~15 lines (but see §4.2 — this one is already free) | ~20 |
| `core/agentenv`: the nine env names and the per-agent sets, which `cmd/agentop` then calls | ~120 lines, and the silent-copy risk in §2.4 | ~150, mostly moved |
| `cortexrun.Serve(cfg, opts)` — the live subset of `main()` as a library | ~400 lines, and most of §2.5 | ~450, mostly moved |
| `contextguru`: a path setting for its state DB | one omitted plugin (§5.4) | ~15 |

The second and fourth are small, are improvements to cortex on their own terms (a shared
derivation cannot disagree with itself; an unconfigurable write path is a bug in any
embedded use), and would each delete a named risk from this document. The third is a
refactor of a hot file and should not be attempted as a side effect of this project.

**Recommendation:** build at zero, ship, and then propose the second and fourth as
standalone PRs with this document as their motivation. Do not block on them.

---

## 3. One binary, two roles

### 3.1 What weakens, said plainly

The #1645 design's central move was to split the promise by *process*: `cortex` writes,
`agentop` cannot, and "cannot" was enforced by an AST audit over `agentop`'s source with
an empty allowlist. One binary appears to destroy that argument, because the binary
obviously writes.

It does not, and the reason is worth being precise about: **the guarantee was always
per-process, not per-executable.** `cortex-portable exec -- claude` is its own process
with its own lifetime; that it was started from the same file as the server is irrelevant
to what it touches. What is lost is only the *structural* guarantee that came free from
two modules — that the client code could not even link a writer.

That is recovered with an import-graph rule instead of a module boundary:

- `internal/live/` owns every write: directory creation, approval, config, trust files,
  descriptor, removal.
- `internal/clientenv/` owns discovery, env derivation and exec. It may import
  `internal/livenames` (strings, ports, descriptor *decoding*) and must not import
  `internal/live`.
- A test runs `go list -deps ./internal/clientenv` and fails if `internal/live` appears
  in the closure. The dependency is structural, so it cannot be waived by a comment.
- Inside that closure, the #1645 AST audit still applies: no `os.WriteFile`, `Create`,
  `OpenFile`, `Mkdir*`, `Remove*`, `Rename`, `Chmod`, `Symlink`, `Truncate`, `WriteString`
  — with an empty allowlist, so a future write must be argued for.
- And the fingerprint test from #1645 carries over unchanged: a decoy `$HOME` populated
  with the five files an install would have written, fingerprinted with mode, size and
  content hash across a real `exec` run, plus the live directory, which only the server
  may touch.

Two of these three checks are *stronger* than what two binaries gave, because the
import-graph rule is checked by the toolchain rather than by a source scan.

### 3.2 And the sandbox is the backstop

§7's sandbox is not only a test harness. A seatbelt profile that permits writes under one
subpath is the only mechanism in this document that holds against code the cortex-portable does
not control — a future `core` package, or a plugin, that writes somewhere new. §5.4 is a
real example of exactly that, found while writing this document. The design's layers are:
config (what we ask for), import graph and audit (what we link), fingerprint tests (what
we observe), and sandbox (what the kernel permits). Only the last one is not a promise.

---

## 4. The certificates

### 4.1 Embedded, and why — in brief

The TLS bridge terminates and re-signs agent traffic, so it needs a CA **private key**
before the first request, and the agent must trust it. Three ways to get one:

| Option | What the agent must do | What a second shell must do |
|---|---|---|
| Ephemeral, new per run | re-point after every restart | wait, then read a path |
| Generated per machine | point at a machine-specific path | read the running proxy's config |
| **Fixed, built into the binary** | **point at identical bytes, always** | **nothing** |

The first two are what `core/tlsbridge` already offers and they are right for an install
and for a cluster. Both assume a setup step. This binary's whole purpose is not having
one. Identical bytes everywhere are also what makes `env` (§6.2) possible with no server
round trip for the CA, and what makes a README command work unmodified on a colleague's
laptop.

The key therefore ships inside a published binary and is **public by construction**.
Anyone holding the binary can mint a certificate for any host a process trusting this CA
will accept. This is not a leak to rotate; it is the mechanism. Four bounds:

1. **The Common Name says so**, in words, so it is recognisable on sight in a trust store:
   `cortex-portable PUBLIC TEST CA - DO NOT TRUST`. Never the generated CA's
   `authbridge-tls-bridge-ca` — a public CA and a machine's own must never be confusable.
2. **Only an opted-in process trusts it**, for one process lifetime. Nothing is added to
   any system trust store; the proxy binds loopback only.
3. **The key is never written to disk** (§4.2), so no `cp`, `tar` or backup can carry it
   into a real deployment.
4. **20 years of validity, not 20 days.** A short life shortens no exposure window — the
   key is public the day it ships — and costs a great deal: `tlsbridge` does not renew a
   CA it was told not to generate, and it validates `IsCA`, key usage and the key match
   but **not** the dates, so an expired CA loads silently and mints leaves every client
   rejects. The standalone checks the expiry itself at startup and refuses with one
   sentence ("update cortex-portable"), and a test fails a year ahead of time.

### 4.2 In memory, not on disk — and here it is free

`cmd/cortex` writes `tls.crt` and `tls.key` into its CA directory, because `main.go`
loads the pair with `tlsbridge.EnsureFileSource(caDir, false)`. An in-repo version of
this idea therefore needed either a key on disk or an upstream change plus a
`ca_source:` config sentinel to say the key was elsewhere.

**The standalone gets it for nothing**, because `CASource` is an exported *interface*:

```go
// core/tlsbridge/ca.go
type CASource interface {
    Issuer() (cert *x509.Certificate, key crypto.Signer)
    CACertPEM() []byte
}
```

So the cortex-portable implements it in a dozen lines over its own embedded PEM and hands the
result to `tlsbridge.NewMinter`. `EnsureFileSource` is never called; there is no file to
point it at; no sentinel value is needed in any config, because the cortex-portable's `main`
supplies the source and nothing else can. The signing key exists in exactly one place on
the machine: the binary's read-only data.

This is the one place where **the cortex-portable can be stricter than the cortex branch can**,
and it removes that design's worst failure mode outright. With a key on disk, copying
`config.yaml` into `~/.cortex/` or a ConfigMap *works* — a real deployment comes up
terminating TLS with a published private key, and nothing warns anybody, because from the
loader's point of view it was pointed at a valid CA and loaded it. With no key anywhere,
that copy cannot work. Fail-closed by construction rather than by a check someone has to
remember to write.

Because there is no `ca_source` sentinel, the cortex-portable's `config.yaml` keeps a header
saying in words what the file is and that its CA is public — the first thing anyone
copying it reads — and the config remains a plain, path-shaped, valid cortex config that
any `/config` reader can consume (§6.4 depends on that).

### 4.3 What must be on disk on the SERVER side, and why it cannot be less

| File | Why |
|---|---|
| `trust/ca.crt` | **An agent is handed a path, never bytes.** `NODE_EXTRA_CA_CERTS` names a file; no mechanism passes a certificate to a child in memory. It is a public certificate, which is what a trust directory is for. |
| `trust/bundle.crt` | **It cannot be embedded**: it is the bridge CA plus *this machine's* platform roots (334 KB where measured, different on the next machine). `tlsbridge.EnsureTrustBundle(dir)` builds it at startup by reading `ca.crt` from that same directory — **verified** at `core/tlsbridge/bundle.go:114`. It is mandatory, not a convenience: `SSL_CERT_FILE`, `CURL_CA_BUNDLE`, `REQUESTS_CA_BUNDLE` and `GIT_SSL_CAINFO` *replace* a tool's trust store, so aiming them at a bare `ca.crt` leaves the agent trusting the bridge and nothing else, and every host the bridge does not terminate fails. |

The directory is `trust/`, not `ca/`: a directory called `ca` claims an authority lives
there, and this one holds two public files.

That table is about the server. The client side was assumed to follow from it for longer
than it should have been, and it does not.

### 4.3.1 The client needs no file of the server's at all

**Symptom.** In a macOS seatbelt sandbox confined to one directory, with a
cortex-portable running elsewhere, `exec` printed the proxy variables and left all five
CA variables unset. Its note said "permission denied" and suggested `ca > ca.crt` —
accurate, and still the wrong answer, because the user's requirement was a directory with
**no new files in it**.

**Why it was wrong.** Two things had been run together:

1. *Every mechanism for trusting a CA names a file, and none takes bytes.* True, checked:
   `NODE_EXTRA_CA_CERTS`, `SSL_CERT_FILE`, `CURL_CA_BUNDLE`, `REQUESTS_CA_BUNDLE`,
   `GIT_SSL_CAINFO` — all paths. Claude Code is Node, so this is not negotiable.
2. *Therefore the client must read the server's `trust/`.* **False.** The CA is
   **embedded** and byte-identical in every copy of the binary (§4.1). Needing the
   *server's* copy was an accident of implementation. (1) demands that a file exist; it
   says nothing about which directory, who wrote it, or how long it lives.

**The mechanism that was tried first, and rejected on measurement.** A temp file,
written, then `unlink`ed while keeping the fd, passed to the child as `ExtraFiles[0]` with
the path `/dev/fd/3`. It is the appealing answer: the inode has no name from the moment it
is created, so nothing is "created" as the filesystem sees it, and it vanishes even on
`kill -9`.

Measured on macOS, it is unsafe:

```
read 1 ok: 71 bytes, starts "-----BEGIN CERTIFICATE-----"
read 2 ok: 0 bytes, starts "\x00\x00..."
```

Opening `/dev/fd/N` does not create an independent file description — it shares the
parent's, **offset included**. A loader that reads a CA file once works; one that reads it
twice gets an **empty trust store** and fails every verification, intermittently and with
no useful error. That is a worse failure than the problem it solves, and it is precisely
the kind a clever mechanism hides until production.

**What is implemented.** `internal/childca`: `os.CreateTemp`, mode 0600, removed as soon
as the child exits. Each `open()` gets its own offset, which is the one property that
matters. `TestTheFileCanBeReadMoreThanOnce` is named after the failure above and would
pass trivially on any correct implementation — which is the point, since it fails on the
clever one.

| | |
|---|---|
| **Where** | `$TMPDIR`, else `/tmp` (`os.TempDir()`). If both are denied — and **`/tmp` is denied in the sandbox this was built for**, measured: `mkdir /tmp/go-build…: operation not permitted` — it falls back to the directory it is running in. Nothing survives the command either way. |
| **When** | Only when all three hold: the caller can accept a transient file, the server's own files are unreadable, and the user did not name their own with `--ca-file`. The normal case touches none of this and still writes nothing at all. |
| **`exec` vs `env`** | `exec` only. `env` prints paths for a shell to keep — `eval "$(… env)"` outlives the process — so a disappearing path would be worse than an unset variable. `env` says so and names `ca > ca.crt`. |
| **Bundle** | Built in memory as embedded CA + this machine's roots from the first readable platform bundle. With no readable roots, `BundlePath` is empty and the four *replacing* variables stay unset, so unbridged HTTPS keeps working rather than everything failing. |

**The promise this bends, stated exactly rather than quietly.** `exec` creates **no file
in any directory you chose, and nothing that outlives the command**. That is weaker than
the "writes nothing anywhere" which still holds whenever the server's trust files are
readable. The alternative was `exec` not working in a sandbox at all.

**It stays structural.** `internal/clientenv` must not reach `internal/childca`: the AST
audit over `clientenv` would *not* catch the migration, because a call to
`childca.Materialise` contains no `os.Create` of its own. So the import graph carries it —
`TestTheWriterOfTransientFilesIsUnreachableFromTheClientPath` — and materialising lives in
`cmd`, which passes the paths in as `clientenv.Override`.

**Verified end to end, against a real server in another sandbox** whose `trust/` this
process genuinely could not read (`ls`: *Operation not permitted*), from an empty
directory:

```
$ ../cortex-portable exec -- curl -w '%{http_code} verify=%{ssl_verify_result}' \
      https://api.anthropic.com/v1/models
HTTP 401  via-proxy=1  ssl_verify=0
```

`ssl_verify=0` is OpenSSL reporting verification **succeeded**; `401` is Anthropic itself
answering. Directory still empty afterwards, and no `cortex-portable-*.crt` anywhere.

### 4.4 How the material is stored in the cortex-portable repo

`internal/embedca/ca.crt.b64` and `ca.key.b64`: base64 of the PEM, under a header of
comment lines stating that the material is public test material and not a secret, and
printing its own `base64 -d` command. Nothing is concealed. The reason is that a PEM
private key in a source tree means one thing to every reader and every scanner that meets
it — a credential that escaped — and a file that announces otherwise is cheaper than a
finding triaged at every clone. The marking is **load-bearing**: the loader refuses a file
that does not carry the marker, so an edit that strips the explanation cannot leave a bare
key behind. `*.key` and `*.pem` therefore stay absolute in `.gitignore`, with no
exception. (This is the storage form already implemented on the cortex branch; it carries
over unchanged, including `scripts/gen-ca.sh` and its tests for a missing marker, a
swapped pair, and any raw PEM reappearing in the directory.)

---

## 5. The directory, and "never writes outside it"

### 5.1 Setup, approval, and what is created

`cortex-portable run` resolves `./.cortex-portable/` (0700), prints **every path it
will create**, and asks. `y`/`yes` proceeds; anything else prints *not approved; nothing
was created* and exits 0 — the user was asked and said no, which is success. A non-TTY
without `--yes` exits 2 (*stdin is not a terminal, so there is nobody to ask*), because
auto-approving on a pipe is the thing this mode exists not to do. The listing prints even
under `--yes`, so a CI log shows what was created.

The refusals that make `rm` safe are a named, table-tested function: the resolved
directory equals `$PWD`; is `$HOME` or contains it; is `/` or its parent is `/`; is
`~/.cortex` or inside it; or the path contains `${`, `"`, `\` or a newline — `config.Load` performs `${ENV_VAR}` expansion and the
template writes the path into YAML, so both would fail at a distance.

| Path | Mode | Contents |
|---|---|---|
| `config.yaml` | 0600 | the live config, with a header saying what it is |
| `trust/ca.crt`, `trust/bundle.crt` | 0644 | §4.3. **No `tls.key`, no `tls.crt`.** |
| `sessions/` | 0700 | session archive — raw prompts and completions |
| `cost/` | 0700 | cost ledger |
| `portable.json` | 0600 | descriptor: dir, pid, version, addresses, trust dir |
| `.gitignore` | 0644 | one `*` line |

**A directory inside `$HOME` is allowed**, including the default `~/.cortex-portable`
from running the tool in `~`. An earlier version of this design refused that, reasoning
that a home directory is not a place for disposable state. That was wrong, and a sandbox
is where it is most obviously wrong: in a sandbox, a container or a VM image **`$HOME`
is the workspace**, so "cd to a project directory" names a directory that does not
exist and the refusal leaves the user with nowhere to run at all. Nothing about being
inside `$HOME` weakens the guarantee — one named subdirectory, an approved listing, and
`rm` proving ownership through the descriptor all hold there exactly as they do under
`/tmp`. What a home directory does deserve is to be said out loud, so the listing names
it, and the fixed "not your home directory" clause is dropped there rather than
overclaiming.

The descriptor walk has to match: `Find` stops **at** `$HOME` rather than before it, and
looks for a descriptor there only when the walk *started* there. Both halves matter — a
descriptor in `$HOME` must not be found from a project below it, or one stray directory
would capture every project on the machine, but when `$HOME` is itself the working
directory its descriptor is the right one and the only one.

The descriptor is written **before** boot, so a failed start still leaves a directory `rm`
can prove it owns — that proof is what makes an `os.RemoveAll` of a `$PWD`-derived path
defensible. The `.gitignore` holds a comment and `*`, which ignores every file in the
directory *including itself*, so `git status` says nothing and `git add -A` cannot commit
the session history. The repository's own `.gitignore` is never touched: that would be a
write outside the approved directory.

### 5.2 The exact property, since `config.Load` needs a file

`config.Load(path)` is the only entry point into the config — **verified**: there is no
exported `Parse([]byte)` or `Decode`. So "writes nothing at all" is not achievable, and
the honest claim is the one the design can defend:

> The `run` process writes **only** inside the directory it printed and you approved.
> The `env` and `exec` processes write **nothing, anywhere**.

### 5.3 Three config keys that are mandatory here

Each one is a write outside the directory if omitted:

| Key | Value | Why mandatory |
|---|---|---|
| `cost_ledger.dir` | `<dir>/cost`, absolute | `cost_ledger.enabled: true` with no `dir:` writes to `~/.cortex/cost` — on a machine that never installed Cortex. `LedgerEnabled` honours a *present* key and ignores the default, and the path then falls through to `defaultCortexDir()`. |
| `session.archive.dir` | `<dir>/sessions`, absolute | off entirely without it outside `~/.cortex`; with it, history survives a restart |
| `memory.limit_mb` | `2048` | `MemoryLimitBytes(localInstall=false)` returns 0 otherwise |

Both directories must be absolute: the validators refuse relative paths.

### 5.4 One plugin writes outside the directory with no way to stop it

This was found while writing this document, and it is the clearest argument for §3.2.

`context-guru` keeps per-session state in SQLite. The path is **not configurable** —
`core/plugins/contextguru/statedb.go`:

```go
func stateDBPath(local bool) (string, error) {
    if local { return filepath.Join(home, ".cortex", stateDBFileName), nil }
    dir, err := os.UserCacheDir()            // macOS: ~/Library/Caches
    return filepath.Join(dir, "cortex", stateDBFileName), nil
}
```

A cortex-portable instance is not a local install, so the plugin would write
`~/Library/Caches/cortex/context-guru-state.db` on the first turn. Worse, it **fails open**
— with one WARN it keeps the state in memory — so the write is silent either way and its
absence proves nothing.

Upstream made `context-guru` part of the built-in pipeline in #2120 (replacing
`tool-prune`), so "mirror the built-in pipeline" and "write only inside the directory" are
now in direct conflict. The resolution, in both designs:

- The standalone's pipeline is the three parsers (`inference-parser`, `mcp-parser`,
  `a2a-parser`) and **not** `context-guru`.
- The divergence is recorded as a subtraction in the drift test (§2.5), not waived, so any
  *other* difference still fails.
- The cost is stated rather than hidden: a standalone trial does not exercise context
  compaction and therefore does not show the token savings an install would.
- Closing it is the fourth PR in §2.6 — a path setting on the plugin.

Three write paths that §2.4 removes for free are worth noting as the other side of this
ledger: the plugin store (`~/.cortex/plugin-state.json`), the bundled price-list cache
(`~/.cortex/price-list.json`) and the update trigger all live in `cmd/cortex`, so the
standalone does not merely disable them — it never links them.

### 5.5 Loopback only, in three independent places

1. **Config**: every address is `127.0.0.1:…`, and `listener.bind_loopback_only: true`.
2. **The listener plan**: `config.ListenerPlan(cfg, noRedirectInFront=true)`. This matters
   more than it looks. `ApplyPreset` defaults `transparent_proxy_addr` to `:8082` for the
   forward role, so **omitting the key does not remove that listener, it relocates it** to
   every interface on a port real dev servers use. The address is pinned and the plan
   argument is what stops the bind; a test asserts exactly four listeners, with a
   companion asserting the `false` case *would* bind a fifth, so a dropped argument is
   detectable.
3. **The sandbox profile**: `network-bind` is allowed for four `localhost:` ports and
   nothing else (§7.3).

Ports **47800–47804** — forward proxy, session API, stats, transparent (pinned, never
bound), health — two hundred clear of an install's 47600s and a hundred clear of the
47700s an in-repo variant would have used, so they can all run at once and a port in
`lsof` names which one it belongs to. One constant if review prefers to share the 47700 block.

---

### 5.6 The directory is portable: copy it, move it, run it

This is the section the name comes from (§0), and it was a reversal: the first version of
this program **refused** a directory whose descriptor named a different path, on the
grounds that it looked like a copy of somebody else's instance.

That was safe and unhelpful. A single binary plus a disposable directory are exactly the
things people copy — onto a stick, into a container image, to another machine — and
refusing left them with a directory they could neither run nor delete.

**The problem is real, though, and it is why the refusal existed.** core requires
ABSOLUTE paths for the cost ledger, the session archive and the trust directory
(`costLedgerDir` and `SessionArchiveConfig.Validate` reject relative ones), so the
generated config carries three of them. Copy the directory and all three still name the
old place: a server started in the new directory would read this config and write its
sessions and cost somewhere else entirely — silently, and outside the directory the user
is standing in, which is the one promise this tool makes.

So the directory is relocatable instead, and the descriptor is what makes that cheap:

| Field | Job |
|---|---|
| `dir` | the directory **the config's paths currently point at** — not "where this file is". It is the exact prefix to replace, recorded rather than guessed |
| `originalDir` | where it was first created; never changes. Used for nothing, there because it is the first question anybody asks of a directory that has travelled |
| `movedFrom`, `moveCount`, `movedAt` | diagnostics. A directory that has moved five times is worth knowing about when its archive looks odd |

On `run`, a descriptor naming another path is `Move`, not `Refuse`. `PlanRelocation`
then reads the config, replaces every occurrence of `dir` with the new path, and —
before writing anything — **loads and validates the result** and asserts that
`cost_ledger.dir`, `session.archive.dir` and `tls_bridge.ca_dir` all land inside the new
directory. A rewrite that would point anywhere else is refused with the reason, and
nothing is written.

**Why a textual prefix replacement rather than rewriting three fields.** Because the
three fields are not necessarily all of them: a user may hand-add
`tls_bridge.upstream_ca_bundle`, or a comment naming the path, or a key this version does
not know about. Replacing the recorded prefix catches every occurrence uniformly, where a
field-by-field rewrite leaves the rest pointing at a directory that may no longer exist.
It also keeps the user's own edits, which matters because the config is written once and
never regenerated.

The write order is config first, then descriptor. A crash between them leaves a config
that is correct for this directory and a descriptor still naming the old one, so the next
run plans a relocation whose prefix is absent, finds nothing to replace, validates the
already-correct paths and continues. The other order would leave a descriptor claiming a
rewrite that had not happened, which is the failure that cannot be recovered
automatically.

Two things travel without help. `trust/ca.crt` is the embedded CA, identical in every
copy, so an agent configured against the original keeps working against the copy with no
reconfiguration. `trust/bundle.crt` is machine-specific — that CA plus *this* machine's
platform roots — and `EnsureTrustBundle` compares content at every start and rewrites it
only when it differs, so a directory carried to another machine heals itself on first run.

`rm` was relaxed to match. A descriptor that parses, in this schema, is the proof of
authorship the guard is for; the path it names is a different question, and refusing to
delete a copy was the same unhelpfulness in the other direction. It now says what it
noticed — *this directory records that its config was written for X; it has been copied
or moved, so that other directory is not affected* — and deletes the one it was pointed
at.

What is still refused, unchanged: a non-empty directory with **no** usable descriptor.
Relaxing the path check must not relax the authorship check, and a test states exactly
that.

### 5.7 The pid file, and why the process table is not enough

`<dir>/cortex-portable.pid` holds the running server's process id, one line.

The descriptor already carries the PID, so this looks redundant. It is not, because of
where this runs. **Inside a macOS seatbelt sandbox a process cannot see processes outside
it**, so "find the server and stop it" has no answer from the process table. Measured
here, while a server held all five ports:

```
$ ps -A -o pid,comm | grep cortex-portable
(nothing)
$ ps -p 93355
operation not permitted
$ cat .cortex-portable/cortex-portable.pid
93355
```

An orphaned test server held 47800-47804 with `ps` showing not one cortex-portable, and
the pid recorded on disk was the only way to reach it. The ports are pinned, so a stray
server is not a cosmetic problem: it blocks the next start outright.

| | |
|---|---|
| **Written** | by `WriteDescriptor`, from the same function and the same `os.Getpid()` as the descriptor's `PID` field. One place recording one fact, because two places are how they come to disagree — verified: both read 93355 |
| **Removed** | on clean shutdown. A file naming a dead process, or worse a pid the OS has since reused, misleads more than no file does |
| **Trusted** | as a hint, never as proof. `Running` asks the *port*, which is the only thing that answers "is something serving here?" |
| **Named** | `cortex-portable.pid`, not `.pid`: greppable, says what it belongs to if seen on its own, and a second dotfile inside a dot-directory is a file people stop seeing |

The ready banner prints the command, because the moment somebody needs this they are not
in a position to go looking:

```
  From another shell, or a sandbox where ps cannot see this process:

      kill -INT "$(cat /path/to/.cortex-portable/cortex-portable.pid)"
```

## 6. The command surface

Subcommands, not flags. Adding this to `cortex` would have meant a flag per job, because
`cortex` is a server binary that has to stay one. This binary is deliberately **three**
things — a server, a client, and a viewer — and a verb says which one you are invoking.

    run                      the server: one directory, after it asks
    env                      the variables, for eval or as JSON
    exec -- CMD              one child through the proxy
    export                   the archive as content-free records, to stdout
    ca                       the embedded bridge CA, to stdout
    agentop observe          agentop's viewer, built in (also: observe)
    nono                     sample nono sandbox profiles for both halves
    update                   replace this binary with a published release (§7)
    rm                       delete the directory
    version                  this build, and the upstream Cortex it carries

The roles matter beyond tidiness, and they are what the write contract is written
against: `run` writes inside one approved directory, `env`/`exec`/`export`/`ca` write
nothing at all anywhere, the viewer writes only what §6.7.5 describes, and `nono` and
`update` write **outside** the approved directory — the sample profiles where you asked
for them, the binary where you keep it. Those last two are the only commands here that
do, and each prints every path before it touches one. Each role is a separate package,
and the boundaries between them are asserted by tests rather than observed by convention
(§3.1).

### 6.1 `run` — the server

```sh
cortex-portable run                        # here, in ./.cortex-portable/, foreground
cortex-portable run --dir /tmp/eval --yes  # elsewhere, unattended
cortex-portable run --export-dir ./records # keep the records after rm (§6.6)
cortex-portable rm                         # delete the directory, once ownership is proven
```

`run` is the default with no subcommand, so a bare `cortex-portable` in a directory does
the obvious thing. Startup order is the design: resolve and check the path → probe for a
standalone already serving here (if so, say *already running, use it from another shell*
and exit 0, which makes the command safe in a README or an alias) → **probe the four ports
to be bound** → decide reuse-vs-create → print the listing and ask → write. The port
pre-probe matters because a clash discovered later would exit *after* the directory was
created.

Ctrl-C returns immediately: a foreground process gets a 1-second shutdown budget and no
drain, because one open SSE stream against a 15-second deadline makes the keystroke look
broken. The directory is left intact and the stopped banner names both the restart command
and `rm`.

`rm` refuses (exit 1) when the directory does not exist, has no descriptor (*was not
created by cortex-portable* — the guard against deleting a directory we did not create),
the descriptor names another path, the schema is unknown, or **a server is still serving
there** (removing the CA from under a running bridge fails every in-flight agent with no
explanation). Then it prints the path and asks, symmetrically with creation.

### 6.2 `env` — print the variables

```sh
cortex-portable env                             # shell-quoted export lines
eval "$(cortex-portable env)"                   # apply to this shell
cortex-portable env --for bob                   # plus what Bob needs, said plainly
cortex-portable env --format json               # for a script
```

Writes nothing. It requires a running server and refuses with the same message and exit
code as `exec` when there is none — `bundle.crt` exists only after the proxy has started,
so an environment printed earlier would name a file that is not there.

### 6.3 `exec` — run an agent

```sh
cortex-portable exec -- claude
cortex-portable exec -- bob
cortex-portable exec --for codex -- codex
cortex-portable exec -- curl -sv https://api.anthropic.com/v1/messages
```

Everything after `--` is passed through exactly as typed and never parsed, so the
command's own flags need no escaping. Exit status is the child's (127 not found,
128+signum killed), so it is safe in a pipeline or a Makefile. Keyboard signals reach the
child through the shared process group; a signal aimed at the parent — `timeout 30 …`, a
CI runner — is relayed, so the child is never orphaned holding an injected environment.

**The guarantee's limit is stated wherever it is claimed:** it covers this binary, not the
child. `exec -- claude` still lets `claude` write its own `~/.claude`. §6.5 is what can be
done about that, and what it costs.

**In a sandbox that cannot read the server's directory**, `exec` uses the **embedded** CA
rather than the server's copy — byte-identical, so nothing is lost — in a temporary file
that exists for the child's lifetime only. No file is created in your directory. §4.3.1
has the mechanism, the `/dev/fd` variant that was rejected on measurement, and the exact
wording of the promise that bends.

### 6.4 Discovery, and no silent fallback

`env` and `exec` are separate processes, possibly in another shell or another sandbox, so
they must *find* the server: walk up from `$PWD` for `portable.json` (stopping before
`$HOME` and before `/`), probe the stats port with a 400 ms dial, read `/config`, then
require `listener.forward_proxy_addr == 127.0.0.1:47800` **and** an enabled TLS bridge;
with a descriptor, additionally require the server's `ca_dir` to be the `trust/` directory
inside it, so a standalone started for another project cannot quietly record this shell's
session. This costs no new server surface at all — `/config` is a documented contract
(`docs/proxy-contract.md`) that already carries `listener.forward_proxy_addr`,
`tls_bridge.mode` and `tls_bridge.ca_dir`, which is also why §4.2 keeps `ca_dir`
path-shaped.

An installed Cortex on 47600, or a live one on 47700, can never pass that check. When
nothing is running, the refusal names what was probed, where it looked, the exact command
to start one, and why an installed Cortex is *not* being used.

The nine variables are the ones `agentop exec` injects — four proxy spellings (there is no
agreed one; a tool reading only the spelling we left out would bypass the proxy
invisibly), `NODE_EXTRA_CA_CERTS` → `ca.crt` because it *extends* Node's store, and
`SSL_CERT_FILE`/`GIT_SSL_CAINFO`/`REQUESTS_CA_BUNDLE`/`CURL_CA_BUNDLE` → `bundle.crt`
because they *replace* it. The proxy URL is `http://`: the scheme says how to reach the
*proxy*, and Cortex's forward proxy speaks plain HTTP and CONNECT-tunnels TLS.

Every agent gets all nine — deliberately *not* the narrower per-agent set
`agentop configure <agent> enable` writes. That set is narrow because a settings file is
shared by every session on the machine, so a needless key there is a liability; a process
environment that lasts one command has the opposite asymmetry — an ignored variable costs
nothing, a missing one fails silently. What is genuinely per-agent is everything else:

| `--for` | Added | Why |
|---|---|---|
| `claude` (default) | — | the nine are enough |
| `codex` | — | not Node, ignores `NODE_EXTRA_CA_CERTS`; reads `SSL_CERT_FILE`, which it has |
| `opencode` | a stderr note | its traffic leaves a background service, not this child; a running service keeps its own environment and must be restarted |
| `bob` | a stated limit | VS Code's proxy layer hands the extension host an explicit CA list whenever `http.systemCertificates` is true, and an explicit list *replaces* Node's store, dropping `NODE_EXTRA_CA_CERTS` with it. Setting it is a write to the user's configuration, which this mode refuses — so `env --for bob` says, in one sentence, that Bob's own model calls are not read until that setting is changed, and that `agentop configure bob enable` is the command that does it, as an install |
| `pi` | a stated limit | Pi sends no session header, so without an extension file every conversation lands in one bucket |
| `any` | — | `curl`, `python`, a test suite |

### 6.5 Out of the surface, with reasons

- **`--isolate`** (`CLAUDE_CONFIG_DIR`, `CODEX_HOME`, `PI_CODING_AGENT_DIR` pointed inside
  the directory) would extend the guarantee to the child and let `rm` take the agent's
  state too. It is not free: a redirected config directory has none of the user's login,
  MCP servers or settings, so the agent asks them to authenticate again inside a directory
  they are about to delete. Worth building later, off by default, printing what it does.
- **A TUI.** `cmd/agentop/tui` is importable (§2.2), but it writes
  `~/.cortex/agentop-config.yaml` and `session-metadata.json`. Linking it would put a
  writer into the closure §3.1 proves is write-free. `curl http://127.0.0.1:47801/v1/sessions`
  is the honest answer until the TUI has its own no-write work.
- **`--generate-ca`**, for somebody who wants a per-machine CA. Additive later.

### 6.6 Every `agentop` command, and what it becomes here

`agentop` has sixteen subcommands. This binary is not a port of it — most of those
commands manage an installation, and there is no installation here — but "which of them
do I lose?" is the first question anybody who already uses Cortex will ask, so the whole
list is answered rather than the convenient half.

Three verdicts are used: **have it**, **planned** (designed, write-free, a known amount
of work), and **not applicable** (the command's whole subject does not exist here).

| `agentop` | What it does | `cortex-portable` |
|---|---|---|
| `exec -- CMD` | run one child through Cortex | **have it** — `exec -- CMD`, same semantics, same pass-through after `--` |
| `exec --print` | the variables, for `eval` | **have it** — `env`, plus `--format json` |
| `observe` | the traffic viewer (TUI) | **have it** — `agentop observe`, or just `observe`. agentop's real viewer via `tui.Run`, not a copy. §6.7.5 |
| `cost` | spend by window and agent | **planned**, §6.7.2 — a formatted read of `/v1/usage`, already served |
| `pricing` | the model rates in effect | **planned**, §6.7.2 — a formatted read of the rates the stats server already publishes |
| `pipeline get` | the plugin pipeline in effect | **planned**, §6.7.2 — `/v1/pipeline` is already served |
| `export` | the archive as content-free NDJSON | **have it** — `export [--since D] [--session ID]`, to stdout. No `--out`/`--gzip`, by design (§6.7.2). `--export-dir` (§6.7.3) is still planned |
| `tools scan` | tool-definition costs, writes a prune list | **planned** — the scan is a read; writing the result into `config.yaml` is a write *inside* the approved directory, which is allowed. Needs `tool-prune` first (§6.7.1) |
| `server` | which inference server new sessions use | **planned** as `run --server URL`, folded into the generated config rather than edited afterwards — one write, at setup, inside the directory |
| `import` | agent transcripts into the archive | **planned, with care** — the importers are importable and only *read* `$HOME`, which is not a write; the records land in the archive inside the directory. `POST /v1/import` is deliberately not served (§5), so this would be a local subcommand |
| `configure <agent>` | write an agent's settings file | **not applicable, by design** — the one thing this tool exists not to do. The useful half is **planned**: `env --format settings --for claude` prints the JSON block for you to paste, which writes nothing |
| `doctor` | check this machine's install | **planned, narrowed** — there is no install to check, but a `doctor` that checks *this* directory, the running server, the trust files and the ports is worth having and is all reads |
| `script <action>` | install the shipped script plugins | **blocked upstream** — `SlotDir` hard-codes `~/.cortex/plugins` as the root and rejects absolute paths, so there is nowhere inside a disposable directory to put one |
| `setup` | install or repair Cortex | **not applicable** — `run` is the whole of setup, and it asks first |
| `uninstall` | remove Cortex | **not applicable** — `rm` removes the one directory; there is nothing else |
| `update` | install the newest release | **built, and it is this binary's own `update`** (§7). This row used to say "not applicable: an update check would have to write a cache somewhere, which is the opposite of the point". The cache turned out to be one line in the directory `run` already owns — `last-time-update-check` — so the objection was to a cost that was never paid. What `agentop update` does and this does not is manage an *installed* Cortex |
| `service <action>` | run Cortex as a service | **not applicable** — it runs in the foreground and stops with Ctrl-C. A service that outlives your shell is an installation |
| `experimental` | deprecated alias for `observe` | **not applicable** |

So of the sixteen: **three are here** (`exec`, `export`, `observe`, plus `env` for
`exec --print`), six are planned, five do not apply, and one is blocked upstream. What is
lost and cannot be recovered is the script-plugin workflow.

### 6.7 The planned additions, in the order worth building them

Ordered by value per line of code. Each one is write-free unless it says otherwise, and
each says what it costs.

#### 6.7.1 `tool-prune` and `inference-router`

Two build tags and two config entries, and the two most useful plugins this binary does
not register.

- **`tool-prune`** drops unused tool definitions from the outbound manifest. No writes, no
  `$HOME`. It was in the generated config until upstream #2120 replaced it with
  `context-guru`, which cannot be used here (§5.4), so this is also how the token-savings
  story comes back in a form that is allowed.
- **`inference-router`** sends each terminal to the server its API key selects. No
  writes. For a trial it is arguably the most interesting plugin in the catalogue,
  because it is the one that changes what an agent can reach rather than only observing
  it.

Both are `include_plugin_*` tags in `.build-tags` plus an entry in `configYAML`. The
drift test already asserts the registered plugin set equals the config's, so a tag
dropped from one and not the other fails rather than yielding a binary that rejects its
own config.

The rest of the catalogue is deliberately left out and the reasons differ:
`static-inject`, `session-budget` and `evolve` are easy and of narrow interest;
`litellm-budget-track` writes a spend file but its path is **configurable**, so it can
point inside the directory; `opa`, `sparc` and `ibac` want a policy bundle or inbound
A2A traffic a laptop does not have; `jwt-validation`, `token-exchange`,
`token-exchange-aiac` and `token-broker` need Keycloak or SPIRE; `lineage-telemetry`
needs an OTLP collector, and requiring one in order to try Cortex is the opposite of
this tool's purpose; `cpex` needs cgo, which would end the single static cross-built
binary.

#### 6.7.2 `cost`, `pricing`, `pipeline` and `export` as subcommands

Four formatted reads of endpoints the server already serves — `/v1/usage`,
the stats server's rates handler, `/v1/pipeline`, `/v1/export`. Together a few hundred
lines, all of it in `internal/clientenv`, all of it write-free, so the import-graph and
AST guarantees of §3.1 cover them unchanged.

They earn their place because `curl | jq` is a poor answer for cost in particular: the
numbers want aligning, and a window (`--window today|month|7d|1h`) wants naming. The
rule for all four is that they add **no new server surface**: anything they show must
already be reachable over HTTP, so the directory stays the only state and a user who
prefers `curl` loses nothing.

#### 6.7.3 `--export-dir DIR`

The one feature here that writes outside the directory, which is why it is a flag the
user types rather than a default.

Everything a run produces lives in the directory, and `rm` deletes it. Somebody
evaluating Cortex wants to keep the *measurement* — what it cost, which models, how many
turns — and keep nothing else. `--export-dir` writes one file per run,
`<dir>/cortex-portable-<YYYYMMDDTHHMMSSZ>-<pid>.ndjson`, mode 0600, using
`sessionexport.Walk`, so the bytes are identical to `GET /v1/export`: content-free
records built as an allowlist, never prompts, completions, tool arguments or results.

Snapshot, not append: each flush re-walks and replaces the file atomically, so a
`kill -9` leaves the previous complete snapshot rather than a half-written line. Flushed
every `--export-interval` (60 s default) and once more on clean shutdown — and that final
flush must come **after** the archive's own shutdown flush, because `/v1/export` serves
the archive, which lags the live store. Measured: three events visible in `/v1/sessions`
immediately and in `/v1/export` about twenty seconds later.

The breach of §5 is bounded four ways: the flag is the consent, the path is named in the
approval listing and the ready banner, `rm` never touches it and says so, and it is
refused inside `~/.cortex`, at `$HOME` itself, inside the portable directory (where `rm`
would delete the thing you asked to keep) and over a file this run did not write.

#### 6.7.4 `listener.egress_allow_hosts`

One config key, no code, and the only item on this list that makes the tool *safer*
rather than more capable: a deny-by-default egress allow list. An off-list CONNECT target
or absolute-form host is refused 403 `destination_denied` by name, before the pipeline,
before DNS and before any dial.

It matters here more than in an install, because this is the binary people point at an
agent they have just downloaded and do not yet trust. Entries are exact `host:port`;
portless and wildcard entries are startup errors, and so is an unbracketed IPv6 literal.
It covers the forward proxy only — which is the only listener this binary runs, so for
once that caveat costs nothing.

Proposed shape: `run --allow-host api.anthropic.com:443` (repeatable), written into the
generated config, plus a line in the ready banner saying the list is on and how many
entries it has. Off by default: a trial that refuses the user's own model endpoint
because they forgot a flag is worse than one that does not.

#### 6.7.5 `observe` — the TUI (BUILT)

This was the biggest user-visible gap and is now built, as `cortex-portable agentop
observe` (and the shorter `observe`). What follows is the design it was built to; see
the implementation report for what the embedding actually cost.

`cmd/agentop/tui` **is** an importable package (§2.2), so the viewer itself is reachable.
What is not free is that it writes: `~/.cortex/agentop-config.yaml` for its own
preferences, and `session-metadata.json` for the names it shows beside sessions. Linking
it naively would put a writer into the package closure that §3.1 proves is write-free,
which would not merely weaken the guarantee — it would delete the test that states it.

The shape is a **third role**, not an extension of the client half:

- A new package, `internal/view`, outside `internal/clientenv`. The `go list -deps` rule
  keeps naming `internal/clientenv`, so it stays exactly as strong as it is now, and the
  new package is honestly declared as a writer.
- Its preferences file goes **inside the approved directory**
  (`<dir>/agentop-prefs.yaml`) via the TUI's existing `--prefs` flag, so the one thing it
  writes is inside the one directory the user approved and `rm` takes it away.
- `session-metadata.json` is the harvester's, and is off by default here
  (`--skip-claude-metadata`), because naming sessions means reading the agent's own
  history out of `$HOME`. Reading is not writing, so it can be opt-in rather than absent.
- The approval listing gains a line for the prefs file, because the listing must stay a
  complete account of what exists in that directory.

One discovery changed the shape for the better: `tui.RunOptions.Save` is a **callback**,
and nil disables persistence entirely. So the viewer does not have to write at all — and
when it does, the caller decides where, which is how the preferences file ends up inside
the approved directory rather than in `~/.cortex`.

What could not be redirected is the viewer's **yank key**, which writes the focused event
as JSON under `$HOME` (`cmd/agentop/tui`'s `yankDir`, derived from `os.UserHomeDir`). It
is a keypress rather than something the tool does, and there is no option for it, so it
is **disclosed** before the viewer starts rather than claimed away.

A fourth check now guards the arrangement: `TestClientPathCannotLinkTheViewer` asserts
`internal/view` is absent from `internal/clientenv`'s dependency closure. Without it,
someone reaching for `clientenv.Find` from the viewer would quietly put a writer into the
closure that §3.1 proves is write-free, and neither existing rule would notice — the
import-graph rule names `internal/live`, and the AST audit scans only clientenv's own
files.

### 6.8 Asking the program what it is and what it takes

Two questions every CLI is asked, both of which this got wrong in a way that only shows up
when somebody actually types it.

**Version.** `--version` fell through to the subcommand split — which treats only a
non-dash first argument as a command — and reached `run`, which rejected it as an unknown
flag. The `version` subcommand worked and the flag did not, so the spelling most people
try first was the broken one. Then `-V` was missing while `-v` worked.

All four spellings now answer:

| | |
|---|---|
| `--version` | universal, and the first thing most people try |
| `-V` | the conventional short form |
| `-v` | accepted too |
| `version` | a subcommand, as `go`, `git` and `gh` also offer |

`-V` is capital **for a reason**: Python (`-V`/`-VV`), curl, and every clap-based CLI
(ripgrep, fd) use `-V` for version and leave `-v` for *verbose*. GNU coreutils goes
further and gives version no short form at all, for the same reason. The tools that spend
`-v` on version — node, docker — are ones with no verbose flag.

Accepting both does spend `-v`, so verbosity, if ever wanted, gets `--verbose` with no
short form, which is what coreutils does anyway. The trade is deliberate: a version query
that fails is a worse outcome than a long-only verbose flag.

Answering every spelling is not cosmetic: `release.Executable` verifies a download by
running `<binary> version`, and a release that knew only `--version` failed that check,
reported itself unrunnable, and blocked updating entirely (§7.6). That is also why the
check still tries `--version` as a fallback — `update --to` can be pointed at one of
those older releases.

**Help.** `--help`, `-h` and `help` all printed the same 85 lines — every command, every
flag, the port table, the session API, the CA warning, the `PATH` note. That is a
reasonable *overview* and a poor *answer* to "what flags does `run` take?", and on an
80×24 terminal the command list scrolled off the top. `run --help` printed those same 85
lines, so the one spelling that should narrow the output did nothing.

And `rm --help` answered:

```
cortex-portable: rm: unknown flag --help -- did you mean --help?
```

It listed `--help` among its known flags and had no case for it. The two lists were
separate literals in different parts of the file, which is how they came to disagree.

| | |
|---|---|
| `--help`, `-h`, `help` | the command list, short enough to read |
| `help COMMAND`, `COMMAND --help` | that command's synopsis, what it does, and its flags **with their arguments** |
| `help --all` | the 85 lines, for when they are what you want |

**One source of truth.** `cmdFlags` holds every subcommand's flags and is read by both the
help and the unknown-flag error, so the two cannot disagree again. `flagHelp` is keyed by
flag rather than by command, because `--dir` in `run` and in `rm` had better not diverge.
A test asserts the behaviour rather than the map — every command accepting the `--help` it
advertises — because a map agreeing with itself is not the property that matters.

That test earned its keep immediately: it caught a **panic** on bare `help`, where
`args[1:]` sliced a slice the dispatch had already sliced. A crash in the one command a
confused user reaches for.

**80 columns is tested against a long path.** The index first failed its own width test
under `go test`, where the self path is the build cache's. That looked like a test
artifact and was not: running the binary by absolute path is the *documented* way to use
it from another shell, so a 64-character self is the common case, and two of them on one
line wrapped. The test pins three widths, including a realistic absolute path.

### 6.9 `export`, and what an empty one means

`export` streams the archive's content-free records to stdout, and has no `--out` by
design (§6.5). Two things about it were wrong and neither was the streaming.

**The ready banner never mentioned it.** It listed `curl -s …/v1/export > records.ndjson`
and `agentop export --endpoint … --out records.ndjson` — recommending a tool that is not
installed over the command built into the binary printing the message. Both the ready
banner and the stopped message now lead with `cortex-portable export`.

**An empty export said nothing.** It printed zero bytes and exited 0, which is
indistinguishable from a failure — and the first thing it is likely to be is the archive
lag, since exporting right after making a request is the obvious thing to try.
`clientenv.ExportLag`, a constant written to explain exactly this, was **referenced by
nothing**. An empty export now names the filters it applied and prints that note.

This also caught a misdiagnosis worth recording: one request, `export` → nothing, then
`curl /v1/export` → three records, reported as a bug in `export`. It was not. The `curl`
ran *after* the export attempts, by which time the archive had flushed; the lag is
documented and was measured again here at about twenty seconds. *Comparing two
observations taken at different times is not a comparison.*

A `--session` naming nothing answers HTTP 400 rather than an empty 200, and a bare
`HTTP 400` left the user guessing which of three flags was at fault. It now says which to
check and how to list the real session ids.

## 7. Updating: how cortex does it, and `cortex-portable update`

**Status: built.** Two ways in, one implementation: a daily check inside `run` (§7.1.1)
and an `update` subcommand for everything deliberate (§7.3). Both go through
`internal/release` (resolve, download, verify) and `internal/updater` (identify, swap,
restart), so there is exactly one copy of each decision below.

### 7.1 How the cortex installer and its auto-update work

Summarised from `scripts/install.sh` (1,447 lines), `cmd/cortex/update_trigger.go`,
`cmd/agentop/cmd_update.go` and `docs/laptop-service.md`. Worth reading closely, because
most of its decisions were paid for, and an update path that ignores them will rediscover
the same failures.

**Resolving "latest" uses TWO sources, in order, and that is not redundancy.**
`github.com/<repo>/releases/latest` is fetched **without** `-L`: the redirect *target*
carries the tag, so the page behind it is never downloaded. Only if that yields nothing
does it fall back to `api.github.com/repos/<repo>/releases/latest`. The installer's own
comment gives the reason: the API allows 60 unauthenticated requests per hour **per IP,
shared by everyone behind one NAT**, and exhausting it broke the documented one-liner and
told people to go find a version and pass `--ref` — the opposite of a one-line install.
Observed on a normal laptop, not contrived. A shape check (`v[0-9]*`) is the backstop:
reaching it empty means neither source answered — an error page, a rate-limit body, a
schema change — so it fails with advice rather than building a download URL out of
garbage.

**Artifacts and verification.** Per-platform tarballs at
`https://github.com/<repo>/releases/download/<version>/`, named
`agentop_<version>_<os>_<arch>.tar.gz` and `cortex_<version>_<os>_<arch>.tar.gz` (plus
`cortex-gateway_…` under `--praxis`). SHA-256 is checked against the release's
`checksums.txt` using `shasum -c` by preference — always present on macOS, and its `-c`
reads the GNU-style file reliably where some non-GNU `sha256sum` builds reject `-c` —
falling back to `sha256sum`.

**Download, verify, THEN change anything.** Everything lands in a staging directory and is
verified there; only then does it hand off to `agentop setup --from <stage>`, which lists
what it will change, asks once, installs into `~/.local/bin`, starts Cortex, **undoes what
it did if a step fails**, and deletes the stage. A `restage` step copies the stage under
`~/.cortex/tmp` when `TMPDIR` is mounted `noexec`, because a verified binary you cannot
execute is not progress.

**Auto-update is the proxy starting a separate unit.** The running proxy triggers an
updater unit at most every 3 hours (`update.check_every`), first 10 minutes after start —
`io.rossoctl.cortex.update` on launchd, `cortex-update.service` on systemd. The unit runs
`agentop update --yes --auto`, which then **restarts the proxy**; attached sessions lose
the request in flight and retry it. State goes to `~/.cortex/update.json`, which
`agentop doctor` and the viewer's title bar read.

Three rules in that path are judgement rather than mechanism, and they are the ones worth
copying:

| Rule | Why it exists |
|---|---|
| Install Latest only once it is **≥6 hours old** (`update.wait`), measured by the upload time of `checksums.txt` | A release that turns out to be broken gets a window in which no unattended machine has taken it |
| A release-candidate install moves **only forward** (`v0.10.0` over `v0.10.0-rc.1`, never back); a plain release follows Latest **in both directions** | The second half is deliberate: it lets maintainers *withdraw* a bad release and have machines come back |
| A `dev` or `main-<sha>` build is **never** auto-updated | It has no version order against Latest and is usually ahead of it. Guessing would downgrade someone's working tree |

### 7.1.1 The daily check, built into `run`

The common case needs no second binary and no flag to discover. `run` looks for a newer
official release **at most once a day** and offers to install it.

**Two windows, which are easy to confuse.**

| | |
|---|---|
| **24 hours** | how often to LOOK. Recorded in `<dir>/last-time-update-check` |
| **6 hours** | how old a RELEASE must be before it is offered, so nothing takes one in the window where it might still be withdrawn. Same number and same reason as `update --min-age` and cortex's own `update.wait` |

A release younger than six hours is not offered and the stamp is still written: it will be
offered at the next day's check, by which time it has aged past the window.

**What it does when approved**, and nothing happens without a printed plan and a yes:

```
An update is available: v0.10.4-portable.1 -> v0.10.5-portable.1

This will, OUTSIDE the directory above and nowhere else:
  download   …/cortex-portable_v0.10.5-portable.1_darwin_arm64.tar.gz
  verify     against …/checksums.txt
  replace    /path/to/cortex-portable
  keep       /path/to/cortex-portable-old   (the version you have now, still runnable)
  restart    this command, with the same arguments, using the new binary

The directory is untouched either way. Declining is remembered for a day.

Update and restart? [y/N]
```

**This widens "writes only one directory", and the widening is the point to argue about.**
The stamp is inside the directory, so the *check* writes nothing new. The *install* does
not: it replaces the binary and keeps the old one beside it, both outside. That is handled
the way the directory is — a printed plan and an explicit yes — plus two hard rules:

- **`--yes` does not approve it.** `--yes` approves the *directory listing*. A CI job that
  said yes to creating a directory did not say yes to its own executable being replaced,
  so an unattended run prints a one-line note and installs nothing. `run --yes` in CI
  swapping its own binary is exactly the surprise worth refusing.
- **`--no-update-check`** turns the whole thing off, including the network request —
  somebody who passes it is often on a machine that should not be talking to GitHub at
  all. It is recorded in `LaunchArgs`, so a restart keeps it off.

**`-old`, not `.old`.** This copy is meant to be seen and run: a user whose new version
misbehaves needs the old one obviously present and obviously executable, and a dotted
suffix reads as debris. (`update` keeps `<target>.old` for the opposite reason — it
deletes that copy once the new binary answers, so it *is* debris by design. §7.5 has both
names in one table.)

**Where it sits, and why that is the whole design.** Between setup and serve:

- *after* setup, because the stamp that rate-limits it lives in the directory, so the
  directory must exist and be ours;
- *before* serve, because serve binds five ports and blocks. Replacing the binary under a
  running server would mean stopping listeners, draining sessions and racing the pinned
  ports on the way back up — which is precisely what `update --restart` already does,
  from another shell, with the PID file, for the case where somebody *else* is serving.
  Doing it before anything is bound makes the restart a plain `exec` with nothing to unwind.

**The restart is `syscall.Exec`, not a child process.** It replaces the process image, so
there is one PID throughout, the terminal and signal handling carry over untouched, and
the shell keeps waiting on the same job. For a foreground server started by hand — how
this is meant to be run — that is the difference between a restart nobody notices and one
that leaves Ctrl-C going to the wrong process. The arguments replayed are `os.Args`, not
the descriptor's `LaunchArgs`: "the same arguments" means literally the ones this process
was given, including `--yes`, which the descriptor deliberately omits but which on a
restart has already been answered.

**The stamp is written BEFORE the network request, and that ordering is load-bearing.**
After an update this process re-execs and the new process reaches this same check. A stamp
written only on success would be absent there, so a **declined** update would loop: offer,
decline, restart, offer. Writing it first makes the second pass skip whatever happened, and
also stops a machine with no network from making the request on every single start.
`TestMaybeOffer_WritesTheStampBeforeOfferingAnything` reads the stamp from inside the
resolver to assert it.

**Every failure is non-fatal.** An update check must never be the reason a server does not
start: a failed resolution is one line and the server comes up. The policy itself is a
pure function, `decideOffer`, of (installed, available, published, now, minAge,
unattended) — pure because every branch is a rule somebody will want to argue about, and
an argument about a rule is only possible if the rule can be read and tested without a
network, a clock or a filesystem.

**A wart this surfaced, named rather than hidden.** `--yes` answers two different
questions: approve this directory, and (by making the run unattended) decline the update.
That conflation is why the end-to-end test cannot reach an interactive update on a *fresh*
directory at all — `live.Setup` requires a real terminal for the directory question, and a
pipe is not one. The test works around it by creating the directory in a first run and
reusing it, which is also the realistic shape, since a daily check by definition happens
to a directory that already exists. Splitting the two approvals is the obvious fix and is
not done here.

### 7.2 Why updating is a subcommand, and not a second binary

A portable binary needs no update command at all: you download a new one and run it. Updating
exists for when that is tedious — a repeated or unattended workflow — and it stays
**optional**, which keeps the "one binary" claim intact for anybody who ignores it.

**This section has now argued three different things, and the record of the changes is
more useful than the current answer alone.** It first argued that updating in-process was
the wrong shape; then that a separate binary was still needed for the cases the daily
check deliberately skips; and now that one binary with an `update` subcommand is right.
Each revision was forced by something that happened, so each is written down.

#### What the original objections were, and how they held up

The two objections to updating from inside cortex-portable were:

1. **A serving process cannot replace-and-restart itself without a gap.** It holds the five
   ports, so it must stop listening before the new one can bind — and once it has exited it
   cannot report that the restart failed.
2. **It keeps a network download path out of the binary that promises not to write.**

Objection 1 was **correct and still is**, and it is the reason §7.1.1 puts the check
*before* `Serve` rather than teaching a running server to swap itself. What the objection
missed is that a start is not a serving process yet: at that point nothing is bound, so
there is no gap to cover and no listeners to unwind. The restart becomes a plain `exec`.
Replacing the binary of an *already serving* instance — the case the objection actually
describes — is still `update --restart`'s job, from another shell, with the PID file.

Objection 2 was **the weaker one**, and `--no-update-check` plus "the install needs its
own yes" is a cheaper answer than a second binary. What survives of it is honesty about
scope: the check does fetch over the network and does replace a file outside the
directory, and §7.1.1 says so where the behaviour is described.

#### Why a separate BINARY did not follow from objection 1

Objection 1 is about which **process** holds the sequence, and a separate binary was the
wrong conclusion drawn from a correct premise. `cortex-portable update --restart` runs in
its own process, started from its own shell, exactly as a separate executable did. That it
is built from the same source changes nothing about who holds the sequence or who can
report which step broke. The one mechanical fact it depends on — that renaming a running
binary's file is fine on Unix, because the process keeps its open inode (§7.5) — was
already true of the separate binary and is what made *it* work too.

So the split bought nothing, and it cost five things. Measured, not supposed:

| Cost | What it was |
|---|---|
| A second version to keep current | Which is a second thing that can be **stale**, and it was: the updater shipped in `v0.10.4-portable.1` could not resolve a release, so fixing it required the broken binary to update itself |
| `--self-update` | About eighty lines and a flag that existed *only* because there were two binaries, with its own weaker verification story — a server proves itself by answering `/healthz`, an updater could only be asked its version, which a broken build answers correctly |
| `--prune-old` | Needed because `--self-update` kept `-old-<version>` copies it could not safely delete |
| Two answers to one question | `--check` had to report on **both** binaries, because somebody asking "is anything out of date" means both. Having to know to ask twice is exactly how a stale updater survives for months |
| A second name to discover | `cortex-portable update` is the command somebody guesses. A second executable is something they have to be told, and the tarball carried it whether or not they ever looked |

Against that, merging costs one thing, and it is the thing §7.1.1 had already spent: a
network path and a write outside the approved directory now live in the same binary that
makes the §5 guarantee. That was true the moment `run` gained a daily check. What the
merge changes is that the whole of it is in one place a reader can see, rather than split
across a boundary that implied a separation the code no longer had.

#### What holds the boundary now that the toolchain does not

While updating was a separate program, no import graph could connect it to the half of
this binary that promises to write nothing — different binaries, nothing to prove. One
binary gives that up, so it is replaced by a test:
`internal/guard.TestTheUpdatePathIsUnreachableFromTheClientPath` asserts that
`internal/clientenv` cannot reach `internal/release` or `internal/updater` through any
import path. Neither existing rule would have caught it: the other import-graph rules name
packages by hand, and the AST audit reads only `clientenv`'s own files, so a call to
`updater.Replace` contains no `os.Rename` of its own and would have passed while the
guarantee quietly died. That is the same gap `internal/childca` opened, closed the same
way. A companion rule, `TestThereIsExactlyOneCommandBinary`, is where the argument for
ever adding a second one has to be written down.

**The contract still differs from the rest of the binary, and this says so rather than
implying the inherited one:** `update` writes *outside* any portable directory — that is
its purpose — so §5's guarantee does not cover it. It writes exactly two things: the
binary it was pointed at, and a staging directory it deletes. It is handled the way the
directory itself is: a printed plan, and an explicit yes.

### 7.3 Surface

```sh
cortex-portable update                       # the newest release, with a plan and a question
cortex-portable update --latest --yes        # the newest official release, unattended
cortex-portable update --restart            # ...and restart it where it was running
cortex-portable update --check              # report only; change nothing
cortex-portable update --list               # every published release, newest first
cortex-portable update --to v0.10.4-portable.2    # a specific one, including older
cortex-portable update --target ~/bin/cortex-portable --yes
```

| Flag | |
|---|---|
| `--target PATH` | the binary to replace. Default `./cortex-portable`, then the one on `PATH` if the working directory has none |
| `--check` | resolve, compare, print, exit. **0** when current, **10** when an update is available, so a script branches on the code rather than parsing text |
| `--list` | every published release, newest first, with its date and whether it has a build for this platform. Changes nothing |
| `--latest` | the newest official release, whatever is installed now. Takes no value, which is the point — see §7.3.1. Keeps the age wait, unlike `--to` |
| `--to VERSION` | install this release. The one way to move **backwards**, and it skips the age wait. `--ref` is accepted as its older spelling |
| `--restart` | after replacing, stop a running instance and start the new binary in the same directory (§7.4) |
| `--min-age D` | how old a release must be before an **unattended** install takes it. Default 6h, matching cortex's own `update.wait`; `0` disables it |
| `--keep-backup` | leave `<target>.old` in place after a successful update |
| `--prune-old` | delete the kept copies of previous binaries — `<target>-old`, `<target>.old` — and exit |
| `--yes` | do not ask. The plan still prints, as everywhere in this project |

**`--list` is the one thing here that needs GitHub's API**, and that asymmetry is
deliberate. `--check` and a plain `update` read the newest tag off the `Location` header of
`/releases/latest` *without following it*, specifically to stay off an API that allows 60
unauthenticated requests an hour **per IP, shared behind one NAT** — exhausting it is what
broke cortex's documented one-liner install. There is no equivalent trick for a list: the
redirect names exactly one tag and the page behind it is HTML to scrape. So `--list` uses
the API, nothing calls it automatically, and when the API refuses it says so and names the
web page and `--to`, because every version it would have shown can be read off that page
and typed in. A convenience that fails must not become a dead end.

It also filters what it shows to what `--to` can actually install. Upstream cortex's own
tags live in the same repository — cortex-portable is a directory inside a fork, which is
what lets it add no file outside itself — and drafts have no downloadable assets at all.
| `--min-age D` | override the 6-hour wait; `0` disables it |
| `--keep-backup` | leave `<target>.old` in place instead of deleting it after a successful start |
| `--version`, `-V`, `-v`, `version` | all four, for the reason in §6.8 |

Inherited from §7.1, deliberately and for the reasons given there: two-source version
resolution with the shape check, `checksums.txt` verification with `shasum` preferred,
staging-then-placing with verification before anything is touched, the `noexec` `TMPDIR`
fallback, the ≥6-hour age rule, OS/arch detection, printing what it will do and asking
once, and rollback on failure.

**Not** inherited: the installer's refusal to move a `dev`/`main-<sha>` build. That was
copied here and was wrong as a default — §7.3.1.

Dropped, because there is nothing here for them to act on: service units, `~/.local/bin`,
`PATH` modification, agent configuration, the port preflight (the running instance already
holds the ports, and `--restart` is what deals with that), and anything touching
`~/.cortex`.

### 7.3.1 A `dev` build asks; it is not refused

**The behaviour.** The bare command — the one people actually run — resolves the newest
official release and updates to it. When the installed version can be ordered against
that release and is older, it updates. When it is a `dev` or `main-<sha>` build, which has
no position in the version sequence, it **asks**, having first disclosed what it cannot
prove.

**What this replaced, and why each attempt was wrong.** A dev build cannot be compared to
a release, so the first version copied the installer's refusal:

```
the installed version cannot be ordered against the release (a dev or main build),
so this will not decide for you. Pass --ref to install a specific release.
```

It named no version, while having printed the release two lines above. The reader had to
go and look up something the program was holding. Fixed by naming it — which left the
reader copying a string back to the program that printed it. Fixed again by adding
`--latest`, so no string needs copying. All three still refused by default, and that is
the part that was wrong: **a dev build is the case where somebody most wants to land on a
release, and refusing is the least useful response to it.**

The original caution was sound, though — a build from `main` can be newer than the newest
release, so installing may be a downgrade. So it becomes a **disclosure and a question**
rather than a refusal:

```
dev has no position in the version sequence, so this cannot tell whether
v0.10.4-portable.4 is newer or older than what you have. If yours is a build from main,
this is a DOWNGRADE to the newest official release.

This will:
  release    portable-v0.10.4-portable.4   (the newest official release)
  published  14h0m0s ago
  download   …
Proceed? [y/N]
```

**`--latest` is not `--ref` with the version filled in.** `--ref` is a deliberate choice
of a *specific* release and skips the age wait with it. `--latest` chooses no particular
release, so the wait still applies. Passing both is a usage error (exit 2) rather than a
silent preference, since a command carrying both has not said which it means.

**`--check` reports exit 10, not 0.** A script asking "is there an update?" was told `0`
— *current* — for a dev build, which was simply false. It now answers 10 with the caveat
printed beside it.

**"Attended" is observed, not detected.** The age wait is skipped when the run is about to
ask a human, so the honest question is whether anybody is there. The first implementation
guessed with `os.Stdin.Stat()` and `os.ModeCharDevice`, and **that cannot work**:
`/dev/null` is a character device too, so `Stat` cannot tell it from a terminal — measured,
`updater < /dev/null` printed the plan and asked. Only an `ioctl` can, and that is a
dependency this module does not have (`go mod tidy -diff` is a CI gate).

So nothing is detected. `ask()` reports whether an answer **arrived** as well as what it
was, which needs no device test and is right for pipes, closed stdin and `/dev/null`
alike:

| stdin | outcome | exit |
|---|---|---|
| a human types `y` | installs | 0 |
| a human types anything else | `not approved; nothing was changed` | 0 |
| EOF — pipe, cron, `< /dev/null` | `nobody answered` + the `--latest --yes` command | **1** |

The third row used to be the second: EOF read as "no", printing *not approved* with exit
0, as though somebody had considered the plan and declined it. Safe, but untrue, and a
script could not tell it from a real decline.

**Verified end to end** against real GitHub, on a throwaway copy reporting `dev`: `--check`
→ exit 10; `< /dev/null` → exit 1 with the unattended command; `n` → declined, exit 0;
`y` → downloaded, checksum verified, replaced, `dev` → `v0.10.4-portable.4`, and `--check`
afterwards → *already up to date*, exit 0.

### 7.4 Replacing a running instance, and why the PID alone is not enough

The descriptor records the PID, so `--restart` has somewhere to start. A PID is not proof
of anything, though: **it can be reused**, and signalling a stale one means signalling
whatever holds that number now. So the instance is identified by three independent facts,
all of which must agree:

1. `portable.json` in the target directory records a PID;
2. `127.0.0.1:47802` answers, and its `/config` reports `forward_proxy_addr` of
   `127.0.0.1:47800` with an enabled bridge — the same identity check `exec` uses (§6.4);
3. that server's `tls_bridge.ca_dir` is the `trust/` directory inside *this* directory.

Any disagreement is a refusal naming what did not match, never a signal sent anyway.

**SIGINT, then wait, then say so.** `cortex-portable` exits in about 350 ms on SIGINT and
flushes the session archive and the cost ledger on the way out; the ledger writes closed
minutes, so a `SIGKILL` discards up to a minute of cost history. So: SIGINT, wait up to 10
seconds, and if it is still there **report that and stop** rather than escalating silently.
`--force` escalates, and says what it costs.

**Restarting faithfully needs the flags, so the descriptor must record them.** A run started
with `--bridge-port 8443 --upstream-ca ./ca.pem` is not the same server as a bare `run`, and
a restart that quietly dropped those would leave the user with a proxy that tunnels the
traffic they were watching. The descriptor gains `launchArgs` (a schema bump), written at
startup, and `--restart` replays them. Where they are absent — a descriptor from an older
binary — it restarts bare **and says which flags it could not recover**.

The order, and each step is where it is for a reason:

```
resolve latest -> compare -> download+verify into a stage -> ask
  -> identify the running instance -> SIGINT, wait
  -> rename target -> target.old, stage -> target     (same filesystem: atomic)
  -> start target in the recorded directory, with the recorded args
  -> wait for /healthz -> delete target.old
```

Nothing is stopped until the replacement is downloaded and verified, so a failed download
costs nothing. The old binary survives as `target.old` until the new one has answered
`/healthz`, so a version that cannot start is one `mv` from recovered — and `update`
performs that `mv` itself before reporting failure, rather than leaving a broken tree and a
message.

**Not solved, and named:** the window between SIGINT and `/healthz` is a few hundred
milliseconds in which an agent's request fails. That is the same trade the installed
service makes — "attached sessions lose the request in flight and retry it" — and a
portable instance has no second process to hand over to, so it cannot be closed here.
`--check` exists so that unattended use can pick its own moment.

### 7.5 Replacing the binary you are running

Both ways in end up here, and the default target is usually the file the process was
started from: `run` replaces its own executable after an accepted daily offer, and
`update` with no `--target` resolves `./cortex-portable`, which is very often the binary
being invoked. This is the fact that makes both safe, and it is also why the separate
updater was never necessary (§7.2).

**A process can rename its own executable on Unix.** It holds an open inode and keeps
running from it regardless of what the path now points to; what fails is *writing into*
the file (`ETXTBSY` on Linux). So both steps are renames, as in §7.4, and the consequence
to keep in mind is that after the swap **the code still executing is the old code**.
So the caller does this **last** and then exits. `update` prints a line saying the
process is still the old code when it has just replaced its own file, because otherwise
the obvious next move — ask it `--version` in the same shell — gives the previous number
and looks like a failed install.

**Two names are kept, by two different things, and the difference is deliberate:**

| Name | Written by | Deleted |
|---|---|---|
| `<self>-old` | `run`, replacing itself in place | never automatically — it is meant to be **seen and run** |
| `<target>.old` | `update` | as soon as the new binary answers, unless `--keep-backup` |

The plain suffix is for the copy somebody may need to *run*: a user whose new version
misbehaves needs the old one obviously present and obviously executable, and a dotted
suffix reads as debris to be cleaned up. The dotted one genuinely is debris, which is why
§7.4 removes it once `/healthz` answers. `update --prune-old` removes both when the user
is satisfied, plus the `-old-<version>` copies the separate binary used to leave, because
a cleanup that ignores the files left by the version it replaced is not a cleanup.

**`--check` answers once**, about this binary. It had to report on *two* while there were
two, because somebody asking "is anything out of date" means both — and having to know to
ask twice is exactly how a stale updater survives for months. That is the failure that
actually happened (§7.2).

**One trap, found by doing it.** `release.Executable` verifies a download by running
`<binary> version`, and the binary shipped up to `v0.10.4-portable.3` answered only
`--version`. So the check reported a freshly downloaded binary as unrunnable and refused,
with a message guessing at a `noexec` mount. Nothing was installed, which is the fail-safe
behaving correctly, but updating was impossible. Every spelling is answered now, and the
check still tries `--version` as a fallback so that `--to` can verify one of those older
releases.

### 7.6 What the verification does and does not prove

`checksums.txt` is served by the same host as the artifact it describes, so verifying
against it proves the download was not **corrupted** — a truncated transfer, a cache
serving the wrong bytes. It does **not** prove **provenance**: anyone who can publish a
release, or tamper with both files, satisfies it. The cortex installer has the same
property, and the honest statement is that this verifies integrity, not authorship.

Closing it needs a signature over the checksums — `cosign` or `minisign`, with a key this
binary carries — and that is a release-process change in `rossoctl/cortex`, which this
project changes no file in. It is §11's open question rather than a footnote here.

One thing that *is* bounded: `update` refuses to replace a binary `--check` reports as
already current unless `--to` was given. So the common quiet failure — a download that
installs an older build over a newer one — needs an explicit flag.

## 8. Test plan: two macOS sandboxes, HTTPS between them

### 8.1 Why a sandbox, and why two

A single-process test can only check what the code *tried* to do. Two sandboxes check what
the kernel *permitted*, and they do it in the shape a user actually runs: the server in one
place, the agent in another, nothing shared but loopback.

The property that makes this test strong is a consequence of proxying: when the agent has
`HTTPS_PROXY=http://127.0.0.1:47800`, it sends `CONNECT api.anthropic.com:443` to the
proxy, and **the proxy** does the DNS and the egress. So the agent's sandbox needs no DNS
and no outbound access except to one loopback port. If the agent reaches an LLM at all, it
provably did so through cortex-portable. There is no path for a false pass.

`/usr/bin/sandbox-exec` is present on macOS and takes a seatbelt profile. (Note for
whoever runs this: inside Claude Code's own sandbox `sandbox-exec` is shimmed and nesting
silently no-ops, so these runs belong on a developer machine or a CI runner, not inside
another sandbox.)

### 8.2 Topology

```
 sandbox A  (writer)                          sandbox B  (agent)
 ┌────────────────────────────┐               ┌────────────────────────────┐
 │ cortex-portable run      │               │ cortex-portable exec     │
 │                            │               │   -- claude | curl         │
 │ writes: $WORK/.cortex-     │               │ writes: $SCRATCH only      │
 │         standalone/ ONLY   │               │ HOME=$SCRATCH              │
 │ binds: 127.0.0.1:47800-4   │               │                            │
 │ egress: 443/80 + DNS       │               │ egress: 127.0.0.1:47800    │
 └──────────┬─────────────────┘               └──────────┬─────────────────┘
            │        127.0.0.1:47800 (CONNECT + TLS)     │
            └───────────────────────────────────────────◄─┘
            │
            ▼ TLS to the real upstream, or to the stub in 7.5
```

### 8.3 Profile A — the writer

```scheme
(version 1)
(deny default)
(allow process-fork)
(allow process-exec (literal "@BIN@"))
(allow sysctl-read)
(allow file-read*
  (subpath "/usr/lib") (subpath "/System") (subpath "/private/etc/ssl")
  (literal "/dev/urandom") (literal "/dev/random") (literal "/dev/null")
  (subpath "@WORK@"))
;; The whole claim of this design, as one line the kernel enforces:
(allow file-write* (subpath "@WORK@/.cortex-portable"))
(allow network-bind
  (local ip "localhost:47800") (local ip "localhost:47801")
  (local ip "localhost:47802") (local ip "localhost:47804"))
(allow network-outbound
  (remote ip "localhost:*")                      ; accepted connections from B
  (remote tcp "*:443") (remote tcp "*:80")       ; the proxy's own egress
  (literal "/private/var/run/mDNSResponder"))    ; DNS
```

Note what is *not* allowed: writes anywhere else, and in particular
`~/Library/Caches` — which is what would have caught §5.4 before it reached a user.

### 8.4 Profile B — the agent

```scheme
(version 1)
(deny default)
(allow process-fork)
(allow process-exec (literal "@BIN@") (subpath "/usr/bin") (subpath "/bin"))
(allow file-read* (subpath "/usr/lib") (subpath "/System") (subpath "@SCRATCH@")
                  (subpath "@WORK@/.cortex-portable/trust"))   ; ca.crt, bundle.crt
(allow file-write* (subpath "@SCRATCH@"))
;; One port. No DNS. No 443. Everything the agent reaches, it reaches through A.
(allow network-outbound (remote ip "localhost:47800"))
```

B runs with `HOME=$SCRATCH`, so the agent writes its own state into a directory the test
owns. That is also what makes §6.3's limit visible rather than theoretical: the child does
write, and here we watch it do so, somewhere harmless.

### 8.5 What the agent talks to over HTTPS

Two variants, and both are worth having:

- **Signal test (default).** `curl https://api.anthropic.com/v1/messages` with a junk key,
  expecting **401**. That single response proves the whole chain: CONNECT accepted, TLS
  terminated, a leaf minted by the embedded CA, the leaf verified by the agent against
  `bundle.crt`, the request re-signed upstream, the real response relayed back, and the
  event recorded. No credentials and no account needed. Then the same again with
  `claude --dangerously-skip-permissions -p 'say hi'` where a key is available.
- **Hermetic variant (CI).** A stub HTTPS server with its own self-signed CA, in a third
  sandbox on `127.0.0.1:8443`, with
  `tls_bridge.upstream_ca_bundle: <stub-ca.pem>` in the config — **verified** to exist as
  a config field. No internet, no flake, and it still exercises bridging end to end.
  `upstream_insecure` is deliberately *not* used: it would skip the verification the test
  is partly there to check.

### 8.6 Assertions

| # | Claim | How |
|---|---|---|
| 1 | The server writes only inside its directory | fingerprint `$WORK`, `$HOME`, `~/Library/Caches` and `~/.cortex` (path, mode, size, content hash) before and after; only `.cortex-portable/**` may differ |
| 2 | No private key is on disk | every file under the directory is parsed; none decodes as a PKCS#8/EC/RSA private key |
| 3 | Nothing listens off loopback | `lsof -nP -iTCP -sTCP:LISTEN` shows only `127.0.0.1:4780{0,1,2,4}`; nothing on `:8082` |
| 4 | The agent's HTTPS went through the bridge | `GET /v1/sessions` has the request, with a tunnel row for the host; the agent saw a leaf whose issuer fingerprint equals the embedded CA's |
| 5 | The agent cannot reach the internet directly | negative control: the same `curl` in B with the proxy variables **unset** fails |
| 6 | `exec` and `env` write nothing | fingerprint `$HOME`, `$SCRATCH` and the server's directory across both; plus the `go list -deps` and AST checks of §3.1 |
| 7 | Every instance presents the same certificates | a second `run` in another directory; its `trust/ca.crt` is byte-identical |
| 8 | A restart changes nothing for a running agent | restart A, re-run B with no reconfiguration |
| 9 | Ctrl-C is immediate | `SIGINT` with an SSE stream attached returns in under 2 s |
| 10 | `rm` leaves nothing and refuses what it does not own | the directory is gone; the refusals table of §6.1 |
| 11 | Records survive the directory | `--export-dir` file exists after `rm`, parses as NDJSON, and contains the request from #4 |

### 8.7 What this cannot prove

Said so nobody reads more into it: a seatbelt profile is not a VM. The two sandboxes share
a kernel, a filesystem and a loopback interface; the profiles are allowlists written by
the same people who wrote the code, and a path missed in a profile shows up as a *test
failure*, not as a leak. It also says nothing about what the agent itself does with the
network access it legitimately has through the proxy. Its job is narrower and still worth
it: it is the only check here that does not depend on the standalone's own code being
correct.

### 8.8 CI

A macOS runner for §8.2–7.6 hermetic variant; the signal test runs nightly, where a real
401 is acceptable flake. Linux gets the same topology with `bwrap --unshare-net` plus a
loopback-only pair, or two containers on a shared loopback namespace — a different harness
for the same assertions, and the assertion table is the part that must not fork.

---

## 9. Build and release

```sh
TAGS="$(go -C <cortex>/scripts/profile-tags run . local)"   # or the pinned literal
CGO_ENABLED=0 go build -tags "$TAGS" -trimpath \
  -ldflags="-s -w -X main.version=$VERSION" -o cortex-portable-$GOOS-$GOARCH ./cmd/cortex-portable
```

| | measured |
|---|---|
| darwin/arm64, unstripped | 48 MB |
| darwin/arm64, `-s -w` | **37 MB** |
| linux/arm64, static | 44 MB |

Four targets: `darwin/arm64`, `darwin/amd64`, `linux/amd64`, `linux/arm64`. `CGO_ENABLED=0`
throughout, which is only possible because the `cpex` plugin — the one cgo dependency — is
behind a build tag the standalone never sets. No Docker image: a single static binary is
the product.

The plugin tag set is pinned as a literal in the Makefile with a comment pointing at
`scripts/profile-tags`, because a build must not depend on having the cortex checkout. A
test asserts the registered plugin names equal the config's, so a tag dropped from that
literal fails loudly instead of yielding a binary that rejects its own config.

`core` is pinned by pseudo-version. Bumping it is a deliberate commit that runs §2.5's
conformance test and §7's suite — the pin is the project's main maintenance ritual, and it
should be a scheduled job (weekly) rather than something remembered.

---

## 10. Implementation plan

| # | Task | Depends | Size |
|---|---|---|---|
| T1 | Repo skeleton: module, `go.mod` with the `core` pseudo-version pin, Makefile with the tag literal and the four targets, CI | — | ~120 |
| T2 | `internal/livenames`: directory and file names, the five pinned addresses, the descriptor type with `Write`/`Load`/`Find`. Stdlib only; must not import `internal/live` | — | ~230 |
| T3 | `internal/embedca`: `gen-ca.sh`, the two marked base64 files, the loader with the required marker, `CheckValid`, and a `tlsbridge.CASource` implementation over it | — | ~180 |
| T4 | `internal/live`: config template, `checkDir` refusals, approval prompt, trust-file publication via `EnsureTrustBundle`, descriptor, banners, `rm` | T2, T3 | ~450 |
| T5 | `internal/live/serve.go`: the live subset of `main()` — listener plan, forward proxy and its nine fields, bridge, store, archive, ledger, session API, stats, health, shutdown | T4 | ~420 |
| T6 | `internal/clientenv`: discovery, identity check, the nine variables, per-agent additions, refusal texts, `exec` with signal relay | T2 | ~330 |
| T7 | `cmd/cortex-portable`: the four subcommands, flag exclusions, usage | T4, T5, T6 | ~180 |
| T8 | The guarantees: `go list -deps` import-graph test, the AST write audit, the `$HOME` + directory fingerprint tests, the no-private-key test | T6, T7 | ~260 |
| T9 | The conformance test of §2.5 against upstream's pinned `main.go` | T5 | ~180 |
| T10 | `--export-dir` (§6.7.3) | T5 | ~200 |
| T11 | The sandbox suite of §7: two profiles, the stub upstream, the assertion table, CI wiring | T7, T8 | ~400 |
| T12 | README and docs, including every limit stated in §6.3 and §8.7 | — | ~250 |

T1–T8 are the first release; T9 should land with them, because the drift it catches starts
accruing at the first `core` bump. T10–T11 are the second.

---

## 11. Open questions for review

1. **Ports.** 47800–47804 to coexist with both an install and a live cortex, or share the
   47700 block on the view that the two modes are the same thing and should never both
   run? One constant.
2. **Directory name.** `./.cortex-portable/` is unambiguous and long. `./.cortex-live/`
   is shorter and collides with #1645 if both ever run in one tree — which is precisely
   the case the ports question is about.
3. **Owner and name.** `rossoctl/cortex-portable` makes the `core` dependency a
   first-party one and implies the §2.6 PRs are welcome; a personal fork ships sooner and
   makes the pin's maintenance a solo job.
4. **Do §2.6's second and fourth PRs anyway?** They are small, they improve cortex on its
   own terms, and each deletes a named risk from this document. The recommendation is to
   ship at zero first and propose them with this document attached — but if the cortex
   maintainers would take them now, T6 and §5.4 both get materially better.
5. **Should the release be signed?** §7.5: checksum verification proves integrity, not
   provenance — here and in the cortex installer both. A signature over `checksums.txt`
   closes it, and it is a release-process change rather than anything this project can do
   alone.
6. **Is `context-guru`'s absence acceptable for a first release?** It is the plugin that
   demonstrates the token savings, and §5.4 is why it cannot be on. If it is considered
   essential to the evaluation story, the fourth PR becomes a blocker rather than a
   follow-up.
