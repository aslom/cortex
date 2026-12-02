# Telemetry design: local always, shared only if you say so

**Status: designed, not built.** `internal/stats/consent.go` exists and nothing imports
it. This document is what to build and, more usefully, the reasons — several of which are
arguments against the obvious design.

Issue: [rossoctl/cortex#2246](https://github.com/rossoctl/cortex/issues/2246), which asks
for "basics such as version installed, usage rough statistics (bucketed no precise time
or numbers) commands used, errors" and to "ask users for gift of feedback… explain what
data is collected and how to see it before sending and after sending". Related:
[#1924](https://github.com/rossoctl/cortex/issues/1924). The comparison throughout is to
GitHub CLI's telemetry, which was read at `cli/cli@trunk` and **measured** on `gh
2.105.0`, and to Mozilla's data collection policy. What was borrowed and what was
rejected is in §9.

---

## 1. The three states, because two is not enough

Most tools have a boolean. This has three, and the middle one is the default.

| State | Recorded locally | Sent | How you get here |
|---|---|---|---|
| `off` | **no** — no files created at all | no | you asked for it: `telemetry off` |
| `local` | yes, in `<dir>/telemetry/` | **no** | **the default**, and what declining leaves you in |
| `shared` | yes | yes, when you run `telemetry send` or at exit | you said yes to the question in §3 |

**Why three.** "Opt-out by default" is the requirement, and a boolean forces a bad reading
of it. If the default were `off`, the first-run question would have nothing to show — a
consent prompt that describes data it has not collected yet is asking you to agree to a
description. If the default were `shared`, it would not be opt-in. `local` makes the
prompt in §3 able to say *here is the actual file, read it* — and makes "how to see it
before sending" (the issue's words) a `cat`, not a feature.

**`off` exists because declining must be able to mean what it says.** Somebody who
answers no to "share anonymous usage?" is answering about *sharing*. Somebody who wants
nothing written at all is asking a different question, and conflating the two would mean
one of them gets ignored. `run --no-telemetry` and `telemetry off` are that second answer,
and they delete `<dir>/telemetry/` on the way.

The default is `local` and not `shared`, which is the whole point: **nothing leaves this
machine until somebody says yes.**

---

## 2. What is on disk

Inside the one approved directory, so `rm` is still complete and the §5 guarantee still
needs no footnote.

```
.cortex-portable/
  telemetry/
    consent.json        the answer, the schema it was given under, the device id
    events.ndjson       one JSON object per line, append-only, the whole record
    sent.json           what was sent, when, and to where -- the duplicate guard
```

Three files rather than one, because they have three different lifetimes: the answer is
written once, the events grow, and the ledger grows only when something is sent. A single
file would mean rewriting the answer every time a command runs.

**`events.ndjson` is append-only and line-delimited** so that a crash mid-write costs one
truncated line rather than the file, and so that `telemetry show` can stream it. A JSON
array would need rewriting from the start on every event and would be unreadable if
interrupted.

### Rule 4 applies

> **Everything listed in the approval prompt is everything that exists in the directory.**
> Add a file, add a line.

So `live.Setup`'s printed listing gains `telemetry/` and its three files, and the test
that asserts the listing matches the directory gains them too. This is not optional
paperwork: a file appearing in that directory that the prompt did not name is the one
thing this project cannot ship.

---

## 3. The question, asked once

Worth writing out, because the wording *is* the design. It is shown after the directory
listing is approved and before the server binds — a separate question from the directory
one, because `--yes` approves a directory and must never approve this.

```
One more question, and it will not be asked again.

cortex-portable comes from a small open-source project, and the thing we have least
of is knowing what people actually do with it -- not opinions, but which commands
get run, with which flags, on which platforms, and where they fail. If you are
willing to share that, it genuinely is a gift, and it is the main way a small
project learns what to fix next.

Here is all of it. Nothing below is a summary -- it is the whole list.

  Recorded on this machine either way, and deleted with `rm`:
      /Users/you/proj/.cortex-portable/telemetry/events.ndjson

  Sent to telemetry.cortex.rossoctl.io, ONLY if you say yes:
      a random id for this directory   9f3a2c...   (new; not your machine, not you)
      this binary                      v0.10.4-portable.6
      platform                         darwin / arm64
      which commands ran               run, exec            -- names only
      which flags were set             dir, yes             -- names, NEVER values
      how many times, roughly          2-5                  -- bucketed, not counted
      when, roughly                    2026-12-02           -- to the day, not the second
      what went wrong                  port-in-use          -- from a fixed list

  Never, and not as a matter of policy -- there is no code that could:
      nothing you typed. No prompts, no completions, no model responses, no file
      paths, no directory names, no repository names, no hostnames, no IP
      addresses, no environment variable values, no flag values, no error
      messages, no stack traces, no account of any kind.

  Read every byte before any of it leaves:   cortex-portable telemetry show
  Change your mind, either direction:        cortex-portable telemetry on | off
  Have what was already sent deleted:        cortex-portable telemetry forget

Share anonymous usage with the Cortex project? [y/N]
```

Four things about that text are deliberate:

- **"it is the whole list", and it has to be true.** A consent prompt that says "such as"
  is not consent. §4 is the enumeration, and §4.3 is the test that keeps the prompt and
  the code from drifting apart.
- **The local path is printed before the endpoint.** The first fact is that this is your
  data on your disk; sending is the second, optional fact.
- **`[y/N]`** — capital N. The default is no, and the prompt shows it.
- **No second ask.** A decline is an answer. `ShouldAsk` returns false for a decline
  permanently, and the only re-ask is a schema bump (§6). "Ask again in 30 days" is
  nagging: nothing changed and the answer was already given.

### The unattended case

`--yes` approves the directory listing and **never** this. An unattended run gets state
`local`: it records, it sends nothing, and it prints one line saying so with the command
to change it. This is the same judgement as `run --yes` refusing to replace its own
binary — a CI job that agreed to a directory did not agree to be a data source.

Borrowed from Glean's integration checklist, which requires that telemetry from CI is
"either not sent to the telemetry server or tagged with the `automation` tag": if a
`shared` run is detected as CI, the batch carries `automation: true` rather than being
silently mixed in with human usage. Detecting CI is `CI`/`GITHUB_ACTIONS`, as `gh` does.

---

## 4. What is collected, exactly

### 4.1 The event

```json
{"t":"2026-12-02","schema":1,"kind":"command","command":"exec","flags":["for"],"count":"2-5"}
{"t":"2026-12-02","schema":1,"kind":"error","command":"run","cause":"port-in-use"}
{"t":"2026-12-02","schema":1,"kind":"session","commands":"2-5","minutes":"5-30","bridged":"1-10"}
```

Common to every event, written once per batch rather than per line:

| Field | Example | Mozilla category |
|---|---|---|
| `device_id` | `9f3a2c…` (32 hex) | 1 — technical |
| `version` | `v0.10.4-portable.6` | 1 |
| `upstream` | the pinned `core` version | 1 |
| `os` / `arch` | `darwin` / `arm64` | 1 |
| `is_tty` | `true` | 1 |
| `ci` / `automation` | `false` | 1 |
| `schema` | `1` | — |

### 4.2 Flag NAMES, never flag values

This is the single most important property, and it is the one `gh` gets right. Measured on
`gh 2.105.0`:

```
$ gh repo view --json name --jq .name
  "command": "gh repo view",
  "flags": "jq,json"
```

The values `name` and `.name` are gone; the positional argument is gone. `gh` builds this
with `cmd.Flags().Visit`, which visits only flags the user actually set, collects
`f.Name`, sorts, and joins. **Do exactly this.** It makes "no personal data" a property of
the code rather than a promise in a document — `--dir /Users/me/clients/acme` can only
ever be recorded as `dir`.

### 4.3 The enumeration is a closed set, and a test says so

A `FieldSchema` constant already exists. Add to it the list of permitted field names, and
a test that fails when an event carries a key not in the list. The reason is the prompt in
§3: it claims to be exhaustive, so a field added in code without a line in the prompt
makes the program lie to the user. A test is the only thing that holds that.

The same test asserts the reverse — every field in the list appears in the prompt text —
so the two cannot drift in either direction.

### 4.4 Bucketing: no precise numbers, no precise times

From the issue: "bucketed no precise time or numbers". This is where the design departs
from `gh`, which sends `"timestamp": "2026-12-02T14:24:46.152Z"` — millisecond precision,
which across a few events is a behavioural fingerprint of when somebody works.

| Quantity | Sent as |
|---|---|
| time | the **UTC date**, `2026-12-02`. No clock time |
| counts | `1`, `2-5`, `6-20`, `21-100`, `100+` |
| durations | `<1m`, `1-5m`, `5-30m`, `30m-2h`, `2h+` |
| bytes / tokens | powers of ten as a range, never a figure |

Bucket at the moment of **writing**, not of sending. If a precise number is never written
to `events.ndjson`, then no later bug, no later feature and no compromise of the endpoint
can leak it — and `telemetry show` shows the user the same buckets the server will get,
which is what makes "read it before it leaves" meaningful rather than a different view of
the same data.

### 4.5 Errors: the cause, never the message

The issue asks for errors. `gh` collects **none** — its recording site sets only `command`
and `flags`, there is no `recover()` anywhere, and `runErr` is returned to the caller and
never attached to an event. So a `gh` command that fails is indistinguishable from one
that succeeds. That is a real gap for a project trying to learn what breaks.

We can do better without taking on the risk, because the risk is specifically in **error
text**: messages in this program quote paths, ports, directory names and config values by
design (see the conventions — "a diagnostic that guesses is worse than one that quotes").
Sending message text would undo §4.2 in one line.

So: **a closed enumeration of causes**, assigned at the point of failure.

```
dir-refused        port-in-use         trust-unreadable    checksum-mismatch
not-approved       no-terminal         upstream-unreachable  descriptor-foreign
update-declined    download-failed     config-rejected     bridge-failed
```

No message, no path, no stack trace, no exit code beyond the class. A cause not in the
list is recorded as `other`, which is deliberately useless and therefore an incentive to
name the real one in code.

**No crash reporting.** Mozilla classifies crash data as Category 1 but its crash reporter
can carry "memory contents, dumps, captures of screen data, or DOM data" — which the same
policy classifies as **Category 4**, default-off with mandatory notice and consent. That
is exactly why Firefox's crash reporter is a separate per-crash prompt and not part of the
telemetry stream. A Go panic trace carries goroutine stacks and argument values, so it is
Category 4 by the same reasoning. A panic here prints a trace and asks for an issue, as
`gh` does.

### 4.6 What is never collected, by construction

Nothing from Mozilla's **Category 3** (stored content and communications — saved URLs,
browsing history, file contents) or **Category 4** (identifiable data, memory dumps,
precise location). Concretely: no prompts, no completions, no model responses, no session
ids, no file paths, no hostnames, no IP addresses, no flag values, no environment variable
values, no account or email, no error text.

The session API's payloads hold raw prompts and completions, and the cost ledger holds
spend. **Neither is a telemetry source.** The import graph is how that is held (§8).

---

## 5. The device id

16 random bytes as 32 hex characters, generated by `crypto/rand`. **Not a UUID**: a v4
UUID spends four bits on version and variant markers that say nothing here, and formatting
them would mean a dependency, which `go mod tidy -diff` gates.

**Per-directory, not per-machine.** `gh` puts its id in `~/.local/state/gh/device-id`
(measured: mode `0600`, 36 bytes, no trailing newline) so the question is asked once per
machine. That was rejected here, and the convenience being given up is real:

> A promise with an exception is not a promise. "It writes only the directory you
> approved" is something a person can hold in their head and check. "It writes only that
> directory, unless you agreed to the other thing, in which case there is also a file in
> your home directory" is something nobody remembers the state of.

The cost is that a second directory asks again. Accepted: most people have one, and a
question asked twice is a smaller harm than a guarantee that needs a footnote.

**A copied directory gets a NEW id.** The directory is portable (design §5.6), so a copy
to another machine would otherwise report two machines under one identifier — quietly
corrupting the exact number the id exists to provide. `live.Relocate` calls `stats.Reset`.

**It is created only on consent.** `gh` writes its id lazily on first need, unasked. Here
the first action of the binary cannot be to write a persistent identifier nobody agreed
to; no amount of later documentation repairs that.

**Worth stealing from `gh`: the creation race.** Its `getOrCreateDeviceID` writes to a temp
file and then **hard-links** it into place, because `os.Link` fails atomically if the
target exists — so with several processes racing on first run, exactly one wins and the
losers re-read the winner's value. Two commands in one pipeline cannot mint two
identities. `consent.go` currently uses write-temp-then-rename, where last writer wins;
with `telemetry send` able to run beside `run`, the link form is the right one.

---

## 6. Consent is versioned, not timed

`FieldSchema` is a constant, stored in `consent.json` alongside the answer. The question is
re-asked **only when that number grows** — because what actually invalidates an old answer
is a change to *what is collected*. Consent to the fields in schema 1 is not consent to a
field added in schema 2.

This is better than Firefox's model and better than a reminder interval, and it is cheap:
raising `FieldSchema` is the one action a developer must take when adding a field, and the
§4.3 test fails until they do.

A corrupt or unreadable `consent.json` reads as **no record** — ask again, and never guess
yes.

---

## 7. Sending

### 7.1 Only on purpose

```sh
cortex-portable telemetry show            # print what would be sent. Never sends
cortex-portable telemetry send            # send what has not been sent. One attempt
cortex-portable telemetry on | off        # change the answer
cortex-portable telemetry forget          # delete locally, and request deletion
cortex-portable telemetry status          # the state, the id, what was sent when
```

`show` is the `GH_TELEMETRY=log` equivalent, and it is strictly better for one reason
worth noting: **`gh`'s log mode does not show you sampling.** Its sample rate defaults to
`1` — one percent — and is passed only on the `Enabled` arm, never the `Logged` one. So
`GH_TELEMETRY=log` prints a payload every time while the real thing transmits roughly one
in a hundred, and anyone reasoning about volume from log mode is off by 100×. Here there
is no sampling at all (§9), so `show` and `send` operate on the same bytes.

### 7.2 The duplicate guard, and what "no retries" means

`sent.json` is the ledger:

```json
{"batches":[
  {"id":"b7f2…","lines":[1,48],"at":"2026-12-02T14:31:00Z","to":"telemetry.cortex.rossoctl.io","ok":true},
  {"id":"c019…","lines":[49,61],"at":"2026-12-03T09:02:00Z","to":"telemetry.cortex.rossoctl.io","ok":false}
]}
```

A batch is a line range of `events.ndjson` plus a random batch id. `send` reads the ledger,
takes everything after the last **successful** range, and makes **one** HTTP attempt.

- **No retry loop, no backoff.** One attempt per batch per invocation of `send`. A failure
  records `ok:false` with the timestamp and the destination, and returns non-zero.
- A failed batch is **not** lost: the next `send` includes those lines again, because the
  ledger advances on success only. That is the next invocation's single attempt, not a
  retry of this one — the distinction being that nothing happens without the user running
  the command again.
- **Exactly-once is not promised, and the ledger says why.** If the request succeeds and
  the response is lost, the batch records `ok:false` and will be sent again. Double-count
  on the server is the acceptable failure; silently dropping a user's only copy is not.
  The batch id makes server-side de-duplication possible for whoever wants it.

The ledger records `to`, so a user who changed endpoints can see which data went where —
and it answers the issue's "after sending retrieve" directly: `telemetry status` can say
*these buckets, on this date, to this host.*

### 7.3 The request

Modelled on `gh`'s, which is deliberately unambitious:

| | |
|---|---|
| endpoint | `https://telemetry.cortex.rossoctl.io` (**to be decided** — see §10), override with `CORTEX_PORTABLE_TELEMETRY_ENDPOINT` |
| method | `POST`, JSON |
| timeout | **2 seconds**, whole request, as `gh` uses |
| auth | **none.** No token is read or attached |
| retries | none (§7.2) |
| User-Agent | `cortex-portable <version>` |
| max payload | 64 KiB; a larger batch is split by line range |

**No token, ever.** `gh`'s send command calls `cmdutil.DisableAuthCheck`; the equivalent
here is that the sender must not be able to reach credentials — it is in a package with no
access to the config or the trust directory.

**Nothing in `argv`.** `gh` passes its payload to a child process over **stdin**, with the
source comment saying it is "so that it is not visible to other users through process
argument inspection (e.g. `ps aux`)". We send in-process, so the lesson applies as a
prohibition rather than a mechanism: the payload never becomes a command-line argument,
and the endpoint override is an environment variable, not a flag.

### 7.4 At exit, if `shared`

A `shared` run sends once on clean shutdown, in the foreground, with the 2s timeout, after
the ports are closed. **Not detached**, which is where this parts company with `gh`: `gh`
spawns a detached `gh send-telemetry` child, calls `Process.Release()` and never waits.
That is right for a tool run hundreds of times a day and wrong here — this is a foreground
server that the user is watching, and a failed send should appear on their terminal rather
than in a process they cannot see. If the send fails, one line says so and names
`telemetry send`.

`Ctrl-C` must not be delayed by it: the exit path already has a 1s budget, so if the send
has not completed, it is abandoned and the batch stays unsent.

---

## 8. Where this is allowed to live

Telemetry adds a writer **and** a network client, which is the combination this project
guards hardest.

```
internal/stats/      consent, the device id, bucketing, the event record. WRITES
internal/telemetry/  the sender. NETWORK. Imports stats, imported only by cmd
```

Two packages, not one, for the same reason `internal/release` is separate from
`internal/updater`: the half that talks to the network and the half that owns the files
should be testable apart, and the sender should be reviewable in isolation.

**The guard rules this needs**, by analogy with the ones the updater merge required:

1. `internal/clientenv` must not reach `internal/stats` or `internal/telemetry` through
   any import path. `env`, `exec` and `export` promise they write nothing, anywhere; this
   is the sixth and seventh writer in AGENTS.md's rule-3 table.
2. `internal/stats` must not import `core/session`, `core/sessionapi` or anything that can
   read a prompt. §4.6 is a claim about what the code *can* see, and this is what makes it
   structural rather than careful.
3. The field-name test of §4.3.

Each should fail by name when broken, and each should be mutation-checked — put the bug
back, watch it fail — as the two merge rules were.

---

## 9. What was taken from `gh` and Firefox, and what was not

### Taken

| From | What | Why |
|---|---|---|
| `gh` | **Flag names, never values** (`Flags().Visit` → names → sort → join) | Makes the privacy claim structural. The single best idea in their design |
| `gh` | `os.Link` to create the id atomically | Two racing processes cannot mint two identities |
| `gh` | 2s timeout, no auth token, no retries | A telemetry send must never be why something is slow or fails |
| `gh` | Payload never in `argv` | Their stdin comment names the threat: `ps aux` |
| `gh` | `DO_NOT_TRACK` honoured | Cross-tool convention, free to support |
| `gh` | An inspection mode, and showing the *absence* of data explicitly (`Telemetry payload: none`) | Silence and disabled must look different |
| Firefox | **Category 1–4 vocabulary**, with 3 and 4 excluded by construction | Gives a reviewable framing: every field states its category |
| Firefox | A **deletion request** (`deletion-request` ping → `telemetry forget`) | Consent you cannot withdraw is not consent |
| Glean | The **`automation` tag** for CI-origin data | Better than discarding it and better than mixing it in silently |
| Firefox | `about:telemetry` → `telemetry show` | The user's right to read their own data before it moves |

### Rejected

| | Why not |
|---|---|
| **`gh`'s opt-out default** | Its `ParseTelemetryState` ends in an unconditional `return Enabled` and there is no prompt anywhere. Defensible for a tool people install; not here, where the binary's one promise is that it writes nothing you did not approve |
| **Sampling** (`gh` defaults to 1%) | This project is small — the issue says so. One percent of a small user base is noise. Sample everything, and keep the volume down by bucketing instead |
| **A home-directory identifier** | §5. The guarantee would need a footnote |
| **Millisecond timestamps** | §4.4. A behavioural fingerprint, and the issue asks for buckets |
| **Detached background sending** | §7.4. Right for a CLI run constantly, wrong for a foreground server somebody is watching |
| **Crash reports / stack traces** | §4.5. Category 4 by Mozilla's own reasoning, which is why their crash reporter is a separate prompt |
| **Error message text** | §4.5. This program's diagnostics quote paths and config values on purpose |
| **A second binary to send it** | `gh` has `gh send-telemetry`. See design §7.2 for what a second binary cost this project once already |

---

## 10. Open questions

1. **The endpoint does not exist.** `telemetry.cortex.rossoctl.io` is a placeholder. What
   it is, who operates it, what retention applies, and whether it is reachable without
   auth are all decisions for the Cortex project, not for this directory. Until then the
   design is testable end to end against a local server, exactly as the release tests
   stand up a fake GitHub.
2. **Does cortex itself share this?** The same consent model would fit `cortex`/`agentop`,
   but an installed Cortex has a home directory to put state in and a service that runs
   unattended — so the "ask on first run" moment is `agentop setup`, not a server start.
   The field list and the bucketing should be shared; the consent plumbing probably cannot
   be.
3. **A published schema.** If this is to be useful, the field list wants to live somewhere
   a reader can check it against what arrives — Glean's Dictionary is the model.
4. **Signature over the payload.** Not for privacy but for integrity: anyone can POST
   anything to an unauthenticated endpoint, so the numbers are only as good as the
   endpoint's own filtering. Worth saying out loud rather than discovering later.
5. **Is `local` by default right?** It writes a file nobody asked for, inside a directory
   they did approve. The alternative — `off` until asked — makes the §3 prompt describe
   data rather than show it. This is the one decision here I would most like a second
   opinion on.
