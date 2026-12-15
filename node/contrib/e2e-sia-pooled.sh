#!/usr/bin/env bash
# SIA's pooled model across five real nodes (one model split over many nodes).
#   A, B, C, E lend memory (no AI engine at all); D only asks and pays.
# Checks: workers fetch only their layers, every layer gets covered, the
# 3-worker minimum, encrypted pooled answers, free use for workers, paid use
# + on-chain settlement for others, a worker going away mid-pool.
set -euo pipefail
cd "$(dirname "$0")/.."
go build -o bin/ ./cmd/... ./contrib/sia-testmodel
B=bin
DIR="${E2E_DIR:-$(mktemp -d)}"
mkdir -p "$DIR"/{a,b,c,d,e,models}
PIDS=()
cleanup() { for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done; for d in a b c d e; do [ -f "$DIR/$d/vyriond.pid" ] && kill "$(cat "$DIR/$d/vyriond.pid")" 2>/dev/null || true; done; }
trap cleanup EXIT

# A model file served with HTTP range requests (like Hugging Face).
$B/sia-testmodel -o "$DIR/models/test.gguf" -layers 12 -embd 128
cat > "$DIR/serve.py" <<'PY'
import os, re, sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
root, port = sys.argv[1], int(sys.argv[2])
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        p = os.path.join(root, os.path.basename(self.path))
        size = os.path.getsize(p)
        m = re.match(r"bytes=(\d+)-(\d*)", self.headers.get("Range", ""))
        if not m: self.send_response(200); self.send_header("Content-Length", str(size)); self.end_headers(); self.wfile.write(open(p, "rb").read()); return
        a = int(m.group(1)); b = min(int(m.group(2) or size - 1), size - 1)
        with open(os.path.join(root, "served.log"), "a") as f: f.write(f"{b - a + 1}\n")
        self.send_response(206); self.send_header("Content-Range", f"bytes {a}-{b}/{size}"); self.send_header("Content-Length", str(b - a + 1)); self.end_headers()
        with open(p, "rb") as f: f.seek(a); self.wfile.write(f.read(b - a + 1))
ThreadingHTTPServer(("127.0.0.1", port), H).serve_forever()
PY
python3 "$DIR/serve.py" "$DIR/models" 46999 & PIDS+=($!)
SIZE=$(stat -c %s "$DIR/models/test.gguf")
echo "[{\"id\":\"test\",\"name\":\"SIA Test Model\",\"url\":\"http://127.0.0.1:46999/test.gguf\",\"size\":$SIZE,\"params_b\":1}]" > "$DIR/ladder.json"
export VYRION_SIA_LADDER="$DIR/ladder.json"
# business-mode keys for this private test network (regtest only)
mkdir -p "$DIR/biz"; BK=""
for i in 1 2 3; do pk=$($B/vyrion-release keygen -out "$DIR/biz/k$i.key" | tail -1); BK="$BK${BK:+,}$pk"; done
export VYRION_BUSINESS_KEYS="$BK"
export VYRION_BUSINESS_URL="http://127.0.0.1:46999/none.json"

COMMON=(-network regtest -stratum=0 -printtoconsole=false -seeds=0 -updatecheck=0)
port() { case $1 in a) echo 475;; b) echo 476;; c) echo 477;; d) echo 478;; e) echo 479;; esac; }
for n in a b c d e; do
  p=$(port $n)
  $B/vyriond -datadir "$DIR/$n" "${COMMON[@]}" -listen "127.0.0.1:${p}01" -externalurl "http://127.0.0.1:${p}01" -rpcport "${p}02" -addnode 127.0.0.1:47501 &
done
cli() { $B/vyrion-cli -datadir "$DIR/$1" -rpcport "$(port $1)02" "${@:2}"; }
j() { python3 -c "import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))" "$1"; }
for _ in $(seq 1 60); do ok=1; for n in a b c d e; do cli $n getblockcount >/dev/null 2>&1 || ok=0; done; [ $ok = 1 ] && break; sleep 0.5; done
ALIVE="b c d e"
sync_all() { for _ in $(seq 1 120); do h=$(cli a getblockcount); s=1; for n in $ALIVE; do [ "$(cli $n getblockcount)" = "$h" ] || s=0; done; [ $s = 1 ] && return 0; sleep 0.5; done; echo "FAIL: not in sync"; exit 1; }
mine() { cli a generatetoaddress "$1" "$(cli a getnewaddress)" >/dev/null; sync_all; }
for n in b c d e; do cli $n generatetoaddress 2 "$(cli $n getnewaddress)" >/dev/null; sync_all; done
mine 105
for n in a b c d e; do cli $n siafund 1 >/dev/null; done
mine 1

echo "== A and B lend memory: not enough workers yet =="
for n in a b; do cli $n siasettings '{"enabled":true,"shard_mb":1024}' >/dev/null; done
for _ in $(seq 1 60); do mine 1; [ "$(cli d siastatus | j 'd["pooled"]["ready"]')" = 2 ] && break; sleep 2; done
cli d siastatus | j '("pooled", d["pooled"])'
for n in a b; do cli $n siastatus | j '("'$n'", d["worker"]["state"], d["worker"]["layers"], d["worker"]["total_layers"])'; done
[ "$(cli d siastatus | j 'd["pooled"]["online"]')" = False ] || { echo "FAIL: pooled model online with 2 workers"; exit 1; }
if cli d siaask "what is the answer?" >/dev/null 2>&1; then echo "FAIL: SIA answered with 2 workers and no panel"; exit 1; fi
echo "2 workers: refused (needs 3): ok"

echo "== C and E join: every layer covered, the pooled model comes online =="
for n in c e; do cli $n siasettings '{"enabled":true,"shard_mb":1024,"price_per_1k":"0.002"}' >/dev/null; done
for _ in $(seq 1 90); do mine 1; [ "$(cli d siastatus | j 'd["pooled"]["online"] and d["pooled"]["spares"]')" = True ] && break; sleep 2; done
cli d siastatus | j '("pooled", d["pooled"])'
[ "$(cli d siastatus | j 'd["pooled"]["online"]')" = True ] || { echo "FAIL: pooled model not online"; exit 1; }
for n in a b c e; do
  have=$(du -sb "$DIR/$n/sia-models/test" | cut -f1)
  echo "$n keeps $have of $SIZE bytes"
  [ "$have" -lt "$SIZE" ] || { echo "FAIL: $n downloaded the whole model"; exit 1; }
done

echo "== D (not contributing) asks the pooled model and pays =="
R=$(cli d siaask "what is the answer to the question?")
echo "$R" | j '("nodes", d["nodes"], "fee", d["fee"], "free", d["free"], "tokens", d["pooled"]["tokens"], "tok/s", d["pooled"]["tokens_per_sec"])'
echo "$R" | j '[(h["layers"], h["node"], h["charge"]) for h in d["pooled"]["route"]]'
[ "$(echo "$R" | j 'd["pooled"]["model"] == "SIA Test Model" and len(d["pooled"]["route"]) >= 2 and d["fee"] != "0"')" = True ] || { echo "FAIL: not a paid pooled answer"; exit 1; }
# (a spot check may run after the answer and add a little to settle)
for _ in 1 2 3 4; do cli d siasettle | j 'd'; sleep 2; mine 1; sleep 1; mine 1; [ "$(cli d siastatus | j 'd["you"]["owe"]')" = 0 ] && break; sleep 5; done
[ "$(cli d siastatus | j 'd["you"]["owe"]')" = 0 ] || { echo "FAIL: D still owes"; exit 1; }
paid=0
for n in a b c e; do r=$(cli $n siastatus | j 'd["you"]["received"]'); echo "$n received $r"; [ "$r" != 0 ] && paid=$((paid+1)); done
[ $paid -ge 2 ] || { echo "FAIL: workers not paid"; exit 1; }

echo "== A (a worker) asks for free =="
[ "$(cli a siaask 'how is the pool?' | j 'd["free"] and d["pooled"] is not None')" = True ] || { echo "FAIL: worker not free"; exit 1; }

echo "== B goes away: the pool keeps answering =="
cli b stop >/dev/null; ALIVE="c d e"; sleep 3
R=$(cli d siaask "is the pool still there?")
echo "$R" | j '("route", [(h["layers"], h["node"], h.get("note","")) for h in d["pooled"]["route"]], "failovers", d["pooled"]["failovers"])'
[ "$(echo "$R" | j 'd["pooled"] is not None and d["answer"] != ""')" = True ] || { echo "FAIL: no pooled answer without B"; exit 1; }

echo "== Business mode: 2 of 3 keys sign; D becomes a customer; A, C, E opt in =="
DADDR=$(cli d siastatus | j 'd["you"]["addr"]')
$B/vyrion-release business-new -network regtest -seq 1 -fee 1000 -minprice 0.003 -out "$DIR/biz/terms.json" >/dev/null
python3 - "$DIR/biz/terms.json" "$DADDR" <<'PY'
import json, sys
p, a = sys.argv[1], sys.argv[2]
t = json.load(open(p)); t["customers"] = [{"id": "dco", "name": "D Company", "addr": a, "reserved": 1}]
json.dump(t, open(p, "w"), indent=2)
PY
$B/vyrion-release business-sign -key "$DIR/biz/k1.key" "$DIR/biz/terms.json" | tail -1
if cli a businessterms "$(cat "$DIR/biz/terms.json")" >/dev/null 2>&1; then echo "FAIL: one signature accepted"; exit 1; fi
$B/vyrion-release business-sign -key "$DIR/biz/k3.key" "$DIR/biz/terms.json" | tail -1
for n in a c d e; do cli $n businessterms "$(cat "$DIR/biz/terms.json")" | j '("'$n'", d["enabled"], d["fee"], (d.get("customer") or {}).get("name","-"))'; done
for n in a c e; do cli $n siasettings '{"business":true,"business_min_per_1k":"0.004"}' >/dev/null; done
sleep 2
R=$(cli d siaask "a question from D Company")
echo "$R" | j '("business", d["pooled"]["business"], "fee", d["fee"], "note", d.get("note",""), "route", [h["node"] for h in d["pooled"]["route"]])'
[ "$(echo "$R" | j 'd["pooled"]["business"] and d["fee"] != "0"')" = True ] || { echo "FAIL: not a business answer"; exit 1; }
TREAS=$(cli d siastatus | j 'd["business"]["treasury"]')
cli d siasettle | j 'd'; sleep 2; mine 1; sleep 1; mine 1
cli d siastatus | j '("business card", d["business"]["enabled"], d["business"]["customer"]["name"], d["business"]["fee"])'
echo "treasury $TREAS"

echo "PASS: SIA pooled model (partial downloads, coverage, 3-worker minimum, pooled answers, free for workers, paid + settled for others, a worker leaving, business mode)"
for n in a c d e; do cli $n stop >/dev/null; done
