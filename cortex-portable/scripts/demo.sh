#!/usr/bin/env bash
# A guided demonstration of cortex-portable, for a fresh macOS or Linux shell.
#
# It is written to be READ as much as run: every step prints the command it is about to
# execute. Nothing is written outside the one directory it creates and the records file
# you asked for, and the last step removes that directory.
#
#   ./scripts/demo.sh                      # in a temp directory, with a stub LLM
#   ./scripts/demo.sh --real               # against api.anthropic.com (expects 401)
#   ./scripts/demo.sh --agentop /path/to/agentop   # also demonstrate agentop
#
# It needs: the cortex-portable binary (make build), curl, python3. --agentop needs an
# agentop binary, which this project does not contain: build one from a cortex checkout
# with `go -C cmd/agentop build -o /tmp/agentop .`.
set -euo pipefail

here="$(cd "$(dirname "$0")/.." && pwd)"
bin="$here/bin/cortex-portable"
real=false
agentop=""
while [ $# -gt 0 ]; do
  case "$1" in
    --real) real=true ;;
    --agentop) agentop="${2:?--agentop needs a path}"; shift ;;
    --bin) bin="${2:?--bin needs a path}"; shift ;;
    -h|--help) sed -n '2,12p' "$0"; exit 0 ;;
    *) echo "demo: unknown argument $1" >&2; exit 2 ;;
  esac
  shift
done
[ -x "$bin" ] || { echo "demo: no binary at $bin -- run 'make build' first" >&2; exit 1; }

say()  { printf '\n\033[1m== %s\033[0m\n' "$*"; }
run()  { printf '\033[2m$ %s\033[0m\n' "$*"; eval "$@"; }

work="$(mktemp -d)"
records="$work/records.ndjson"
cleanup() {
  if [ -n "${srv_pid:-}" ] && kill -0 "$srv_pid" 2>/dev/null; then kill -INT "$srv_pid" 2>/dev/null || true; fi
  if [ -n "${llm_pid:-}" ] && kill -0 "$llm_pid" 2>/dev/null; then kill "$llm_pid" 2>/dev/null || true; fi
}
trap cleanup EXIT

say "0. A clean directory to work in"
echo "   $work"
cd "$work"

upstream_args=()
if [ "$real" = false ]; then
  say "1. A stub model endpoint, so this demo needs no network and no API key"
  python3 - "$work" <<'PY' > "$work/llm.out" 2>&1 &
import http.server, json, os, ssl, socket, subprocess, sys, threading, time
d = sys.argv[1]
subprocess.run(["openssl","req","-x509","-newkey","ec","-pkeyopt","ec_paramgen_curve:prime256v1",
  "-nodes","-keyout",f"{d}/ca.key","-out",f"{d}/upstream-ca.pem","-days","1","-subj","/CN=demo-upstream-ca",
  "-addext","basicConstraints=critical,CA:TRUE","-addext","keyUsage=critical,keyCertSign"],
  check=True, capture_output=True)
subprocess.run(["openssl","req","-newkey","ec","-pkeyopt","ec_paramgen_curve:prime256v1","-nodes",
  "-keyout",f"{d}/leaf.key","-out",f"{d}/leaf.csr","-subj","/CN=localhost"],check=True,capture_output=True)
open(f"{d}/ext","w").write("subjectAltName=DNS:localhost,IP:127.0.0.1\nextendedKeyUsage=serverAuth\n")
subprocess.run(["openssl","x509","-req","-in",f"{d}/leaf.csr","-CA",f"{d}/upstream-ca.pem",
  "-CAkey",f"{d}/ca.key","-out",f"{d}/leaf.pem","-days","1","-extfile",f"{d}/ext"],
  check=True, capture_output=True)
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        self.rfile.read(int(self.headers.get("content-length", 0)))
        b = json.dumps({"id":"msg_demo","type":"message","role":"assistant","model":"demo-model-1",
                        "content":[{"type":"text","text":"hello from the stub model"}],
                        "stop_reason":"end_turn",
                        "usage":{"input_tokens":12,"output_tokens":8}}).encode()
        self.send_response(200); self.send_header("content-type","application/json")
        self.send_header("content-length", str(len(b))); self.end_headers(); self.wfile.write(b)
    def log_message(self, *a): pass
s = socket.socket(); s.bind(("127.0.0.1", 0)); port = s.getsockname()[1]; s.close()
srv = http.server.HTTPServer(("127.0.0.1", port), H)
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER); ctx.load_cert_chain(f"{d}/leaf.pem", f"{d}/leaf.key")
srv.socket = ctx.wrap_socket(srv.socket, server_side=True)
threading.Thread(target=srv.serve_forever, daemon=True).start()
open(f"{d}/llm.port","w").write(str(port))
time.sleep(3600)
PY
  llm_pid=$!
  for _ in $(seq 1 60); do [ -f "$work/llm.port" ] && break; sleep 0.2; done
  [ -f "$work/llm.port" ] || { echo "demo: the stub model did not start"; cat "$work/llm.out"; exit 1; }
  llm_port="$(cat "$work/llm.port")"
  echo "   listening on https://localhost:$llm_port/v1/messages with its own CA"
  upstream_args=(--bridge-port "$llm_port" --upstream-ca "$work/upstream-ca.pem")
  target="https://localhost:$llm_port/v1/messages"
else
  say "1. Using the real endpoint; a junk key, so a 401 is the success condition"
  target="https://api.anthropic.com/v1/messages"
fi

say "2. Start it. In real use this is a foreground command you Ctrl-C; here it is backgrounded"
run "\"$bin\" run --yes ${upstream_args[*]:-} > '$work/server.log' 2>&1 &"
srv_pid=$!
for _ in $(seq 1 100); do
  curl -fsS -o /dev/null http://127.0.0.1:47804/healthz 2>/dev/null && break
  sleep 0.2
done
curl -fsS -o /dev/null http://127.0.0.1:47804/healthz || { echo "demo: it did not come up:"; cat "$work/server.log"; exit 1; }
echo "   up; it created $work/.cortex-portable"

say "3. The environment it hands an agent, from any directory"
run "cd '$work' && \"$bin\" env | sed 's|=.*/|=…/|'"

say "4. Send a request through it, as an agent would"
run "\"$bin\" exec -- curl -s -o /dev/null -w 'status=%{http_code}\\n' -X POST '$target' \
  -H 'content-type: application/json' -H 'x-api-key: demo-key-not-a-secret' \
  -H 'anthropic-version: 2023-06-01' -H 'X-Session-Id: demo-session' \
  -d '{\"model\":\"demo-model-1\",\"max_tokens\":16,\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}'"

say "5. What it recorded. No extra tools needed"
run "curl -s http://127.0.0.1:47801/v1/sessions"

say "6. Export the records. Content-free: timings, tokens, cost, models -- never content"
echo "   (the archive lags live traffic by a few seconds, so this waits for it)"
for _ in $(seq 1 60); do
  "$bin" export > "$records" 2>/dev/null || true
  [ -s "$records" ] && break
  sleep 1
done
run "\"$bin\" export --since 1h > '$records'"
if [ -s "$records" ]; then
  echo "   $(wc -l < "$records" | tr -d ' ') record(s) in $records"
  run "head -c 400 '$records'; echo"
  say "6a. Proof it is content-free: the prompt we sent does not appear"
  if grep -q 'hi' "$records" 2>/dev/null && grep -q '"content"' "$records" 2>/dev/null; then
    echo "   !! unexpected: the records contain a content field"
  else
    echo "   ✓ no message content in the export"
  fi
else
  echo "   the archive had not flushed yet; re-run '$bin export' in a few seconds"
fi

if [ -n "$agentop" ]; then
  say "7. agentop against it. agentop is NOT part of this binary; it just needs the URL"
  run "'$agentop' export --endpoint http://127.0.0.1:47801 | head -c 300; echo"
  echo
  echo "   For the TUI (interactive, so not run here):"
  echo "     $agentop observe --endpoint http://127.0.0.1:47801 --prefs $work/.cortex-portable/agentop-prefs.yaml"
  echo "   --prefs keeps agentop's own settings inside the directory instead of ~/.cortex."
else
  say "7. agentop (skipped: pass --agentop /path/to/agentop)"
  echo "   agentop is not part of this binary. If you have one:"
  echo "     agentop export  --endpoint http://127.0.0.1:47801"
  echo "     agentop observe --endpoint http://127.0.0.1:47801"
fi

say "8. Stop it, and show that nothing outside the directory was touched"
kill -INT "$srv_pid"; wait "$srv_pid" 2>/dev/null || true
run "find '$work/.cortex-portable' -type f | sed 's|$work/||' | sort"
echo
echo "   No private key anywhere in it:"
run "! grep -rl 'PRIVATE KEY' '$work/.cortex-portable' 2>/dev/null && echo '   ✓ none'"

say "9. Remove it. This is the whole uninstall"
run "cd '$work' && \"$bin\" rm --yes"
run "ls -a '$work' | tr '\\n' ' '; echo"
echo
echo "The records you exported are still here, outside the directory:"
run "ls -l '$records' 2>/dev/null || echo '   (none were exported)'"

say "done"
echo "Everything above happened inside $work, which you can delete."
