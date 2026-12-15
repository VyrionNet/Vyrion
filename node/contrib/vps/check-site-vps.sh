#!/usr/bin/env bash
# Read-only check of the website on the VPS: changes nothing.
#   ssh root@vyrionnet.com 'bash check-site-vps.sh' > site-check.txt
# Shows the Caddyfile, the node version, and whether every explorer file the
# public gets is the one the explorer itself serves (not shadowed by the main
# website's files).
DOMAIN="${DOMAIN:-vyrionnet.com}"
CADDYFILE="${CADDYFILE:-/etc/caddy/Caddyfile}"
UP="${EXPLORER_BIND:-127.0.0.1:8080}"
echo "=== date"; date -u
echo "=== node"
vyriond -version 2>/dev/null || /usr/local/bin/vyriond -version 2>/dev/null || echo "vyriond not on PATH"
systemctl is-active vyriond caddy 2>/dev/null | paste -sd' ' | sed 's/^/vyriond, caddy: /'
command -v vyrion >/dev/null && vyrion getblockchaininfo 2>/dev/null | grep -E '"(chain|blocks|headers|consensus)"' | head -5
echo "=== Caddyfile ($CADDYFILE)"; cat "$CADDYFILE" 2>/dev/null || echo "missing"
echo "=== other site config"; ls -la /etc/caddy/ 2>/dev/null
echo "=== public vs explorer (same = OK)"
printf '%-30s %-6s %-28s %s\n' PATH HTTP TYPE "MATCHES EXPLORER?"
for p in /explorer /site.js /site.css /site-end.js /assets/app.css /assets/logo.png /robots.txt /api/v1/status /api/v1/supply/circulating; do
	pub=$(curl -s -m 10 -w '\n%{http_code} %{content_type}' "https://${DOMAIN}$p")
	meta=$(printf '%s' "$pub" | tail -n1)
	ph=$(printf '%s' "$pub" | sed '$d' | sha256sum | cut -c1-12)
	src="$p"; [ "$p" = /explorer ] && src=/
	lh=$(curl -s -m 10 "http://${UP}$src" | sha256sum | cut -c1-12)
	same="DIFFERENT"; [ "$ph" = "$lh" ] && same="same"
	case "$p" in /api/v1/status) same="(live data, $(printf '%s' "$pub" | grep -o '"height":[0-9]*' | head -1))";; esac
	printf '%-30s %-6s %-28s %s\n' "$p" "${meta%% *}" "${meta#* }" "$same"
done
echo "=== main site"
for p in / /news/ /whitepaper.pdf /favicon.ico; do
	printf '%-30s %s\n' "$p" "$(curl -s -m 10 -o /dev/null -w '%{http_code} %{content_type}' "https://${DOMAIN}$p")"
done
echo "=== www redirect"; curl -s -m 10 -o /dev/null -w '%{http_code} -> %{redirect_url}\n' "https://www.${DOMAIN}/"
echo "=== done"
