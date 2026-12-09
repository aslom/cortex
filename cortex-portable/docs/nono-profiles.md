# Running cortex-portable under nono: the two profiles

[nono](https://github.com/nolabs-ai/nono) sandboxes a process and filters its network.
cortex-portable has two halves — a **server** that writes and listens, and an **agent**
that writes nothing — so running the pair under nono needs **two profiles**, not one, and
they have to agree with each other about four things: the five pinned ports, the directory
name, the `trust/` subdirectory, and which CA variable *extends* a trust store versus
*replaces* it.

`cortex-portable nono` generates both from the same constants the binary itself uses, so a
mismatched pair is impossible rather than merely discouraged. It is the one command here
that writes outside the directory `run` owns, so it prints every path first and refuses to
overwrite.

## Quickstart

```sh
cortex-portable nono                      # writes two .json files into the current directory

mkdir -p ~/.config/nono/profiles
cp nono-cortex-portable.json ~/.config/nono/profiles/cortex-portable.json
cp nono-claude-cortex.json   ~/.config/nono/profiles/claude-cortex.json
nono profile validate cortex-portable
```

Then two shells:

```sh
# shell 1 -- the server
nono run -p cortex-portable -- cortex-portable run --dir "$PWD/.cortex-portable"

# shell 2 -- the agent
nono run -p claude-cortex -- claude
```

The `cp` is left to you on purpose: where nono looks for profiles is nono's business, and
`cortex-portable nono` never writes into `~/.config/nono`.

**The file name is not the profile name.** `nono run -p NAME` takes the name *inside* the
file (`meta.name`), and nono finds it by the file being called `NAME.json` in its own
directory — which is why the `cp` renames: `nono-cortex-portable.json` →
`cortex-portable.json`.

## Before the agent starts: the trust files must exist

The agent profile names two files and nono grants read access to exactly those paths. They
have to be there when the agent starts:

```
<dir>/trust/ca.crt       the bridge CA
<dir>/trust/bundle.crt   that CA plus this machine's roots
```

`cortex-portable run` writes both. Without a server you can make them yourself, because the
CA is embedded in the binary and byte-identical in every copy:

```sh
mkdir -p .cortex-portable/trust
cortex-portable ca > .cortex-portable/trust/ca.crt
cat .cortex-portable/trust/ca.crt /etc/ssl/cert.pem > .cortex-portable/trust/bundle.crt
```

## The server profile — `nono-cortex-portable.json`

Two grants, and nothing else:

```json
{
  "meta": {
    "name": "cortex-portable",
    "description": "Run cortex-portable's server. Binds 47800-47804 on loopback so an agent in another sandbox can reach the forward proxy. On macOS the port range is intent, not enforcement: Seatbelt cannot filter by port."
  },
  "network": {
    "open_port_range": [[47800, 47804]]
  },
  "filesystem": {
    "allow": ["$HOME/proj/.cortex-portable"]
  }
}
```

| Grant | Why |
|---|---|
| `open_port_range` 47800–47804 | the five pinned ports: forward proxy, session API, stats, transparent (pinned, never bound), health |
| `filesystem.allow` on the one directory | the only place the server writes: config, `trust/`, `sessions/`, `cost/`, the descriptor, the pid file |

A path under `$HOME` is written as `$HOME/...` — nono expands `$HOME`, `$WORKDIR`, `$TMPDIR`
and `$XDG_*` in both `set_vars` values and filesystem paths — so the generated file is
shareable between machines instead of pinned to one username. A path outside home stays
absolute, because there is nothing honest to substitute.

## The agent profile — `nono-claude-cortex.json`

```json
{
  "meta": { "name": "claude-cortex", "description": "..." },
  "network": {
    "allow_domain": ["api.anthropic.com"],
    "upstream_proxy": "127.0.0.1:47800"
  },
  "environment": {
    "set_vars": {
      "NODE_EXTRA_CA_CERTS": "$HOME/proj/.cortex-portable/trust/ca.crt",
      "SSL_CERT_FILE":       "$HOME/proj/.cortex-portable/trust/bundle.crt",
      "GIT_SSL_CAINFO":      "$HOME/proj/.cortex-portable/trust/bundle.crt",
      "REQUESTS_CA_BUNDLE":  "$HOME/proj/.cortex-portable/trust/bundle.crt",
      "CURL_CA_BUNDLE":      "$HOME/proj/.cortex-portable/trust/bundle.crt",
      "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1"
    }
  },
  "filesystem": {
    "read_file": [
      "$HOME/proj/.cortex-portable/trust/ca.crt",
      "$HOME/proj/.cortex-portable/trust/bundle.crt"
    ],
    "deny": ["$HOME/proj/.cortex-portable/config.yaml"]
  }
}
```

| Entry | Why |
|---|---|
| `upstream_proxy` | nono chains its CONNECT to the forward proxy instead of terminating it |
| `allow_domain` | hostnames the agent may reach **through** the proxy. One by default |
| `NODE_EXTRA_CA_CERTS` → `ca.crt` | it **extends** Node's trust store, so it takes the CA alone |
| the four `*_CA_*`/`*_CERT_*` → `bundle.crt` | they **replace** a trust store wholesale, so they need the CA *plus* this machine's roots. Pointing them at `ca.crt` breaks every host the bridge does not terminate, which is most of them |
| `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC` | not a Cortex variable: it keeps Claude Code's own telemetry out of what you are trying to read. Drop it to see that traffic too |
| `read_file` on the two trust files | the sandbox would otherwise deny them |
| `deny` on `config.yaml` | it names the upstream model endpoint and the pipeline; being proxied does not require reading it |

**No proxy variables here on purpose.** nono sets and replaces `HTTP_PROXY`/`HTTPS_PROXY`
itself; a profile that also set them would be fighting it.

## Why the chain works, and what breaks it

Two facts about nono are load-bearing:

1. **nono's filtering proxy runs in its unsandboxed supervisor.** The hop to
   `127.0.0.1:47800` is made by nono's parent process, not by the agent — so the agent's
   sandbox needs **no port grant at all**. (A first draft of these profiles granted the
   agent `open_port` for 47800–47804. It was unnecessary.)
2. **`upstream_proxy` chains CONNECT rather than terminating it.** TLS therefore stays
   end-to-end from the agent to whatever terminates it — which is cortex-portable's
   bridge. The agent trusts **our** CA, and nono never sees plaintext.

Fact 2 holds **only while every `allow_domain` entry is a plain hostname.** nono's docs are
explicit: plain host allowlisting tunnels CONNECT without interception, so no CA is used.
Add a path glob, an endpoint rule or a credential route and nono must terminate TLS itself
to see the request — at which point there are two interceptors in series, nono's generated
CA is what the agent must trust, and nono's own documentation does not say whether that
works through an upstream proxy at all.

That is why `--allow-domain` refuses anything containing `/`, `*` or `:` rather than passing
it through. Wildcards for subdomains (`*.example.com`) belong in the file, which you can
edit.

## Caveats the files cannot state for themselves

- **`extends` is not set.** There is no built-in `claude` profile; it comes from a pack —
  `nono pull nolabs-ai/claude`, then add `"extends": ["nolabs-ai/claude"]`. Read that pack's
  own `network` block first: `allow_domain` **merges** across `extends`, so an inherited
  endpoint rule would switch TLS interception on behind you.
- **On macOS the server's port range is intent, not enforcement.** Seatbelt cannot filter
  outbound by destination port, and granting any listen port makes it permit bind and
  inbound broadly, because it cannot restrict those by port number either. On Linux it is
  real, via Landlock V4+ (kernel 6.7+). The range is still worth writing: enforced where it
  can be, stated where it cannot.
- **Go programs ignore `SSL_CERT_FILE` on macOS** — `crypto/x509` excludes darwin — so
  Go-based tools inside the agent's sandbox will not trust the bridge whatever this file
  sets. Nothing in the profile can fix that.

## Flags

```
cortex-portable nono [--server] [--agent] [--dir DIR] [--out DIR]
```

| Flag | Effect |
|---|---|
| `--server` | only the server profile |
| `--agent` | only the agent profile. **Neither flag means both** — the pair is the only configuration that actually works, since one half chains to a server the other half starts |
| `--dir DIR` | the portable directory the profiles should refer to, instead of `./.cortex-portable`. Resolved by the same function `run` and `rm` use, so a path this accepts is one `run` would accept |
| `--out DIR` | write the files into `DIR` instead of the current directory. Must already exist |
| `--allow-domain HOST` | a host the agent may reach through the proxy, repeatable. Replaces the default list. Hostnames only |
| `--force` | replace the files if they already exist |

Files are written 0644 — a profile is configuration with no secret in it, and the point is
that it can be read, copied and committed. A second run **refuses** rather than overwriting,
naming every clashing file at once: these are editable samples, and a silent replace would
discard the edits that made them useful.

## Troubleshooting

| Symptom | Cause |
|---|---|
| nono cannot find the profile | the `cp` was skipped, or the file was copied under its generated name. nono wants `<profile-name>.json` in its own directory |
| the agent's TLS fails on every host | a `*_CA_*` variable points at `ca.crt` instead of `bundle.crt`, so the machine's roots are gone |
| the agent's TLS fails only on the bridged host | `trust/` is missing or was written after the agent started |
| the agent cannot reach anything | the host is not in `allow_domain`; or the server is not up, so the chained CONNECT has nowhere to go |
| a Go tool inside the agent sandbox still refuses the bridge | expected on macOS; see the caveat above |
| the server fails to bind | something else holds 47800–47804. An installed Cortex uses 47600–47604, and `cortex --portable` upstream pins this same 47800 block — only one of the two can run |

## See also

- [`design.md`](design.md) §5 for what the server writes and why, §5.5 for the three
  independent places loopback-only is enforced, and §8 for the two-sandbox test plan these
  profiles implement.
- `cortex-portable help --all` for the ports, the session API and the embedded-CA warning.
- The generator is `internal/nonoconf`; `cmd/cortex-portable/nono.go` is the command. The
  tests there cross-check the agent profile's CA variables against `clientenv.Derive`, so a
  tenth variable added to the client path cannot be forgotten here.
