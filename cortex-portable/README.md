# cortex-portable

Look at what your AI coding agent actually sends to the model — its requests, tokens
and cost — without installing anything.

One binary. One directory, which it shows you before it creates it. No installer, no
background service, no settings file, nothing in your home directory, and one command
to remove every trace.

```sh
./cortex-portable run                # in one shell, in a directory you choose
~/dl/cortex-portable exec -- claude  # in another shell, any directory
curl -s http://127.0.0.1:47801/v1/sessions    # what it saw
./cortex-portable rm                 # nothing left behind
```

**Note the `./` and the path.** Downloading a binary does not put it on your `PATH`, so
a bare `cortex-portable` gives you `zsh: command not found`. Run it as
`./cortex-portable` from the directory holding it, or by its full path from anywhere
else — and if you would rather type the bare name, put it on your `PATH` first:

```sh
mkdir -p ~/bin && mv ./cortex-portable ~/bin/
export PATH="$HOME/bin:$PATH"          # add this to ~/.zshrc to keep it
```

The rest of this page writes `cortex-portable` for brevity. Everywhere it appears,
read it as whichever of the three spellings you chose. The tool itself does not guess:
its own output prints the path you actually invoked it with, so anything it suggests can
be pasted as-is.

---

## Install

There is no install. Download the binary for your platform, make it executable, and
run it.

| Platform | File |
|---|---|
| macOS, Apple silicon | `cortex-portable-darwin-arm64` |
| macOS, Intel | `cortex-portable-darwin-amd64` |
| Linux, x86-64 | `cortex-portable-linux-amd64` |
| Linux, arm64 | `cortex-portable-linux-arm64` |

```sh
chmod +x cortex-portable-darwin-arm64
./cortex-portable-darwin-arm64 run        # ready to use, right there
```

Putting it on your `PATH` is optional and only saves typing:

```sh
mkdir -p ~/bin && mv cortex-portable-darwin-arm64 ~/bin/cortex-portable
export PATH="$HOME/bin:$PATH"
cortex-portable run                        # now the bare name works
```

To build it yourself: `make build` (Go 1.26+, no C toolchain needed), which writes
`bin/cortex-portable`. `make release` cross-builds all four platforms, `make check`
runs the formatter, vet, tidy and every test.

If you are building it from inside a cortex checkout, note that this is a module of its
own and is deliberately **not** listed in the repo's `go.work` — adding it there would
mean editing a file this project does not touch. The Makefile sets `GOWORK=off` for
you; if you run `go` by hand here, set it too:

```sh
GOWORK=off CGO_ENABLED=0 go build -tags "$(cat .build-tags)" -o bin/cortex-portable ./cmd/cortex-portable
```

---

## Use it

### 1. Start it where you want it to write

```sh
cd ~/work/my-project
cortex-portable run
```

It prints every path it is about to create and asks:

```
cortex-portable will create this directory and nothing else:

  /Users/you/work/my-project/.cortex-portable/

    config.yaml              the proxy config (editable; written once, never rewritten)
    trust/ca.crt             the bridge CA certificate - PUBLIC, from this binary
    trust/bundle.crt         that CA plus this machine's root certificates
    sessions/                session history: RAW prompts, completions and tool results
    cost/                    cost history
    portable.json          what this instance is, so `rm` can prove it owns this directory
    .gitignore               one `*` line, so git stays silent about all of it

Nothing else is written. Not your home directory, not ~/.cortex, not any agent's
settings file, not your shell profile. There is no installer and no uninstaller:

    cortex-portable rm      removes exactly the directory above

Create it? [y/N]
```

Answer `n` and nothing happens — the command exits 0, because you were asked and you
declined. Answer `y` and it starts, in the foreground, listening on `127.0.0.1` only.
Stop it with Ctrl-C; the directory stays, and so does its history.

**Running it in your home directory is fine**, including with no `--dir` at all. That is
the normal shape in a sandbox, a container or a VM image, where `$HOME` *is* the
workspace: the default becomes `~/.cortex-portable`, the listing says so before it
asks, and `cortex-portable rm` removes exactly that one subdirectory. What is still
refused is anything that would make "remove this directory" mean something enormous —
`$HOME` itself, a parent of it, `/`, a top-level directory, `~/.cortex`, or the working
directory itself.

In a git repository this is safe: the directory ignores itself (a single `*` line
covers every file in it, including the `.gitignore`), so `git status` says nothing and
`git add -A` cannot commit your prompts. Your repository's own `.gitignore` is never
touched.

### 2. Point an agent at it, from anywhere

In another shell, in any directory. **This is where `./` stops working** — you are no
longer in the directory holding the binary — so use its full path, or put it on your
`PATH` as above. The ready banner the server printed spells it out for you, with the
path you started it from:

```sh
~/dl/cortex-portable exec -- claude
~/dl/cortex-portable exec -- bob
~/dl/cortex-portable exec --for codex -- codex
~/dl/cortex-portable exec -- curl -sv https://api.anthropic.com/v1/messages
~/dl/cortex-portable exec -- python my_script.py
```

Everything after `--` is passed through exactly as you typed it and is never parsed,
so the command's own flags need no escaping. `exec` exits with the child's exit status,
so it is safe in a pipeline or a Makefile, and Ctrl-C reaches the child.

Or set the variables in your current shell instead:

```sh
eval "$(cortex-portable env)"
claude          # and anything else in this shell
```

`env --format json` prints the same values for a script. Neither form writes anything.

**In a sandbox, or anywhere the server's directory is off limits**, `exec` just works and
creates nothing in your directory:

```sh
cd /some/empty/sandboxed/dir
~/dl/cortex-portable exec -- claude
```

The bridge CA is **embedded in the binary** and byte-identical in every copy, so `exec`
uses its own rather than the server's — it prints a note saying so — and puts it in a
temporary file that is removed the moment the child exits. You do not need to copy
`ca.crt`, and nothing is left behind.

Two details worth knowing. `exec` places that file in `$TMPDIR`, or `/tmp` if that is
unset, falling back to the current directory if a sandbox denies both. And `env` does
**not** do this: it prints paths for your shell to keep, which outlive the command, so a
file that vanished would leave you with a dangling path. In a sandbox, use `exec`, or make
the file yourself:

```sh
cortex-portable ca > ca.crt            # the embedded CA; your shell does the writing
eval "$(cortex-portable env --ca-file ./ca.crt)"
```

### Keeping it up to date

`run` looks for a newer official release at most once a day, and offers it:

```
An update is available: v0.10.4-portable.1 -> v0.10.5-portable.1

This will, OUTSIDE the directory above and nowhere else:
  download   …   verify   …
  replace    /path/to/cortex-portable
  keep       /path/to/cortex-portable-old   (the version you have now, still runnable)
  restart    this command, with the same arguments, using the new binary

Update and restart? [y/N]
```

Say yes and it downloads, checks the release's SHA-256, swaps itself, keeps the previous
binary as `cortex-portable-old`, and restarts with the arguments you gave it. Say no and
it is not asked again for a day. Either way the directory is untouched.

Two things it will not do:

- **It never updates unattended.** `--yes` approves the *directory listing*, not replacing
  your binary, so `run --yes` prints a one-line note and installs nothing.
- **It never offers a release less than 6 hours old**, so nothing takes a release that
  might still be withdrawn.

`--no-update-check` switches it off completely, including the network request.

`--update-check` is the opposite: look **now**, whatever the stamp says, and waive the
six-hour wait so a release published this morning can be seen.

For anything beyond the daily offer — updating a binary somewhere else, restarting an
instance that is already running, listing what exists, or installing a specific or older
release — use `update`:

```sh
./cortex-portable update                  # ask about the newest release
./cortex-portable update --latest --yes   # the newest, unattended
./cortex-portable update --check          # exit 0 current, 10 update available
./cortex-portable update --list           # every release, newest first
./cortex-portable update --restart        # ...and restart the running instance
./cortex-portable update --to v0.10.4-portable.1 --yes     # a specific one
./cortex-portable update --prune-old      # delete the kept copies of old binaries
```

It writes two things and no more: the binary it was pointed at, and a staging directory it
deletes. That is the one place this tool writes outside the directory `run` owns, and it
prints every path before touching one.

### Stopping it from another shell

Ctrl-C works where you started it. From anywhere else, use the pid file:

```sh
kill -INT "$(cat .cortex-portable/cortex-portable.pid)"
```

This matters more than it looks: inside a macOS sandbox, `ps` cannot see processes outside
it, so the process table may show nothing at all while the ports are plainly in use. The
pid file is the answer. It is removed when the server stops cleanly.

### 3. See what it recorded

```sh
curl -s http://127.0.0.1:47801/v1/sessions          # one row per session
curl -s http://127.0.0.1:47801/v1/sessions/<id>     # every event in one
curl -s http://127.0.0.1:47801/v1/usage             # tokens and cost
curl -s http://127.0.0.1:47802/config               # what this proxy is doing
```

Full endpoint reference:
[`docs/session-api.md`](https://github.com/rossoctl/cortex/blob/main/docs/session-api.md).

The session API is on loopback and has **no authentication**, and its payloads hold
raw prompts and completions. That is why it binds `127.0.0.1` and nothing else.

### The traffic viewer, built in

agentop's viewer is **inside this binary** — you do not need agentop installed:

```sh
cortex-portable agentop observe        # or just: cortex-portable observe
cortex-portable agentop observe --endpoint http://127.0.0.1:47801   # elsewhere
```

It is the real viewer, not a copy: agentop's TUI is a library, so this is the same
panes, the same keys, the same rendering.
Guide: [`docs/using-agentop.md`](https://github.com/rossoctl/cortex/blob/main/docs/using-agentop.md).

Two things it writes, both only when you ask:

- **Its own settings** — columns, sort, theme, saved as you change them. They go to
  `<dir>/agentop-prefs.yaml`, **inside** the directory, so `rm` takes them with
  everything else. Not to `~/.cortex/agentop-config.yaml`, which is where agentop itself
  puts them. `--no-save-prefs` turns it off; with no directory found it is off anyway,
  and says so.
- **The yank key** writes the focused event as JSON under your home directory. That is
  the one thing here that leaves the directory, it is a keypress, and the viewer says so
  before it starts.

What is deliberately off: the Kubernetes pod picker (there is no cluster), the pipeline
editor (it would write a config outside the directory), the installed-Cortex panes, and
session-name harvesting (it reads your agent's own transcripts out of `$HOME`).

Other `agentop` subcommands are answered individually — `agentop export` routes to
`export`, the install-managing ones explain there is no install, and the remaining reads
print the `curl` that gets the same thing today.

### 4. Export the records, to keep after `rm`

Everything a run produces lives in the directory, and `rm` deletes it. To keep the
*measurement* — what it cost, which models, how many turns — and keep nothing else:

```sh
curl -s http://127.0.0.1:47801/v1/export > records.ndjson
curl -s 'http://127.0.0.1:47801/v1/export?since=1h'
curl -s 'http://127.0.0.1:47801/v1/export?session=<id>'

# or, with agentop:
agentop export --endpoint http://127.0.0.1:47801 --out records.ndjson
agentop export --endpoint http://127.0.0.1:47801 --since 24h --gzip --out r.ndjson.gz
```

One NDJSON line per event, reduced to content-free scalars: timings, token counts,
cost, model and host names, outcomes. Never prompts, completions, tool arguments or
results, no bodies, no headers, no URL paths — *never copied in*, rather than removed
afterwards. Format and the fields that are **not** short (`sessionId`, `requestId`):
[`docs/session-export.md`](https://github.com/rossoctl/cortex/blob/main/docs/session-export.md).

Two things to know. Export serves the **archive**, which lags live traffic by a few
seconds, so a request made a moment ago may not be in it yet. And it needs the server
up, which is exactly what you no longer have after Ctrl-C — so **export before you
`rm`**.

### 5. Remove it

```sh
cortex-portable rm
```

It refuses unless it can prove it created the directory, and refuses while a server is
still serving there. Then it asks, and deletes exactly that directory.

---

## What it writes, and what it does not

**It writes** one directory, in the location you approved, and nothing else — not
`$HOME`, not `~/.cortex`, not `~/Library/Caches`, not your shell profile, not any
agent's settings file.

**`env` and `exec` write nothing at all, anywhere.** Three things hold that rather than
promise it: the package that writes is not in those commands' import graph (checked
with `go list -deps`), their source is scanned for any `os.WriteFile`/`Create`/`Mkdir`
call with an empty allowlist, and a test fingerprints a decoy `$HOME` across a real
`exec` run.

**The limit, stated plainly: that covers this binary, not the child.**
`cortex-portable exec -- claude` still lets `claude` write its own `~/.claude`. What
is guaranteed is that *cortex-portable* changes nothing.

---

## The certificates

To read an agent's HTTPS traffic, the proxy terminates TLS and re-signs it, so it needs
a certificate authority the agent trusts. This binary **carries its own**, the same in
every copy. That is what makes a command in a README work on anybody's laptop with no
"first find your CA directory" step, and what lets you restart the server without
reconfiguring a running agent.

**The private key is therefore public.** It is inside a binary anyone can download.
Anyone holding it can mint a certificate for any host that a process trusting this CA
will accept. That is not a leak — it is the mechanism — and it is bounded:

- The certificate's name says so: `cortex-portable PUBLIC TEST CA - DO NOT TRUST`.
  You will recognise it in a trust store listing.
- Only a process you launched through `exec` (or whose shell you ran `eval` in) trusts
  it, for that process's lifetime. Nothing is added to any system trust store.
- The proxy binds loopback only.
- **The key is never written to disk.** Not at mode 0600, not for a moment. It lives in
  the binary's read-only memory, so there is no file for a `cp`, a `tar` or a backup to
  carry anywhere.

Use it to look at your own traffic on your own machine. Never trust it for anything
else. If you want a CA that exists only on your machine, you want a real Cortex
install, which generates one: see
[cortex](https://github.com/rossoctl/cortex) and `agentop setup`.

One consequence worth knowing: because the key is not on disk, **copying
`config.yaml` out of the directory cannot produce a working deployment.** There is no
key on any path it names, so a copy fails to start rather than quietly serving real
traffic with a published CA.

---

## Building it yourself

```sh
./scripts/local-build.sh    # -> bin/cortex-portable, for this machine
./scripts/release.sh        # check everything and build all four platforms
```

One command each, from any directory. They need nothing on your `PATH` and nothing
exported; `local-build.sh` takes a version as the first argument and an output path as the
second. `release.sh` checks the upstream version, the working tree, the tags and the test
suite, builds the four release tarballs with their checksums, and pushes **only** when
given `--yes`. `make` does the same where `make` is really make — on macOS it is often an
Xcode shim.

## Commands

```
cortex-portable run     [--dir DIR] [--yes] [--upstream-ca FILE] [--bridge-port N]
                        [--update-check | --no-update-check]
cortex-portable env     [--for AGENT] [--format sh|json]
cortex-portable exec    [--for AGENT] -- COMMAND [ARG...]
cortex-portable export  [--since D] [--session ID] [--with-tool-calls]
cortex-portable ca
cortex-portable agentop observe [--endpoint URL] [--no-save-prefs]
cortex-portable nono    [--server] [--agent] [--out DIR] [--allow-domain HOST]
cortex-portable update  [--check | --list | --to VERSION] [--restart] [--yes]
cortex-portable rm      [--dir DIR] [--yes]
cortex-portable version
```

`run` is the default, so a bare `cortex-portable` starts the server.

| Flag | |
|---|---|
| `--dir DIR` | use `DIR` instead of `./.cortex-portable` |
| `--yes` | approve the printed listing without asking. The listing still prints, so an unattended run leaves the same record in its log |
| `--upstream-ca FILE` | additionally trust `FILE` when connecting to the model endpoint, for a self-hosted server with a private CA. It is **added** to the system roots, so public endpoints keep working |
| `--bridge-port N` | also terminate TLS on port `N` (repeatable). The default is 443 and 8443, so a model server on another port needs this |
| `--for AGENT` | `claude`, `codex`, `opencode`, `bob`, `pi` or `any`. Every agent gets all nine variables; `--for` adds what is specific to one, including the two limits an environment alone cannot fix |
| `--format sh\|json` | `env` only. `sh` is shell-quoted for `eval` |
| `--since D` `--session ID` | `export` only. `D` is a duration (`24h`) or a day count (`7d`); `--session` is repeatable and comma-separated |
| `--endpoint URL` | `observe` only. Defaults to this machine's instance |
| `--no-save-prefs` | `observe` only. Do not save the viewer's settings at all |
| `--update-check` | `run` only. Look for a newer release **now**, whatever the daily stamp says, and waive the six-hour minimum age |
| `--no-update-check` | `run` only. Skip the daily look entirely, network request included |
| `--check` | `update` only. Resolve and compare; change nothing. Exit **0** when current, **10** when an update is available, so a script branches on the code |
| `--list` | `update` only. Every published release, newest first, with its date and whether it has a build for this platform |
| `--to VERSION` | `update` only. Install this release, including an older one. The one way to move backwards, and it skips the age wait. `--ref` is its older spelling |
| `--latest` | `update` only. The newest release whatever is installed now — for a `dev` or `main` build, which has no position in the version sequence |
| `--target PATH` | `update` only. The binary to replace. Default `./cortex-portable`, then the one on `PATH` |
| `--restart` | `update` only. After replacing, stop the running instance and start the new binary with the flags it was started with |
| `--min-age D` | `update` only. How old a release must be before an **unattended** install takes it. Default `6h`, matching cortex's own `update.wait`; `0` disables it |
| `--keep-backup` `--prune-old` | `update` only. Keep `<target>.old` after a success; or delete the kept copies of previous binaries and exit |

Two commands write **outside** the directory `run` owns, and they are the only two:
`nono` writes the sample profiles where you ask for them, and `update` writes the binary
where you keep it. Both print every path first.

### Ports

All on `127.0.0.1`:

| | |
|---|---|
| 47800 | forward proxy — the `HTTPS_PROXY` target |
| 47801 | session API |
| 47802 | stats and `/config` |
| 47803 | reserved, never bound |
| 47804 | health |

A hundred clear of `cortex --live-distribution` (47700s) and two hundred clear of an
installed Cortex (47600s), so all three can run at once and a port in `lsof` says which
one it belongs to.

`exec` and `env` will **not** use an installed Cortex or a live one, even if one is
running. A session recorded somewhere you did not start is worse than a clear failure,
so they refuse and say how to start the right server.

---

## Per-agent notes

Most agents need nothing but the environment. Two need one more thing, and
`--for` says so rather than letting you discover it:

**IBM Bob** needs `"http.systemCertificates": false` in its settings. VS Code's proxy
layer hands the extension host an explicit CA list whenever that setting is on, and an
explicit list *replaces* Node's trust store, dropping `NODE_EXTRA_CA_CERTS` with it.
Writing that setting is a write to your configuration, which this tool does not do — so
Bob's own model calls are not read until you change it yourself. `agentop configure bob
enable` is the command that writes it, as part of a real install.

**Pi** sends no session header, so every Pi conversation lands in one bucket here.
Separating them needs an extension file in Pi's agent directory, which is another write
this tool will not make.

**OpenCode**'s model traffic leaves its background service, not the child process, so a
service that is already running keeps its own environment. Restart it, or its requests
will not appear.

---

## Troubleshooting

**`zsh: command not found: cortex-portable`** — the binary is not on your `PATH`.
That is normal: downloading a file does not install it. Use `./cortex-portable` from
the directory holding it, its full path from anywhere else, or move it onto your `PATH`
(see [Install](#install)). `./cortex-portable help` prints the three spellings for
your case.

**`no cortex-portable is running`** — start one: `cortex-portable run`. The message
names what it probed and where it looked. It will not fall back to an installed Cortex.

**`bundle.crt does not exist yet`** — the server writes it at startup. Start the server
first. The four variables that name that file *replace* a tool's trust store, so
pointing them at a missing file would break every HTTPS call the child makes; this
fails early instead.

**`is not empty and has no portable.json`** — a directory of that name is there and
this tool did not create it. It will not adopt it, because `rm` would then delete
something that is not ours. Use `--dir` to name another path.

**`a cortex-portable is still serving`** on `rm` — stop it with Ctrl-C in its own
shell first. Removing the trust files from under a running bridge fails every in-flight
agent with no explanation.

**`47800 is already in use`** — another cortex-portable, or something else. Nothing has been
created. Stop it, or run elsewhere.

**The agent runs but nothing is recorded.** Its traffic may not be going through the
proxy. Check with `cortex-portable exec -- curl -sv https://api.anthropic.com/v1/messages`:
if that appears in `/v1/sessions` and your agent does not, the agent is not reading the
proxy variables — see the per-agent notes above.

**A Go program is not intercepted on macOS.** Expected, and it is Cortex's own
behaviour: a Go binary cannot be pointed at a CA file by environment on macOS, so the
bridge tunnels Go clients there rather than breaking them. Their requests are still
recorded as tunnels; their bodies are not read.

---

## What this is

A single binary that contains the parts of [Cortex](https://github.com/rossoctl/cortex)
it needs — the proxy, the TLS bridge, the plugin pipeline, the session store and the
session API, imported as a library — plus the client half of `agentop`, which it
re-implements because that one is a `main` package Go cannot import.

It is **not** a fork. Cortex is a dependency, pinned by version, and this project makes
no changes to that repository at all. If you want the full product — a background
service, agent configuration written for you, the `agentop` TUI, context compaction,
policy plugins, Kubernetes — install Cortex itself.

The design, including why each decision is the way it is, is in
[`docs/design.md`](docs/design.md). What is and is not implemented, what was measured,
and what is still missing is in
[`docs/implementation-report.md`](docs/implementation-report.md).
