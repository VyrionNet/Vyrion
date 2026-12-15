#!/usr/bin/env bash
# SIA, the pooled AI, across four real nodes.
#   A, B, C mine SIA (each with its own stand-in model); D only asks and pays.
# Checks: on-chain registration, the 3-node minimum, merged answers, free use for
# contributors, paid use + on-chain settlement for others, failover, leaving.
set -euo pipefail
cd "$(dirname "$0")/.."
go build -o bin/ ./cmd/...
B=bin
DIR="${E2E_DIR:-$(mktemp -d)}"
mkdir -p "$DIR"/{a,b,c,d}
PIDS=()
cleanup() { for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done; for d in a b c d; do [ -f "$DIR/$d/vyriond.pid" ] && kill "$(cat "$DIR/$d/vyriond.pid")" 2>/dev/null || true; done; }
trap cleanup EXIT
cat > "$DIR/llm.py" <<'PY'
import json, sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
name, port = sys.argv[1], int(sys.argv[2])
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def send(self, o):
        b = json.dumps(o).encode(); self.send_response(200); self.send_header("Content-Type", "application/json"); self.send_header("Content-Length", str(len(b))); self.end_headers(); self.wfile.write(b)
    def do_GET(self):
        if open(f"{sys.argv[3]}/down-{name}", "a+").seek(0, 2) > 0: self.send_response(503); self.end_headers(); return
        self.send({"status": "ok"})
    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length", "0"))) or b"{}")
        if self.path.startswith("/tokenize"): return self.send({"tokens": [1] * len(body.get("content", "").split())})
        if open(f"{sys.argv[3]}/down-{name}", "a+").seek(0, 2) > 0: self.send_response(500); self.end_headers(); return
        u = body["messages"][-1]["content"]
        r = f"MERGED({u.count('<<DRAFT ')}) by {name}" if "merging node" in u else f"Answer from {name}: Paris is the capital of France."
        self.send({"choices": [{"message": {"content": r}}], "usage": {"prompt_tokens": 120, "completion_tokens": 30}})
ThreadingHTTPServer(("127.0.0.1", port), H).serve_forever()
PY
COMMON=(-network regtest -stratum=0 -printtoconsole=false -seeds=0 -updatecheck=0)
port() { case $1 in a) echo 465;; b) echo 466;; c) echo 467;; d) echo 468;; esac; }
for n in a b c d; do
  p=$(port $n)
  python3 "$DIR/llm.py" "$n" "${p}90" "$DIR" & PIDS+=($!)
  $B/vyriond -datadir "$DIR/$n" "${COMMON[@]}" -modelurl "http://127.0.0.1:${p}90" -listen "127.0.0.1:${p}01" -externalurl "http://127.0.0.1:${p}01" -rpcport "${p}02" -addnode 127.0.0.1:46501 &
done
cli() { $B/vyrion-cli -datadir "$DIR/$1" -rpcport "$(port $1)02" "${@:2}"; }
j() { python3 -c "import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))" "$1"; }
for _ in $(seq 1 60); do ok=1; for n in a b c d; do cli $n getblockcount >/dev/null 2>&1 || ok=0; done; [ $ok = 1 ] && break; sleep 0.5; done
sync_all() { for _ in $(seq 1 120); do h=$(cli a getblockcount); s=1; for n in b c d; do [ "$(cli $n getblockcount)" = "$h" ] || s=0; done; [ $s = 1 ] && return 0; sleep 0.5; done; echo "FAIL: not in sync"; exit 1; }
mine() { cli a generatetoaddress "$1" "$(cli a getnewaddress)" >/dev/null; sync_all; }
for n in a b c d; do for _ in $(seq 1 40); do [ "$(cli $n getmodelstatus | j 'd["ok"]')" = True ] && break; sleep 0.5; done; done
for n in b c d; do cli $n generatetoaddress 2 "$(cli $n getnewaddress)" >/dev/null; sync_all; done
mine 105

echo "== A and B join the pool =="
for n in a b c d; do cli $n siafund 1 >/dev/null; done
mine 1
cli a siasettings '{"enabled":true}' >/dev/null; cli b siasettings '{"enabled":true}' >/dev/null
for _ in $(seq 1 20); do mine 1; [ "$(cli d siastatus | j 'd["registered"]')" = 2 ] && break; sleep 1; done
cli d siastatus | j '("registered", d["registered"], "online", d["online"])'
if cli d siaask "What is the capital of France?" >/dev/null 2>&1; then echo "FAIL: SIA must not run with 2 nodes"; exit 1; fi
echo "2 nodes: refused (needs 3): ok"

echo "== C joins: SIA comes online =="
cli c siasettings '{"enabled":true, "price_per_1k":"0.002"}' >/dev/null
for _ in $(seq 1 20); do mine 1; [ "$(cli d siastatus | j 'd["online"]')" = True ] && break; sleep 1; done
cli d siastatus | j '("online", d["online"], "live", d["live"], "models", len(d["models"]), "you free", d["you"]["free"])'

echo "== D (not contributing) asks and pays =="
R=$(cli d siaask "What is the capital of France?")
echo "$R" | j '(d["answer"], "nodes", d["nodes"], "fee", d["fee"], "free", d["free"])'
echo "$R" | j '[(x["role"], x["node"], x["charge"]) for x in d["drafts"]]'
[ "$(echo "$R" | j 'd["answer"].startswith("MERGED(3)")')" = True ] || { echo "FAIL: not a merged answer of 3 drafts"; exit 1; }
cli d siasettle | j 'd'
sleep 2; mine 1; sleep 1; mine 1
for n in a b c; do cli $n siastatus | j '("'$n' served", d["you"]["served"], "received", d["you"]["received"])'; done
for n in a b c; do
  [ "$(cli $n siastatus | j 'd["you"]["served"] == 0 or d["you"]["received"] != "0"')" = True ] || { echo "FAIL: $n worked but was not paid"; exit 1; }
done
[ "$(cli d siastatus | j 'd["you"]["owe"]')" = 0 ] || { echo "FAIL: D still owes"; exit 1; }

echo "== A (contributing) asks for free =="
cli a siaask "What is the capital of France?" | j '("free", d["free"], "fee", d["fee"], d["answer"][:20])'
[ "$(cli a siaask 'Again?' | j 'd["free"]')" = True ] || { echo "FAIL: contributor not free"; exit 1; }
echo "== the wallet's way: ask in the background, watch progress =="
ID=$(cli a siaaskstart "What is the capital of Italy?" | j 'd["id"]')
for _ in $(seq 1 120); do S=$(cli a siaaskstatus "$ID"); [ "$(echo "$S" | j 'd["done"]')" = True ] && break; echo "$S" | j '("  ", d["stage"], round(d["secs"]))'; sleep 1; done
echo "$S" | j '("done", d["done"], d.get("error",""), d["answer"]["nodes"] if d.get("answer") else None)'
[ "$(echo "$S" | j 'bool(d.get("answer"))')" = True ] || { echo "FAIL: background question"; exit 1; }
ID=$(cli a siaaskstart "Stop me" | j 'd["id"]')
cli a siaaskcancel "$ID" >/dev/null
for _ in $(seq 1 30); do S=$(cli a siaaskstatus "$ID"); [ "$(echo "$S" | j 'd["done"]')" = True ] && break; sleep 0.5; done
[ "$(echo "$S" | j 'd.get("error")')" = stopped ] || { echo "FAIL: stop ($S)"; exit 1; }

echo "== D joins too, then B's model breaks: SIA keeps answering =="
cli d siasettings '{"enabled":true}' >/dev/null
for _ in $(seq 1 20); do mine 1; [ "$(cli a siastatus | j 'd["live"]')" = 4 ] && break; sleep 1; done
echo x > "$DIR/down-b"
R=$(cli a siaask "Still there?")
echo "$R" | j '(d["answer"], [(x["role"], x["node"], x.get("error","")) for x in d["drafts"]])'
[ "$(echo "$R" | j 'sum(1 for x in d["drafts"] if x["role"]=="proposer" and not x.get("error"))')" -ge 3 ] || { echo "FAIL: no failover"; exit 1; }
rm -f "$DIR/down-b"

echo "== C stops mining SIA and leaves the pool =="
cli c siasettings '{"enabled":false}' >/dev/null
for _ in $(seq 1 20); do mine 1; [ "$(cli a siastatus | j 'd["registered"]')" = 3 ] && break; sleep 1; done
cli a siastatus | j '("registered", d["registered"], "live", d["live"])'

echo "PASS: SIA pooled AI (registration, 3-node minimum, merged answers, free for contributors, paid + settled for others, failover, leaving)"
for n in a b c d; do cli $n stop >/dev/null; done
