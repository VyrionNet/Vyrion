#!/usr/bin/env bash
# Quantum stage 2 on regtest (HybridHeight 150, PQHeight 200, switch delay 10..1000):
# two current nodes (A mines, B follows) and an old node C (OLD=path to a
# 0.20.x vyriond) that must stop, not fork, at the first dual-signed block.
#   - dual-signed spend from a quantum-ready address (wallet setting), relayed and mined
#   - quantum switch signed by all 3 (regtest) keys with vyrion-release, put on chain
#   - after the switch: wallets sign with both keys automatically; restart keeps it
#   - the public explorer shows it all
set -euo pipefail
cd "$(dirname "$0")/.."
go build -o bin/ ./cmd/...
B=bin
OLD="${OLD:-}"
DIR="${E2E_DIR:-$(mktemp -d)}"
mkdir -p "$DIR"/{a,b,c,keys}
printf 'explorer=1\nexplorerbind=127.0.0.1:43090\n' > "$DIR/a/vyrion.conf"
COMMON=(-network regtest -modelbackend mock -printtoconsole=false -seeds=0 -updatecheck=0)
cleanup() { for d in a b c; do [ -f "$DIR/$d/vyriond.pid" ] && kill "$(cat "$DIR/$d/vyriond.pid")" 2>/dev/null || true; done; }
trap cleanup EXIT
start_a() { $B/vyriond -datadir "$DIR/a" "${COMMON[@]}" -listen 127.0.0.1:43001 -externalurl http://127.0.0.1:43001 -rpcport 43002 -stratumport 43003 -addnode 127.0.0.1:43011 -addnode 127.0.0.1:43021 & }
start_a
$B/vyriond -datadir "$DIR/b" "${COMMON[@]}" -listen 127.0.0.1:43011 -externalurl http://127.0.0.1:43011 -rpcport 43012 -stratumport 43013 -addnode 127.0.0.1:43001 &
if [ -n "$OLD" ]; then
  "$OLD" -datadir "$DIR/c" -network regtest -modelbackend mock -printtoconsole=false -seeds=0 -updatecheck=0 \
    -listen 127.0.0.1:43021 -externalurl http://127.0.0.1:43021 -rpcport 43022 -stratumport 43023 -addnode 127.0.0.1:43001 &
fi
cli() { local d=$1; shift; local p=43002; [ "$d" = b ] && p=43012; [ "$d" = c ] && p=43022; $B/vyrion-cli -datadir "$DIR/$d" -rpcport $p "$@"; }
j() { python3 -c "import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))" "$1"; }
wait_up() { for _ in $(seq 1 60); do cli "$1" getblockcount >/dev/null 2>&1 && return 0; sleep 0.25; done; echo "FAIL: $1 not up"; exit 1; }
wait_height() { for _ in $(seq 1 120); do [ "$(cli "$1" getblockcount)" -ge "$2" ] && return 0; sleep 0.5; done
  echo "FAIL: $1 did not reach $2 (at $(cli "$1" getblockcount))"; exit 1; }
fail() { echo "FAIL: $*"; exit 1; }
wait_up a; wait_up b; [ -n "$OLD" ] && wait_up c
[ -n "$OLD" ] && echo "old node C: $("$OLD" -version)"

A=$(cli a getnewaddress mining)
Q=$(cli a getquantumaddress 0 | j 'd["quantum_address"]')
BADDR=$(cli b getnewaddress)
echo "A=$A Q=$Q"

echo "== mine to 160 (quantum-ready addresses from 150), fund Q =="
cli a generatetoaddress 160 "$A" >/dev/null
cli a sendtoaddress "$Q" 50 >/dev/null
cli a generatetoaddress 1 "$A" >/dev/null
wait_height b 161; [ -n "$OLD" ] && wait_height c 161
[ "$(cli a getaddressinfo "$Q" | j 'd["balance"]')" = "50.00000000" ] || fail "Q not funded"

echo "== before block 200: setting on, but no dual signatures yet =="
cli a setdualsign true | grep -q '"dual_sign_now": false' || fail "dual signing should wait for block 200"
T1=$(cli a sendfrom "$Q" "$BADDR" 1 "stage1")
cli a getrawtransaction "$T1" true | grep -q dual_signed && fail "dual signature before block 200"
cli a generatetoaddress $((199 - $(cli a getblockcount))) "$A" >/dev/null
wait_height b 199; [ -n "$OLD" ] && wait_height c 199
cli a getblockchaininfo | j 'd["quantum"]["stage"]' | grep -q 2 || fail "stage 2 should start at next block 200"

echo "== block 200: dual-signed spend (Ed25519 + SLH-DSA), relayed to B and mined =="
cli a getwalletinfo | grep -q '"dual_sign_now": true' || fail "dual signing not on at 200"
T2=$(cli a sendfrom "$Q" "$BADDR" 2 "dual")
V=$(cli a getrawtransaction "$T2" true)
echo "$V" | j 'd["dual_signed"], d["size"]'
echo "$V" | grep -q '"dual_signed": true' || fail "not dual-signed"
[ "$(echo "$V" | j 'd["size"]')" -gt 7900 ] || fail "dual tx too small"
for _ in $(seq 1 30); do cli b getrawmempool | grep -q "$T2" && break; sleep 0.3; done
cli b getrawmempool | grep -q "$T2" || fail "dual tx not relayed to B (16 KB relay limit?)"
cli a generatetoaddress 1 "$A" >/dev/null
wait_height b 200
[ "$(cli a getbestblockhash)" = "$(cli b getbestblockhash)" ] || fail "A and B differ"
cli b getrawtransaction "$T2" true | grep -q '"confirmations": 1' || fail "B did not confirm the dual tx"
if [ -n "$OLD" ]; then
  sleep 3
  HC=$(cli c getblockcount)
  echo "old node C stays at $HC (A at 200)"
  [ "$HC" = 199 ] || fail "old node C should stop at 199, is at $HC"
  cli c getblockhash 199 | grep -q "$(cli a getblockhash 199)" || fail "C is on another chain"
fi

echo "== quantum switch: create, sign with all 3 keys (one by one), verify =="
cat > "$DIR/keys/main.go" <<'EOF'
package main

import (
	"encoding/hex"
	"fmt"
	"os"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

func main() {
	for i := 0; i < 3; i++ {
		k := blockchain.RegtestSwitchKey(i)
		_ = os.WriteFile(fmt.Sprintf("%s/key%d.key", os.Args[1], i+1), []byte(hex.EncodeToString(k.Private.Seed())+"\n"), 0o600)
	}
}
EOF
mkdir -p cmd/zz-e2e-keys && cp "$DIR/keys/main.go" cmd/zz-e2e-keys/main.go
go run ./cmd/zz-e2e-keys "$DIR/keys"; rm -rf cmd/zz-e2e-keys
H=$(cli a getblockcount)
ACT=$((H + 25))
SW="$DIR/switch.json"
$B/vyrion-release quantum-switch-new -network regtest -activate $ACT -out "$SW"
$B/vyrion-release quantum-switch-sign -key "$DIR/keys/key1.key" "$SW"
$B/vyrion-release quantum-switch-sign -key "$DIR/keys/key3.key" "$SW"
$B/vyrion-release quantum-switch-verify "$SW" 2>/dev/null && fail "2 of 3 verified"
OUT=$(cli a quantumswitch "$(cat "$SW")" true 2>&1 || true); echo "$OUT" | grep -q "missing" || fail "node accepted 2 of 3: $OUT"
$B/vyrion-release quantum-switch-sign -key "$DIR/keys/key2.key" "$SW"
$B/vyrion-release quantum-switch-verify "$SW"
cli a quantumswitch "$(cat "$SW")" true | grep -q '"valid": true' || fail "dry run"
SWTX=$(cli a quantumswitch "$(cat "$SW")" | j 'd["txid"]')
for _ in $(seq 1 30); do cli b getrawmempool | grep -q "$SWTX" && break; sleep 0.3; done
cli a generatetoaddress 1 "$A" >/dev/null
wait_height b $((H + 1))
for n in a b; do
  QI=$(cli $n getblockchaininfo | j 'd["quantum"]')
  echo "$n: $QI"
  echo "$QI" | grep -q "'switch_set': True" || fail "$n: switch not set"
  echo "$QI" | grep -q "'required_from': $ACT" || fail "$n: wrong start"
done
cli a getrawtransaction "$SWTX" true | grep -q '"kind": "quantum-switch"' || fail "switch tx view"
OUT=$(cli a quantumswitch "$(cat "$SW")" 2>&1 || true); echo "$OUT" | grep -q "already set" || fail "second switch not refused: $OUT"

echo "== after the switch: dual signing is automatic, whatever the setting =="
cli a setdualsign false | grep -q '"dual_sign_now": true' || fail "dual signing should be forced near the start"
cli a generatetoaddress $((ACT - $(cli a getblockcount))) "$A" >/dev/null
wait_height b $ACT
cli a getblockchaininfo | j 'd["quantum"]["dual_sig_required"]' | grep -q True || fail "not required at $ACT"
T3=$(cli a sendfrom "$Q" "$BADDR" 3 "required")
cli a getrawtransaction "$T3" true | grep -q '"dual_signed": true' || fail "spend after the switch not dual-signed"
T4=$(cli a sendtoaddress "$BADDR" 1 "plain")   # plain addresses keep working
cli a generatetoaddress 1 "$A" >/dev/null
wait_height b $((ACT + 1))
cli b getrawtransaction "$T3" true | grep -q '"confirmations": 1' || fail "B: dual spend after switch"
cli b getrawtransaction "$T4" true | grep -q '"confirmations": 1' || fail "B: plain spend after switch"

echo "== restart A: the switch is rebuilt from the chain =="
cli a stop >/dev/null; sleep 2
start_a; wait_up a
cli a getblockchaininfo | j 'd["quantum"]["required_from"]' | grep -q "$ACT" || fail "switch lost on restart"

echo "== public explorer =="
for _ in $(seq 1 20); do curl -sf 127.0.0.1:43090/api/v1/status >/dev/null && break; sleep 0.5; done
curl -s 127.0.0.1:43090/api/v1/status | j 'd["quantum"]'
curl -s 127.0.0.1:43090/api/v1/tx/$T2 | grep -q '"dual_signed":true' || fail "explorer tx"
curl -s 127.0.0.1:43090/api/v1/tx/$SWTX | grep -q '"activate_at":'$ACT || fail "explorer switch"
echo "PASS: quantum stage 2"
if [ -n "${E2E_HOLD:-}" ]; then echo "holding $E2E_HOLD s"; sleep "$E2E_HOLD"; fi
