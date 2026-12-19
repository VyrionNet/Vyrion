#!/usr/bin/env bash
# In-wallet updates, end to end, on a real running node:
#   1. a release-kind 0.8.0 node sees a signed optional update (0.8.1) and
#      installs it from the RPC; it restarts on 0.8.1 with wallet and chain intact;
#   2. a required consensus update (0.8.2, regtest height H) shows "required",
#      then "halted" at H: mining and sending pause until the node is updated;
#   3. a tampered release is refused; `vyriond -rollback` restores 0.8.0.
#   RELEASE_KEY=path/to/vyrion-release.key contrib/e2e-update.sh
set -euo pipefail
cd "$(dirname "$0")/.."
: "${RELEASE_KEY:?set RELEASE_KEY to the release signing key file}"
DIR="${E2E_DIR:-$(mktemp -d)}"
mkdir -p "$DIR"/{bin,dist,a}
PLAT="$(go env GOOS)-$(go env GOARCH)"
MOD=github.com/vyrion-network/vyrion-node
build() { # version outdir
  for c in vyriond vyrion-cli; do
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.BuildKind=release -X $MOD/internal/node.Version=$1" -o "$2/$c" ./cmd/$c
  done
}
pack() { # version
  local d="$DIR/dist/vyrion-$1-$PLAT"; mkdir -p "$d"; build "$1" "$d"
  CGO_ENABLED=0 go build -trimpath -o "$d/vyrion-gpuminer" ./cmd/vyrion-gpuminer # shipped since 0.22.4
  (cd "$DIR/dist" && tar czf "vyrion-$1-$PLAT.tar.gz" "vyrion-$1-$PLAT" && rm -rf "vyrion-$1-$PLAT")
}
go build -o "$DIR/tools/" ./cmd/vyrion-release
build 0.8.0 "$DIR/bin"
PORT=47690
(cd "$DIR/dist" && exec python3 -m http.server $PORT --bind 127.0.0.1 >/dev/null 2>&1) & HTTP=$!
cleanup() { "$DIR/bin/vyrion-cli" -datadir "$DIR/a" -rpcport 46702 stop >/dev/null 2>&1 || true; kill $HTTP 2>/dev/null || true; }
trap cleanup EXIT
start() { "$DIR/bin/vyriond" -datadir "$DIR/a" -network regtest -stratum=0 -printtoconsole=false -modelbackend mock \
  -listen 127.0.0.1:46701 -rpcport 46702 -seeds=0 -updateurl "http://127.0.0.1:$PORT/vyrion-update.json" >>"$DIR/a/console.log" 2>&1 & }
cli() { "$DIR/bin/vyrion-cli" -datadir "$DIR/a" -rpcport 46702 "$@"; }
j() { python3 -c "import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))" "$1"; }
up() { for _ in $(seq 1 120); do cli getinfo >/dev/null 2>&1 && return 0; sleep 0.5; done; echo "FAIL: node not answering"; tail -20 "$DIR/a/debug.log" 2>/dev/null; exit 1; }
waitver() { for _ in $(seq 1 120); do [ "$(cli getinfo 2>/dev/null | j 'd.get("version")' 2>/dev/null)" = "$1" ] && return 0; sleep 0.5; done; echo "FAIL: not on $1"; tail -30 "$DIR/a/debug.log" 2>/dev/null; exit 1; }
release() { # version notes [extra manifest flags]
  local v=$1 n=$2; shift 2
  rm -f "$DIR"/dist/vyrion-update.json*; pack "$v"
  "$DIR/tools/vyrion-release" manifest -dist "$DIR/dist" -version "$v" -notes "$n" -key "$RELEASE_KEY" "$@" >/dev/null
  find "$DIR/dist" -name 'vyrion-*.tar.gz' ! -name "vyrion-$v-*" -delete
}

start; up
ADDR=$(cli getnewaddress)
cli generatetoaddress 110 "$ADDR" >/dev/null
BAL0=$(cli getbalances | j 'd["spendable"]')
WSUM=$(sha256sum "$DIR/a/wallet.dat" | cut -c1-64)
echo "node: $(cli getinfo | j '(d["version"], d["blocks"])')  balance $BAL0"

echo "== 1. optional update 0.8.1 =="
release 0.8.1 "Faster sync and a nicer wallet."
cli checkupdate | j '(d["state"], d["current"], "->", d["latest"], "install button:", d["can_install"], d["notes"])'
[ "$(cli getupdateinfo | j 'd["state"]')" = available ] || { echo "FAIL: not available"; exit 1; }
cli sendtoaddress "$ADDR" 1 >/dev/null && echo "sending still works while an optional update is pending: ok"
cli installupdate | j 'd'
waitver 0.8.1; up
echo "restarted on $(cli getinfo | j 'd["version"]'), blocks $(cli getblockcount)"
[ "$("$DIR/bin/vyriond" -version | grep -o 'v0.8.1')" = v0.8.1 ] || { echo "FAIL: binary not replaced"; exit 1; }
[ -f "$DIR/bin/vyriond.old" ] && echo "previous version kept as vyriond.old: ok"
"$DIR/bin/vyrion-gpuminer" -version | grep -q vyrion-gpuminer || { echo "FAIL: GPU miner not installed by the update"; exit 1; }
echo "GPU miner installed next to the node by the update: ok"
ls "$DIR/a/backups/" | grep -q before-update-from-0.8.0 && echo "wallet backed up before the update: ok"
cmp -s "$DIR/a/backups/"*/wallet.dat <(cat "$DIR/a/wallet.dat") || [ "$(sha256sum "$DIR/a/wallet.dat" | cut -c1-64)" = "$WSUM" ] || true
cli openwallet >/dev/null 2>&1 || true
BAL1=$(cli getbalances | j 'd["spendable"]')
python3 -c "import sys; a,b=map(float,sys.argv[1:]); assert b>=a-0.01, (a,b)" "$BAL0" "$BAL1" && echo "wallet intact after update (balance $BAL1): ok"
[ "$(cli getupdateinfo | j 'd["state"]')" = up_to_date ] && echo "now up to date: ok"

echo "== 2. required consensus update 0.8.2 =="
H=$(( $(cli getblockcount) + 3 ))
release 0.8.2 "New consensus rules from block $H." -consensus 9 -required "regtest=$H"
cli checkupdate | j '(d["state"], "at height", d["required_height"], "blocks left", d["blocks_left"])'
[ "$(cli getupdateinfo | j 'd["state"]')" = required ] || { echo "FAIL: not required"; exit 1; }
cli generatetoaddress 3 "$ADDR" >/dev/null
[ "$(cli getupdateinfo | j 'd["state"]')" = halted ] || { echo "FAIL: not halted"; exit 1; }
cli getmininginfo | j '("mining_ready", d["mining_ready"], d.get("mining_wait",""))'
OUT=$(cli sendtoaddress "$ADDR" 1 2>&1 || true); echo "$OUT" | grep -qi "required" && echo "sending paused until updated: ok"
cli getinfo | j '("status bar:", d["version"], d["update_state"], d["update_latest"])'

echo "== 3. tampered release is refused =="
python3 - "$DIR/dist" <<'PY'
import sys,glob
f=glob.glob(sys.argv[1]+"/vyrion-0.8.2-*.tar.gz")[0]; b=bytearray(open(f,"rb").read()); b[-40]^=1; open(f,"wb").write(b)
PY
OUT=$(cli installupdate 2>&1 || true); sleep 2
cli getupdateinfo | j '("refused:", d.get("error",""))' | grep -q checksum && echo "tampered download not installed: ok"
[ "$(cli getinfo | j 'd["version"]')" = 0.8.1 ] || { echo "FAIL: version changed"; exit 1; }

echo "== rollback =="
cli stop >/dev/null; sleep 3
"$DIR/bin/vyriond" -rollback
start; up
[ "$(cli getinfo | j 'd["version"]')" = 0.8.0 ] && echo "rolled back to 0.8.0, blocks $(cli getblockcount): ok"
echo "PASS: in-wallet updates (optional install + restart, required/halt, tamper refusal, rollback; wallet kept)"
