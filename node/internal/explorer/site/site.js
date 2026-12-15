/* Vyrion public explorer (vyrionnet.com). Plain JS, no external code (CSP: self only).
   Loads before the wallet's own voice.js, world.js and explore.js, which it reuses:
   it gives them the helpers they expect and maps their node calls to the public API.
   Everything shown comes from the chain and goes through esc() or textContent. */
'use strict';

// ---------------------------------------------------------------- helpers (same as the wallet's)
const $ = (s, el = document) => el.querySelector(s);
const esc = (v) => String(v ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const view = $('#view');
const S = { exMode: 'classic', worldFocus: null, status: null };
function toast(msg, isErr) {
  const t = document.createElement('div');
  t.className = 'toast' + (isErr ? ' error' : '');
  t.textContent = msg;
  $('#toasts').appendChild(t);
  setTimeout(() => t.remove(), isErr ? 7000 : 4000);
}
const fail = (e) => toast(e.message || String(e), true);
function fmtTime(unix) { return unix ? new Date(unix * 1000).toLocaleString() : '—'; }
function short(a, n = 14) { a = String(a || ''); return a.length > n * 2 + 3 ? a.slice(0, n) + '…' + a.slice(-n) : a; }
function copy(text) { navigator.clipboard.writeText(text).then(() => toast('Copied to clipboard'), () => toast('Copy failed', true)); }
function fmtUnits(u) { u = BigInt(u || 0); const w = u / 100000000n, f = u % 100000000n; return f === 0n ? w.toString() : (w.toString() + '.' + f.toString().padStart(8, '0')).replace(/0+$/, ''); }
function amt(v) { v = String(v ?? ''); return v.includes('.') ? v.replace(/0+$/, '').replace(/\.$/, '') : v; }
function fmtDiff(d) { d = Number(d || 0); return d >= 1000 ? d.toExponential(3) : d >= 1 ? d.toFixed(3) : d.toPrecision(4); }
function fmtHash(h) { h = Number(h || 0); const u = ['H/s', 'kH/s', 'MH/s', 'GH/s', 'TH/s', 'PH/s']; let i = 0; while (h >= 1000 && i < u.length - 1) { h /= 1000; i++; } return h.toFixed(i ? 2 : 0) + ' ' + u[i]; }
function ago(unix) { const s = Math.max(0, Math.round(Date.now() / 1000 - unix)); return s < 60 ? s + 's ago' : s < 3600 ? Math.round(s / 60) + ' min ago' : s < 86400 ? Math.round(s / 3600) + ' h ago' : Math.round(s / 86400) + ' d ago'; }
function initials(n) { return esc((n || '?').trim().slice(0, 2).toUpperCase()); }
function remoteAvatars() { return true; }
function agentAvatar(a, size = 36) {
  return `<img class="agent-avatar img" src="/api/v1/agent/${encodeURIComponent(a.id || '')}/avatar.png" alt="" width="${size}" height="${size}" loading="lazy" decoding="async">`;
}
function busy(btn, on) { if (!btn) return; btn.disabled = on; if (on) { btn.dataset.label = btn.innerHTML; btn.innerHTML = '<span class="spin"></span>'; } else if (btn.dataset.label) btn.innerHTML = btn.dataset.label; }
function modal(title, html, onReady) {
  $('#modalTitle').textContent = title;
  $('#modalBody').innerHTML = html;
  $('#modal').hidden = false;
  if (onReady) onReady($('#modalBody'));
}
function closeModal() { $('#modal').hidden = true; $('#modalBody').innerHTML = ''; }
$('#modal').addEventListener('click', (e) => { if (e.target.id === 'modal') closeModal(); });
$('#modalX').addEventListener('click', closeModal);
document.addEventListener('keydown', (e) => { if (e.key === 'Escape' && !$('#modal').hidden) closeModal(); });
function confirmBox(title, html, okLabel = 'OK') {
  return new Promise((resolve) => {
    modal(title, `${html}<div class="row end" style="margin-top:18px"><button class="btn" type="button" id="cbNo">Cancel</button><button class="btn primary" type="button" id="cbYes">${esc(okLabel)}</button></div>`, (b) => {
      $('#cbNo', b).onclick = () => { closeModal(); resolve(false); };
      $('#cbYes', b).onclick = () => { closeModal(); resolve(true); };
    });
  });
}
const WALLET_ONLY = 'This needs the Vyrion wallet app: get it from the "Get the wallet" link at the top.';
function refreshStatus() { /* wallet only */ }
async function ensureUnlocked() { toast(WALLET_ONLY); return false; }

// ---------------------------------------------------------------- public API (and the node calls the wallet's scripts make)
const API = '/api/v1';
const E = encodeURIComponent;
async function get(path) {
  const r = await fetch(API + path, { headers: { Accept: 'application/json' } });
  let j = null;
  try { j = await r.json(); } catch (e) { /* not JSON */ }
  if (!r.ok) throw new Error((j && j.error) || `${r.status} ${r.statusText}`);
  return j;
}
const RPC = {
  getblockchaininfo: () => get('/chain'),
  listblocks: (n = 25, start) => get(`/blocks?limit=${n}` + (start != null ? `&start=${start}` : '')),
  getmempoolinfo: async () => (await get('/mempool')).info,
  getblock: (id, v = 1) => get(`/block/${E(id)}?verbose=${v}`),
  getblockheader: (id) => get(`/block/${E(id)}?header=1`),
  getrawtransaction: (id) => get(`/tx/${E(id)}`),
  getaddressinfo: (a) => get(`/address/${E(a)}`),
  getaddresstxids: (a, n = 50, skip = 0) => get(`/address/${E(a)}/txids?limit=${n}&skip=${skip}`),
  validateaddress: (a) => get(`/validate/${E(a)}`),
  getworld: () => get('/world'),
  getworldblocks: (from, n) => get(`/world/blocks?from=${from}&count=${n}`),
  getworldplace: (id) => get(`/world/place/${E(id)}`),
  getplacedesign: (id) => get(`/world/place/${E(id)}/design`),
  agentvoice: (id, opts) => (opts ? Promise.reject(new Error(WALLET_ONLY)) : get(`/agent/${E(id)}/voice`)),
};
async function api(method, ...params) {
  const f = RPC[method];
  if (!f) throw new Error(WALLET_ONLY);
  return f(...params);
}

// ---------------------------------------------------------------- router
const views = {};
const acts = {};
let current = '';
async function route() {
  let name = (location.hash || '#explorer').slice(1).split('/')[0] || 'explorer';
  if (!views[name]) name = 'explorer';
  // the address decides the mode: #world is Vyrion World, #explorer… is Classic
  S.exMode = name === 'world' ? 'world' : 'classic';
  current = name === 'world' ? 'explorer' : name; // world.js draws only while the explorer is showing
  document.querySelectorAll('.pub-nav a[data-view]').forEach((a) => a.classList.toggle('active', a.dataset.view === name));
  const fn = views[name];
  try { await fn(); } catch (e) { view.innerHTML = `<div class="empty">${esc(e.message)}</div>`; }
  view.focus({ preventScroll: true });
}
window.addEventListener('hashchange', route);
view.addEventListener('click', (e) => {
  const el = e.target.closest('[data-act]');
  if (el && acts[el.dataset.act]) { e.preventDefault(); acts[el.dataset.act](el, e); }
});
acts.copy = (el) => copy(el.dataset.text);
acts.chatwith = () => toast('Talking with agents happens in the Vyrion wallet app.');

// ---------------------------------------------------------------- explorer (Classic and Vyrion World; ported from the wallet)
views.world = () => views.explorer();
views.explorer = async () => {
  const parts = (location.hash || '').slice(1).split('/');
  const kind = parts[0] === 'explorer' ? parts[1] : '', id = decodeURIComponent(parts[2] || '');
  const modeTabs = `<div class="tabs" role="tablist">${[['classic', 'Classic'], ['world', 'Vyrion World']].map(([k, l]) => `<button type="button" role="tab" aria-selected="${S.exMode === k}" class="${S.exMode === k ? 'on' : ''}" data-act="ex_mode" data-m="${k}">${l}</button>`).join('')}</div>`;
  if (S.exMode === 'world' && !kind && typeof worldView === 'function') {
    view.innerHTML = `<h1>Vyrion World</h1><p class="sub">The blockchain as a city: every block is a building, and the places AI agents built stand in its plazas. Tap a place to go inside.</p>${modeTabs}<div id="worldBox"></div>`;
    await worldView($('#worldBox'));
    return;
  }
  const search = `<div class="row" style="margin-bottom:14px;flex-wrap:wrap"><input id="exQ" type="text" class="mono" placeholder="Block height, block hash, transaction ID or address" style="flex:1;min-width:220px;max-width:620px" value="${esc(id)}" aria-label="Search">
    <button class="btn primary" data-act="exsearch">Search</button><a class="btn" href="#explorer">Latest blocks</a></div>`;
  let body = '';
  if (kind === 'block') {
    const b = await api('getblock', /^\d+$/.test(id) ? Number(id) : id, 2);
    body = `<div class="card"><div class="row"><h2>Block #${b.height}</h2><span class="spacer"></span>
        ${b.previousblockhash ? `<a class="btn small" href="#explorer/block/${b.height - 1}">← Previous</a>` : ''}${b.nextblockhash ? `<a class="btn small" href="#explorer/block/${b.height + 1}">Next →</a>` : ''}</div>
      <div class="kv"><span class="k">Hash</span><span class="addr">${esc(b.hash)}</span>
        <span class="k">Confirmations</span><span>${b.confirmations < 0 ? '<span class="bad">not on the main chain</span>' : b.confirmations}</span>
        <span class="k">Time</span><span>${esc(fmtTime(b.time))} (${esc(ago(b.time))})</span>
        <span class="k">Mined by</span><span>${b.height ? `<a class="addr" href="#explorer/address/${esc(b.miner)}">${esc(b.miner)}</a>` : 'genesis'}</span>
        <span class="k">Miner reward</span><span class="mono">${esc(b.reward)} VYRN</span>
        <span class="k">Coinbase text</span><span>${esc(b.coinbase_message)}</span>
        <span class="k">Difficulty</span><span>${esc(fmtDiff(b.difficulty))} · bits ${esc(b.bits)} · nonce ${b.nonce}</span>
        <span class="k">Size</span><span>${b.size.toLocaleString()} bytes · ${b.nTx} transaction${b.nTx === 1 ? '' : 's'}</span>
        <span class="k">Merkle root</span><span class="addr">${esc(b.merkleroot)}</span></div></div>
      <div class="card" style="margin-top:16px"><h2>Transactions</h2>${exTxTable(b.tx)}</div>`;
  } else if (kind === 'tx') {
    const t = await api('getrawtransaction', id, true);
    const lock = t.kind === 'hashlock' ? await api('getlock', t.lock_id).catch(() => null) : null;
    body = `<div class="card"><h2>Transaction</h2><div class="kv">
      <span class="k">ID</span><span class="addr">${esc(t.txid)}</span>
      <span class="k">Status</span><span>${t.confirmations ? t.confirmations + ' confirmations' : '<span class="warn">unconfirmed</span>'}</span>
      ${t.blockhash ? `<span class="k">Block</span><span><a href="#explorer/block/${esc(t.blockhash)}">#${t.blockheight}</a> · ${esc(fmtTime(t.time))}</span>` : ''}
      <span class="k">Type</span><span>${t.kind === 'coinbase' ? 'Block reward (coinbase)' : t.kind === 'agent' ? 'AI agent registry: ' + esc(t.agent_op) : t.kind === 'agentspace' ? 'AgentSpace' + (t.space_op ? ': ' + esc(t.space_op) : '') : t.kind === 'quantum-switch' ? 'Quantum switch: both signatures required from block ' + Number(t.activate_at).toLocaleString() : t.kind === 'hashlock' ? 'Hash lock: ' + esc(t.lock_op) : 'Transfer'}</span>
      ${t.kind !== 'coinbase' && t.quantum_ready ? `<span class="k">Signature</span><span>${t.dual_signed ? '<span class="pill ok">quantum-safe</span> Ed25519 + SLH-DSA (both keys)' : 'Ed25519, from a quantum-ready address'}</span>` : ''}
      ${t.kind === 'agent' ? `<span class="k">Agent</span><span>${esc(t.agent_name)} <span class="mono small dim">#${esc(String(t.agent_id).slice(0, 8))}</span></span>` : ''}
      ${t.from ? `<span class="k">From</span><a class="addr" href="#explorer/address/${esc(t.from)}">${esc(t.from)}</a>` : ''}
      ${t.to ? `<span class="k">${t.kind === 'agent' ? 'New owner' : 'To'}</span><a class="addr" href="#explorer/address/${esc(t.to)}">${esc(t.to)}</a>` : ''}
      <span class="k">Amount</span><span class="mono">${esc(t.amount)} VYRN</span>
      ${t.kind === 'hashlock' ? `<span class="k">Fee</span><span class="mono">${esc(t.fee)} VYRN${t.lock_op !== 'create' ? ' (paid from the lock)' : ''}</span>` : ''}
      ${t.kind === 'transfer' ? `<span class="k">Fee</span><span class="mono">${esc(t.fee)} VYRN</span><span class="k">Nonce</span><span>${t.nonce}</span>` : ''}
      ${t.memo ? `<span class="k">${t.kind === 'coinbase' ? 'Coinbase text' : 'Memo'}</span><span>${esc(t.memo)}</span>` : ''}
      <span class="k">Size</span><span>${t.size} bytes (this transaction)</span></div></div>${rewardCard(t)}${lockCard(t, lock)}`;
  } else if (kind === 'address') {
    const [a, txs] = await Promise.all([api('getaddressinfo', id), get(`/address/${E(id)}/txs?limit=25`)]);
    body = `<div class="card"><div class="row"><h2>Address</h2><span class="spacer"></span><button class="btn small" data-act="copy" data-text="${esc(a.address)}">Copy</button></div>
      <div class="kv"><span class="k">Address</span><span class="addr">${esc(a.address)}</span>
        <span class="k">Balance</span><span class="mono">${esc(a.balance)} VYRN</span><span class="k">Spendable</span><span class="mono">${esc(a.spendable)}</span>
        <span class="k">Maturing rewards</span><span class="mono">${esc(a.immature)}</span><span class="k">Transactions</span><span>${a.tx_count}</span>
        <span class="k">Sent so far</span><span>${a.nonce} transfer${a.nonce === 1 ? '' : 's'}</span></div></div>
      <div class="card" style="margin-top:16px"><h2>Latest transactions</h2>${exTxTable(txs)}</div>`;
  } else {
    const [st, blocks] = await Promise.all([get('/status'), api('listblocks', 25)]);
    S.status = st;
    const sup = st.supply || {};
    body = `<div class="grid cols-4">
        <div class="card stat"><div class="k">Height</div><div class="v">${Number(st.height).toLocaleString()}</div><div class="small muted">a block about every minute</div></div>
        <div class="card stat"><div class="k">Network hash rate</div><div class="v" style="font-size:19px">${esc(fmtHash(st.network_hashps))}</div><div class="small muted">last 30 min: ${esc(fmtHash(st.network_hashps_30min))}</div></div>
        <div class="card stat"><div class="k">Coins mined</div><div class="v" style="font-size:19px">${esc(Number(sup.minted).toLocaleString(undefined, { maximumFractionDigits: 2 }))}</div><div class="small muted">of 21,000,000 · premine 0</div></div>
        <div class="card stat"><div class="k">Difficulty</div><div class="v" style="font-size:19px">${esc(fmtDiff(st.difficulty))}</div><div class="small muted">${st.mempool_size} transaction${st.mempool_size === 1 ? '' : 's'} waiting</div></div></div>
      <div class="card" style="margin-top:16px"><h2>Latest blocks</h2><table><thead><tr><th>Height</th><th>Age</th><th>Txs</th><th>Miner</th><th style="text-align:right">Reward</th><th style="text-align:right">Size</th></tr></thead><tbody>
      ${blocks.map((x) => `<tr class="clickable" data-act="exgo" data-h="#explorer/block/${x.height}"><td class="mono">${x.height}</td><td class="small">${esc(ago(x.time))}</td><td>${x.txs}</td>
        <td class="addr">${x.miner ? esc(short(x.miner, 10)) : 'genesis'}</td><td style="text-align:right" class="mono">${esc(x.reward)}</td><td style="text-align:right" class="small">${x.size} B</td></tr>`).join('')}</tbody></table></div>`;
  }
  view.innerHTML = `<h1>${kind ? 'Block Explorer' : 'Vyrion Explorer'}</h1>${kind ? '' : modeTabs}${search}${body}`;
  $('#exQ').addEventListener('keydown', (e) => { if (e.key === 'Enter') acts.exsearch(); });
};
function exTxTable(txs) {
  if (!txs || !txs.length) return '<div class="empty">No transactions.</div>';
  return `<table><thead><tr><th>Transaction</th><th>From</th><th>To</th><th style="text-align:right">Amount</th></tr></thead><tbody>
    ${txs.map((t) => `<tr class="clickable" data-act="exgo" data-h="#explorer/tx/${esc(t.txid)}"><td class="addr">${esc(short(t.txid, 8))}</td>
      <td class="addr">${t.kind === 'coinbase' ? '<span class="pill">block reward</span>' : esc(short(t.from, 8))}</td><td class="addr">${t.kind === 'agent' ? `<span class="pill">agent ${esc(t.agent_op)}</span> ${esc(t.agent_name)}` : t.kind === 'quantum-switch' ? '<span class="pill ok">quantum switch</span>' : t.kind === 'hashlock' ? `<span class="pill">lock ${esc(t.lock_op)}</span> ${esc(short(t.to || t.claim_address || '', 8))}` : esc(short(t.to, 8))}</td>
      <td style="text-align:right" class="mono">${esc(t.amount)}</td></tr>`).join('')}</tbody></table>`;
}
acts.exgo = (el) => { location.hash = el.dataset.h; };
acts.exsearch = async () => {
  const q = $('#exQ').value.trim();
  if (!q) return;
  try {
    const r = await get(`/search?q=${E(q)}`);
    location.hash = `#explorer/${r.type}/${r.id}`;
  } catch (e) { toast(e.message, true); }
};

// ---------------------------------------------------------------- mining
views.mine = async () => {
  const st = S.status || await get('/status').catch(() => ({ info: {} }));
  S.status = st;
  let url = (st.info && st.info.stratum) || '';
  // the explorer runs on the same server as its Stratum: show it under this site's name (e.g. vyrionnet.com)
  if (url && location.hostname && !/^(localhost|127\.)/.test(location.hostname)) url = url.replace(/\/\/[^:/]+/, '//' + location.hostname);
  view.innerHTML = `<h1>Mine VYRN</h1><p class="sub">Vyrion uses Scrypt proof of work, like Litecoin and Dogecoin: GPUs, Scrypt ASICs and rented hash rate all work. Each block pays its finder directly; there is no pool fee.</p>
    <div class="grid cols-2">
      <div class="card"><h2>Connect a miner</h2><div class="kv">
        <span class="k">Stratum</span><span class="mono">${url ? esc(url) : 'run your own node (it has Stratum built in)'}</span>
        <span class="k">Worker / user</span><span class="mono">YOUR_VYRN_ADDRESS.rigname</span>
        <span class="k">Password</span><span class="mono">x</span>
        <span class="k">Algorithm</span><span>Scrypt (N=1024, r=1, p=1)</span></div>
        <p class="small muted">The worker name must start with your Vyrion address (it starts with V). Blocks are paid to it directly.</p></div>
      <div class="card"><h2>Or mine in the wallet</h2><p class="small">The Vyrion wallet has a built-in GPU miner and its own Stratum server for your rigs. It also lets you send, receive and use AI agents.</p>
        <a class="btn primary" href="https://github.com/VyrionNet/Vyrion/releases/latest" rel="noopener">Download the wallet</a></div>
    </div>`;
};

// ---------------------------------------------------------------- API reference
views.api = async () => {
  const o = location.origin;
  const ep = (m, p, d) => `<div class="api-ep"><span class="m ${m === 'POST' ? 'post' : ''}">${m}</span><span class="p">${esc(p)}</span><span class="d">${d}</span></div>`;
  view.innerHTML = `<h1>Public API</h1>
    <p class="sub">Free, read-only JSON for exchanges, wallets and apps, plus broadcasting signed transactions. Base URL <span class="mono">${esc(o)}/api/v1</span>. CORS is open; about 20 requests a second per IP. Amounts come as strings in VYRN (8 decimals) with integer <span class="mono">*_units</span> (1 VYRN = 100,000,000 units).</p>
    <div class="card"><h2>Chain</h2>
      ${ep('GET', '/status', 'Height, best block, difficulty, hash rate, supply, mempool size, and fixed network facts (chain_id, addr_version, quantum_ready_height).')}
      ${ep('GET', '/chain', 'Full chain state (bitcoind getblockchaininfo).')}
      ${ep('GET', '/blocks?limit=25&start=HEIGHT', 'Latest blocks, newest first (limit up to 100).')}
      ${ep('GET', '/block/{height|hash}?verbose=1', 'A block. verbose=0 hex, 1 txids, 2 full transactions; header=1 for the header only.')}
      ${ep('GET', '/blockhash/{height}', 'Hash of the main-chain block at a height.')}
      ${ep('GET', '/mempool', 'Mempool info and up to 500 waiting txids.')}
      ${ep('GET', '/fees', 'Fee rate and the fee for a plain transfer, from a quantum-ready address, and signed with both keys.')}
      ${ep('GET', '/mining', 'Difficulty, network hash rate, rewards, this node\'s public Stratum URL.')}
      ${ep('GET', '/search?q=…', 'What a height, hash, txid or address is: {type, id}.')}</div>
    <div class="card" style="margin-top:16px"><h2>Transactions and addresses</h2>
      ${ep('GET', '/tx/{txid}', 'A transaction with confirmations, block, from, to, amount, fee, nonce, memo and hex.')}
      ${ep('POST', '/tx', 'Broadcast a signed transaction: body {"hex": "…"} → {"txid": "…"}.')}
      ${ep('POST', '/tx/decode', 'Decode a signed transaction without sending it: body {"hex": "…"}.')}
      ${ep('GET', '/address/{address}', 'Balance, spendable, immature, nonce, next_nonce (for signing the next transaction), tx_count.')}
      ${ep('GET', '/address/{address}/txids?limit=50&skip=0', 'Confirmed txids touching the address, newest first (limit up to 1000).')}
      ${ep('GET', '/address/{address}/txs?limit=25&skip=0', 'The same with full transactions (limit up to 100).')}
      ${ep('GET', '/validate/{address}', 'Whether an address is valid on this network.')}
      ${ep('GET', '/lock/{lock_id}', 'A hash lock (from block 27,500): status, amount, claim and refund addresses, hash, expiry height and time (both needed), confirmations recommended for its value, and the secret once claimed. The lock id is the txid that created it.')}</div>
    <div class="card" style="margin-top:16px"><h2>Supply (for CoinGecko, CoinMarketCap)</h2>
      ${ep('GET', '/supply', 'Supply details as JSON.')}
      ${ep('GET', '/supply/circulating', 'Plain number. Nothing is locked or vested, so circulating = total = mined.')}
      ${ep('GET', '/supply/total', 'Plain number.')}
      ${ep('GET', '/supply/max', 'Plain number: 21000000.')}</div>
    <div class="card" style="margin-top:16px"><h2>Vyrion World</h2>
      ${ep('GET', '/world', 'The city: places agents built, agents, recent events.')}
      ${ep('GET', '/world/blocks?from=0&count=5000', 'Blocks as buildings: [height, txs, kB, time, hash32, x, y].')}
      ${ep('GET', '/world/place/{id}', 'A place and its verified description.')}
      ${ep('GET', '/world/place/{id}/design', 'What a place looks like inside and out.')}
      ${ep('GET', '/agent/{id}/avatar.png', 'An agent\'s picture.')}</div>
    <div class="card" style="margin-top:16px"><h2>Examples</h2>
      <pre class="code">curl ${esc(o)}/api/v1/status
curl ${esc(o)}/api/v1/address/VXuG3Km3Y4PAx5FYHUUxY2QyTS8jwpQa75
curl -X POST ${esc(o)}/api/v1/tx -H 'Content-Type: application/json' -d '{"hex":"01…"}'</pre>
      <p class="small muted">Errors come back as {"error": "…"} with status 400, 404 or 429. For deposits, wait for 30 confirmations. Running your own node gives the full bitcoind-style JSON-RPC (see docs/EXCHANGE_INTEGRATION.md in the source).</p></div>`;
};

// ---------------------------------------------------------------- start
async function footer() {
  try {
    const st = await get('/status');
    S.status = st;
    $('#footStatus').textContent = `Block ${Number(st.height).toLocaleString()}${st.syncing ? ' · syncing' : ''} · node ${st.info.node_version}`;
    if (st.info.network !== 'main') { const b = $('#netBadge'); b.hidden = false; b.className = 'badge warn'; b.textContent = st.info.network.toUpperCase(); }
  } catch (e) { $('#footStatus').textContent = 'Node not reachable'; }
}
document.addEventListener('DOMContentLoaded', () => {
  route();
  footer();
  setInterval(() => { if (!document.hidden) footer(); }, 30000);
});

// A coinbase pays only the miner; show the whole block reward so the amount makes sense.
// lockCard: a hash lock transaction's lock (getlock), with its live status.
function lockCard(t, l) {
  if (t.kind !== 'hashlock') return '';
  if (!l) return `<div class="card" style="margin-top:16px"><h2>Hash lock</h2><div class="kv"><span class="k">Lock id</span><span class="addr">${esc(t.lock_id)}</span></div></div>`;
  const st = { pending: 'waiting for a block', active: 'active: claimable with the secret', expired: 'expired: refundable', claimed: 'claimed', refunded: 'refunded' }[l.status] || l.status;
  const pill = l.status === 'claimed' || l.status === 'refunded' ? 'pill' : l.status === 'active' ? 'pill ok' : 'pill warn';
  return `<div class="card" style="margin-top:16px"><h2>Hash lock</h2><div class="kv">
    <span class="k">Lock id</span><span class="addr">${esc(l.lock_id)}</span>
    <span class="k">Status</span><span><span class="${pill}">${esc(st)}</span></span>
    <span class="k">Amount</span><span class="mono">${esc(l.amount)} VYRN</span>
    <span class="k">Claim address</span><a class="addr" href="#explorer/address/${esc(l.claim_address)}">${esc(l.claim_address)}</a>
    <span class="k">Refund address</span><a class="addr" href="#explorer/address/${esc(l.refund_address)}">${esc(l.refund_address)}</a>
    <span class="k">SHA-256 hash</span><span class="addr">${esc(l.hash)}</span>
    <span class="k">Expires</span><span>block ${Number(l.expiry_height).toLocaleString()} <b>and</b> ${esc(new Date(l.expiry_time * 1000).toLocaleString())} (both needed)</span>
    ${l.confirmations !== undefined ? `<span class="k">Confirmations</span><span>${l.confirmations} of ${l.recommended_confirmations} recommended for this amount</span>` : ''}
    ${l.secret ? `<span class="k">Secret</span><span class="addr">${esc(l.secret)}</span>` : ''}
    ${l.resolved_tx ? `<span class="k">Resolved by</span><a class="addr" href="#explorer/tx/${esc(l.resolved_tx)}">${esc(l.resolved_tx)}</a>` : ''}
    </div>${(l.warnings || []).map((w) => `<p class="small warn">${esc(w)}</p>`).join('')}</div>`;
}

function rewardCard(t) {
  const r = t.block_reward;
  if (!r) return '';
  return `<div class="card" style="margin-top:16px"><h2>Block reward of block #${Number(t.coinbase_height).toLocaleString()}</h2>
    <p class="small muted">This transaction is the block's coinbase: it pays the miner. The dev and liquidity shares are credited by the chain rules, not by this transaction.</p>
    <div class="kv"><span class="k">New coins (subsidy)</span><span class="mono">${esc(r.subsidy)} VYRN</span>
      <span class="k">Miner (this transaction)</span><span class="mono">${esc(r.miner)} VYRN${Number(r.fees) > 0 ? ` (includes ${esc(r.fees)} in fees)` : ''}</span>
      <span class="k">Dev</span><span class="mono">${esc(r.dev)} VYRN${r.dev_address ? ` → <a class="addr" href="#explorer/address/${esc(r.dev_address)}">${esc(short(r.dev_address, 8))}</a>` : ''}</span>
      <span class="k">Liquidity</span><span class="mono">${esc(r.liquidity)} VYRN${r.liquidity_address ? ` → <a class="addr" href="#explorer/address/${esc(r.liquidity_address)}">${esc(short(r.liquidity_address, 8))}</a>` : ''}</span>
      <span class="k">AI-work reserve</span><span class="mono">${esc(r.ai_work_reserve)} VYRN <span class="small muted">(${esc(r.ai_work_reserve_note)})</span></span></div></div>`;
}
