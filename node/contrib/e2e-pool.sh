#!/usr/bin/env bash
# Shared mining pool on regtest: two Stratum miners (alice full speed, bob
# half speed) mine through the pool on port 44003; the pool finds blocks,
# splits them PPLNS with a 1% fee, waits for maturity, pays both miners and
# the fee address; state survives a restart; the public API shows no IPs.
# The solo Stratum (44004) keeps working beside it.
set -euo pipefail
cd "$(dirname "$0")/.."
go build -o bin/ ./cmd/...
B=bin
DIR="${E2E_DIR:-$(mktemp -d)}"
mkdir -p "$DIR/a"
cat > "$DIR/a/vyrion.conf" <<EOF
explorer=1
explorerbind=127.0.0.1:44090
pool=1
poolport=44003
poolminpayout=0.01
poolpayinterval=1
EOF
COMMON=(-network regtest -modelbackend mock -printtoconsole=false -seeds=0 -updatecheck=0)
start() { $B/vyriond -datadir "$DIR/a" "${COMMON[@]}" -listen 127.0.0.1:44001 -externalurl http://127.0.0.1:44001 -rpcport 44002 -stratumport 44004 & }
cleanup() { kill $(jobs -p) 2>/dev/null || true; [ -f "$DIR/a/vyriond.pid" ] && kill "$(cat "$DIR/a/vyriond.pid")" 2>/dev/null || true; }
trap cleanup EXIT
cli() { $B/vyrion-cli -datadir "$DIR/a" -rpcport 44002 "$@"; }
j() { python3 -c "import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))" "$1"; }
fail() { echo "FAIL: $*"; exit 1; }
# generate n blocks, waiting whenever the chain's clock has run ahead of real time
gen() { local left=$1
  for _ in $(seq 1 120); do
    [ "$left" -le 0 ] && return 0
    local k=$(( left < 10 ? left : 10 ))
    if cli generatetoaddress $k "$OTHER" >/dev/null 2>&1; then left=$((left-k)); else sleep 3; fi
  done; fail "could not generate blocks"; }
wait_up() { for _ in $(seq 1 80); do cli getblockcount >/dev/null 2>&1 && return 0; sleep 0.25; done; fail "node not up"; }
start; wait_up
OTHER=$(cli getnewaddress other)
ALICE=$(cli getnewaddress alice); BOB=$(cli getnewaddress bob)
cli generatetoaddress 5 "$OTHER" >/dev/null
INFO=$(cli getpoolinfo)
echo "$INFO" | j 'd["url"], d["fee_percent"], d["fee_address"], d["pool_address"], d["min_payout"]'
POOLADDR=$(echo "$INFO" | j 'd["pool_address"]'); FEEADDR=$(echo "$INFO" | j 'd["fee_address"]')

echo "== solo Stratum still works (testminer on 44004) =="
python3 contrib/testminer.py -o 127.0.0.1:44004 -u "$OTHER.solo" --seconds 4 --hps 10 | tee "$DIR/solo.json"
[ "$(j 'd["accepted"]' < "$DIR/solo.json")" -gt 0 ] || fail "solo Stratum shares"

echo "== alice (full speed) and bob (half speed) mine through the pool =="
H0=$(cli getblockcount)
python3 contrib/testminer.py -o 127.0.0.1:44003 -u "$ALICE.rig1" --seconds 20 --hps 12 > "$DIR/alice.json" &
PA=$!
python3 contrib/testminer.py -o 127.0.0.1:44003 -u "$BOB.rig1" --seconds 20 --hps 12 --duty 0.5 > "$DIR/bob.json" &
PB=$!
sleep 12
LIVE=$(curl -s 127.0.0.1:44090/api/v1/pool)
echo "$LIVE" | j 'd["miners"], d["workers"], round(d["hashrate"]), round(d["round"]["effort"]*100)'
echo "$LIVE" | grep -q '"remote"' && fail "the public pool API exposes worker IPs"
[ "$(echo "$LIVE" | j 'd["miners"]')" = 2 ] || fail "two miners expected"
curl -s "127.0.0.1:44090/api/v1/pool/miner/$ALICE" | j 'd["hashrate"]>0 and len(d["workers"])==1' | grep -q True || fail "alice live view"
wait $PA $PB
cat "$DIR/alice.json" "$DIR/bob.json"
INFO=$(cli getpoolinfo)
FOUND=$(echo "$INFO" | j 'd["blocks_found"]')
echo "pool blocks found: $FOUND (chain $H0 -> $(cli getblockcount))"
[ "$FOUND" -ge 1 ] || fail "the pool found no block"
for h in $(echo "$INFO" | j '" ".join(str(b["height"]) for b in d["blocks"])'); do
  P=$(cli getblock "$(cli getblockhash "$h")" 2 | j 'd["tx"][0].get("to") or d["tx"][0].get("payout") or d["tx"][0]')
  echo "$P" | grep -q "$POOLADDR" || fail "pool block $h does not pay the pool address ($P)"
done

echo "== maturity: young blocks immature, old ones confirmed =="
INFO=$(cli getpoolinfo)
echo "$INFO" | python3 -c "
import json,sys
d=json.load(sys.stdin); m=d['maturity_blocks']; bad=[]
for b in d['blocks']:
    young = b['confirmations'] < m + 1
    if young and b['status']!='immature': bad.append(b)
    if not young and b['status']=='immature': bad.append(b)
print('checked', len(d['blocks']), 'recent pool blocks; maturity', m)
sys.exit(1 if bad else 0)" || fail "maturity status wrong"
M=$(cli getpoolminer "$ALICE")
echo "$M" | j 'd["immature"], d["balance"], d["paid"]'
python3 -c "import sys; sys.exit(0 if float('$(echo "$M" | j 'd["immature"]')')>0 else 1)" || fail "alice has no immature credit"

echo "== mature the blocks, wait for payouts =="
gen 105
for _ in $(seq 1 40); do
  n=$(cli getpoolinfo | j 'len([p for p in d["payouts"]])')
  [ "$n" -ge 3 ] && break
  sleep 5
done
cli getpoolinfo | j '[(p["to"][:8], p["amount"], p["status"]) for p in d["payouts"]]'
[ "$n" -ge 3 ] || fail "payouts not made (alice, bob, fee)"
gen 7
for _ in $(seq 1 12); do
  pend=$(cli getpoolinfo | j 'len([p for p in d["payouts"] if p["status"]!="confirmed"])')
  [ "$pend" = 0 ] && break
  sleep 5
done
[ "$pend" = 0 ] || fail "payouts not confirmed"
A=$(cli getpoolminer "$ALICE"); Bm=$(cli getpoolminer "$BOB")
AP=$(echo "$A" | j 'd["paid"]'); BP=$(echo "$Bm" | j 'd["paid"]')
echo "alice paid $AP, bob paid $BP"
python3 -c "import sys; a,b=float('$AP'),float('$BP'); sys.exit(0 if a>b>0 else 1)" || fail "alice (more work) should be paid more than bob"
ABAL=$(cli getaddressinfo "$ALICE" | j 'd["balance"]')
python3 -c "import sys; sys.exit(0 if abs(float('$ABAL')-float('$AP'))<1e-8 else 1)" || fail "alice's on-chain balance $ABAL != paid $AP"
INFO=$(cli getpoolinfo)
python3 -c "import sys; sys.exit(0 if float('$(echo "$INFO" | j 'd["fees_total"]')')>0 else 1)" || fail "no fee"
echo "$INFO" | j '[p for p in d["payouts"] if p["to"]==sys.argv[0]]' "$FEEADDR" >/dev/null
echo "$INFO" | grep -q "\"to\": \"$FEEADDR\"" || fail "the fee was not paid to the fee address"
echo "fees total $(echo "$INFO" | j 'd["fees_total"]'), paid total $(echo "$INFO" | j 'd["paid_total"]')"

echo "== restart keeps the pool's state and key =="
cli stop >/dev/null; sleep 3
start; wait_up
INFO2=$(cli getpoolinfo)
[ "$(echo "$INFO2" | j 'd["pool_address"]')" = "$POOLADDR" ] || fail "pool key changed"
[ "$(echo "$INFO2" | j 'd["paid_total"]')" = "$(echo "$INFO" | j 'd["paid_total"]')" ] || fail "paid total lost"
[ "$(echo "$INFO2" | j 'd["blocks_found"]')" = "$FOUND" ] || fail "rounds lost"
ls -l "$DIR/a/regtest/pool/" 2>/dev/null || ls -l "$DIR"/a/*/pool/ 2>/dev/null || true
echo "PASS: mining pool"
