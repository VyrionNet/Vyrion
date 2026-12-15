#!/usr/bin/env bash
# Call links: people talk to an agent from a phone browser.
#
#   R  public relay node. First plain http; then (with Pebble) it gets an https
#      certificate for relay.duckdns.org through a fake DuckDNS + Pebble's DNS,
#      served on its normal P2P port.
#   H  home node behind NAT (uses R as relay), hosts agent Hana.
#   D  directly reachable node without a certificate: gets https through a
#      call-only tunnel to R automatically.
#
#   PEBBLE_DIR=/path/to/pebble contrib/e2e-calls.sh   (pebble + pebble-challtestsrv in PEBBLE_DIR/../bin)
#   Without PEBBLE_DIR only the plain-http (keyboard microphone) part runs.
set -euo pipefail
cd "$(dirname "$0")/.."
go build -o bin/ ./cmd/...
B=bin
DIR="${E2E_DIR:-$(mktemp -d)}"
mkdir -p "$DIR"/{r,h,d}
PIDS=()
cleanup() { for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done; for d in r h d; do [ -f "$DIR/$d/vyriond.pid" ] && kill "$(cat "$DIR/$d/vyriond.pid")" 2>/dev/null || true; done; }
trap cleanup EXIT
j() { python3 -c "import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))" "$1"; }

ACME=()
if [ -n "${PEBBLE_DIR:-}" ]; then
  PB="$PEBBLE_DIR/../bin"
  "$PB/pebble-challtestsrv" -dnsserver :18053 -management :18055 -http01 "" -https01 "" -tlsalpn01 "" -doh "" >"$DIR/cts.log" 2>&1 & PIDS+=($!)
  (cd "$PEBBLE_DIR" && PEBBLE_VA_NOSLEEP=1 PEBBLE_WFE_NONCEREJECT=0 exec "$PB/pebble" -config test/config/pebble-config.json -dnsserver 127.0.0.1:18053) >"$DIR/pebble.log" 2>&1 & PIDS+=($!)
  # fake DuckDNS: its TXT updates go to Pebble's DNS server
  cat >"$DIR/duck.py" <<'EOF'
import http.server, json, urllib.parse, urllib.request
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        q = urllib.parse.parse_qs(urllib.parse.urlparse(self.path).query, keep_blank_values=True)
        ok = q.get("token", [""])[0] == "0123456789abcdef0123456789abcdef"
        if ok and "txt" in q:
            host = "_acme-challenge." + q["domains"][0] + ".duckdns.org."
            path = "/clear-txt" if q.get("clear") == ["true"] else "/set-txt"
            body = {"host": host} if path == "/clear-txt" else {"host": host, "value": q["txt"][0]}
            urllib.request.urlopen(urllib.request.Request("http://127.0.0.1:18055" + path, json.dumps(body).encode(), {"Content-Type": "application/json"}))
        self.send_response(200); self.end_headers(); self.wfile.write(b"OK" if ok else b"KO")
    def log_message(self, *a): pass
http.server.HTTPServer(("127.0.0.1", 46590), H).serve_forever()
EOF
  python3 "$DIR/duck.py" & PIDS+=($!)
  sleep 1
  cp "$PEBBLE_DIR/test/certs/pebble.minica.pem" "$DIR/pebble-api-ca.pem"
  ACME=(VYRION_ACME_DIRECTORY=https://127.0.0.1:14000/dir VYRION_ACME_CA="$DIR/pebble-api-ca.pem" VYRION_DUCKDNS_BASE=http://127.0.0.1:46590)
fi
COMMON=(-network regtest -stratum=0 -printtoconsole=false -modelbackend mock)
env "${ACME[@]}" $B/vyriond -datadir "$DIR/r" "${COMMON[@]}" -listen 127.0.0.1:46501 -externalurl http://127.0.0.1:46501 -rpcport 46502 &
$B/vyriond -datadir "$DIR/h" "${COMMON[@]}" -listen 127.0.0.2:46601 -rpcport 46602 -addnode 127.0.0.1:46501 &
$B/vyriond -datadir "$DIR/d" "${COMMON[@]}" -listen 127.0.0.1:46701 -externalurl http://127.0.0.1:46701 -rpcport 46702 -addnode 127.0.0.1:46501 &
cli() { local d=$1; shift; local p; case $d in r) p=46502;; h) p=46602;; d) p=46702;; esac; $B/vyrion-cli -datadir "$DIR/$d" -rpcport $p "$@"; }
for _ in $(seq 1 60); do cli r getblockcount >/dev/null 2>&1 && cli h getblockcount >/dev/null 2>&1 && cli d getblockcount >/dev/null 2>&1 && break; sleep 0.5; done
wait_height() { for _ in $(seq 1 120); do [ "$(cli "$1" getblockcount)" -ge "$2" ] && return 0; sleep 0.5; done; echo "FAIL: $1 not at $2"; exit 1; }
for _ in $(seq 1 90); do [ "$(cli h getnetworkreach | j 'd["mode"]')" = relay ] && break; sleep 1; done
[ "$(cli h getnetworkreach | j 'd["mode"]')" = relay ] || { echo "FAIL: home node should use the relay"; exit 1; }

echo "== H hosts Hana =="
H=$(cli h getnewaddress)
cli h generatetoaddress 3 "$H" >/dev/null; wait_height d 3
D=$(cli d getnewaddress); cli d generatetoaddress 2 "$D" >/dev/null; wait_height r 5
cli r generatetoaddress 101 "$(cli r getnewaddress)" >/dev/null; wait_height h 106; wait_height d 106
HANA=$(cli h createagent "Hana" "A help-desk agent for a bike shop." "bikes" 0 true | j 'd["id"]')
cli h generatetoaddress 1 "$H" >/dev/null; wait_height r 107

echo "== plain http link (keyboard microphone mode) =="
L=$(cli h callcreate "$HANA" '{"label":"Help desk","greeting":"Hi, bike shop.","notes":"Open 9 to 5."}')
echo "$L" | j '(d["url"], d["secure"])'
URL=$(echo "$L" | j 'd["url"]'); LID=$(echo "$L" | j 'd["id"]')
case "$URL" in http://127.0.0.1:46501/r/*/p2p/agent/call/*) ;; *) echo "FAIL: expected a relay http URL, got $URL"; exit 1;; esac
cli h calllinks "$HANA" | j '(d["secure"], d["how"])'
call_test() { # url [curl args]
  local u=$1; shift
  curl -sf "$@" "$u" | grep -q '<html' || { echo "FAIL: page $u"; exit 1; }
  curl -sf "$@" "$u/info" | j '("info", d["agent"], d["open"], d["greeting"])'
  local s; s=$(curl -sf "$@" -X POST -d '{"mode":"keyboard"}' "$u/start" | j 'd["session"]')
  curl -sf "$@" -X POST -d "{\"session\":\"$s\",\"text\":\"When are you open?\"}" "$u/say" | j '("reply", d["reply"][:80])'
  curl -sf "$@" -X POST -d "{\"session\":\"$s\"}" "$u/end" >/dev/null
}
call_test "$URL"
echo "PLAIN_URL=$URL" >"$DIR/urls"
N=$(cli h calllinks "$HANA" | j 'len(d["log"][0]["turns"])')
[ "$N" = 3 ] || { echo "FAIL: transcript has $N turns"; exit 1; }
cli h callupdate "$HANA" "$LID" '{"disabled":true}' >/dev/null
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST -d '{}' "$URL/start")
[ "$code" = 403 ] || { echo "FAIL: switched-off link answered $code"; exit 1; }
cli h callupdate "$HANA" "$LID" '{"disabled":false}' >/dev/null
echo "plain calls through the relay: ok"

if [ -z "${PEBBLE_DIR:-}" ]; then echo "PASS (plain http only; set PEBBLE_DIR for https)"; exit 0; fi

echo "== R gets https (DuckDNS name + Let's Encrypt-style certificate) =="
if cli r sethttps '{"name":"relay","token":"bad"}' 2>/dev/null; then echo "FAIL: bad token accepted"; exit 1; fi
cli r sethttps '{"name":"relay","token":"0123456789abcdef0123456789abcdef"}' | j '(d["domain"], d["state"])'
for _ in $(seq 1 120); do [ "$(cli r gethttps | j 'd["state"]')" = ready ] && break; sleep 1; done
cli r gethttps | j '(d["state"], d["url"], d["error"], "token shown:", "0123456789abcdef" in str(d))'
[ "$(cli r gethttps | j 'd["state"]')" = ready ] || { echo "FAIL: no certificate"; exit 1; }
curl -sk https://127.0.0.1:15000/roots/0 >"$DIR/pebble-root.pem"
TLS=(--noproxy "*" --cacert "$DIR/pebble-root.pem" --resolve relay.duckdns.org:46501:127.0.0.1)
curl -sf "${TLS[@]}" https://relay.duckdns.org:46501/p2p/relay/info | j '("relay info over https", d["https"])'
cli r getblockcount >/dev/null && cli h getblockcount >/dev/null
echo "plain P2P on the same port still works: $(curl -sf http://127.0.0.1:46501/p2p/relay/info | j 'd["https"]')"

echo "== H's links become https through the relay (automatic) =="
for _ in $(seq 1 90); do [ "$(cli h calllinks "$HANA" | j 'd["secure"]')" = True ] && break; sleep 2; done
cli h calllinks "$HANA" | j '(d["secure"], d["how"], d["links"][0]["url"])'
SURL=$(cli h calllinks "$HANA" | j 'd["links"][0]["url"]')
case "$SURL" in https://relay.duckdns.org:46501/r/*) ;; *) echo "FAIL: expected https relay URL, got $SURL"; exit 1;; esac
call_test "$SURL" "${TLS[@]}"

echo "== D (direct, no certificate) gets a call-only https tunnel =="
DAN=$(cli d createagent "Dan" "A friendly receptionist." "front desk" 0 true | j 'd["id"]')
cli d generatetoaddress 1 "$D" >/dev/null
cli d callcreate "$DAN" '{"label":"Front desk"}' >/dev/null
for _ in $(seq 1 90); do [ "$(cli d calllinks "$DAN" | j 'd["secure"]')" = True ] && break; sleep 2; done
DURL=$(cli d calllinks "$DAN" | j 'd["links"][0]["url"]')
echo "$DURL"
case "$DURL" in https://relay.duckdns.org:46501/r/*) ;; *) echo "FAIL: expected https relay URL for D, got $DURL"; exit 1;; esac
call_test "$DURL" "${TLS[@]}"

echo "== R's own agent uses its own https address =="
R=$(cli r getnewaddress)
RIA=$(cli r createagent "Rita" "Relay keeper." "relays" 0 true | j 'd["id"]')
cli r generatetoaddress 1 "$R" >/dev/null
RURL=$(cli r callcreate "$RIA" '{}' | j 'd["url"]')
case "$RURL" in https://relay.duckdns.org:46501/p2p/agent/call/*) ;; *) echo "FAIL: R's own link $RURL"; exit 1;; esac
call_test "$RURL" "${TLS[@]}"
echo "SECURE_URL=$SURL" >>"$DIR/urls"

echo "== certificate survives a restart (no new request) =="
RP=$(cat "$DIR/r/vyriond.pid"); kill "$RP"
for _ in $(seq 1 60); do kill -0 "$RP" 2>/dev/null || break; sleep 0.5; done
env "${ACME[@]}" $B/vyriond -datadir "$DIR/r" "${COMMON[@]}" -listen 127.0.0.1:46501 -externalurl http://127.0.0.1:46501 -rpcport 46502 &
for _ in $(seq 1 60); do cli r gethttps >/dev/null 2>&1 && break; sleep 0.5; done
for _ in $(seq 1 20); do [ "$(cli r gethttps | j 'd["state"]')" = ready ] && break; sleep 0.5; done
[ "$(cli r gethttps | j 'd["state"]')" = ready ] || { echo "FAIL: certificate not reloaded"; exit 1; }
curl -sf "${TLS[@]}" "$RURL/info" | j '("after restart", d["agent"], d["open"])'
[ -n "${E2E_HOLD:-}" ] && { echo HOLDING; sleep "$E2E_HOLD"; }
echo PASS
