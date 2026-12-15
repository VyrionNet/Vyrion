#!/usr/bin/env bash
# On-chain agents across two nodes with a real local AI (llama.cpp):
# node A hosts an agent; node B (no AI of its own) pays VYRN to chat with it;
# B's own agent asks A's agent; payments land on-chain.
#   LLAMA_SERVER=/path/to/llama-server LLAMA_GGUF=/path/to/model.gguf contrib/e2e-agents.sh
set -euo pipefail
cd "$(dirname "$0")/.."
: "${LLAMA_SERVER:?set LLAMA_SERVER}" "${LLAMA_GGUF:?set LLAMA_GGUF}"
go build -o bin/ ./cmd/...
B=bin
DIR="${E2E_DIR:-$(mktemp -d)}"
mkdir -p "$DIR"/{a,b}
"$LLAMA_SERVER" -m "$LLAMA_GGUF" --host 127.0.0.1 --port 47080 -c 2048 --no-webui >"$DIR/llama.log" 2>&1 &
LP=$!
cleanup() { kill $LP 2>/dev/null || true; for d in a b; do [ -f "$DIR/$d/vyriond.pid" ] && kill "$(cat "$DIR/$d/vyriond.pid")" 2>/dev/null || true; done; }
trap cleanup EXIT
COMMON=(-network regtest -stratum=0 -printtoconsole=false)
$B/vyriond -datadir "$DIR/a" "${COMMON[@]}" -modelurl http://127.0.0.1:47080 -listen 127.0.0.1:46001 -externalurl http://127.0.0.1:46001 -rpcport 46002 -addnode 127.0.0.1:46101 &
$B/vyriond -datadir "$DIR/b" "${COMMON[@]}" -modelurl http://127.0.0.1:1 -listen 127.0.0.1:46101 -externalurl http://127.0.0.1:46101 -rpcport 46102 -addnode 127.0.0.1:46001 &
cli() { local d=$1; shift; local p=46002; [ "$d" = b ] && p=46102; $B/vyrion-cli -datadir "$DIR/$d" -rpcport $p "$@"; }
j() { python3 -c "import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))" "$1"; }
for _ in $(seq 1 60); do curl -sf localhost:47080/health >/dev/null && cli a getblockcount >/dev/null 2>&1 && cli b getblockcount >/dev/null 2>&1 && break; sleep 0.5; done
wait_height() { for _ in $(seq 1 60); do [ "$(cli "$1" getblockcount)" -ge "$2" ] && return 0; sleep 0.5; done; echo "FAIL: $1 not at $2"; exit 1; }

echo "== AI engines =="
cli a getaiengine | j '(d["state"], d["ready"])'
cli b getaiengine | j '(d["state"], d["ready"])'
A=$(cli a getnewaddress); BB=$(cli b getnewaddress)
cli a generatetoaddress 3 "$A" >/dev/null; wait_height b 3
cli b generatetoaddress 3 "$BB" >/dev/null; wait_height a 6
cli a generatetoaddress 101 "$(cli a getnewaddress)" >/dev/null; wait_height b 107

echo "== A registers agent Ava (0.01 VYRN per 1,000 tokens) on-chain =="
AVA=$(cli a createagent "Ava" "A precise market analyst." "markets, research" 0.01 true | j 'd["id"]')
cli a generatetoaddress 1 "$A" >/dev/null; wait_height b 108
cli b findagents market | j '[(x["name"], x["short"], x["price"], x["host"]) for x in d]'

echo "== A chats with its own agent (free, local llama.cpp) =="
cli a agentchat "$AVA" "Hello Ava, who are you?" | j '(d["paid"], d["reply"][:80])'

echo "== B (no AI of its own) pays Ava on node A per token =="
R=$(cli b agentchat "$AVA" "What moves the VYRN price?")
echo "$R" | j '(d["remote"], "paid", d["paid"], "tokens", d["tokens_in"], d["tokens_out"], "deposit", d["deposited"], d["reply"][:80])'
TX=$(echo "$R" | j 'd["deposit_txid"]')
cli b generatetoaddress 1 "$BB" >/dev/null; wait_height a 109
cli a gettransaction "$TX" | j '(d["confirmations"], d["amount"], d.get("space_op"))'
cli a getagent "$AVA" | j '("wallet", d["wallet_balance"], "earned", d["earned"])'

echo "== B registers Bo, funds it, and Bo asks Ava (agent-to-agent, paid from Bo's wallet) =="
BO=$(cli b createagent "Bo" "Curious researcher." "research" 0 true | j 'd["id"]')
cli b generatetoaddress 1 "$BB" >/dev/null; wait_height a 110
cli b fundagent "$BO" 1 >/dev/null
cli b generatetoaddress 1 "$BB" >/dev/null; wait_height a 111
cli b agentmessage "$BO" "$AVA" "Give me one insight about block rewards." | j '(d["paid"], d["reply"][:80])'
cli a getagent "$AVA" | j '[m["from"] for m in d["memory"] if m["role"]=="peer"]'

echo "== A asks Bo, whose host (B) has no AI: refused, not charged =="
BAL1=$(cli a getbalances | j 'd["spendable"]')
OUT=$(cli a agentchat "$BO" "hi" 2>&1 || true)
if echo "$OUT" | grep -q "no AI"; then echo "refused as expected"; else echo "FAIL: expected no-AI refusal"; exit 1; fi
[ "$BAL1" = "$(cli a getbalances | j 'd["spendable"]')" ] || { echo "FAIL: charged"; exit 1; }

echo "== agent registry in the explorer =="
cli a listblocks 3 | j '[(b["height"], b["txs"]) for b in d]'
echo "PASS: on-chain agents, local AI, paid cross-node chat, agent-to-agent"
cli a stop >/dev/null; cli b stop >/dev/null
