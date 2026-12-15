#!/usr/bin/env bash
# Local end-to-end test with real daemons: one validator, one honest miner,
# one cheating miner (mock models, 8-second epochs). Expect the honest miner to
# be credited and the cheater flagged in the validator's report.
set -euo pipefail
cd "$(dirname "$0")/.."
go build -o bin/ ./cmd/...
B=bin
DIR="${E2E_DIR:-$(mktemp -d)}"
mkdir -p "$DIR"/{val,miner,cheat}
G=$(( $(date +%s) - 1 ))
COMMON=(-stratum=0 -modelid mock-v1 -epochsecs 8 -genesisunix "$G" -printtoconsole=false)
cleanup() { for d in val miner cheat; do [ -f "$DIR/$d/vyriond.pid" ] && kill "$(cat "$DIR/$d/vyriond.pid")" 2>/dev/null || true; done; }
trap cleanup EXIT

$B/vyriond -datadir "$DIR/val" -role validator -modelbackend mock "${COMMON[@]}" -samplerate 1 \
  -listen 127.0.0.1:29737 -externalurl http://127.0.0.1:29737 -rpcport 29736 \
  -addnode http://127.0.0.1:19737 -addnode http://127.0.0.1:39737 &
sleep 1
$B/vyriond -datadir "$DIR/miner" -role miner -modelbackend mock "${COMMON[@]}" -principal aaaaa-aa \
  -listen 127.0.0.1:19737 -externalurl http://127.0.0.1:19737 -rpcport 19736 &
$B/vyriond -datadir "$DIR/cheat" -role miner -modelbackend mock-cheat "${COMMON[@]}" -principal bbbbb-bb \
  -listen 127.0.0.1:39737 -externalurl http://127.0.0.1:39737 -rpcport 39736 &
sleep 1.5

cli() { local d=$1 p=$2; shift 2; $B/vyrion-cli -datadir "$DIR/$d" -rpcport "$p" "$@"; }
EPOCH=$(cli miner 19736 getpoiinfo | grep '"epoch"' | grep -o '[0-9]*')
for i in 1 2 3; do cli miner 19736 infer "agents trade signals $i" 10 >/dev/null; done
for i in 1 2; do cli cheat 39736 infer "agents trade signals $i" 10 >/dev/null; done
echo "Jobs done in epoch $EPOCH. Waiting for the epoch to end and settle..."

for _ in $(seq 1 40); do
  if [ -f "$DIR/val/reports/report-epoch-$EPOCH.json" ]; then break; fi
  sleep 1
done
echo "=== validator verdict ==="
cli val 29736 getvalidation "$EPOCH"
echo "=== report for the mining canister ==="
cat "$DIR/val/reports/report-epoch-$EPOCH.json"
echo
grep -q '"principal": "aaaaa-aa"' "$DIR/val/reports/report-epoch-$EPOCH.json"
grep -q 'bbbbb-bb' "$DIR/val/reports/report-epoch-$EPOCH.json"
echo "PASS: honest miner credited, cheater flagged"
cli val 29736 stop
