#!/usr/bin/env bash
# Two regtest nodes: mining (RPC, built-in CPU miner and the real minerd over
# Stratum if MINERD is set), block sync, a transfer relayed and confirmed on
# both, maturity, and a reorg after a partition.
set -euo pipefail
cd "$(dirname "$0")/.."
go build -o bin/ ./cmd/...
B=bin
DIR="${E2E_DIR:-$(mktemp -d)}"
mkdir -p "$DIR"/{a,b}
COMMON=(-network regtest -modelbackend mock -printtoconsole=false)
cleanup() { for d in a b; do [ -f "$DIR/$d/vyriond.pid" ] && kill "$(cat "$DIR/$d/vyriond.pid")" 2>/dev/null || true; done; }
trap cleanup EXIT
start_a() { $B/vyriond -datadir "$DIR/a" "${COMMON[@]}" -listen 127.0.0.1:41001 -externalurl http://127.0.0.1:41001 -rpcport 41002 -stratumport 41003 -addnode 127.0.0.1:42001 & }
start_b() { $B/vyriond -datadir "$DIR/b" "${COMMON[@]}" -listen 127.0.0.1:42001 -externalurl http://127.0.0.1:42001 -rpcport 42002 -stratumport 42003 -addnode 127.0.0.1:41001 "$@" & }
start_a; start_b
sleep 1.5
cli() { local d=$1; shift; local p=41002; [ "$d" = b ] && p=42002; $B/vyrion-cli -datadir "$DIR/$d" -rpcport $p "$@"; }
j() { python3 -c "import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))" "$1"; }
wait_height() { # node height
  for _ in $(seq 1 60); do [ "$(cli "$1" getblockcount)" -ge "$2" ] && return 0; sleep 0.5; done
  echo "FAIL: $1 did not reach height $2 (at $(cli "$1" getblockcount))"; exit 1; }

A=$(cli a getnewaddress "mining")
BADDR=$(cli b getnewaddress "from A")
echo "A=$A  B=$BADDR"

echo "== mine 105 blocks on A (rewards mature after 100), B must sync =="
cli a generatetoaddress 105 "$A" >/dev/null
wait_height b 105
[ "$(cli a getbestblockhash)" = "$(cli b getbestblockhash)" ] || { echo "FAIL: tips differ"; exit 1; }
cli a getbalances

echo "== send 1.5 VYRN A -> B (relay to B's mempool) =="
TX=$(cli a sendtoaddress "$BADDR" 1.5 "hello B")
echo "txid $TX"
for _ in $(seq 1 20); do cli b getrawmempool | grep -q "$TX" && break; sleep 0.3; done
cli b getrawmempool | grep -q "$TX" || { echo "FAIL: tx not relayed"; exit 1; }
[ "$(cli b getunconfirmedbalance)" = "1.50000000" ] || { echo "FAIL: unconfirmed balance"; exit 1; }
cli b generatetoaddress 1 "$BADDR" >/dev/null
wait_height a 106
cli a gettransaction "$TX" | grep -q '"confirmations": 1' || { echo "FAIL: not confirmed on A"; exit 1; }
cli b listtransactions 5 | grep -q '"category": "receive"' || { echo "FAIL: B history"; exit 1; }
echo "B spendable: $(cli b getbalance)  immature: $(cli b getbalances | j 'd["immature"]')"

echo "== built-in CPU miner on B =="
cli b setgenerate true 1 >/dev/null
wait_height a 108
cli b setgenerate false >/dev/null

if [ -n "${MINERD:-}" ]; then
  echo "== real minerd over Stratum on A =="
  H=$(cli a getblockcount)
  "$MINERD" -a scrypt -t 1 -q -o stratum+tcp://127.0.0.1:41003 -u "$A" -p x >"$DIR/minerd.log" 2>&1 &
  MP=$!
  wait_height b $((H + 3))
  kill $MP
  cli a getmininginfo | j 'd["stratum"]["blocks_found"]'
fi

echo "== partition: A and B each mine alone, then reconnect -> shorter chain reorgs =="
wait_up() { for _ in $(seq 1 40); do cli "$1" getblockcount >/dev/null 2>&1 && return 0; sleep 0.25; done; echo "FAIL: $1 not up"; exit 1; }
cli a stop >/dev/null; cli b stop >/dev/null; sleep 1
$B/vyriond -datadir "$DIR/a" "${COMMON[@]}" -listen 127.0.0.1:41001 -rpcport 41002 -stratumport 41003 &
wait_up a
cli a generatetoaddress 2 "$A" >/dev/null
HA=$(cli a getblockcount); TIPA=$(cli a getbestblockhash)
cli a stop >/dev/null; sleep 1
$B/vyriond -datadir "$DIR/b" "${COMMON[@]}" -listen 127.0.0.1:42001 -rpcport 42002 -stratumport 42003 &
wait_up b
cli b generatetoaddress 5 "$BADDR" >/dev/null
HB=$(cli b getblockcount)
start_a
wait_up a
wait_height a "$HB"
[ "$(cli a getbestblockhash)" = "$(cli b getbestblockhash)" ] || { echo "FAIL: no reorg"; exit 1; }
cli a getblockheader "$TIPA" | grep -q '"confirmations": -1' || { echo "FAIL: old tip still main"; exit 1; }
[ "$(cli a getaddressinfo "$A" | j 'd["balance"]')" = "$(cli b getaddressinfo "$A" | j 'd["balance"]')" ] || { echo "FAIL: state differs"; exit 1; }
echo "A reorged from its own tip at $HA to B's chain at $HB"
cli a getblockchaininfo | j 'd["supply"]'
echo "PASS: chain sync, relay, mining, stratum, reorg"
cli a stop >/dev/null; cli b stop >/dev/null
