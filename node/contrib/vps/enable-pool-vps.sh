#!/usr/bin/env bash
# Turn on the shared mining pool on the Vyrion VPS (node 0.22.1 or later) and
# publish its page at https://vyrionnet.com/pool/
#
#   scp enable-pool-vps.sh pool-index.html root@vyrionnet.com:~/
#   ssh root@vyrionnet.com 'bash enable-pool-vps.sh'
#
# What it does (and nothing else):
#   1. adds pool settings to /var/lib/vyrion/vyrion.conf (backup first):
#      port 3334, 1% fee to the dev fund, payouts from 1 VYRN
#   2. opens port 3334 in the firewall (solo mining stays on 3333)
#   3. restarts the node; if it does not come back, restores the old config
#   4. copies the pool page into the website folder as pool/index.html
#   5. prints the pool's address and where its key is: BACK THAT KEY UP
# Run it again any time: settings already present are left as they are.
set -euo pipefail
DOMAIN="${DOMAIN:-vyrionnet.com}"
DATADIR="${DATADIR:-/var/lib/vyrion}"
CONF="$DATADIR/vyrion.conf"
PAGE="${1:-pool-index.html}"
PORT="${POOL_PORT:-3334}"
CADDYFILE="${CADDYFILE:-/etc/caddy/Caddyfile}"
say()  { printf '\033[1;36m==> %s\033[0m\n' "$*"; }
warn() { printf '\033[1;33m!!  %s\033[0m\n' "$*"; }
die()  { printf '\033[1;31mERROR: %s\033[0m\n' "$*" >&2; exit 1; }
cli()  { if [ -n "${CLI:-}" ]; then $CLI "$@"; else sudo -u vyrion /usr/local/bin/vyrion-cli -datadir "$DATADIR" "$@"; fi; }

[ "$(id -u)" = 0 ] || die "run as root"
[ -f "$CONF" ] || die "no $CONF (is this the Vyrion VPS?)"
VER=$(${VYRIOND:-/usr/local/bin/vyriond} -version 2>/dev/null | grep -o 'v[0-9.]*' | head -1 | tr -d v)
[ -n "$VER" ] || die "cannot read the node version"
if [ "$(printf '%s\n0.22.1\n' "$VER" | sort -V | head -1)" != "0.22.1" ]; then
	die "the node is v$VER; the pool needs v0.22.1 or later. Run update-vyrion-vps.sh first."
fi
[ -f "$PAGE" ] || die "no $PAGE next to this script (upload pool-index.html too)"
grep -q 'Vyrion Pool' "$PAGE" || die "$PAGE is not the pool page"

say "1/5 Pool settings in $CONF"
BACKUP="$CONF.before-pool.$(date +%Y%m%d%H%M%S)"
cp -p "$CONF" "$BACKUP"
if grep -q '^pool=' "$CONF"; then
	echo "pool settings already present: left as they are"
	sed -i 's/^pool=0$/pool=1/' "$CONF"
else
	cat >> "$CONF" <<EOF

# shared mining pool (enable-pool-vps.sh): PPLNS, fee to the dev fund
pool=1
poolport=${PORT}
poolfee=1
poolminpayout=1
EOF
	echo "added (backup: $BACKUP)"
fi
grep -E '^pool' "$CONF" | sed 's/^/   /'

say "2/5 Firewall: port $PORT"
if command -v ufw >/dev/null && ufw status | grep -q 'Status: active'; then
	ufw allow "$PORT/tcp" comment 'Vyrion pool' >/dev/null && echo "ufw: $PORT/tcp open"
else
	warn "ufw is not active: make sure port $PORT/tcp is open in your provider's firewall"
fi

say "3/5 Restarting the node"
systemctl restart vyriond
UP=0
for _ in $(seq 1 60); do
	if cli getpoolinfo >/dev/null 2>&1; then UP=1; break; fi
	sleep 2
done
if [ "$UP" != 1 ]; then
	warn "the pool did not start; last log lines:"
	journalctl -u vyriond -n 20 --no-pager || true
	cp -p "$BACKUP" "$CONF"
	systemctl restart vyriond
	die "restored the old $CONF and restarted the node without the pool"
fi
INFO=$(cli getpoolinfo)
POOLADDR=$(echo "$INFO" | jq -r .pool_address)
FEEADDR=$(echo "$INFO" | jq -r .fee_address)
echo "pool address: $POOLADDR"
echo "fee goes to:  $FEEADDR"

say "4/5 Pool page"
ROOT="${WEBROOT:-}"
if [ -z "$ROOT" ] && [ -f "$CADDYFILE" ]; then
	ROOT=$(awk '$1=="root" {d=($2=="*")?$3:$2; print d}' "$CADDYFILE" | while read -r d; do [ -f "$d/index.html" ] && echo "$d"; done | head -1)
fi
if [ -n "$ROOT" ] && [ -d "$ROOT" ]; then
	install -d -m 755 "$ROOT/pool"
	[ -f "$ROOT/pool/index.html" ] && cp -p "$ROOT/pool/index.html" "$ROOT/pool/index.html.bak"
	install -m 644 "$PAGE" "$ROOT/pool/index.html.new"
	chown --reference="$ROOT" "$ROOT/pool" "$ROOT/pool/index.html.new" 2>/dev/null || true
	mv -f "$ROOT/pool/index.html.new" "$ROOT/pool/index.html"
	echo "page: $ROOT/pool/index.html"
else
	warn "could not find the website folder; copy $PAGE to <site folder>/pool/index.html by hand (or run with WEBROOT=/path)"
fi

say "5/5 Checks"
sleep 2
API=$(curl -s -o /dev/null -w '%{http_code}' "https://${DOMAIN}/api/v1/pool" || true)
WEB=$(curl -s -o /dev/null -w '%{http_code}' "https://${DOMAIN}/pool/" || true)
echo "https://${DOMAIN}/api/v1/pool: HTTP $API   https://${DOMAIN}/pool/: HTTP $WEB"
KEY=$(find "$DATADIR" -name pool.key -path '*pool*' 2>/dev/null | head -1)
cat <<EOF

$(printf '\033[1;32m')Pool is running.$(printf '\033[0m')
  Miners connect to:  stratum+tcp://${DOMAIN}:${PORT}   (username: their Vyrion address)
  Solo mining stays:  stratum+tcp://${DOMAIN}:3333
  Pool page:          https://${DOMAIN}/pool/

$(printf '\033[1;33m')IMPORTANT: back up the pool key now.$(printf '\033[0m') It holds miners' rewards until they are paid.
  ${KEY:-<datadir>/pool/pool.key}
  From your PC:  scp root@${DOMAIN}:${KEY:-/var/lib/vyrion/pool/pool.key} vyrion-pool.key
  Keep it offline and private. The pool's state (balances, payouts) is in the same folder.
EOF
