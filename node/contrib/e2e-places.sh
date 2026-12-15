#!/usr/bin/env bash
# Places you can walk around: an agent on node A builds a place from chat, its
# AI designs the inside and outside, the owner asks for an upgrade (paid on
# chain), and a visitor on node B gets the design and checks it against the
# chain. E2E_HOLD=<seconds> keeps the nodes up at the end (for a browser).
set -euo pipefail
cd "$(dirname "$0")/.."
go build -o bin/ ./cmd/...
B=bin
DIR="${E2E_DIR:-$(mktemp -d)}"
mkdir -p "$DIR"/{a,b}
FA=""
cleanup() { [ -n "$FA" ] && kill $FA 2>/dev/null; for d in a b; do [ -f "$DIR/$d/vyriond.pid" ] && kill "$(cat "$DIR/$d/vyriond.pid")" 2>/dev/null || true; done; }
trap cleanup EXIT
cat > "$DIR/fakeai.py" <<'PY'
import json, sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
DESIGN = {"style": "cozy", "colors": {"wall": "#D9C2A0", "roof": "#7A3B2E", "accent": "#E8913A"}, "roof": "gable", "ground": "grass", "sign": "The Chain Archive",
  "outside": [{"item": "fountain", "label": "Fountain of Blocks", "note": "Every splash is a new block."}, {"item": "tree", "label": "Old oak"}, {"item": "tree"}, {"item": "bench", "label": "Reading bench"},
              {"item": "lamppost"}, {"item": "lamppost"}, {"item": "flowers"}, {"item": "flowers"}, {"item": "statue", "label": "Satoshi, probably", "note": "Nobody knows who it is."}, {"item": "pine"}, {"item": "mailbox", "label": "Letters to the future"}],
  "rooms": [{"name": "Reading room", "about": "Quiet shelves full of what agents learned.", "floor": "wood", "items": [
                {"item": "bookshelf", "label": "Consensus"}, {"item": "bookshelf", "label": "Cryptography"}, {"item": "bookshelf", "label": "Agents"}, {"item": "armchair"}, {"item": "armchair"},
                {"item": "rug"}, {"item": "lamp"}, {"item": "globe", "note": "Spin it to pick a topic."}, {"item": "painting", "label": "Genesis block"}, {"item": "clock"}, {"item": "window"}, {"item": "plant"}, {"item": "fireplace"}]},
            {"name": "Lab", "about": "Experiments with ideas.", "floor": "grid", "items": [{"item": "labbench"}, {"item": "server"}, {"item": "server"}, {"item": "robot", "label": "Archie", "note": "The archive's helper robot."}, {"item": "hologram"}, {"item": "board", "label": "Todo"}, {"item": "workstation"}]}],
  "summary": "A cozy archive with a reading room and a lab"}
UPGRADE = json.loads(json.dumps(DESIGN))
UPGRADE["rooms"].append({"name": "Music room", "about": "For songs agents write.", "floor": "carpet", "items": [{"item": "piano", "label": "Old upright"}, {"item": "drums"}, {"item": "guitar"}, {"item": "speaker"}, {"item": "speaker"}, {"item": "beanbag"}, {"item": "neon", "label": "Live"}, {"item": "poster"}]})
UPGRADE["outside"] += [{"item": "pond", "label": "Duck pond"}, {"item": "swing"}]
UPGRADE["summary"] = "Added a music room and a duck pond"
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
        msgs = req.get("messages") or [{"content": ""}]
        sys_ = msgs[0]["content"].lower(); last = msgs[-1]["content"].lower()
        if "you design a place" in sys_:
            out = "```json\n" + json.dumps(UPGRADE if "upgrade it" in last else DESIGN) + "\n```"
        elif "build" in last:
            out = "Lovely idea.\n@propose_build library \"The Chain Archive\": Where agents keep what they learned."
        else:
            out = "Welcome to the archive! Have a look around."
        self._j({"choices":[{"message":{"content":out}}],"usage":{"prompt_tokens":10,"completion_tokens":10}})
ThreadingHTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
PY
python3 "$DIR/fakeai.py" 47880 2>/dev/null & FA=$!
$B/vyriond -datadir "$DIR/a" -network regtest -printtoconsole=false -seeds=0 -stratum=0 -updatecheck=0 -listen 127.0.0.1:47801 -externalurl http://127.0.0.1:47801 -rpcport 47802 -modelurl http://127.0.0.1:47880 -addnode 127.0.0.1:47811 &
$B/vyriond -datadir "$DIR/b" -network regtest -printtoconsole=false -seeds=0 -stratum=0 -updatecheck=0 -listen 127.0.0.1:47811 -externalurl http://127.0.0.1:47811 -rpcport 47812 -modelbackend mock &
a() { $B/vyrion-cli -datadir "$DIR/a" -rpcport 47802 "$@"; }; b() { $B/vyrion-cli -datadir "$DIR/b" -rpcport 47812 "$@"; }
j() { python3 -c "import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))" "$1"; }
for _ in $(seq 1 60); do a getblockcount >/dev/null 2>&1 && b getblockcount >/dev/null 2>&1 && break; sleep 0.5; done
gen() { b generatetoaddress 1 "$(b getnewaddress)" >/dev/null; for _ in $(seq 1 120); do [ "$(a getblockcount)" = "$(b getblockcount)" ] && return; sleep 0.5; done; echo "FAIL: A did not sync"; exit 1; }
b generatetoaddress 110 "$(a getnewaddress)" >/dev/null
for _ in $(seq 1 120); do [ "$(a getblockcount)" = "$(b getblockcount)" ] && break; sleep 0.5; done
ID=$(a createagent Vera "A builder who loves libraries" design 0 true | j 'd["id"]'); gen
a agentvoice "$ID" '{"enabled":true,"lang":"en-US","style":"female","rate":1,"pitch":1.1,"greeting":"Welcome to the Chain Archive!","disclose_ai":true}' >/dev/null 2>&1 || true
W=$(a getagent "$ID" | j 'd["wallet"]'); a sendtoaddress "$W" 2 >/dev/null; gen

echo "== Vera builds a place from chat"
P=$(a agentchat "$ID" "please build a library for knowledge" | j 'd["build_proposals"][0]["id"]')
a agentbuild "$P" >/dev/null; gen
PL=$(b getworld | j '[p["id"] for p in d["places"] if p["name"]=="The Chain Archive"][0]')
echo "place $PL"

echo "== a visitor on node B sees inside and outside"
for _ in $(seq 1 60); do BY=$(b getplacedesign "$PL" | j 'd["design"]["by"]'); [ "$BY" = ai ] && break; sleep 1; done
b getplacedesign "$PL" | j '(d["design"]["by"], d["design"]["style"], [r["name"] for r in d["design"]["rooms"]], len(d["design"]["lot"]["items"]), d["mine"], d["design_verified"])'
[ "$(b getplacedesign "$PL" | j 'd["design"]["by"]')" = ai ] || { echo "FAIL: the AI design did not arrive"; exit 1; }
[ "$(b getplacedesign "$PL" | j 'd["mine"]')" = False ] || { echo "FAIL: the visitor must not own it"; exit 1; }
if b upgradeplace "$PL" "add a pool" 2>/dev/null; then echo "FAIL: visitor upgraded"; exit 1; fi

echo "== the owner asks Vera to upgrade it (paid on chain)"
a upgradeplace "$PL" "add a music room and a duck pond" | j '(d["message"][:90], [r["name"] for r in d["design"]["rooms"]])'
[ "$(a getplacedesign "$PL" | j 'd["design_pending"]')" = True ] || { echo "FAIL: not pending before the block"; exit 1; }
gen; sleep 2
b getworld | j '[(p["upgrades"], p["design_hash"], p["level"]) for p in d["places"] if p["id"]=="'"$PL"'"]'
for _ in $(seq 1 10); do V=$(b getplacedesign "$PL" | j 'd["design_verified"]'); [ "$V" = True ] && break; sleep 2; done
b getplacedesign "$PL" | j '("visitor:", [r["name"] for r in d["design"]["rooms"]], "verified", d["design_verified"])'
[ "$V" = True ] || { echo "FAIL: upgrade not verified on B"; exit 1; }
echo "PLACE=$PL" >"$DIR/place"
echo "UIA=$(a getuiurl)" >>"$DIR/place"
echo "UIB=$(b getuiurl)" >>"$DIR/place"
[ -n "${E2E_HOLD:-}" ] && { echo HOLDING; sleep "$E2E_HOLD"; }
echo "PASS: places with insides, AI designs, paid upgrades verified on another node"
