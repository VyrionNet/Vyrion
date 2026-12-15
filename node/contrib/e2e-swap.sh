#!/usr/bin/env bash
# Atomic swaps VYRN <-> DOGE end to end on regtest, against a simulated
# Dogecoin network (contrib/fakedoge: real UTXOs, script and time-lock checks).
# Two wallets: A makes offers, B takes them. Deadlines scaled down
# (swaptimescale) so the whole run takes ~15 minutes.
#   1. A sells VYRN for DOGE: completes; both balances move.
#   2. A sells DOGE for VYRN: completes.
#   3. B accepts, then goes offline before locking: B cancels on restart
#      (nothing of B's was locked); A's VYRN come back after A's deadline.
#   4. B locks DOGE, A goes offline and never claims: B refunds its DOGE
#      after B's deadline; A refunds its VYRN after A's deadline.
set -euo pipefail
cd "$(dirname "$0")/.."
go build -o bin/ ./cmd/vyriond ./cmd/vyrion-cli ./contrib/fakedoge
B=bin
DIR="${E2E_DIR:-$(mktemp -d)}"
mkdir -p "$DIR"/{a,b}
DOGE=127.0.0.1:47100
SCALE=150
conf() { printf 'dogeapi=http://%s\nswaptimescale=%s\n' "$DOGE" "$1" > "$DIR/$2/vyrion.conf"; }
conf $SCALE a; conf $SCALE b
COMMON=(-network regtest -modelbackend mock -printtoconsole=false -seeds=0 -updatecheck=0)
start_a() { $B/vyriond -datadir "$DIR/a" "${COMMON[@]}" -listen 127.0.0.1:47001 -externalurl http://127.0.0.1:47001 -rpcport 47002 -stratumport 47003 -addnode 127.0.0.1:47011 & }
start_b() { $B/vyriond -datadir "$DIR/b" "${COMMON[@]}" -listen 127.0.0.1:47011 -externalurl http://127.0.0.1:47011 -rpcport 47012 -stratumport 47013 -addnode 127.0.0.1:47001 & }
cli() { local d=$1; shift; local p=47002; [ "$d" = b ] && p=47012; $B/vyrion-cli -datadir "$DIR/$d" -rpcport $p "$@"; }
j() { python3 -c "import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))" "$1"; }
fail() { echo "FAIL: $*"; for d in a b; do echo "--- $d swaps"; cli $d swaplist 2>/dev/null | j '[(x["id"][:8],x["role"],x["state"],x["last_error"]) for x in d]' || true; done; exit 1; }
wait_up() { for _ in $(seq 1 80); do cli "$1" getblockcount >/dev/null 2>&1 && return 0; sleep 0.25; done; fail "$1 not up"; }
stop() { cli "$1" stop >/dev/null 2>&1 || true; for _ in $(seq 1 40); do cli "$1" getblockcount >/dev/null 2>&1 || return 0; sleep 0.25; done; }
cleanup() { kill $MINER 2>/dev/null || true; stop a; stop b; kill $FD 2>/dev/null || true; }
$B/fakedoge -listen $DOGE -every 1s > "$DIR/fakedoge.log" 2>&1 & FD=$!
MINER=""
trap cleanup EXIT
start_a; start_b; wait_up a; wait_up b
MA=$(cli a getnewaddress mining)
cli a generatetoaddress 240 "$MA" >/dev/null   # past LockHeight 220 and maturity
for _ in $(seq 1 60); do [ "$(cli b getblockcount)" -ge 240 ] && break; sleep 0.5; done
BV=$(cli b getnewaddress)
cli a sendtoaddress "$BV" 100 >/dev/null
# keep mining one block a second (confirmations)
( while true; do cli a generatetoaddress 1 "$MA" >/dev/null 2>&1 || true; sleep 1; done ) & MINER=$!
DA=$(cli a dogeinfo | j 'd["address"]'); DB=$(cli b dogeinfo | j 'd["address"]')
echo "A doge $DA, B doge $DB"
curl -s -X POST "http://$DOGE/faucet?addr=$DA&amount=500" >/dev/null
curl -s -X POST "http://$DOGE/faucet?addr=$DB&amount=500" >/dev/null
sleep 4
dbal() { curl -s "http://$DOGE/balance/$1" | j 'float(d["confirmed"])'; }
echo "DOGE: A $(dbal $DA) B $(dbal $DB)   VYRN: A $(cli a getbalance) B $(cli b getbalance)"

wait_state() { # node id want timeout
  for _ in $(seq 1 "$4"); do
    st=$(cli "$1" swapget "$2" | j 'd["state"]+"|"+d["outcome"]')
    case "$st" in "$3"*) echo "  $1: $st"; return 0;; esac
    sleep 1
  done
  cli "$1" swapget "$2" | j '[e["msg"] for e in d["events"]][-6:]'
  fail "$1 swap $2 did not reach $3 (at $st)"
}

echo "== 1. A sells 10 VYRN for 50 DOGE =="
VB0=$(cli b getbalance); DA0=$(dbal $DA)
O=$(cli a swapoffer sell_vyrn 10 50)
ID=$(echo "$O" | j 'd["id"]'); CODE=$(echo "$O" | j 'd["offer_code"]')
echo "offer code: ${CODE:0:40}…"
P=$(cli b swappreview "$CODE"); echo "B sees: gives $(echo "$P" | j 'd["you_give"]'), gets $(echo "$P" | j 'd["you_get"]')"
OUT=$(cli a swappreview "$CODE" 2>&1 || true); echo "$OUT" | grep -q "your own offer" || fail "A previewing its own offer: $OUT"
ACC=$(cli b swapaccept "$CODE" | j 'd["accept_code"]')
OUT=$(cli b swapaccept "$CODE" 2>&1 || true); echo "$OUT" | grep -q "already accepted" || fail "double accept: $OUT"
cli a swapstart "$ACC" | j 'd["state"]'
wait_state a "$ID" "done|completed" 240
wait_state b "$ID" "done|completed" 120
sleep 3
VB1=$(cli b getbalance); DA1=$(dbal $DA)
echo "B VYRN $VB0 -> $VB1, A DOGE $DA0 -> $DA1"
python3 -c "import sys; sys.exit(0 if 9.99 < float('$VB1')-float('$VB0') <= 10 else 1)" || fail "B did not get ~10 VYRN"
python3 -c "import sys; sys.exit(0 if 49 < float('$DA1')-float('$DA0') < 50 else 1)" || fail "A did not get ~50 DOGE"

echo "== 2. A sells 30 DOGE for 5 VYRN =="
O=$(cli a swapoffer sell_doge 5 30); ID=$(echo "$O" | j 'd["id"]')
ACC=$(cli b swapaccept "$(echo "$O" | j 'd["offer_code"]')" | j 'd["accept_code"]')
cli a swapstart "$ACC" >/dev/null
wait_state a "$ID" "done|completed" 240
wait_state b "$ID" "done|completed" 120

echo "== bad codes =="
OUT=$(cli b swapaccept "VYRNSWAP-OFFER-abc-12345678" 2>&1 || true); echo "$OUT" | grep -q "damaged" || fail "damaged code: $OUT"
OUT=$(cli a swapstart "$ACC" 2>&1 || true); echo "$OUT" | grep -q "already started" || fail "reused accept code: $OUT"

echo "== switch to shorter deadlines for the refund cases (both nodes) =="
kill $MINER; MINER=""
stop a; stop b; conf 300 a; conf 300 b; start_a; start_b; wait_up a; wait_up b
( while true; do cli a generatetoaddress 1 "$MA" >/dev/null 2>&1 || true; sleep 1; done ) & MINER=$!

echo "== 3. B accepts but goes offline before locking =="
VA0=$(cli a getbalance)
O=$(cli a swapoffer sell_vyrn 3 20); ID3=$(echo "$O" | j 'd["id"]')
ACC=$(cli b swapaccept "$(echo "$O" | j 'd["offer_code"]')" | j 'd["accept_code"]')
stop b
cli a swapstart "$ACC" >/dev/null
wait_state a "$ID3" "wait_resp" 20
sleep 80   # past B's lock-by time (72 s at this scale)
start_b; wait_up b
wait_state b "$ID3" "done|cancelled" 30
OUT=$(cli b swapcancel "$ID3" 2>&1 || true); echo "$OUT" | grep -q "already finished" || fail "cancel finished swap: $OUT"

echo "== 4. B locks DOGE, A goes offline =="
O=$(cli a swapoffer sell_vyrn 4 25); ID4=$(echo "$O" | j 'd["id"]')
ACC=$(cli b swapaccept "$(echo "$O" | j 'd["offer_code"]')" | j 'd["accept_code"]')
cli a swapstart "$ACC" >/dev/null
wait_state b "$ID4" "wait_secret" 90
kill $MINER; stop a
# keep B's chain moving without A: B mines
BM=$(cli b getnewaddress)
( while true; do cli b generatetoaddress 1 "$BM" >/dev/null 2>&1 || true; sleep 1; done ) & MINER=$!
DB0=$(dbal $DB)
wait_state b "$ID4" "done|refunded" 260
echo "B DOGE $DB0 -> $(dbal $DB) after refund"
kill $MINER; start_a; wait_up a
( while true; do cli a generatetoaddress 1 "$MA" >/dev/null 2>&1 || true; sleep 1; done ) & MINER=$!
wait_state a "$ID4" "wait_refund" 30
wait_state a "$ID3" "done|refunded" 300
wait_state a "$ID4" "done|refunded" 200
sleep 3
VA1=$(cli a getbalance)
echo "A VYRN $VA0 -> $VA1 (mining keeps adding)"
cli a swaplist | j '[(x["id"][:8],x["role"],x["outcome"]) for x in d]'
grep -c "refused" "$DIR/fakedoge.log" | sed 's/^/fake Dogecoin refusals (non-final refunds retried, duplicates): /'
echo "PASS: atomic swaps"
