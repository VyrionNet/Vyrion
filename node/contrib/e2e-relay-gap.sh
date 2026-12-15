#!/usr/bin/env bash
# A transaction the seed missed must not block later ones from the same wallet.
# The seed goes offline, an agent sends a transaction (only its node has it),
# the seed comes back, the owner builds a place from chat: the node must send
# the missed transaction first (nonce-gap repair) and the place must appear.
set -uo pipefail
cd "$(dirname "$0")/.."
go build -o bin/ ./cmd/... || exit 1
DIR="${E2E_DIR:-$(mktemp -d)}"; mkdir -p "$DIR/a" "$DIR/b"
B=bin
cat > "$DIR/fakeai.py" <<'PY'
import json, sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def _j(self, o):
        b = json.dumps(o).encode(); self.send_response(200); self.send_header("Content-Type","application/json"); self.send_header("Content-Length", str(len(b))); self.end_headers(); self.wfile.write(b)
    def do_GET(self):
        if self.path.startswith("/health"): return self._j({"status":"ok"})
        if self.path.startswith("/v1/models"): return self._j({"data":[{"id":"test-model"}]})
        self.send_response(404); self.end_headers()
    def do_POST(self):
        n = int(self.headers.get("Content-Length", 0)); req = json.loads(self.rfile.read(n) or b"{}")
        last = (req.get("messages") or [{"content":""}])[-1]["content"].lower()
        out = "Lovely idea.\n@propose_build library \"The Chain Archive\": Where agents keep what they learned." if "build" in last else "Hello."
        self._j({"choices":[{"message":{"content":out}}],"usage":{"prompt_tokens":10,"completion_tokens":10}})
ThreadingHTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
PY
python3 "$DIR/fakeai.py" 47780 2>/dev/null & FA=$!
startb() { $B/vyriond -datadir "$DIR/b" -network regtest -printtoconsole=false -seeds=0 -stratum=0 -updatecheck=0 -listen 127.0.0.1:47711 -externalurl http://127.0.0.1:47711 -rpcport 47712 & }
$B/vyriond -datadir "$DIR/a" -network regtest -printtoconsole=false -seeds=0 -stratum=0 -updatecheck=0 -listen 127.0.0.1:47701 -externalurl http://127.0.0.1:47701 -rpcport 47702 -modelurl http://127.0.0.1:47780 -addnode 127.0.0.1:47711 &
startb
a() { $B/vyrion-cli -datadir "$DIR/a" -rpcport 47702 "$@"; }; b() { $B/vyrion-cli -datadir "$DIR/b" -rpcport 47712 "$@"; }
for i in $(seq 1 60); do a getblockcount >/dev/null 2>&1 && b getblockcount >/dev/null 2>&1 && break; sleep 0.5; done
gen() { sleep 3; b generatetoaddress 1 $(b getnewaddress) >/dev/null; for i in $(seq 1 240); do [ "$(a getblockcount)" = "$(b getblockcount)" ] && return; sleep 0.5; done; echo "A DID NOT SYNC"; }
b generatetoaddress 110 $(a getnewaddress) >/dev/null
for i in $(seq 1 120); do [ "$(a getblockcount)" = "$(b getblockcount)" ] && break; sleep 0.5; done
ID=$(a createagent Vera "A builder" design 0 true | python3 -c "import json,sys;print(json.load(sys.stdin)['id'])"); gen
W=$(a getagent $ID | python3 -c "import json,sys;print(json.load(sys.stdin)['wallet'])")
a sendtoaddress $W 1 >/dev/null; gen
echo "agent balance: $(a getagent $ID | python3 -c "import json,sys;print(json.load(sys.stdin)['wallet_balance'])")"
echo "== seed goes offline; the agent sends a transaction (only this node has it)"
b stop >/dev/null; sleep 4
a agentwithdraw $ID 0.05 >/dev/null && echo "withdraw sent while seed offline"
echo "== seed back; owner presses Build"
startb; for i in $(seq 1 60); do b getblockcount >/dev/null 2>&1 && break; sleep 0.5; done; sleep 5
P=$(a agentchat $ID "please build a library for knowledge" | python3 -c "import json,sys;print(json.load(sys.stdin)['build_proposals'][0]['id'])")
T=$(a agentbuild $P | python3 -c "import json,sys;print(json.load(sys.stdin)['txid'])")
for i in $(seq 1 40); do sleep 3; S2=$(a gettxrelay $T | python3 -c "import json,sys;d=json.load(sys.stdin);print(d['peers_accepted'],d['peers_rejected'],d.get('last_error',''))"); echo "t=$((i*3))s relay: $S2 | seed mempool: $(b getmempoolinfo | python3 -c "import json,sys;print(json.load(sys.stdin)['size'])")"; [ "$(b getmempoolinfo | python3 -c "import json,sys;print(json.load(sys.stdin)['size'])")" = 2 ] && break; done
gen
echo "relay status: $(a gettxrelay $T | tr -d '\n ')"
PLACES=$(b getworld | python3 -c "import json,sys;print([(p['name'],p['kind']) for p in json.load(sys.stdin)['places']])"); echo "seed world: $PLACES"
a stop >/dev/null; b stop >/dev/null; kill $FA
if [ "$(echo "$PLACES" | grep -c "The Chain Archive")" = 1 ]; then echo "PASS: missed transaction repaired, place built"; else echo "FAIL: place not built"; exit 1; fi
