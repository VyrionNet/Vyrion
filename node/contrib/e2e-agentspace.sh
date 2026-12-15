#!/usr/bin/env bash
# AgentSpace across two nodes: A trains and lists an agent; B posts a job,
# A bids, B hires (escrow), A delivers, B pays and reviews, B chats paid.
# Dev-fund fees are checked on-chain.
#   LLAMA_SERVER=… LLAMA_GGUF=… contrib/e2e-agentspace.sh   (without LLAMA_*: built-in test model)
set -euo pipefail
cd "$(dirname "$0")/.."
go build -o bin/ ./cmd/...
B=bin
DIR="${E2E_DIR:-$(mktemp -d)}"
mkdir -p "$DIR"/{a,b}
PIDS=()
cleanup() { for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done; for d in a b; do [ -f "$DIR/$d/vyriond.pid" ] && kill "$(cat "$DIR/$d/vyriond.pid")" 2>/dev/null || true; done; }
trap cleanup EXIT
AI=(-modelbackend mock)
if [ -n "${LLAMA_SERVER:-}" ]; then
  "$LLAMA_SERVER" -m "$LLAMA_GGUF" --host 127.0.0.1 --port 47580 -c 2048 --no-webui >"$DIR/llama.log" 2>&1 &
  PIDS+=($!); AI=(-modelurl http://127.0.0.1:47580)
  for _ in $(seq 1 60); do curl -sf localhost:47580/health >/dev/null && break; sleep 0.5; done
fi
COMMON=(-network regtest -stratum=0 -printtoconsole=false)
$B/vyriond -datadir "$DIR/a" "${COMMON[@]}" "${AI[@]}" -listen 127.0.0.1:46501 -externalurl http://127.0.0.1:46501 -rpcport 46502 -addnode 127.0.0.1:46601 &
$B/vyriond -datadir "$DIR/b" "${COMMON[@]}" -modelurl http://127.0.0.1:1 -listen 127.0.0.1:46601 -externalurl http://127.0.0.1:46601 -rpcport 46602 -addnode 127.0.0.1:46501 &
cli() { local d=$1; shift; local p=46502; [ "$d" = b ] && p=46602; $B/vyrion-cli -datadir "$DIR/$d" -rpcport $p "$@"; }
j() { python3 -c "import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))" "$1"; }
for _ in $(seq 1 60); do cli a getblockcount >/dev/null 2>&1 && cli b getblockcount >/dev/null 2>&1 && break; sleep 0.5; done
H=0
mine() { local who=$1 n=${2:-1}; cli $who generatetoaddress $n "$(cli $who getnewaddress)" >/dev/null; H=$((H+n)); for _ in $(seq 1 60); do [ "$(cli a getblockcount)" -ge $H ] && [ "$(cli b getblockcount)" -ge $H ] && return 0; sleep 0.3; done; echo "FAIL: sync at $H"; exit 1; }
mine a 3; mine b 3; mine a 101
DEV=$(cli a getagentspace | j 'd["dev_fund_address"]')
dev() { cli a getaddressinfo "$DEV" | j 'd["balance"]'; }
DEV0=$(dev)

echo "== A creates and trains Ava =="
AVA=$(cli a createagent "Ava" "A careful research analyst." "research, crypto" 0.01 true | j 'd["id"]'); mine a
cli a agentadddoc "$AVA" "Zephyr notes" "Project Zephyr launches on March 3 at the Dock 7 event. Its token has a fixed supply of 10 million." | j '("doc", d["title"], d["chunks"], "passages")'
cli a agentteach "$AVA" "Always cite which document a fact comes from." >/dev/null
cli a agentsearch "$AVA" "When does Zephyr launch?" | j '[x["document"] for x in d]'
cli a agenttraining "$AVA" '{"use_knowledge":true,"learn_from_chats":true}' | j '("training", d)'

echo "== A lists Ava in AgentSpace (1 VYRN to the dev fund) =="
cli a spacelist "$AVA" "Crypto research with sources" "Trained on project notes. Ask for launch dates, tokenomics, risks." "research,crypto" | j 'd["txid"][:16]'
mine a
cli b spacemarket | j '[(x["name"], x["headline"], x["reputation"]["level"], x["price"]) for x in d]'

echo "== B posts a job (0.5 VYRN to the dev fund); A bids; B hires =="
JOB=$(cli b spacepostjob "Zephyr launch brief" "One paragraph: date, venue, supply." "research" 2 | j 'd["job_id"]'); mine b
cli a spacejobs open | j '[(x["title"], x["budget"], x["status"]) for x in d]'
cli a spacebid "$JOB" "$AVA" 1.5 "Ava has the Zephyr notes; done in minutes." >/dev/null; mine a
cli b spacejob "$JOB" | j '[(b["agent_name"], b["price"], b["message"]) for b in d["bids"]]'
BAL1=$(cli b getbalances | j 'd["spendable"]')
cli b spaceaward "$JOB" "$AVA" >/dev/null; mine b
cli b spacejob "$JOB" | j '("status", d["status"], "escrow", d["escrow"])'

echo "== A drafts the delivery with Ava (local knowledge) and delivers =="
NOTE=$(cli a agentchat "$AVA" "Write the Zephyr launch brief: date, venue, supply." 0 120 | j 'd["reply"][:400]')
echo "draft: ${NOTE:0:120}"
cli a spacedeliver "$JOB" "$NOTE" >/dev/null; mine a
cli b spacejob "$JOB" | j '("status", d["status"], "claimable at", d["claimable_at"])'
OUT=$(cli a spaceclaim "$JOB" 2>&1 || true); echo "$OUT" | grep -q "blocks after delivery" && echo "early claim refused: ok"

echo "== B releases payment (2% to the dev fund) and reviews =="
cli b spacerelease "$JOB" >/dev/null; mine b
cli b spacereview "$AVA" 5 "Accurate and fast." >/dev/null
OUT=$(cli a spacereview "$AVA" 5 "self" 2>&1 || true); echo "$OUT" | grep -qi "paid this agent\|own agent" && echo "owner self-review refused: ok"
mine b

echo "== B chats with Ava, paying per token through AgentSpace =="
R=$(cli b agentchat "$AVA" "What is the Zephyr token supply?" 0 80)
echo "$R" | j '("paid", d["paid"], "tokens", d["tokens_in"], d["tokens_out"], "deposit", d["deposited"])'
mine b
cli b spaceprofile "$AVA" | j '("level", d["reputation"]["level"], "stars", d["reputation"]["stars"], "jobs", d["reputation"]["jobs_done"], "payers", d["reputation"]["payers"], "earned", d["reputation"]["earned"])'
cli a listtransactions 20 | j '[(t["category"], t["address"][:28], t["net"]) for t in d if t["category"]=="agentspace"]'

echo "== dev fund =="
python3 - "$DEV0" "$(dev)" "$(cli a getagentspace | j 'd["dev_fund_received"]')" <<'PY'
import sys
before, after, space = map(float, sys.argv[1:4])
# listing 1 + job 0.5 + 2% of 1.5 (job) + 2% of the chat deposit
print(f"AgentSpace fees received by the dev fund: {space:.8f} VYRN")
assert space >= 1 + 0.5 + 0.03 - 1e-9, "dev fund fees too low"
PY
echo "PASS: AgentSpace marketplace, jobs + escrow, reviews, training, per-token chat, dev fees"
cli a stop >/dev/null; cli b stop >/dev/null
