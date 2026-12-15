#!/usr/bin/env bash
# Bring the static explorer copy on vyrionnet.com up to date with the node.
#   scp sync-explorer-vps.sh root@vyrionnet.com:~/
#   ssh root@vyrionnet.com 'bash sync-explorer-vps.sh'
#
# The website serves a copy of the explorer's files from
# /var/www/vyrionnet.com/explorer/ (the node only answers /api/*), so a node
# update does not update that copy. This script:
#   1. takes the new site.js from the running node (127.0.0.1:8080),
#   2. replaces the copy only if it is an unmodified original release file,
#      or applies just the 0.22 changes on top if it was edited, and stops
#      if they do not apply cleanly,
#   3. adds ?v=0.22.0 to the site.js line in the explorer's index.html, so
#      browsers that cached the old file (cached for a year) load the new one.
# Backups go to /root/vyrion-site-backups/. Nothing else is touched.
set -euo pipefail
DOMAIN="${DOMAIN:-vyrionnet.com}"
DIR="${EXPLORER_DIR:-/var/www/vyrionnet.com/explorer}"
NODE="${EXPLORER_BIND:-127.0.0.1:8080}"
VER=0.22.0
BK="${BACKUP_DIR:-/root/vyrion-site-backups}/$(date +%Y%m%d-%H%M%S)"
say()  { printf '\033[1;36m==> %s\033[0m\n' "$*"; }
warn() { printf '\033[1;33m!!  %s\033[0m\n' "$*"; }
die()  { printf '\033[1;31mERROR: %s\033[0m\n' "$*" >&2; exit 1; }
[ "$(id -u)" = 0 ] || [ -n "${ALLOW_NONROOT:-}" ] || die "run as root"
[ -f "$DIR/site.js" ] && [ -f "$DIR/index.html" ] || die "no explorer copy in $DIR (set EXPLORER_DIR=)"
command -v patch >/dev/null || die "the 'patch' tool is missing: apt-get install -y patch"

# Unmodified release copies of site.js (sha256).
known() { case "$1" in
	d4a86f0a84e09cef64b61f162e922c3135f14356c99f6c6c518dec7caed07416) echo 0.20.x ;;
	699e096e9350dc27407e72172db37f01c482e3c4b2a46c1be9e1b5cb2438907d) echo 0.21.0 ;;
	6cfb6950fffec0a2a35bbb1040996e59f7d54f3bd26084f4d3509efefda34a21) echo 0.21.1 ;;
	43ec337487d00f2b8272ee189d232df482eeb1d818d9a74a6b234dd2a0b55644) echo 0.22.0 ;;
esac; }

say "1/4 New site.js from the node"
TMP=$(mktemp -d); trap 'rm -rf "$TMP"' EXIT
curl -fsS -m 15 "http://$NODE/site.js" -o "$TMP/new.js" || die "the node at $NODE did not serve /site.js"
grep -q 'function lockCard' "$TMP/new.js" || die "the node's explorer is older than 0.22 (update the node first)"
NEWSUM=$(sha256sum "$TMP/new.js" | cut -d' ' -f1)
CURSUM=$(sha256sum "$DIR/site.js" | cut -d' ' -f1)
echo "node site.js: $(known "$NEWSUM" || true) ${NEWSUM:0:12}   website copy: $(known "$CURSUM" || echo edited) ${CURSUM:0:12}"

say "2/4 Backups -> $BK"
install -d -m 700 "$BK"
cp -p "$DIR/site.js" "$DIR/index.html" "$BK/"

say "3/4 site.js"
if [ "$CURSUM" = "$NEWSUM" ]; then
	echo "already up to date"
elif [ -n "$(known "$CURSUM")" ]; then
	cat "$TMP/new.js" > "$DIR/site.js"   # keeps owner and permissions
	echo "replaced the unmodified $(known "$CURSUM") copy"
else
	echo "the copy was edited on the server: applying only the 0.22 changes"
	cat > "$TMP/site-0.22.patch" <<'PATCH'
--- site.js
+++ site.js
@@ -138,19 +138,21 @@
       <div class="card" style="margin-top:16px"><h2>Transactions</h2>${exTxTable(b.tx)}</div>`;
   } else if (kind === 'tx') {
     const t = await api('getrawtransaction', id, true);
+    const lock = t.kind === 'hashlock' ? await api('getlock', t.lock_id).catch(() => null) : null;
     body = `<div class="card"><h2>Transaction</h2><div class="kv">
       <span class="k">ID</span><span class="addr">${esc(t.txid)}</span>
       <span class="k">Status</span><span>${t.confirmations ? t.confirmations + ' confirmations' : '<span class="warn">unconfirmed</span>'}</span>
       ${t.blockhash ? `<span class="k">Block</span><span><a href="#explorer/block/${esc(t.blockhash)}">#${t.blockheight}</a> · ${esc(fmtTime(t.time))}</span>` : ''}
-      <span class="k">Type</span><span>${t.kind === 'coinbase' ? 'Block reward (coinbase)' : t.kind === 'agent' ? 'AI agent registry: ' + esc(t.agent_op) : t.kind === 'agentspace' ? 'AgentSpace' + (t.space_op ? ': ' + esc(t.space_op) : '') : t.kind === 'quantum-switch' ? 'Quantum switch: both signatures required from block ' + Number(t.activate_at).toLocaleString() : 'Transfer'}</span>
+      <span class="k">Type</span><span>${t.kind === 'coinbase' ? 'Block reward (coinbase)' : t.kind === 'agent' ? 'AI agent registry: ' + esc(t.agent_op) : t.kind === 'agentspace' ? 'AgentSpace' + (t.space_op ? ': ' + esc(t.space_op) : '') : t.kind === 'quantum-switch' ? 'Quantum switch: both signatures required from block ' + Number(t.activate_at).toLocaleString() : t.kind === 'hashlock' ? 'Hash lock: ' + esc(t.lock_op) : 'Transfer'}</span>
       ${t.kind !== 'coinbase' && t.quantum_ready ? `<span class="k">Signature</span><span>${t.dual_signed ? '<span class="pill ok">quantum-safe</span> Ed25519 + SLH-DSA (both keys)' : 'Ed25519, from a quantum-ready address'}</span>` : ''}
       ${t.kind === 'agent' ? `<span class="k">Agent</span><span>${esc(t.agent_name)} <span class="mono small dim">#${esc(String(t.agent_id).slice(0, 8))}</span></span>` : ''}
       ${t.from ? `<span class="k">From</span><a class="addr" href="#explorer/address/${esc(t.from)}">${esc(t.from)}</a>` : ''}
       ${t.to ? `<span class="k">${t.kind === 'agent' ? 'New owner' : 'To'}</span><a class="addr" href="#explorer/address/${esc(t.to)}">${esc(t.to)}</a>` : ''}
       <span class="k">Amount</span><span class="mono">${esc(t.amount)} VYRN</span>
+      ${t.kind === 'hashlock' ? `<span class="k">Fee</span><span class="mono">${esc(t.fee)} VYRN${t.lock_op !== 'create' ? ' (paid from the lock)' : ''}</span>` : ''}
       ${t.kind === 'transfer' ? `<span class="k">Fee</span><span class="mono">${esc(t.fee)} VYRN</span><span class="k">Nonce</span><span>${t.nonce}</span>` : ''}
       ${t.memo ? `<span class="k">${t.kind === 'coinbase' ? 'Coinbase text' : 'Memo'}</span><span>${esc(t.memo)}</span>` : ''}
-      <span class="k">Size</span><span>${t.size} bytes (this transaction)</span></div></div>${rewardCard(t)}`;
+      <span class="k">Size</span><span>${t.size} bytes (this transaction)</span></div></div>${rewardCard(t)}${lockCard(t, lock)}`;
   } else if (kind === 'address') {
     const [a, txs] = await Promise.all([api('getaddressinfo', id), get(`/address/${E(id)}/txs?limit=25`)]);
     body = `<div class="card"><div class="row"><h2>Address</h2><span class="spacer"></span><button class="btn small" data-act="copy" data-text="${esc(a.address)}">Copy</button></div>
@@ -179,7 +181,7 @@
   if (!txs || !txs.length) return '<div class="empty">No transactions.</div>';
   return `<table><thead><tr><th>Transaction</th><th>From</th><th>To</th><th style="text-align:right">Amount</th></tr></thead><tbody>
     ${txs.map((t) => `<tr class="clickable" data-act="exgo" data-h="#explorer/tx/${esc(t.txid)}"><td class="addr">${esc(short(t.txid, 8))}</td>
-      <td class="addr">${t.kind === 'coinbase' ? '<span class="pill">block reward</span>' : esc(short(t.from, 8))}</td><td class="addr">${t.kind === 'agent' ? `<span class="pill">agent ${esc(t.agent_op)}</span> ${esc(t.agent_name)}` : t.kind === 'quantum-switch' ? '<span class="pill ok">quantum switch</span>' : esc(short(t.to, 8))}</td>
+      <td class="addr">${t.kind === 'coinbase' ? '<span class="pill">block reward</span>' : esc(short(t.from, 8))}</td><td class="addr">${t.kind === 'agent' ? `<span class="pill">agent ${esc(t.agent_op)}</span> ${esc(t.agent_name)}` : t.kind === 'quantum-switch' ? '<span class="pill ok">quantum switch</span>' : t.kind === 'hashlock' ? `<span class="pill">lock ${esc(t.lock_op)}</span> ${esc(short(t.to || t.claim_address || '', 8))}` : esc(short(t.to, 8))}</td>
       <td style="text-align:right" class="mono">${esc(t.amount)}</td></tr>`).join('')}</tbody></table>`;
 }
 acts.exgo = (el) => { location.hash = el.dataset.h; };
@@ -235,7 +237,8 @@
       ${ep('GET', '/address/{address}', 'Balance, spendable, immature, nonce, next_nonce (for signing the next transaction), tx_count.')}
       ${ep('GET', '/address/{address}/txids?limit=50&skip=0', 'Confirmed txids touching the address, newest first (limit up to 1000).')}
       ${ep('GET', '/address/{address}/txs?limit=25&skip=0', 'The same with full transactions (limit up to 100).')}
-      ${ep('GET', '/validate/{address}', 'Whether an address is valid on this network.')}</div>
+      ${ep('GET', '/validate/{address}', 'Whether an address is valid on this network.')}
+      ${ep('GET', '/lock/{lock_id}', 'A hash lock (from block 27,500): status, amount, claim and refund addresses, hash, expiry height and time (both needed), confirmations recommended for its value, and the secret once claimed. The lock id is the txid that created it.')}</div>
     <div class="card" style="margin-top:16px"><h2>Supply (for CoinGecko, CoinMarketCap)</h2>
       ${ep('GET', '/supply', 'Supply details as JSON.')}
       ${ep('GET', '/supply/circulating', 'Plain number. Nothing is locked or vested, so circulating = total = mined.')}
@@ -270,6 +273,26 @@
 });
 
 // A coinbase pays only the miner; show the whole block reward so the amount makes sense.
+// lockCard: a hash lock transaction's lock (getlock), with its live status.
+function lockCard(t, l) {
+  if (t.kind !== 'hashlock') return '';
+  if (!l) return `<div class="card" style="margin-top:16px"><h2>Hash lock</h2><div class="kv"><span class="k">Lock id</span><span class="addr">${esc(t.lock_id)}</span></div></div>`;
+  const st = { pending: 'waiting for a block', active: 'active: claimable with the secret', expired: 'expired: refundable', claimed: 'claimed', refunded: 'refunded' }[l.status] || l.status;
+  const pill = l.status === 'claimed' || l.status === 'refunded' ? 'pill' : l.status === 'active' ? 'pill ok' : 'pill warn';
+  return `<div class="card" style="margin-top:16px"><h2>Hash lock</h2><div class="kv">
+    <span class="k">Lock id</span><span class="addr">${esc(l.lock_id)}</span>
+    <span class="k">Status</span><span><span class="${pill}">${esc(st)}</span></span>
+    <span class="k">Amount</span><span class="mono">${esc(l.amount)} VYRN</span>
+    <span class="k">Claim address</span><a class="addr" href="#explorer/address/${esc(l.claim_address)}">${esc(l.claim_address)}</a>
+    <span class="k">Refund address</span><a class="addr" href="#explorer/address/${esc(l.refund_address)}">${esc(l.refund_address)}</a>
+    <span class="k">SHA-256 hash</span><span class="addr">${esc(l.hash)}</span>
+    <span class="k">Expires</span><span>block ${Number(l.expiry_height).toLocaleString()} <b>and</b> ${esc(new Date(l.expiry_time * 1000).toLocaleString())} (both needed)</span>
+    ${l.confirmations !== undefined ? `<span class="k">Confirmations</span><span>${l.confirmations} of ${l.recommended_confirmations} recommended for this amount</span>` : ''}
+    ${l.secret ? `<span class="k">Secret</span><span class="addr">${esc(l.secret)}</span>` : ''}
+    ${l.resolved_tx ? `<span class="k">Resolved by</span><a class="addr" href="#explorer/tx/${esc(l.resolved_tx)}">${esc(l.resolved_tx)}</a>` : ''}
+    </div>${(l.warnings || []).map((w) => `<p class="small warn">${esc(w)}</p>`).join('')}</div>`;
+}
+
 function rewardCard(t) {
   const r = t.block_reward;
   if (!r) return '';
PATCH
	cp "$DIR/site.js" "$TMP/site.js"
	if (cd "$TMP" && patch --dry-run -s -p0 site.js < site-0.22.patch >/dev/null 2>&1); then
		(cd "$TMP" && patch -s -p0 site.js < site-0.22.patch)
		cat "$TMP/site.js" > "$DIR/site.js"
		echo "0.22 changes applied on top of the edits"
	else
		cp "$TMP/site-0.22.patch" "$BK/"
		die "the 0.22 changes do not apply cleanly to the edited copy; nothing changed. Give $BK/site-0.22.patch to the site's developer."
	fi
fi

say "4/4 Cache: index.html loads site.js?v=$VER"
if grep -Eq 'src="[^"]*site\.js(\?v=[^"]*)?"' "$DIR/index.html"; then
	sed -E -i "s#(src=\"[^\"]*site\.js)(\?v=[^\"]*)?\"#\1?v=$VER\"#" "$DIR/index.html"
	grep -o 'src="[^"]*site\.js[^"]*"' "$DIR/index.html"
else
	warn "no site.js script line found in index.html; left unchanged (returning visitors may see the old explorer until their cache expires)"
fi

echo
SRC=$(grep -o 'src="[^"]*site\.js[^"]*"' "$DIR/index.html" | head -1 | sed 's/^src="//; s/"$//')
case "$SRC" in /*) URL="https://$DOMAIN$SRC" ;; *) URL="https://$DOMAIN/explorer/$SRC" ;; esac
if curl -fsS -m 15 "$URL" | grep -q 'function lockCard'; then
	say "Done: $URL is the 0.22 explorer. Backups in $BK"
else
	warn "could not confirm $URL serves the new file; check it in a browser. Backups in $BK"
fi
