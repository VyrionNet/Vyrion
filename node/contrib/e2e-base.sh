#!/usr/bin/env bash
# Base (USDC and ETH) atomic swaps end to end on regtest, against a simulated
# Base network (contrib/fakebase: the real VyrionHTLC bytecode on the
# built-in EVM). Two wallets: A sells, B buys and also serves the public
# explorer with the swap offer board (swapboard=1).
#   1. A sells 10 VYRN for 25 USDC by code (B locks USDC in the contract).
#   2. A sells 0.01 ETH for 5 VYRN by code (A locks ETH).
#   3. A publishes USDC and ETH offers to B's board; a browser with a Base
#      wallet buys VYRN on /swap with each (contrib/base/e2e-browser.py):
#      the page signs, A's wallet locks VYRN, the page pays, A claims and
#      sends the buyer's VYRN.
#   4. B locks USDC and A goes offline: B refunds its USDC from the contract.
set -euo pipefail
cd "$(dirname "$0")/.."
go build -o bin/ ./cmd/vyriond ./cmd/vyrion-cli ./contrib/fakebase
B=bin
DIR="${E2E_DIR:-$(mktemp -d)}"
mkdir -p "$DIR"/{a,b}
FB=127.0.0.1:47130
EX=127.0.0.1:47025
SCALE=150
DEVKEY=4242424242424242424242424242424242424242424242424242424242424242
$B/fakebase -listen $FB -every 1s -devkey $DEVKEY > "$DIR/fakebase.log" 2>&1 & FBP=$!
for _ in $(seq 1 40); do curl -sf "http://$FB/info" >/dev/null && break; sleep 0.25; done
j() { python3 -c "import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))" "$1"; }
HTLC=$(curl -s "http://$FB/info" | j 'd["htlc"]'); USDC=$(curl -s "http://$FB/info" | j 'd["usdc"]')
echo "fake Base: contract $HTLC, USDC $USDC"
conf() {
  printf 'baseapi=http://%s\nbasecontract=%s\nbaseusdc=%s\nswaptimescale=%s\nswapboardurl=http://%s\n' "$FB" "$HTLC" "$USDC" "$1" "$EX" > "$DIR/$2/vyrion.conf"
  [ "$2" = b ] && printf 'explorer=1\nexplorerbind=%s\nswapboard=1\n' "$EX" >> "$DIR/b/vyrion.conf"
  return 0
}
conf $SCALE a; conf $SCALE b
COMMON=(-network regtest -modelbackend mock -printtoconsole=false -seeds=0 -updatecheck=0)
start_a() { $B/vyriond -datadir "$DIR/a" "${COMMON[@]}" -listen 127.0.0.1:47001 -externalurl http://127.0.0.1:47001 -rpcport 47002 -stratumport 47003 -addnode 127.0.0.1:47011 & }
start_b() { $B/vyriond -datadir "$DIR/b" "${COMMON[@]}" -listen 127.0.0.1:47011 -externalurl http://127.0.0.1:47011 -rpcport 47012 -stratumport 47013 -addnode 127.0.0.1:47001 & }
cli() { local d=$1; shift; local p=47002; [ "$d" = b ] && p=47012; $B/vyrion-cli -datadir "$DIR/$d" -rpcport $p "$@"; }
fail() { echo "FAIL: $*"; for d in a b; do echo "--- $d swaps"; cli $d swaplist 2>/dev/null | j '[(x["id"][:8],x["role"],x["state"],x["last_error"],x["events"][-1]["msg"]) for x in d]' || true; done; exit 1; }
wait_up() { for _ in $(seq 1 80); do cli "$1" getblockcount >/dev/null 2>&1 && return 0; sleep 0.25; done; fail "$1 not up"; }
stop() { cli "$1" stop >/dev/null 2>&1 || true; for _ in $(seq 1 40); do cli "$1" getblockcount >/dev/null 2>&1 || return 0; sleep 0.25; done; }
MINER=""
cleanup() { kill $MINER 2>/dev/null || true; stop a; stop b; kill $FBP 2>/dev/null || true; }
trap cleanup EXIT
start_a; start_b; wait_up a; wait_up b
MA=$(cli a getnewaddress mining)
cli a generatetoaddress 240 "$MA" >/dev/null
for _ in $(seq 1 60); do [ "$(cli b getblockcount)" -ge 240 ] && break; sleep 0.5; done
cli a sendtoaddress "$(cli b getnewaddress)" 100 >/dev/null
( while true; do cli a generatetoaddress 1 "$MA" >/dev/null 2>&1 || true; sleep 1; done ) & MINER=$!
UA=$(cli a coininfo USDC | j 'd["address"]'); UB=$(cli b coininfo USDC | j 'd["address"]')
EA=$(cli a coininfo ETH | j 'd["address"]')
[ "$UA" = "$EA" ] || fail "USDC and ETH should share one Base address ($UA, $EA)"
case "$UA" in 0x*) [ ${#UA} -eq 42 ] || fail "Base address $UA";; *) fail "Base address $UA";; esac
echo "A base $UA, B base $UB"
curl -s "http://$FB/faucet?addr=$UA&eth=1&usdc=0" >/dev/null
curl -s "http://$FB/faucet?addr=$UB&eth=1&usdc=1000" >/dev/null
sleep 3
bal() { cli "$1" coininfo "$2" | j 'float(d["balance"])'; }
cli a coininfo | j '[(x["coin"], x["balance"], x.get("error","")) for x in d if x["coin"] in ("USDC","ETH")]'
cli b coininfo | j '[(x["coin"], x["balance"], x.get("error","")) for x in d if x["coin"] in ("USDC","ETH")]'

wait_state() { # node id want timeout
  for _ in $(seq 1 "$4"); do
    st=$(cli "$1" swapget "$2" | j 'd["state"]+"|"+d["outcome"]')
    case "$st" in "$3"*) echo "  $1: $st"; return 0;; esac
    sleep 1
  done
  cli "$1" swapget "$2" | j '[e["msg"] for e in d["events"]][-6:]'
  fail "$1 swap $2 did not reach $3 (at $st)"
}

echo "== 1. A sells 10 VYRN for 25 USDC (code) =="
VB0=$(cli b getbalance); UA0=$(bal a USDC)
OUT=$(cli a swapoffer sell_vyrn 10 25.0000001 USDC 2>&1 || true); echo "$OUT" | grep -q "6 decimals" || fail "USDC with 7 decimals: $OUT"
OUT=$(cli a swapoffer sell_vyrn 10 1 USDC 2>&1 || true); echo "$OUT" | grep -q "smallest swap" || fail "tiny USDC swap: $OUT"
O=$(cli a swapoffer sell_vyrn 10 25 USDC); ID=$(echo "$O" | j 'd["id"]')
P=$(cli b swappreview "$(echo "$O" | j 'd["offer_code"]')"); echo "B sees: gives $(echo "$P" | j 'd["you_give"]'), waits $(echo "$P" | j 'd["coin_confirmations"]') Base blocks"
ACC=$(cli b swapaccept "$(echo "$O" | j 'd["offer_code"]')" | j 'd["accept_code"]')
cli a swapstart "$ACC" >/dev/null
wait_state a "$ID" "done|completed" 240
wait_state b "$ID" "done|completed" 120
sleep 3
VB1=$(cli b getbalance); UA1=$(bal a USDC); echo "B VYRN $VB0 -> $VB1, A USDC $UA0 -> $UA1"
python3 -c "import sys; sys.exit(0 if 9.99 < float('$VB1')-float('$VB0') <= 10 else 1)" || fail "B did not get ~10 VYRN"
python3 -c "import sys; sys.exit(0 if abs(float('$UA1')-float('$UA0')-25) < 1e-9 else 1)" || fail "A did not get exactly 25 USDC"
cli a swapget "$ID" | j 'd.get("contract","")' | grep -qi "$HTLC" || fail "contract label: $(cli a swapget "$ID" | j 'd.get("contract","")')"

echo "== 2. A sells 0.01 ETH for 5 VYRN (code; A locks ETH) =="
EB0=$(bal b ETH)
O=$(cli a swapoffer sell_eth 5 0.01); ID=$(echo "$O" | j 'd["id"]')
ACC=$(cli b swapaccept "$(echo "$O" | j 'd["offer_code"]')" | j 'd["accept_code"]')
cli a swapstart "$ACC" >/dev/null
wait_state a "$ID" "done|completed" 240
wait_state b "$ID" "done|completed" 120
sleep 3
EB1=$(bal b ETH); echo "B ETH $EB0 -> $EB1 (less B's claim fee)"
python3 -c "import sys; d=float('$EB1')-float('$EB0'); sys.exit(0 if 0.0099 < d < 0.01 else 1)" || fail "B did not get ~0.01 ETH"

echo "== sending on Base =="
OUT=$(cli b coinsend USDC "$UA" 1.5 2>&1) || fail "USDC send: $OUT"
OUT=$(cli b coinsend USDC "$HTLC" 1 2>&1 || true); echo "$OUT" | grep -qi "contract" || fail "USDC to a contract: $OUT"
OUT=$(cli b coinsend ETH "${UA:0:41}x" 0.001 2>&1 || true); echo "$OUT" | grep -qi "address" || fail "bad Base address: $OUT"
OUT=$(cli b coinsend USDC "$UA" 1 7 2>&1 || true); echo "$OUT" | grep -qi "tag\|memo" || fail "tag on USDC: $OUT"

echo "== 3. the offer board, bought from a browser with a Base wallet =="
curl -sf "http://$EX/api/v1/board/info" | j 'd' || fail "board not served"
OUT=$(cli a boardpublish USDC 0.5 10 100 2 24) || fail "publish USDC: $OUT"
OUT=$(cli a boardpublish ETH 0.0004 5 50 1 24) || fail "publish ETH: $OUT"
curl -s "http://$EX/api/v1/board/offers" | j '[(o["coin"], o["price"], o["vyrn_available"]) for o in d["offers"]]'
BUYV=$(cli b getnewaddress buyer)
python3 contrib/base/e2e-browser.py "http://$EX" "http://$FB" "$BUYV" "$DIR" || fail "browser purchase"
sleep 4
BV=$(cli b getaddressinfo "$BUYV" | j 'd["balance"]')
echo "buyer's Vyrion address received $BV VYRN"
python3 -c "import sys; sys.exit(0 if 29.9 < float('$BV') <= 30 else 1)" || fail "buyer did not get ~30 VYRN (20 for USDC + 10 for ETH)"
cli a swaplist | j '[(x["id"][:8], x.get("board_take","")[:8], x["outcome"], x.get("board_vyrn_sent")) for x in d if x.get("board_take")]'
OUT=$(cli a boardoffers | j '[o["id"] for o in d if o["coin"]=="USDC"][0]'); cli a boardwithdraw "$OUT" >/dev/null || fail "withdraw"
curl -s "http://$EX/api/v1/board/offers" | j '[o["coin"] for o in d["offers"]]' | grep -q USDC && fail "withdrawn offer still listed"

echo "== 4. B locks USDC, A goes offline: B refunds =="
kill $MINER; MINER=""
stop a; stop b; conf 600 a; conf 600 b; start_a; start_b; wait_up a; wait_up b
( while true; do cli a generatetoaddress 1 "$MA" >/dev/null 2>&1 || true; sleep 1; done ) & MINER=$!
UB0=$(bal b USDC)   # before B locks (the lock is sent before it is mined)
O=$(cli a swapoffer sell_vyrn 4 12 USDC); ID4=$(echo "$O" | j 'd["id"]')
ACC=$(cli b swapaccept "$(echo "$O" | j 'd["offer_code"]')" | j 'd["accept_code"]')
cli a swapstart "$ACC" >/dev/null
wait_state b "$ID4" "wait_secret" 90
sleep 3; UBL=$(bal b USDC); echo "B USDC $UB0 -> $UBL while locked"
python3 -c "import sys; sys.exit(0 if abs(float('$UB0')-float('$UBL')-12) < 1e-9 else 1)" || fail "B's 12 USDC are not in the contract"
kill $MINER; stop a
BM=$(cli b getnewaddress)
( while true; do cli b generatetoaddress 1 "$BM" >/dev/null 2>&1 || true; sleep 1; done ) & MINER=$!
wait_state b "$ID4" "done|refunded" 200
sleep 3
UB1=$(bal b USDC); echo "B USDC $UB0 -> $UB1 after the refund"
python3 -c "import sys; sys.exit(0 if abs(float('$UB1')-float('$UB0')) < 1e-9 else 1)" || fail "B's USDC was not refunded"
kill $MINER; start_a; wait_up a
( while true; do cli a generatetoaddress 1 "$MA" >/dev/null 2>&1 || true; sleep 1; done ) & MINER=$!
wait_state a "$ID4" "done|refunded" 200
grep -c "REVERTED" "$DIR/fakebase.log" | sed 's/^/fake Base reverted transactions (must be 0): /' || true
if grep -q "REVERTED" "$DIR/fakebase.log"; then fail "a Base transaction reverted (gas wasted)"; fi
echo "PASS: Base swaps"
