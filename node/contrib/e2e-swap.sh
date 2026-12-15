#!/usr/bin/env bash
# Atomic swaps of VYRN against DOGE, LTC and DASH end to end on regtest,
# against simulated networks (contrib/fakedoge -coin: real UTXOs, script,
# fee, dust and time-lock checks).
# Two wallets: A makes offers, B takes them. Deadlines scaled down
# (swaptimescale) so the whole run takes ~15 minutes.
#   1. A sells VYRN for DOGE: completes; both balances move.
#   2. A sells DOGE for VYRN: completes.
#   3. B accepts, then goes offline before locking: B cancels on restart
#      (nothing of B's was locked); A's VYRN come back after A's deadline.
#   4. B locks DOGE, A goes offline and never claims: B refunds its DOGE
#      after B's deadline; A refunds its VYRN after A's deadline. The same
#      runs alongside with LTC.
#   5. A sells VYRN for LTC; 6. A sells DASH for VYRN; sending LTC to a
#      bech32 address and DASH out of the wallet.
set -euo pipefail
cd "$(dirname "$0")/.."
go build -o bin/ ./cmd/vyriond ./cmd/vyrion-cli ./contrib/fakedoge
B=bin
DIR="${E2E_DIR:-$(mktemp -d)}"
mkdir -p "$DIR"/{a,b}
DOGE=127.0.0.1:47100
LTC=127.0.0.1:47101
DASH=127.0.0.1:47102
SCALE=150
conf() { printf 'dogeapi=http://%s\nltcapi=http://%s\ndashapi=http://%s\nswaptimescale=%s\n' "$DOGE" "$LTC" "$DASH" "$1" > "$DIR/$2/vyrion.conf"; }
conf $SCALE a; conf $SCALE b
COMMON=(-network regtest -modelbackend mock -printtoconsole=false -seeds=0 -updatecheck=0)
start_a() { $B/vyriond -datadir "$DIR/a" "${COMMON[@]}" -listen 127.0.0.1:47001 -externalurl http://127.0.0.1:47001 -rpcport 47002 -stratumport 47003 -addnode 127.0.0.1:47011 & }
start_b() { $B/vyriond -datadir "$DIR/b" "${COMMON[@]}" -listen 127.0.0.1:47011 -externalurl http://127.0.0.1:47011 -rpcport 47012 -stratumport 47013 -addnode 127.0.0.1:47001 & }
cli() { local d=$1; shift; local p=47002; [ "$d" = b ] && p=47012; $B/vyrion-cli -datadir "$DIR/$d" -rpcport $p "$@"; }
j() { python3 -c "import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))" "$1"; }
fail() { echo "FAIL: $*"; for d in a b; do echo "--- $d swaps"; cli $d swaplist 2>/dev/null | j '[(x["id"][:8],x["role"],x["state"],x["last_error"]) for x in d]' || true; done; exit 1; }
wait_up() { for _ in $(seq 1 80); do cli "$1" getblockcount >/dev/null 2>&1 && return 0; sleep 0.25; done; fail "$1 not up"; }
stop() { cli "$1" stop >/dev/null 2>&1 || true; for _ in $(seq 1 40); do cli "$1" getblockcount >/dev/null 2>&1 || return 0; sleep 0.25; done; }
cleanup() { kill $MINER 2>/dev/null || true; stop a; stop b; kill $FD $FL $FS 2>/dev/null || true; }
$B/fakedoge -listen $DOGE -every 1s > "$DIR/fakedoge.log" 2>&1 & FD=$!
$B/fakedoge -coin LTC -listen $LTC -every 1s > "$DIR/fakeltc.log" 2>&1 & FL=$!
$B/fakedoge -coin DASH -listen $DASH -every 1s > "$DIR/fakedash.log" 2>&1 & FS=$!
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
LA=$(cli a coininfo LTC | j 'd["address"]'); LB=$(cli b coininfo LTC | j 'd["address"]')
SA=$(cli a coininfo DASH | j 'd["address"]'); SB=$(cli b coininfo DASH | j 'd["address"]')
echo "A ltc $LA dash $SA, B ltc $LB dash $SB"
case "$LA" in m*|n*) ;; *) fail "LTC testnet address $LA";; esac
case "$SA" in y*) ;; *) fail "DASH testnet address $SA";; esac
for a in $LA $LB; do curl -s -X POST "http://$LTC/faucet?addr=$a&amount=20" >/dev/null; done
for a in $SA $SB; do curl -s -X POST "http://$DASH/faucet?addr=$a&amount=50" >/dev/null; done
sleep 4
dbal() { curl -s "http://$DOGE/balance/$1" | j 'float(d["confirmed"])'; }
lbal() { curl -s "http://$LTC/balance/$1" | j 'float(d["confirmed"])'; }
sbal() { curl -s "http://$DASH/balance/$1" | j 'float(d["confirmed"])'; }
cli a coininfo | j '[(x["coin"], x["balance"], x["service"]) for x in d]'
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

echo "== 5. A sells 6 VYRN for 2 LTC =="
VB0=$(cli b getbalance); LA0=$(lbal $LA)
O=$(cli a swapoffer sell_vyrn 6 2 LTC); ID=$(echo "$O" | j 'd["id"]'); CODE=$(echo "$O" | j 'd["offer_code"]')
P=$(cli b swappreview "$CODE"); echo "B sees: gives $(echo "$P" | j 'd["you_give"]'), gets $(echo "$P" | j 'd["you_get"]'), waits $(echo "$P" | j 'd["coin_confirmations"]') LTC confirmations"
echo "$P" | j 'd["you_give"]' | grep -q " LTC$" || fail "LTC preview"
ACC=$(cli b swapaccept "$CODE" | j 'd["accept_code"]')
cli a swapstart "$ACC" >/dev/null
wait_state a "$ID" "done|completed" 240
wait_state b "$ID" "done|completed" 120
sleep 3
VB1=$(cli b getbalance); LA1=$(lbal $LA)
echo "B VYRN $VB0 -> $VB1, A LTC $LA0 -> $LA1"
python3 -c "import sys; sys.exit(0 if 5.99 < float('$VB1')-float('$VB0') <= 6 else 1)" || fail "B did not get ~6 VYRN"
python3 -c "import sys; sys.exit(0 if 1.999 < float('$LA1')-float('$LA0') < 2 else 1)" || fail "A did not get ~2 LTC"

echo "== 6. A sells 3 DASH for 4 VYRN (sell_dash) =="
VA0=$(cli a getbalance); SB0=$(sbal $SB)
O=$(cli a swapoffer sell_dash 4 3); ID=$(echo "$O" | j 'd["id"]')
[ "$(echo "$O" | j 'd["coin"]')" = DASH ] || fail "sell_dash coin"
ACC=$(cli b swapaccept "$(echo "$O" | j 'd["offer_code"]')" | j 'd["accept_code"]')
cli a swapstart "$ACC" >/dev/null
wait_state a "$ID" "done|completed" 240
wait_state b "$ID" "done|completed" 120
sleep 3
SB1=$(sbal $SB); echo "B DASH $SB0 -> $SB1"
python3 -c "import sys; sys.exit(0 if 2.999 < float('$SB1')-float('$SB0') < 3 else 1)" || fail "B did not get ~3 DASH"

echo "== sending LTC (to a bech32 address) and DASH =="
TL=tltc1qw508d6qejxtdg4y5r3zarvary0c5xw7klfsuq0   # tltc1 form of a 20-byte program
OUT=$(cli a coinsend LTC "$TL" 0.5 2>&1) || fail "LTC send to $TL: $OUT"
echo "LTC send: $(echo "$OUT" | j 'd["txid"][:16]') fee $(echo "$OUT" | j 'd["fee"]')"
OUT=$(cli a coinsend DASH "$SB" 1.25 2>&1) || fail "DASH send: $OUT"
OUT=$(cli a coinsend DASH "$LB" 1 2>&1 || true); echo "$OUT" | grep -q "not a Dash" || fail "DASH to an LTC address: $OUT"
OUT=$(cli a coinsend LTC "${TL%?}q" 1 2>&1 || true); echo "$OUT" | grep -qi "checksum\|not a Litecoin" || fail "bad bech32: $OUT"
OUT=$(cli a swapoffer sell_vyrn 6 0.001 LTC 2>&1 || true); echo "$OUT" | grep -q "smallest swap" || fail "tiny LTC swap: $OUT"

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

echo "== 4. B locks DOGE (and LTC), A goes offline =="
O=$(cli a swapoffer sell_vyrn 4 25); ID4=$(echo "$O" | j 'd["id"]')
ACC=$(cli b swapaccept "$(echo "$O" | j 'd["offer_code"]')" | j 'd["accept_code"]')
cli a swapstart "$ACC" >/dev/null
O=$(cli a swapoffer sell_vyrn 2 1.5 LTC); ID4L=$(echo "$O" | j 'd["id"]')
ACC=$(cli b swapaccept "$(echo "$O" | j 'd["offer_code"]')" | j 'd["accept_code"]')
cli a swapstart "$ACC" >/dev/null
wait_state b "$ID4" "wait_secret" 90
wait_state b "$ID4L" "wait_secret" 90
kill $MINER; stop a
# keep B's chain moving without A: B mines
BM=$(cli b getnewaddress)
( while true; do cli b generatetoaddress 1 "$BM" >/dev/null 2>&1 || true; sleep 1; done ) & MINER=$!
DB0=$(dbal $DB); LB0=$(lbal $LB)
wait_state b "$ID4" "done|refunded" 260
wait_state b "$ID4L" "done|refunded" 60
echo "B DOGE $DB0 -> $(dbal $DB), LTC $LB0 -> $(lbal $LB) after refunds"
kill $MINER; start_a; wait_up a
( while true; do cli a generatetoaddress 1 "$MA" >/dev/null 2>&1 || true; sleep 1; done ) & MINER=$!
wait_state a "$ID4" "wait_refund" 30
wait_state a "$ID3" "done|refunded" 300
wait_state a "$ID4" "done|refunded" 200
wait_state a "$ID4L" "done|refunded" 60
sleep 3
VA1=$(cli a getbalance)
echo "A VYRN $VA0 -> $VA1 (mining keeps adding)"
cli a swaplist | j '[(x["id"][:8],x["role"],x["outcome"]) for x in d]'
for c in doge ltc dash; do grep -c "refused" "$DIR/fake$c.log" | sed "s/^/fake $c refusals (non-final refunds retried, duplicates): /" || true; done
echo "PASS: atomic swaps"
