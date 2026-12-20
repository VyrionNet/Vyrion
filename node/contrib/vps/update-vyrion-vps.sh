#!/usr/bin/env bash
# Upgrade the Vyrion node on the VPS (seed node + public explorer at
# https://vyrionnet.com) to a new release. Only the node program changes:
# the chain data, wallet, vyrion.conf, firewall and Caddy are left as they are.
#
#   scp update-vyrion-vps.sh root@77.216.203.102:
#   ssh -t root@77.216.203.102 "sed -i 's/\r$//' update-vyrion-vps.sh && sudo bash update-vyrion-vps.sh"
#
# Another version: sudo VYRION_VERSION=0.21.2 bash update-vyrion-vps.sh
# Turn on the swap offer board (vyrionnet.com/swap) once the Base contract is
# deployed: sudo BASE_CONTRACT=0x... bash update-vyrion-vps.sh
#   (writes basecontract= and swapboard=1 to vyrion.conf after the new node
#   is up; optional BASE_APP_ID=... for Base.dev's app id)
# Before publishing (files copied to /root/vyrion-test): sudo LOCAL=/root/vyrion-test bash update-vyrion-vps.sh
#
# Safety:
#   - the release must be signed by the Vyrion release key (checked here with
#     openssl against the key below, not with anything from the download), and
#     the download must match the signed manifest and SHA256SUMS;
#   - the old programs are kept in /usr/local/lib/vyrion-previous/;
#   - if the new node does not start, or comes up on the wrong network or
#     version, the old one is put back and started again automatically.
set -euo pipefail

VYRION_VERSION="${VYRION_VERSION:-0.23.0}"
DOMAIN="${DOMAIN:-vyrionnet.com}"
REPO="${REPO:-https://github.com/VyrionNet/Vyrion/releases/download/v${VYRION_VERSION}}"
PKG="vyrion-${VYRION_VERSION}-linux-amd64"
DATADIR=/var/lib/vyrion
BACKUP=/usr/local/lib/vyrion-previous
# Vyrion release key 1 (Ed25519 public key; fingerprint f80268a9...021199af)
RELEASE_PUBKEY=f80268a912389780a852f931852651bca2b206da462fa9fd0183682e021199af

say() { printf '\n\033[1;36m==> %s\033[0m\n' "$*"; }
warn() { printf '\033[1;33m!! %s\033[0m\n' "$*"; }
die() { printf '\033[1;31mERROR: %s\033[0m\n' "$*" >&2; exit 1; }
cli() { sudo -u vyrion /usr/local/bin/vyrion-cli -datadir "$DATADIR" "$@"; }
peers() { cli getnetworkinfo 2>/dev/null | jq -r '.connections // 0' 2>/dev/null || echo 0; }

[ "$(id -u)" = 0 ] || die "run with sudo"
if [ -n "${BASE_CONTRACT:-}" ]; then
	[[ "$BASE_CONTRACT" =~ ^0x[0-9a-fA-F]{40}$ ]] || die "BASE_CONTRACT must be a 0x address (40 hex digits)"
fi
if [ -n "${BASE_APP_ID:-}" ]; then
	[[ "$BASE_APP_ID" =~ ^[A-Za-z0-9_-]{1,100}$ ]] || die "BASE_APP_ID: letters, digits, - and _ only"
fi
[ -x /usr/local/bin/vyriond ] || die "no Vyrion node installed here: use setup-vyrion-vps.sh for a new server"
command -v jq >/dev/null 2>&1 || apt-get -y -q install jq >/dev/null
command -v openssl >/dev/null 2>&1 || apt-get -y -q install openssl >/dev/null

OLD_VERSION=$(/usr/local/bin/vyriond -version 2>/dev/null | awk '{print $3}' | sed 's/^v//')
say "Upgrading Vyrion ${OLD_VERSION:-?} -> ${VYRION_VERSION}"
if INFO=$(cli getblockchaininfo 2>/dev/null); then
	echo "now: $(echo "$INFO" | jq -r '"chain \(.chain), height \(.blocks)"'), $(peers) peers"
	CHAIN=$(echo "$INFO" | jq -r .chain)
else
	warn "the node is not answering right now; upgrading anyway"
	CHAIN=$(sed -n 's/^network=//p' "$DATADIR/vyrion.conf" 2>/dev/null | tail -1)
	CHAIN=${CHAIN:-main}
fi

say "1/4 Downloading and checking the release"
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
[ -n "${LOCAL:-}" ] && LOCAL=$(cd "$LOCAL" && pwd)
cd "$TMP"
for f in "${PKG}.tar.gz" SHA256SUMS vyrion-update.json vyrion-update.json.sig; do
	if [ -n "${LOCAL:-}" ]; then
		# files copied to the server before publishing (same checks below)
		cp "$LOCAL/$f" "$f" || die "missing $LOCAL/$f (copy all four release files there)"
	else
		curl -fsSL -o "$f" "${REPO}/$f" || die "could not download $f - is release v${VYRION_VERSION} published on GitHub with all its files?"
	fi
done
[ -n "${LOCAL:-}" ] && echo "using the release files in $LOCAL (not downloaded)"
# signature: Ed25519 over the manifest, by the release key above
python3 -c "import sys;sys.stdout.buffer.write(bytes.fromhex('302a300506032b6570032100$RELEASE_PUBKEY'))" > pub.der
tr -d ' \r\n' < vyrion-update.json.sig | python3 -c "import sys;sys.stdout.buffer.write(bytes.fromhex(sys.stdin.read()))" > sig.bin
openssl pkeyutl -verify -pubin -keyform DER -inkey pub.der -rawin -in vyrion-update.json -sigfile sig.bin >/dev/null 2>&1 ||
	die "the release manifest is NOT signed by the Vyrion release key - not installing"
echo "release signature: OK (Vyrion release key f80268a9...021199af)"
[ "$(jq -r .version vyrion-update.json)" = "$VYRION_VERSION" ] || die "the signed manifest is for version $(jq -r .version vyrion-update.json), not $VYRION_VERSION"
WANT=$(jq -r '.assets["linux-amd64"].sha256' vyrion-update.json)
GOT=$(sha256sum "${PKG}.tar.gz" | awk '{print $1}')
[ -n "$WANT" ] && [ "$WANT" != null ] && [ "$GOT" = "$WANT" ] || die "the download does not match the signed manifest"
grep " ${PKG}.tar.gz\$" SHA256SUMS | sha256sum -c - >/dev/null || die "the download does not match SHA256SUMS"
echo "download: OK (sha256 ${GOT:0:16}...)"
tar xzf "${PKG}.tar.gz"
NEW_VERSION=$("./${PKG}/vyriond" -version | awk '{print $3}' | sed 's/^v//')
[ "$NEW_VERSION" = "$VYRION_VERSION" ] || die "the program says it is $NEW_VERSION, expected $VYRION_VERSION"
echo "release notes: $(jq -r .notes vyrion-update.json | cut -c1-300)..."

say "2/4 Keeping the current programs in $BACKUP"
install -d -m 0755 "$BACKUP"
cp -p /usr/local/bin/vyriond /usr/local/bin/vyrion-cli "$BACKUP/"
[ -f /etc/systemd/system/vyriond.service ] && cp -p /etc/systemd/system/vyriond.service "$BACKUP/"
echo "${OLD_VERSION:-unknown}" > "$BACKUP/VERSION"

rollback() {
	warn "$1"
	warn "putting back Vyrion ${OLD_VERSION:-previous} ..."
	systemctl stop vyriond 2>/dev/null || true
	install -m 0755 "$BACKUP/vyriond" "$BACKUP/vyrion-cli" /usr/local/bin/
	[ -f "$BACKUP/vyriond.service" ] && install -m 0644 "$BACKUP/vyriond.service" /etc/systemd/system/vyriond.service
	systemctl daemon-reload
	systemctl start vyriond
	die "upgrade undone; the old version is running again. See: journalctl -u vyriond -n 80"
}

say "3/4 Installing and restarting"
systemctl stop vyriond 2>/dev/null || true
install -m 0755 "${PKG}/vyriond" "${PKG}/vyrion-cli" /usr/local/bin/
install -m 0644 "${PKG}/vyriond.service" /etc/systemd/system/vyriond.service
systemctl daemon-reload
systemctl start vyriond
up=0
for _ in $(seq 1 60); do
	if cli getblockchaininfo >/dev/null 2>&1; then up=1; break; fi
	sleep 2
done
[ "$up" = 1 ] || rollback "the new node did not answer within 2 minutes"
NOW=$(cli getblockchaininfo)
[ "$(echo "$NOW" | jq -r .chain)" = "$CHAIN" ] || rollback "the new node came up on '$(echo "$NOW" | jq -r .chain)', not '$CHAIN' - check network= in $DATADIR/vyrion.conf"
RUNNING=$(cli getnetworkinfo 2>/dev/null | jq -r '.version // empty' || true)
[ "$RUNNING" = "$VYRION_VERSION" ] || rollback "the running node reports version '${RUNNING}', not ${VYRION_VERSION}"
echo "running: $(/usr/local/bin/vyriond -version)"
if [ -n "${BASE_CONTRACT:-}" ]; then
	# only now: older nodes do not know these settings
	CONF="$DATADIR/vyrion.conf"
	cp -a "$CONF" "$CONF.before-swapboard"
	sed -i '/^basecontract=/d;/^swapboard=/d;/^basedevappid=/d' "$CONF"
	printf '\n# swap offer board at https://%s/swap (Base swap contract)\nbasecontract=%s\nswapboard=1\n' "$DOMAIN" "$BASE_CONTRACT" >> "$CONF"
	[ -n "${BASE_APP_ID:-}" ] && printf 'basedevappid=%s\n' "$BASE_APP_ID" >> "$CONF"
	chown vyrion: "$CONF" 2>/dev/null || true
	systemctl restart vyriond
	up=0
	for _ in $(seq 1 60); do
		if cli getblockchaininfo >/dev/null 2>&1; then up=1; break; fi
		sleep 2
	done
	if [ "$up" != 1 ]; then
		warn "the node did not start with the swap board settings: putting vyrion.conf back"
		cp -a "$CONF.before-swapboard" "$CONF"
		systemctl restart vyriond
	else
		echo "swap offer board on (basecontract=$BASE_CONTRACT)"
	fi
fi

say "4/4 Checking the network and the explorer"
for _ in $(seq 1 20); do
	[ "$(peers)" -gt 0 ] && break
	sleep 3
done
echo "peers: $(peers)"
[ "$(peers)" -gt 0 ] || warn "no peers yet - they usually connect within a minute (vyrion getpeerinfo)"
cli getblockchaininfo | jq -r '"chain: \(.chain)   height: \(.blocks)   syncing: \(.initialblockdownload)   quantum stage: \(.quantum.stage // "-")"'
if grep -q '^explorer=1' "$DATADIR/vyrion.conf" 2>/dev/null; then
	BIND=$(sed -n 's/^explorerbind=//p' "$DATADIR/vyrion.conf" | tail -1)
	BIND=${BIND:-127.0.0.1:8080}
	ok=0
	for _ in $(seq 1 15); do
		V=$(curl -fs "http://${BIND}/api/v1/status" 2>/dev/null | jq -r .info.node_version 2>/dev/null || true)
		[ "$V" = "$VYRION_VERSION" ] && { ok=1; break; }
		sleep 2
	done
	if [ "$ok" = 1 ]; then
		echo "explorer: OK, serving $V on ${BIND} (https://${DOMAIN})"
		systemctl is-active --quiet caddy && echo "website: Caddy running" || warn "Caddy is not running: systemctl restart caddy"
		if grep -q '^swapboard=1' "$DATADIR/vyrion.conf"; then
			B=$(curl -fs "http://${BIND}/api/v1/board/info" 2>/dev/null | jq -r 'if .enabled then "on, contract \(.contract)" else "off" end' 2>/dev/null || echo "not answering")
			echo "swap offer board: $B (https://${DOMAIN}/swap)"
		fi
	else
		warn "the explorer is not answering with version $VYRION_VERSION yet - see: journalctl -u vyriond -n 50"
	fi
fi
say "Done: Vyrion ${OLD_VERSION:-?} -> ${VYRION_VERSION}"
cat <<EOF
Check from your PC:   https://${DOMAIN}   and   https://${DOMAIN}/api/v1/status
Watch the log:        journalctl -u vyriond -f
Undo (if ever needed): sudo systemctl stop vyriond && sudo install -m 0755 ${BACKUP}/vyriond ${BACKUP}/vyrion-cli /usr/local/bin/ && sudo systemctl start vyriond
EOF
