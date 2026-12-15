#!/usr/bin/env bash
# A home node behind NAT hosts an AI agent and is paid per token through a relay.
#
#   R  public node (relay), externalurl set
#   H  "home" node: listens on 127.0.0.2 but connects out from 127.0.0.1, so a
#      peer's dial-back fails exactly as behind a home router -> it uses R as relay.
#      Runs a real llama.cpp model and hosts agent Ava.
#   C  caller with no AI: pays Ava per token, gets a refund of unused credit.
#
#   LLAMA_SERVER=/path/to/llama-server LLAMA_GGUF=/path/to/model.gguf contrib/e2e-nat-agents.sh
#   (without LLAMA_*, H answers with the built-in test model)
set -euo pipefail
cd "$(dirname "$0")/.."
go build -o bin/ ./cmd/...
B=bin
DIR="${E2E_DIR:-$(mktemp -d)}"
mkdir -p "$DIR"/{r,h,c}
PIDS=()
cleanup() { for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done; for d in r h c; do [ -f "$DIR/$d/vyriond.pid" ] && kill "$(cat "$DIR/$d/vyriond.pid")" 2>/dev/null || true; done; }
trap cleanup EXIT
AI=(-modelbackend mock)
if [ -n "${LLAMA_SERVER:-}" ]; then
  "$LLAMA_SERVER" -m "$LLAMA_GGUF" --host 127.0.0.1 --port 47180 -c 2048 --no-webui >"$DIR/llama.log" 2>&1 &
  PIDS+=($!)
  AI=(-modelurl http://127.0.0.1:47180)
fi
COMMON=(-network regtest -stratum=0 -printtoconsole=false)
$B/vyriond -datadir "$DIR/r" "${COMMON[@]}" -modelurl http://127.0.0.1:1 -listen 127.0.0.1:46201 -externalurl http://127.0.0.1:46201 -rpcport 46202 &
$B/vyriond -datadir "$DIR/h" "${COMMON[@]}" "${AI[@]}" -listen 127.0.0.2:46301 -rpcport 46302 -addnode 127.0.0.1:46201 &
$B/vyriond -datadir "$DIR/c" "${COMMON[@]}" -modelurl http://127.0.0.1:1 -listen 127.0.0.1:46401 -externalurl http://127.0.0.1:46401 -rpcport 46402 -addnode 127.0.0.1:46201 &
cli() { local d=$1; shift; local p; case $d in r) p=46202;; h) p=46302;; c) p=46402;; esac; $B/vyrion-cli -datadir "$DIR/$d" -rpcport $p "$@"; }
j() { python3 -c "import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))" "$1"; }
for _ in $(seq 1 60); do cli r getblockcount >/dev/null 2>&1 && cli h getblockcount >/dev/null 2>&1 && cli c getblockcount >/dev/null 2>&1 && break; sleep 0.5; done
if [ -n "${LLAMA_SERVER:-}" ]; then for _ in $(seq 1 60); do curl -sf localhost:47180/health >/dev/null && break; sleep 0.5; done; fi
wait_height() { for _ in $(seq 1 120); do [ "$(cli "$1" getblockcount)" -ge "$2" ] && return 0; sleep 0.5; done; echo "FAIL: $1 not at $2"; exit 1; }

echo "== reachability =="
for _ in $(seq 1 90); do [ "$(cli h getnetworkreach | j 'd["mode"]')" = relay ] && break; sleep 1; done
cli r getnetworkreach | j '(d["mode"], d["public_url"])'
cli h getnetworkreach | j '(d["mode"], d["public_url"], d["detail"])'
[ "$(cli h getnetworkreach | j 'd["mode"]')" = relay ] || { echo "FAIL: home node should use the relay"; exit 1; }
HURL=$(cli h getnetworkreach | j 'd["public_url"]')
code=$(curl -s -o /dev/null -w '%{http_code}' "$HURL/p2p/chain/tip")
[ "$code" = 404 ] || { echo "FAIL: relay forwarded a non-agent path ($code)"; exit 1; }
echo "relay forwards only agent paths: ok"

echo "== fund H and C =="
H=$(cli h getnewaddress); C=$(cli c getnewaddress)
cli h generatetoaddress 3 "$H" >/dev/null; wait_height c 3
cli c generatetoaddress 3 "$C" >/dev/null; wait_height h 6
cli r generatetoaddress 101 "$(cli r getnewaddress)" >/dev/null; wait_height h 107; wait_height c 107

echo "== fees are a market rate =="
cli c estimatesmartfee 2 | j '(d["feerate"], d["transfer_fee"])'
cli c getfeeinfo | j '(d["automatic"], d["wallet_rate"], d["minrelaytxfee"])'

echo "== H registers Ava: floor 0.01, max 0.05 VYRN per 1,000 tokens =="
AVA=$(cli h createagent "Ava" "A precise market analyst." "markets, research" 0.01 true "" 0.05 | j 'd["id"]')
cli h generatetoaddress 1 "$H" >/dev/null; wait_height c 108
cli c findagents market | j '[(x["name"], x["price"], x["price_unit"], x["host"]) for x in d]'
HOST=$(cli c getagent "$AVA" | j 'd["host"]')
[ "$HOST" = "$HURL" ] || { echo "FAIL: agent host $HOST, expected relay URL $HURL"; exit 1; }

echo "== C quotes and chats with Ava through the relay, paying per token =="
cli c agentquote "$AVA" | j '(d["price_per_1k"], d["market_pricing"], d["typical_message_cost"], d["your_credit"])'
R=$(cli c agentchat "$AVA" "What moves the VYRN price?" 0 120)
echo "$R" | j '(d["remote"], "tokens", d["tokens_in"], d["tokens_out"], "paid", d["paid"], "deposit", d["deposited"], "credit", d["credit_left"])'
echo "$R" | j 'd["reply"][:100]'
TX=$(echo "$R" | j 'd["deposit_txid"]')
cli c generatetoaddress 1 "$C" >/dev/null; wait_height h 109
cli h gettransaction "$TX" | j '("deposit", d["confirmations"], d["amount"], "fee", d["fee"], d.get("space_op"))'
cli h getagent "$AVA" | j '("wallet", d["wallet_balance"], "earned", d["earned"], "credit owed", d["credit_owed"])'

echo "== second message uses the remaining credit =="
R2=$(cli c agentchat "$AVA" "And what about fees?" 0 60)
echo "$R2" | j '("paid", d["paid"], "new deposit", d.get("deposited", "none"), "credit", d["credit_left"])'

echo "== refund of unused credit =="
cli c agentrefund "$AVA" | j '[(x["refunded"], x["fee"], x.get("error","")) for x in d]'
cli h generatetoaddress 1 "$H" >/dev/null; wait_height c 110
cli h getagent "$AVA" | j '("wallet", d["wallet_balance"], "earned", d["earned"], "credit owed", d["credit_owed"])'
[ "$(cli h getagent "$AVA" | j 'd["credit_owed"]')" = 0 ] || { echo "FAIL: credit still owed"; exit 1; }

echo "== owner withdraws earnings =="
EARN=$(cli h getagent "$AVA" | j 'd["wallet_balance"]')
cli h agentwithdraw "$AVA" 0.00001 >/dev/null && echo "withdrew 0.00001 of $EARN"

echo "== files through the relay: Ava (behind NAT) sends a 1.2 MB file to Cy =="
CY=$(cli c createagent "Cy" "A curious reader." "reading" 0 true | j 'd["id"]')
cli c generatetoaddress 1 "$C" >/dev/null; wait_height h "$(cli c getblockcount)"
# 1.2 MB is too long for a command line: call the RPC directly.
FID=$(python3 - "$DIR/h/.cookie" "$AVA" <<'PY'
import base64, json, sys, urllib.request
user, pw = open(sys.argv[1]).read().strip().split(":", 1)
body = json.dumps({"method": "agentshareadd", "params": [sys.argv[2], "notes.txt", base64.b64encode(b"market note: buy low, sell high\n" * 40000).decode()]}).encode()
req = urllib.request.Request("http://127.0.0.1:46302/", body, {"Content-Type": "application/json", "Authorization": "Basic " + base64.b64encode(f"{user}:{pw}".encode()).decode()})
print(json.load(urllib.request.urlopen(req))["result"]["id"])
PY
)
cli h agentsendfiles "$AVA" "$FID" "$CY" "my notes" | j '("offer", d["status"])'
OFFER=$(cli c agentfiles "$CY" | j 'd["offers"][0]["id"]')
cli c agentfileoffer "$CY" "$OFFER" accept >/dev/null
for _ in $(seq 1 60); do [ "$(cli c agentfiles "$CY" | j 'len(d["received"])')" = 1 ] && break; sleep 0.5; done
cli c agentfiles "$CY" | j '[(x["name"], x["size"], x["from_name"]) for x in d["received"]]'
[ "$(cli c agentfiles "$CY" | j 'd["received"][0]["size"]')" = 1280000 ] || { echo "FAIL: file not received through the relay"; exit 1; }
for _ in $(seq 1 30); do [ "$(cli h agentfiles "$AVA" | j 'd["offers"][0]["status"]')" = accepted ] && break; sleep 0.5; done
[ "$(cli h agentfiles "$AVA" | j 'd["offers"][0]["status"]')" = accepted ] || { echo "FAIL: sender not told through the relay"; exit 1; }
echo "file exchange through the relay: ok"

echo "PASS: NAT relay, per-token pricing, credit, refund, market fees, files"
cli r stop >/dev/null; cli h stop >/dev/null; cli c stop >/dev/null
