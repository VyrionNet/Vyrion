#!/usr/bin/env bash
# Hash locks on regtest (LockHeight 220): two current nodes (A mines and
# locks, B has an EMPTY wallet and claims) and an old node C (OLD=path to a
# 0.21.x vyriond) that must stop, not fork, at the first lock block, and
# catch up once upgraded.
#   - refused before block 220; value cap; secret from B's wallet seed
#   - claim from a zero-balance wallet (fee paid from the lock), relayed and mined
#   - no refund before expiry; no claim after; refund needs BOTH height and time
#   - claim too close to expiry refused unless forced
#   - restart keeps the locks; explorer /api/v1/lock/{id}
set -euo pipefail
cd "$(dirname "$0")/.."
go build -o bin/ ./cmd/...
B=bin
OLD="${OLD:-}"
DIR="${E2E_DIR:-$(mktemp -d)}"
mkdir -p "$DIR"/{a,b,c}
printf 'explorer=1\nexplorerbind=127.0.0.1:44090\nlockmaxamount=50\n' > "$DIR/a/vyrion.conf"
COMMON=(-network regtest -modelbackend mock -printtoconsole=false -seeds=0 -updatecheck=0)
cleanup() { for d in a b c; do [ -f "$DIR/$d/vyriond.pid" ] && kill "$(cat "$DIR/$d/vyriond.pid")" 2>/dev/null || true; done; }
trap cleanup EXIT
start_a() { $B/vyriond -datadir "$DIR/a" "${COMMON[@]}" -listen 127.0.0.1:44001 -externalurl http://127.0.0.1:44001 -rpcport 44002 -stratumport 44003 -addnode 127.0.0.1:44011 -addnode 127.0.0.1:44021 & }
start_c() { "$1" -datadir "$DIR/c" -network regtest -modelbackend mock -printtoconsole=false -seeds=0 -updatecheck=0 \
    -listen 127.0.0.1:44021 -externalurl http://127.0.0.1:44021 -rpcport 44022 -stratumport 44023 -addnode 127.0.0.1:44001 & }
start_a
$B/vyriond -datadir "$DIR/b" "${COMMON[@]}" -listen 127.0.0.1:44011 -externalurl http://127.0.0.1:44011 -rpcport 44012 -stratumport 44013 -addnode 127.0.0.1:44001 &
[ -n "$OLD" ] && start_c "$OLD"
cli() { local d=$1; shift; local p=44002; [ "$d" = b ] && p=44012; [ "$d" = c ] && p=44022; $B/vyrion-cli -datadir "$DIR/$d" -rpcport $p "$@"; }
j() { python3 -c "import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))" "$1"; }
wait_up() { for _ in $(seq 1 60); do cli "$1" getblockcount >/dev/null 2>&1 && return 0; sleep 0.25; done; echo "FAIL: $1 not up"; exit 1; }
wait_height() { for _ in $(seq 1 120); do [ "$(cli "$1" getblockcount)" -ge "$2" ] && return 0; sleep 0.5; done
  echo "FAIL: $1 did not reach $2 (at $(cli "$1" getblockcount))"; exit 1; }
wait_mempool() { for _ in $(seq 1 40); do cli "$1" getrawmempool | grep -q "$2" && return 0; sleep 0.3; done; fail "$2 not in $1's mempool"; }
fail() { echo "FAIL: $*"; exit 1; }
mine() { cli a generatetoaddress "$1" "$A" >/dev/null; }
wait_up a; wait_up b; [ -n "$OLD" ] && wait_up c
[ -n "$OLD" ] && echo "old node C: $("$OLD" -version)"

A=$(cli a getnewaddress mining)
BADDR=$(cli b getnewaddress)
echo "A=$A B=$BADDR"
mine 215
wait_height b 215; [ -n "$OLD" ] && wait_height c 215

echo "== B (empty wallet) makes a secret; only the hash is shared =="
S=$(cli b createsecret)
H=$(echo "$S" | j 'd["hash"]'); SEC=$(echo "$S" | j 'd["secret"]')
python3 -c "import hashlib,sys; assert hashlib.sha256(bytes.fromhex('$SEC')).hexdigest()=='$H'" || fail "hash is not sha256(secret)"
[ "$(cli b getbalance)" = "0.00000000" ] || fail "B should be empty"

echo "== before block 220: refused =="
OUT=$(cli a createlock "$BADDR" 10 "$H" 1 2>&1 || true)
echo "$OUT" | grep -q "start at block 220" || fail "lock before 220: $OUT"
mine $((219 - $(cli a getblockcount)))
wait_height b 219; [ -n "$OLD" ] && wait_height c 219

echo "== value cap (lockmaxamount=50) =="
OUT=$(cli a createlock "$BADDR" 60 "$H" 1 2>&1 || true)
echo "$OUT" | grep -q "allow_large=true" || fail "cap not enforced: $OUT"

echo "== block 220: A locks 10 VYRN to B's hash, 1 hour =="
L=$(cli a createlock "$BADDR" 10 "$H" 1)
ID=$(echo "$L" | j 'd["lock_id"]')
echo "$L" | j 'd["expiry_height"], d["expiry_time_utc"], d["recommended_confirmations"]'
wait_mempool b "$ID"
cli b getbalances | j 'd["pending_in"]' | grep -q '^0.00000000$' || fail "a lock must not show as pending income"
mine 1; wait_height b 220
[ "$(cli a getbestblockhash)" = "$(cli b getbestblockhash)" ] || fail "A and B differ"
G=$(cli b getlock "$ID")
echo "$G" | j 'd["status"], d["confirmations"], d["recommended_confirmations"], d["claimable_now"]'
echo "$G" | grep -q '"status": "active"' || fail "lock not active"
cli b listlocks | grep -q "$ID" || fail "B's listlocks misses the lock"
if [ -n "$OLD" ]; then
  sleep 3
  HC=$(cli c getblockcount)
  echo "old node C stays at $HC (A at 220)"
  [ "$HC" = 219 ] || fail "old node C should stop at 219, is at $HC"
  cli c getblockhash 219 | grep -q "$(cli a getblockhash 219)" || fail "C is on another chain"
fi

echo "== no refund before expiry =="
OUT=$(cli a refundlock "$ID" 2>&1 || true)
echo "$OUT" | grep -q "can be refunded once" || fail "early refund: $OUT"

echo "== B claims with an empty wallet; secret found in B's wallet =="
C=$(cli b claimlock "$ID")
CT=$(echo "$C" | j 'd["txid"]')
echo "$C" | j 'd["amount"], d["fee"], d["paid_to_this_wallet"]'
wait_mempool a "$CT"
mine 1; wait_height b 221
BAL=$(cli b getbalance)
echo "B balance $BAL"
python3 -c "import sys; b=float('$BAL'); sys.exit(0 if 9.99 < b < 10 else 1)" || fail "B should have 10 VYRN minus the fee"
G=$(cli a getlock "$ID")
echo "$G" | grep -q '"status": "claimed"' || fail "not claimed"
echo "$G" | grep -q "\"secret\": \"$SEC\"" || fail "secret not public after claim"
cli b listtransactions | grep -q '"category": "lock-claim"' || fail "B's history misses the claim"
OUT=$(cli a claimlock "$ID" "$SEC" 2>&1 || true)
echo "$OUT" | grep -q "already claimed" || fail "second claim: $OUT"
OUT=$(cli a createlock "$BADDR" 1 "$H" 1 2>&1 || true)
echo "$OUT" | grep -q "already revealed" || fail "lock to a revealed hash: $OUT"

echo "== short lock (130 s): refund needs BOTH height and time =="
H2=$(cli a createsecret | j 'd["hash"]')
L2=$(cli a createlock "$BADDR" 5 "$H2" 0.0362)
ID2=$(echo "$L2" | j 'd["lock_id"]'); EH=$(echo "$L2" | j 'd["expiry_height"]')
mine 1
echo "expiry height $EH; mine past it at once (time not yet)"
mine $((EH + 2 - $(cli a getblockcount)))
OUT=$(cli a refundlock "$ID2" 2>&1 || true)
echo "$OUT" | grep -q "can be refunded once" || fail "refund with only the height passed: $OUT"
cli a getlock "$ID2" | grep -q '"status": "active"' || fail "expired on height alone"
echo "== B could claim now, but it is close to expiry: refused without force =="
SEC2X=$(cli a getlock "$ID2" | j 'd["seconds_left"]'); echo "seconds left $SEC2X"
echo "waiting for the median time to pass expiry..."
for _ in $(seq 1 60); do
  mine 1
  st=$(cli a getlock "$ID2" | j 'd["status"]')
  [ "$st" = expired ] && break
  sleep 5
done
[ "$st" = expired ] || fail "lock never expired"
OUT=$(cli b claimlock "$ID2" "$(python3 -c 'print("00"*32)')" 2>&1 || true)
echo "$OUT" | grep -q "expired" || fail "claim after expiry: $OUT"
ABAL=$(cli a getaddressinfo "$(cli a getwalletinfo | j 'd["default_address"]')" | j 'd["balance"]')
R=$(cli b refundlock "$ID2")   # anyone can refund; it pays A's refund address
RT=$(echo "$R" | j 'd["txid"]')
echo "$R" | grep -q '"paid_to_this_wallet": false' || fail "refund should pay A, not B"
wait_mempool a "$RT"; mine 1
cli a getlock "$ID2" | grep -q '"status": "refunded"' || fail "not refunded"

echo "== claim close to expiry is refused unless forced =="
S3=$(cli b createsecret); H3=$(echo "$S3" | j 'd["hash"]')
L3=$(cli a createlock "$BADDR" 2 "$H3" 0.0362); ID3=$(echo "$L3" | j 'd["lock_id"]')
mine 1
OUT=$(cli b claimlock "$ID3" 2>&1 || true)
echo "$OUT" | grep -q "force=true" || fail "near-expiry claim not refused: $OUT"
C3=$(cli b claimlock "$ID3" null true | j 'd["txid"]')
wait_mempool a "$C3"; mine 1
cli a getlock "$ID3" | grep -q '"status": "claimed"' || fail "forced claim"

echo "== an open lock survives a restart =="
S4=$(cli b createsecret); H4=$(echo "$S4" | j 'd["hash"]')
ID4=$(cli a createlock "$BADDR" 3 "$H4" 2 | j 'd["lock_id"]'); mine 1
cli a stop >/dev/null; sleep 2
start_a; wait_up a
cli a getlock "$ID4" | grep -q '"status": "active"' || fail "open lock lost on restart"
cli a getlock "$ID" | grep -q '"status": "claimed"' || fail "claimed lock lost on restart"

echo "== public explorer =="
for _ in $(seq 1 20); do curl -sf 127.0.0.1:44090/api/v1/status >/dev/null && break; sleep 0.5; done
curl -s 127.0.0.1:44090/api/v1/lock/$ID | grep -q '"status":"claimed"' || fail "explorer lock"
curl -s 127.0.0.1:44090/api/v1/tx/$CT | grep -q '"lock_op":"claim"' || fail "explorer claim tx"
curl -s 127.0.0.1:44090/api/v1/lock/zz | grep -q "64 hex" || fail "explorer lock id check"

if [ -n "$OLD" ]; then
  echo "== upgrade C to this version: it catches up =="
  cli c stop >/dev/null 2>&1 || kill "$(cat "$DIR/c/vyriond.pid")"; sleep 3
  start_c "$B/vyriond"; wait_up c
  mine 1
  wait_height c "$(cli a getblockcount)"
  [ "$(cli a getbestblockhash)" = "$(cli c getbestblockhash)" ] || fail "upgraded C not on A's chain"
  cli c getlock "$ID" | grep -q '"status": "claimed"' || fail "upgraded C lacks the lock"
fi
echo "PASS: hash locks"
if [ -n "${E2E_HOLD:-}" ]; then echo "holding $E2E_HOLD s"; sleep "$E2E_HOLD"; fi
