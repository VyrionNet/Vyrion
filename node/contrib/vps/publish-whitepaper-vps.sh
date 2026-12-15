#!/usr/bin/env bash
# Publish the Vyrion whitepaper at https://vyrionnet.com/whitepaper.pdf
#
#   scp vyrion-whitepaper.pdf publish-whitepaper-vps.sh root@vyrionnet.com:~/
#   ssh root@vyrionnet.com 'bash publish-whitepaper-vps.sh vyrion-whitepaper.pdf'
#
# Copies the PDF into the folder the main website is served from (found in the
# Caddyfile, or given with WEBROOT=/path). It never edits the Caddyfile, so the
# main page, news and explorer routes stay exactly as they are. Run it again
# with a new PDF to replace it.
set -euo pipefail
DOMAIN="${DOMAIN:-vyrionnet.com}"
CADDYFILE="${CADDYFILE:-/etc/caddy/Caddyfile}"
say()  { printf '\033[1;36m==> %s\033[0m\n' "$*"; }
warn() { printf '\033[1;33m!!  %s\033[0m\n' "$*"; }
die()  { printf '\033[1;31mERROR: %s\033[0m\n' "$*" >&2; exit 1; }

[ "$(id -u)" = 0 ] || die "run as root (sudo bash $0 $*)"
PDF="${1:-vyrion-whitepaper.pdf}"
[ -f "$PDF" ] || die "no file $PDF (pass the path to the PDF)"
[ "$(head -c 5 "$PDF")" = "%PDF-" ] || die "$PDF is not a PDF"

say "1/3 Finding the main website's folder"
ROOT="${WEBROOT:-}"
if [ -z "$ROOT" ]; then
	[ -f "$CADDYFILE" ] || die "no $CADDYFILE; pass the folder: WEBROOT=/path bash $0 $PDF"
	# every "root * /dir" or "root /dir" in the Caddyfile whose folder has an index.html
	CANDS=$(awk '$1=="root" {d=($2=="*")?$3:$2; print d}' "$CADDYFILE" | sort -u | while read -r d; do [ -f "$d/index.html" ] && echo "$d"; done || true)
	N=$(printf '%s' "$CANDS" | grep -c . || true)
	if [ "$N" = 1 ]; then
		ROOT="$CANDS"
	else
		echo "Folders served by Caddy:"; awk '$1=="root"' "$CADDYFILE" | sed 's/^/   /'
		die "could not tell which folder is the main site ($N candidates); run again with WEBROOT=/that/folder"
	fi
fi
[ -d "$ROOT" ] || die "$ROOT is not a folder"
[ -f "$ROOT/index.html" ] || warn "$ROOT has no index.html: is it really the main site's folder?"
echo "main site folder: $ROOT"

say "2/3 Copying the PDF"
OWNER=$(stat -c '%u:%g' "$ROOT")
install -m 644 "$PDF" "$ROOT/.whitepaper.pdf.new"
chown "$OWNER" "$ROOT/.whitepaper.pdf.new" 2>/dev/null || true
mv -f "$ROOT/.whitepaper.pdf.new" "$ROOT/whitepaper.pdf"
ls -l "$ROOT/whitepaper.pdf"

say "3/3 Checking"
TYPE=$(curl -s -o /dev/null -w '%{http_code} %{content_type}' "https://${DOMAIN}/whitepaper.pdf" || true)
EXP=$(curl -s -o /dev/null -w '%{http_code}' "https://${DOMAIN}/api/v1/status" || true)
echo "whitepaper: $TYPE   explorer API: HTTP $EXP"
case "$TYPE" in
	"200 application/pdf"*) say "Done: https://${DOMAIN}/whitepaper.pdf" ;;
	*) warn "https://${DOMAIN}/whitepaper.pdf does not serve the PDF yet. The file is at $ROOT/whitepaper.pdf; ask whoever set up the main site how its files are published (it may need a rebuild or a route)." ;;
esac
