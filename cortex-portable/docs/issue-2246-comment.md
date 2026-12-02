## A design for this, prototyped in `cortex-portable`

I've written up a full design for opt-in telemetry and would value feedback before any of
it gets built. The design is here, and this comment is the argument rather than the spec:

<https://github.com/aslom/cortex/blob/cortex-live-distribution/cortex-portable/docs/telemetry-design.md>

Groundwork: I read GitHub CLI's telemetry at `cli/cli@trunk` and **measured** it against
`gh 2.105.0`, and read Mozilla's data collection policy. Several of their decisions are
worth copying outright and a few are worth refusing. Specifics below, because "we looked at
what others do" is not useful without saying which parts and why.

### Three states, because a boolean forces a bad answer

| State | Recorded locally | Sent |
|---|---|---|
| `off` | no — no files at all | no |
| `local` | yes, in `.cortex-portable/telemetry/` | **no** — **the default** |
| `shared` | yes | yes, and only after an explicit yes |

**Everything is recorded locally from the first run, whether or not anyone opts in. Only
*sending* needs consent.** That one choice answers the hardest part of this issue — "explain
what data is collected and how to see it before sending and after sending" — because
before-sending becomes a `cat` of a file that is already there, not a feature somebody has
to design and the user has to trust.

It also means `off` can mean what it says. Someone declining "share anonymous usage?" is
answering about *sharing*; someone who wants nothing written at all is asking a different
question, and a boolean would silently merge the two.

### The question, since the wording is the design

The issue asks to "ask users for gift of feedback, we are small, open source, and feedback
is gold". I tried to write that without it sounding like marketing:

```
cortex-portable comes from a small open-source project, and the thing we have least
of is knowing what people actually do with it -- not opinions, but which commands
get run, with which flags, on which platforms, and where they fail. If you are
willing to share that, it genuinely is a gift, and it is the main way a small
project learns what to fix next.

Here is all of it. Nothing below is a summary -- it is the whole list.
```

…followed by the enumerated fields, the local path **before** the endpoint, the four
`telemetry` commands, and `[y/N]` with a capital N. "Here is all of it" is load-bearing: a
consent prompt that says "such as" is not consent, so there is a test that fails when a
field exists in code without a line in the prompt. The prompt and the field list cannot
drift apart in either direction.

### Flag names, never flag values — the one idea to take from `gh` unchanged

Measured:

```
$ gh repo view --json name --jq .name
  "command": "gh repo view",
  "flags": "jq,json"
```

`name` and `.name` are gone, and so is the positional argument. They build it with
`cmd.Flags().Visit`, which visits only flags the user actually set, takes `f.Name`, sorts
and joins. That makes "no personal data" a property of the code rather than a promise in a
privacy notice: `--dir /Users/me/clients/acme` can only ever be recorded as `dir`.

### Bucketing, which is where I'd depart from `gh`

The issue asks for "bucketed no precise time or numbers", and `gh` does the opposite — it
sends `"timestamp": "2026-12-02T14:24:46.152Z"`. Millisecond precision across a few events
is a behavioural fingerprint of when somebody works.

| Quantity | Sent as |
|---|---|
| time | the UTC **date**, `2026-12-02`. No clock time |
| counts | `1`, `2-5`, `6-20`, `21-100`, `100+` |
| durations | `<1m`, `1-5m`, `5-30m`, `30m-2h`, `2h+` |

**Bucket at write time, not at send time.** If the precise number never reaches the file,
then no later bug, no later feature and no compromise of the endpoint can leak it — and the
user reading the file sees exactly what the server will get, which is what makes "read it
before it leaves" mean anything.

### Errors: the cause, never the message

This issue asks for errors. `gh` collects **none** — its recording site sets only `command`
and `flags`, there is no `recover()` anywhere, and the run error is returned to the caller
and never attached to an event. I verified it: a failing `gh api` produces an event
identical in shape to a successful one. That is a real gap for a project trying to learn
what breaks.

We can close it without taking the risk, because the risk is specifically in error *text*:
Cortex's diagnostics quote paths, ports and config values on purpose. So a **closed
enumeration of causes**, assigned where the failure happens:

```
dir-refused    port-in-use    trust-unreadable    checksum-mismatch
no-terminal    config-rejected    upstream-unreachable    download-failed
```

No message, no path, no stack trace. A cause not in the list records as `other`, which is
deliberately useless and therefore an incentive to name the real one.

**No crash reports.** Mozilla classifies crash data as Category 1, but their crash reporter
can carry "memory contents, dumps, captures of screen data, or DOM data" — which the same
policy puts in **Category 4**, default-off with mandatory notice and consent. That is
exactly why Firefox's crash reporter is a separate per-crash prompt rather than part of the
telemetry stream. A Go panic trace carries goroutine stacks and argument values, so it is
Category 4 by the same reasoning.

### Mozilla's categories as a review vocabulary

Worth adopting independently of anything else, because it makes a field list reviewable
instead of arguable. Every field declares a category, and **3 and 4 are excluded by
construction** — Category 3 is stored content and communications, which for us is exactly
the session API's prompts and completions, and Category 4 is identifiable data. For
`cortex` that boundary matters more than it does for the portable build: the session API
has no authentication and its payloads hold raw prompts, so "telemetry cannot see it" needs
to be an import-graph fact, not a convention.

### Sending: one attempt, a ledger, and no duplicates

```sh
cortex-portable telemetry show      # print what would be sent. Never sends
cortex-portable telemetry send      # send what has not been sent. One attempt
cortex-portable telemetry forget    # delete locally, and request deletion
cortex-portable telemetry status    # state, id, and what went where when
```

`sent.json` records each batch as a line range of the event file, plus a timestamp and the
destination host. `send` takes everything after the last **successful** range and makes one
HTTP request — 2s timeout, no auth token, no retries, no backoff. A failure records
`ok:false` and returns non-zero; the lines stay eligible for the next time the user runs the
command, which is not a retry because nothing happens without them asking again.

Recording the destination is what answers "after sending retrieve": `telemetry status` can
say *these buckets, on this date, to this host*. Exactly-once is not promised and the design
says so — if the request succeeds and the response is lost, the batch is sent again.
Double-counting on the server is an acceptable failure; dropping somebody's only copy is
not, and the batch id makes server-side de-duplication available to whoever wants it.

### Things I'd refuse, with reasons

- **`gh`'s opt-out default.** Its `ParseTelemetryState` ends in an unconditional `return
  Enabled` and there is no prompt anywhere. Defensible for a tool you install; not for a
  binary whose one promise is that it writes nothing you did not approve.
- **Sampling.** `gh` defaults to **1%** (`sampleRate := 1`), and — worth knowing if you
  ever use their log mode as a reference — the sample rate is passed only on the enabled
  path, never the logging one. So `GH_TELEMETRY=log` prints a payload every time while the
  real thing transmits one in a hundred. For a project this size, 1% of the data is noise.
  Sample everything; keep volume down by bucketing instead.
- **An identifier in `$HOME`.** `gh` keeps its device id in `~/.local/state/gh/device-id`
  so the question is asked once per machine. For the portable build that would put a
  footnote on the central guarantee, so the id lives in the directory and a second
  directory asks again. **For `cortex` proper this inverts** — there already is a
  `~/.cortex`, so per-machine is the natural choice there.
- **Detached background sending.** `gh` spawns a detached child and never waits. Right for
  a CLI run constantly; wrong for a foreground server somebody is watching, where a failed
  send should appear on their terminal.

### Two implementation details from `gh` worth stealing verbatim

- **`os.Link` to create the identifier.** Their `getOrCreateDeviceID` writes a temp file
  then hard-links it into place, because `os.Link` fails atomically if the target exists —
  so with several processes racing on first run, exactly one wins and the losers re-read the
  winner's value. Two commands in one pipeline cannot mint two identities.
- **The payload never appears in `argv`.** They pass it to the child over stdin with a
  comment saying it is "so that it is not visible to other users through process argument
  inspection (e.g. `ps aux`)".

### What I'd want decided before building it

1. **The endpoint.** Mine is a placeholder. What it is, who runs it, what retention applies,
   and whether it accepts unauthenticated POSTs are project decisions. The design is
   testable end to end against a local server until then.
2. **Does `cortex` itself share this?** The field list and the bucketing should be common.
   The consent plumbing probably cannot be: an installed Cortex has a home directory and a
   service that runs unattended, so the ask-on-first-run moment is `agentop setup`, not a
   server start.
3. **A published field list**, checkable against what actually arrives. Glean's Dictionary
   is the model.
4. **Integrity, not privacy:** anyone can POST to an unauthenticated endpoint, so the
   numbers are only as trustworthy as its own filtering. Better said now than discovered
   later.

The one decision I would most like a second opinion on: **recording locally by default**.
It writes a file nobody explicitly asked for, inside a directory they did approve. The
alternative — nothing until consent — makes the consent prompt *describe* data instead of
*showing* it, which I think is the worse trade. But it is a trade.

---

Nothing here is built yet — `internal/stats/consent.go` holds the consent record, the
schema-versioned re-ask and the device id, and nothing imports it. I did not want to write
the collection or the sender before the field list and the three states had been argued
over, since those are the parts that are hard to change once anyone has agreed to them.

Related: #1924. The portable build is at
<https://github.com/aslom/cortex/tree/cortex-live-distribution/cortex-portable>.
