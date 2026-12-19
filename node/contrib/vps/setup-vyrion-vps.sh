#!/usr/bin/env bash
# Vyrion seed node + public explorer (https://vyrionnet.com): one-shot setup
# for a fresh Ubuntu 22.04 / 24.04 / 26.04 VPS.
#
#   Upload this file, then as root:   bash setup-vyrion-vps.sh
#
# Point the domain at this server (before or after running this): at your
# domain registrar add DNS "A" records for vyrionnet.com and www.vyrionnet.com
# with the value 77.216.203.102. The https certificate is fetched by itself
# once DNS points here (until then the site is not reachable by name).
#
# Safe to run again, e.g. to upgrade: VYRION_VERSION=0.21.2 bash setup-vyrion-vps.sh
# It keeps the node's data and wallet, and keeps your vyrion.conf (it only adds
# the explorer lines if they are missing).
# What it does:
#   1. Updates Ubuntu and turns on automatic security updates.
#   2. Firewall: keeps your SSH port open, opens 9737 (P2P), 3333 (Stratum),
#      80 and 443 (website).
#   3. Downloads the Vyrion release from GitHub and checks it against SHA256SUMS.
#   4. Installs vyriond + vyrion-cli, a "vyrion" system user, and a config with
#      the public explorer on (local port 8080, not opened in the firewall).
#   5. Runs the node as a service that starts at boot and restarts if it crashes.
#   6. Installs Caddy as the web server: https for the domain (free Let's
#      Encrypt certificates, renewed automatically), forwarding to the explorer.
set -euo pipefail

VYRION_VERSION="${VYRION_VERSION:-0.22.4}"
PUBLIC_IP="${PUBLIC_IP:-77.216.203.102}"
DOMAIN="${DOMAIN:-vyrionnet.com}"
EXPLORER_BIND=127.0.0.1:8080
SEED="http://24.115.249.51:9737"
REPO="https://github.com/VyrionNet/Vyrion/releases/download/v${VYRION_VERSION}"
DATADIR=/var/lib/vyrion
PKG="vyrion-${VYRION_VERSION}-linux-amd64"

say()  { printf '\n\033[1;36m==> %s\033[0m\n' "$*"; }
warn() { printf '\033[1;33m!! %s\033[0m\n' "$*"; }
die()  { printf '\033[1;31mERROR: %s\033[0m\n' "$*" >&2; exit 1; }

[ "$(id -u)" = 0 ] || die "run as root (sudo bash $0)"
[ "$(uname -m)" = x86_64 ] || die "this script is for x86_64 (amd64) servers"
grep -qi ubuntu /etc/os-release || warn "not Ubuntu: continuing, but only Ubuntu is tested"

say "1/6 Updating Ubuntu (a few minutes the first time)"
export DEBIAN_FRONTEND=noninteractive
apt-get update -q
apt-get -y -q -o Dpkg::Options::=--force-confold upgrade
apt-get -y -q install ufw curl ca-certificates unattended-upgrades jq
dpkg-reconfigure -f noninteractive unattended-upgrades >/dev/null 2>&1 || true

say "2/6 Firewall"
SSH_PORTS=$(sshd -T 2>/dev/null | awk '/^port /{print $2}' | sort -u)
[ -n "$SSH_PORTS" ] || SSH_PORTS=22
for p in $SSH_PORTS; do ufw allow "${p}/tcp" comment 'SSH' >/dev/null; echo "SSH port $p kept open"; done
ufw allow 9737/tcp comment 'Vyrion P2P' >/dev/null
ufw allow 3333/tcp comment 'Vyrion Stratum' >/dev/null
ufw allow 80/tcp comment 'Website (certificates, redirect to https)' >/dev/null
ufw allow 443/tcp comment 'Website https' >/dev/null
ufw --force enable >/dev/null
ufw status | sed 's/^/   /'

say "3/6 Downloading Vyrion ${VYRION_VERSION}"
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
cd "$TMP"
curl -fsSL -o "${PKG}.tar.gz" "${REPO}/${PKG}.tar.gz" ||
	die "could not download ${REPO}/${PKG}.tar.gz - is release v${VYRION_VERSION} published on GitHub with that file?"
curl -fsSL -o SHA256SUMS "${REPO}/SHA256SUMS" || die "could not download SHA256SUMS from the release"
grep " ${PKG}.tar.gz\$" SHA256SUMS | sha256sum -c - || die "checksum mismatch: the download is not the released file"
tar xzf "${PKG}.tar.gz"

say "4/6 Installing"
id vyrion >/dev/null 2>&1 || useradd --system --home "$DATADIR" --shell /usr/sbin/nologin vyrion
if systemctl is-active --quiet vyriond; then
	echo "stopping the running node for the upgrade"
	systemctl stop vyriond
fi
install -m 0755 "${PKG}/vyriond" "${PKG}/vyrion-cli" /usr/local/bin/
install -d -o vyrion -g vyrion -m 0700 "$DATADIR"
CONF="$DATADIR/vyrion.conf"
if [ -f "$CONF" ]; then
	echo "keeping your existing $CONF"
	if ! grep -q '^explorer=' "$CONF"; then
		printf '\n# public explorer and API, served to the internet by Caddy (https://%s)\nexplorer=1\nexplorerbind=%s\n' "$DOMAIN" "$EXPLORER_BIND" >> "$CONF"
		echo "added the public explorer to $CONF"
	fi
else
	cat > "$CONF" <<EOF
# Vyrion seed node (written by setup-vyrion-vps.sh)
network=main
listen=0.0.0.0:9737
externalurl=http://${PUBLIC_IP}:9737
addnode=${SEED}
upnp=0
rpcbind=127.0.0.1
stratum=1
stratumbind=0.0.0.0
# public explorer and API, served to the internet by Caddy (https://${DOMAIN})
explorer=1
explorerbind=${EXPLORER_BIND}
EOF
	chown vyrion:vyrion "$CONF"
	chmod 600 "$CONF"
	echo "wrote $CONF"
fi
install -m 0644 "${PKG}/vyriond.service" /etc/systemd/system/vyriond.service
# 'vyrion' command for you: vyrion getblockchaininfo, vyrion getpeerinfo, ...
cat > /usr/local/bin/vyrion <<'EOF'
#!/bin/sh
exec sudo -u vyrion /usr/local/bin/vyrion-cli -datadir /var/lib/vyrion "$@"
EOF
chmod 0755 /usr/local/bin/vyrion

say "5/6 Starting the node"
systemctl daemon-reload
systemctl enable --now vyriond >/dev/null 2>&1
for i in $(seq 1 30); do
	vyrion getblockchaininfo >/dev/null 2>&1 && break
	sleep 2
done
vyrion getblockchaininfo >/dev/null 2>&1 || die "the node did not start - see: journalctl -u vyriond -n 50"

say "6/6 Website: Caddy (https) for ${DOMAIN}"
if ! command -v caddy >/dev/null 2>&1; then
	apt-get -y -q install debian-keyring debian-archive-keyring apt-transport-https gnupg
	curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' | gpg --dearmor --yes -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
	curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' > /etc/apt/sources.list.d/caddy-stable.list
	chmod o+r /usr/share/keyrings/caddy-stable-archive-keyring.gpg /etc/apt/sources.list.d/caddy-stable.list
	apt-get update -q
	apt-get -y -q install caddy
fi
CADDYFILE=/etc/caddy/Caddyfile
SETUPCOPY="$CADDYFILE.vyrion-setup"   # what this script last wrote
NEWCADDY=$(cat <<CADDY
# Vyrion explorer (written by setup-vyrion-vps.sh)
${DOMAIN} {
	encode zstd gzip
	header Strict-Transport-Security "max-age=31536000"
	handle /whitepaper.pdf {
		root * /var/www/vyrion
		file_server
	}
	handle {
		reverse_proxy ${EXPLORER_BIND}
	}
}
www.${DOMAIN} {
	redir https://${DOMAIN}{uri} permanent
}
CADDY
)
# Only (re)write the Caddyfile if it is missing, is Caddy's stock example, or
# is exactly what this script wrote last time. Anything edited by hand (for
# example a main website added later) is left alone.
WRITE=0
if [ ! -f "$CADDYFILE" ]; then
	WRITE=1
elif grep -q 'The Caddyfile is an easy way to configure your Caddy web server' "$CADDYFILE"; then
	cp "$CADDYFILE" "$CADDYFILE.before-vyrion"; WRITE=1
elif [ -f "$SETUPCOPY" ] && cmp -s "$CADDYFILE" "$SETUPCOPY"; then
	WRITE=1
fi
if [ "$WRITE" = 1 ]; then
	printf '%s\n' "$NEWCADDY" > "$CADDYFILE"
	cp "$CADDYFILE" "$SETUPCOPY"
else
	printf '%s\n' "$NEWCADDY" > "$CADDYFILE.vyrion-suggested"
	warn "$CADDYFILE was changed by hand: left as it is (this script's version is in $CADDYFILE.vyrion-suggested)"
fi
caddy validate --config "$CADDYFILE" --adapter caddyfile >/dev/null 2>&1 || die "the Caddyfile is not valid - see: caddy validate --config $CADDYFILE"
systemctl enable caddy >/dev/null 2>&1
systemctl reload caddy 2>/dev/null || systemctl restart caddy
for i in $(seq 1 15); do
	curl -fs "http://${EXPLORER_BIND}/api/v1/status" >/dev/null && break
	sleep 2
done
if curl -fs "http://${EXPLORER_BIND}/api/v1/status" >/dev/null; then
	echo "the explorer is answering on ${EXPLORER_BIND}"
else
	warn "the explorer is not answering yet - see: journalctl -u vyriond -n 50"
fi
DNS_IP=$(getent ahostsv4 "$DOMAIN" 2>/dev/null | awk 'NR==1{print $1}')
if [ "$DNS_IP" = "$PUBLIC_IP" ]; then
	echo "DNS for ${DOMAIN} points here: the https certificate is fetched automatically (give it a minute)"
else
	warn "DNS for ${DOMAIN} points to '${DNS_IP:-nothing}', not ${PUBLIC_IP}."
	warn "Add A records for ${DOMAIN} and www.${DOMAIN} -> ${PUBLIC_IP} at your registrar; Caddy keeps retrying, and https starts working by itself."
fi

say "Done: Vyrion $(/usr/local/bin/vyriond -version 2>/dev/null | awk '{print $3}') is running"
vyrion getblockchaininfo | jq -r '"chain: \(.chain)   height: \(.blocks)   syncing: \(.initialblockdownload)"' 2>/dev/null || true
cat <<EOF

Useful commands:
  vyrion getblockchaininfo        height and sync status (run again to watch it sync)
  vyrion getpeerinfo              connected nodes
  vyrion getmininginfo            hash rate, Stratum miners
  journalctl -u vyriond -f        live log (Ctrl+C to leave)
  systemctl restart vyriond       restart the node
  journalctl -u caddy -f          website / certificate log

Public addresses of this node:
  Website:    https://${DOMAIN}
  API:        https://${DOMAIN}/api/v1/status
  P2P peers:  http://${PUBLIC_IP}:9737
  Stratum:    stratum+tcp://${DOMAIN}:3333   (or ${PUBLIC_IP}:3333)
EOF
