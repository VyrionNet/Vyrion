/* Vyrion Wallet UI. Plain JS, no external code (CSP: self only).
   All dynamic text goes through esc() or textContent: agent replies, labels and
   peer data are untrusted. */
'use strict';

// ---------------------------------------------------------------- helpers
const $ = (s, el = document) => el.querySelector(s);
const esc = (v) => String(v ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const view = $('#view');
const S = { info: null, wallet: null, model: null, myAgents: [], chatAgent: null, consoleHist: [], consoleIdx: -1, txFilter: 'all', txSearch: '' };

// Wallet picker: the wallet pages (and the top bar on them) act on the wallet
// chosen in the sidebar; everything else (AI agents, mining, network) always
// uses the default wallet, which is the node's own.
const WALLET_VIEWS = new Set(['overview', 'send', 'receive', 'transactions', 'addressbook', 'messages', 'settings', 'wallets']);
const WS = { active: 'default', methods: new Set(), list: [] };
try { WS.active = localStorage.getItem('vy.wallet') || 'default'; } catch (e) { /* private mode */ }
const pageName = () => (location.hash || '#overview').slice(1).split('/')[0] || 'overview';
const walletInUse = () => (WS.active !== 'default' && WALLET_VIEWS.has(pageName()) ? WS.active : 'default');

async function api(method, ...params) {
  const wid = walletInUse();
  if (wid !== 'default' && WS.methods.has(method)) { params = [wid, method, ...params]; method = 'walletrun'; }
  const r = await fetch('/ui/api', {
    method: 'POST', credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json', 'X-Vyrion': '1' },
    body: JSON.stringify({ method, params }),
  });
  if (r.status === 401) { location.reload(); throw new Error('session expired'); }
  const j = await r.json();
  if (j.error) throw new Error(j.error);
  return j.result;
}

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
function fmtUnits(u) { // base units → VYRN string
  u = BigInt(u || 0); const w = u / 100000000n, f = u % 100000000n;
  return f === 0n ? w.toString() : (w.toString() + '.' + f.toString().padStart(8, '0')).replace(/0+$/, '');
}
function amt(v) { v = String(v ?? ''); return v.includes('.') ? v.replace(/0+$/, '').replace(/\.$/, '') : v; }
function fmtDiff(d) { d = Number(d || 0); return d >= 1000 ? d.toExponential(3) : d >= 1 ? d.toFixed(3) : d.toPrecision(4); }
function fmtHash(h) { h = Number(h || 0); const u = ['H/s', 'kH/s', 'MH/s', 'GH/s', 'TH/s', 'PH/s']; let i = 0; while (h >= 1000 && i < u.length - 1) { h /= 1000; i++; } return h.toFixed(i ? 2 : 0) + ' ' + u[i]; }
function ago(unix) { const s = Math.max(0, Math.round(Date.now() / 1000 - unix)); return s < 60 ? s + 's ago' : s < 3600 ? Math.round(s / 60) + ' min ago' : s < 86400 ? Math.round(s / 3600) + ' h ago' : Math.round(s / 86400) + ' d ago'; }
function confBadge(t) {
  const c = t.confirmations || 0;
  if (t.category === 'immature') return `<span class="pill warn" title="Mining reward: spendable after 100 confirmations">${c}/100</span>`;
  if (c === 0) return '<span class="pill warn" title="Waiting for a block">pending</span>';
  if (c < 6) return `<span class="pill" title="${c} confirmations">${c}/6</span>`;
  return `<span class="ok" title="${c} confirmations">✓</span>`;
}
function initials(n) { return esc((n || '?').trim().slice(0, 2).toUpperCase()); }
function remoteAvatars() { try { return localStorage.getItem('vyrion.remoteAvatars') !== 'off'; } catch (e) { return true; } }
// Agent picture (or its generated icon), served by this node; pictures of other
// people's agents are fetched from their host only if the setting allows it.
function agentAvatar(a, size = 36) {
  const q = `id=${encodeURIComponent(a.id || '')}${a.avatar ? '&v=' + encodeURIComponent(String(a.avatar).slice(0, 10)) : ''}${remoteAvatars() ? '' : '&remote=0'}`;
  return `<img class="agent-avatar img" src="/ui/agent-avatar?${q}" alt="" width="${size}" height="${size}" loading="lazy" decoding="async">`;
}
function busy(btn, on) { if (!btn) return; btn.disabled = on; if (on) { btn.dataset.label = btn.innerHTML; btn.innerHTML = '<span class="spin"></span>'; } else if (btn.dataset.label) btn.innerHTML = btn.dataset.label; }

// ---------------------------------------------------------------- modal
function modal(title, html, onReady) {
  if (window.onModalClose) { window.onModalClose(); window.onModalClose = null; }
  $('#modal .modal').classList.remove('wide');
  $('#modalTitle').textContent = title;
  $('#modalBody').innerHTML = html;
  $('#modal').hidden = false;
  const first = $('#modalBody input, #modalBody textarea, #modalBody button');
  if (first) first.focus();
  if (onReady) onReady($('#modalBody'));
}
function closeModal() {
  if (window.onModalClose) { window.onModalClose(); window.onModalClose = null; }
  $('#modal').hidden = true; $('#modalBody').innerHTML = '';
}
$('#modal').addEventListener('click', (e) => { if (e.target.id === 'modal') closeModal(); });
$('#modalX').addEventListener('click', closeModal);
window.addEventListener('hashchange', () => { if (!$('#modal').hidden) closeModal(); });
document.addEventListener('keydown', (e) => { if (e.key === 'Escape' && !$('#modal').hidden) closeModal(); });

function confirmBox(title, html, okLabel = 'Confirm', danger = false) {
  return new Promise((resolve) => {
    modal(title, `${html}<div class="row end" style="margin-top:18px">
      <button class="btn" type="button" id="cbNo">Cancel</button>
      <button class="btn ${danger ? 'danger' : 'primary'}" type="button" id="cbYes">${esc(okLabel)}</button></div>`, (b) => {
      $('#cbNo', b).onclick = () => { closeModal(); resolve(false); };
      $('#cbYes', b).onclick = () => { closeModal(); resolve(true); };
    });
  });
}

// Ensure the wallet is unlocked; prompts for the passphrase if needed.
async function ensureUnlocked() {
  const w = await api('getwalletinfo');
  if (!w.locked) return true;
  return new Promise((resolve) => {
    modal('Unlock wallet', `<p class="muted">Enter your passphrase to continue. The wallet stays unlocked for the time you choose.</p>
      <label for="upw">Passphrase</label><input id="upw" type="password" autocomplete="current-password">
      <label for="utime">Keep unlocked for</label>
      <select id="utime"><option value="60">1 minute</option><option value="300" selected>5 minutes</option><option value="3600">1 hour</option></select>
      <div class="row end" style="margin-top:18px"><button class="btn" type="button" id="uNo">Cancel</button><button class="btn primary" type="button" id="uYes">Unlock</button></div>`, (b) => {
      const go = async () => {
        try { await api('walletpassphrase', $('#upw', b).value, Number($('#utime', b).value)); closeModal(); refreshStatus(); resolve(true); }
        catch (e) { fail(e); }
      };
      $('#uYes', b).onclick = go;
      $('#upw', b).addEventListener('keydown', (e) => { if (e.key === 'Enter') go(); });
      $('#uNo', b).onclick = () => { closeModal(); resolve(false); };
    });
  });
}

// ---------------------------------------------------------------- status
async function refreshStatus() {
  try {
    const [info, w, model] = await Promise.all([api('getinfo'), api('getwalletinfo'), api('getmodelstatus')]);
    S.info = info; S.wallet = w; S.model = model;
    $('#topBalance').textContent = amt(w.balance);
    const ww = WS.list.find((x) => x.id === walletInUse());
    $('.top-balance .label').textContent = ww && !ww.default ? ww.name : 'Balance';
    const net = { main: 'MAINNET', test: 'TESTNET', regtest: 'REGTEST' }[info.network] || String(info.network).toUpperCase();
    $('#netBadge').textContent = net;
    $('#netBadge').className = 'badge ' + (info.network === 'main' ? 'ok' : 'warn');
    $('#netBadge').title = info.network === 'main' ? 'Vyrion mainnet' : 'Test network: coins have no value';
    const c = info.connections;
    $('#sbConn').innerHTML = `<span class="${c > 0 ? 'ok' : 'warn'}">●</span> ${c} peer${c === 1 ? '' : 's'}`;
    $('#sbEpoch').innerHTML = info.syncing ? `<span class="warn">syncing</span> ${info.blocks} / ${info.headers}` : `block <span class="mono">${info.blocks}</span>`;
    $('#sbRole').textContent = 'difficulty ' + fmtDiff(info.difficulty);
    $('#sbModel').innerHTML = `model <span class="${model.ok ? 'ok' : 'bad'}">${model.ok ? 'ready' : 'offline'}</span>`;
    S.update = info.update_state || '';
    const UPD = { up_to_date: ['up to date', 'You have the latest version'], available: ['update ' + (info.update_latest || ''), 'A new version is available: click to update'],
      required: ['update required', 'Vyrion ' + (info.update_latest || '') + ' is required by the network: click to update'],
      halted: ['update to continue', 'Mining and sending are paused until you update to ' + (info.update_latest || '')],
      checking: ['', 'Checking for updates…'], error: ['', 'Could not check for updates'], disabled: ['', 'Update checks are off (updatecheck=0)'] };
    const [ut, utitle] = UPD[S.update] || ['', ''];
    const sv = $('#sbVersion');
    sv.className = 'sb-ver ' + esc(S.update);
    sv.innerHTML = `<span class="dot"></span>v${esc(info.version)}${ut ? ' · ' + esc(ut) : ''}`;
    sv.title = utitle || 'Software version';
    const lockTxt = !w.encrypted ? 'not encrypted' : (w.locked ? 'locked' : 'unlocked');
    $('#sbLock').innerHTML = `wallet <span class="${!w.encrypted ? 'warn' : w.locked ? 'ok' : 'warn'}">${lockTxt}</span>`;
    $('#lockBtn').innerHTML = lockIcon(w);
    $('#lockBtn').title = !w.encrypted ? 'Wallet is not encrypted — click to encrypt' : w.locked ? 'Locked — click to unlock' : 'Unlocked — click to lock';
  } catch (e) { $('#sbConn').innerHTML = '<span class="bad">● daemon not responding</span>'; }
}
function lockIcon(w) {
  const color = !w.encrypted ? '#FFC266' : w.locked ? '#4ADE9B' : '#FFC266';
  const shackle = w.locked || !w.encrypted ? 'M8 11V8a4 4 0 0 1 8 0v3' : 'M8 11V8a4 4 0 0 1 7.5-2';
  return `<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="${color}" stroke-width="2" stroke-linecap="round" aria-hidden="true"><rect x="5" y="11" width="14" height="10" rx="2"></rect><path d="${shackle}"></path></svg>`;
}
$('#lockBtn').addEventListener('click', async () => {
  const w = S.wallet || await api('getwalletinfo');
  if (!w.encrypted) return encryptDialog();
  if (w.locked) await ensureUnlocked();
  else { await api('walletlock'); toast('Wallet locked'); }
  refreshStatus();
});

// ---------------------------------------------------------------- router
const views = {};
let current = '';
async function route() {
  const name = (location.hash || '#overview').slice(1).split('/')[0];
  const fn = views[name] || views.overview;
  current = name;
  document.querySelectorAll('.sidebar a').forEach((a) => a.classList.toggle('active', a.dataset.view === name));
  try { await fn(); } catch (e) { view.innerHTML = `<div class="empty">${esc(e.message)}</div>`; }
  if (name !== 'wallets') walletBanner();
  view.focus({ preventScroll: true });
}
window.addEventListener('hashchange', route);

// Delegated clicks: <button data-act="name" data-x="...">
const acts = {};
view.addEventListener('click', (e) => {
  const el = e.target.closest('[data-act]');
  if (el && acts[el.dataset.act]) { e.preventDefault(); acts[el.dataset.act](el, e); }
});

// ---------------------------------------------------------------- wallets
async function loadWallets() {
  try {
    const r = await fetch('/ui/api', { method: 'POST', credentials: 'same-origin', headers: { 'Content-Type': 'application/json', 'X-Vyrion': '1' },
      body: JSON.stringify({ method: 'listwallets', params: [] }) }).then((x) => x.json());
    if (r.error || !r.result) return;
    WS.list = r.result.wallets || [];
    WS.methods = new Set(r.result.wallet_methods || []);
  } catch (e) { return; }
  if (!WS.list.some((x) => x.id === WS.active && x.open)) setActiveWallet('default', true);
  const sel = $('#walletPick');
  if (!sel) return;
  sel.innerHTML = WS.list.map((x) => `<option value="${esc(x.id)}" ${x.id === WS.active ? 'selected' : ''} ${x.open ? '' : 'disabled'}>${esc(x.name)}${x.open ? '' : ' (not open)'}</option>`).join('')
    + '<option value="__manage">Manage wallets…</option>';
  sel.parentElement.hidden = false;
}
function setActiveWallet(id, quiet) {
  WS.active = id;
  try { localStorage.setItem('vy.wallet', id); } catch (e) { /* private mode */ }
  if (quiet) return;
  const sel = $('#walletPick');
  if (sel) sel.value = id;
  refreshStatus();
  if (!WALLET_VIEWS.has(pageName())) location.hash = '#overview'; else route();
}
$('#walletPick')?.addEventListener('change', (e) => {
  if (e.target.value === '__manage') { e.target.value = WS.active; location.hash = '#wallets'; return; }
  setActiveWallet(e.target.value);
});
function walletBanner() {
  const ww = WS.list.find((x) => x.id === walletInUse());
  if (!ww || ww.default) return;
  view.insertAdjacentHTML('afterbegin', `<div class="card tight wallet-banner"><span class="pill">${esc(ww.name)}</span>
    <span class="small muted">You are using this wallet, not the default one. AI agents, mining and the node's identity always use the default wallet.</span>
    <span class="spacer"></span><button class="btn small" data-act="wdefault" type="button">Back to default</button></div>`);
}
views.wallets = async () => {
  await loadWallets();
  const rows = WS.list.map((x) => {
    const b = x.balances || {};
    const status = x.error ? `<span class="pill bad" title="${esc(x.error)}">not open</span>` : x.encrypted ? (x.locked ? '<span class="pill ok">locked</span>' : '<span class="pill warn">unlocked</span>') : '<span class="pill warn">not encrypted</span>';
    return `<tr><td><b>${esc(x.name)}</b>${x.default ? ' <span class="pill">default</span>' : ''}${x.id === WS.active ? ' <span class="pill ok">in use</span>' : ''}
        <div class="small muted mono" style="word-break:break-all">${esc(x.path)}</div>${x.error ? `<div class="small bad">${esc(x.error)}</div>` : ''}</td>
      <td class="mono">${x.open ? esc(amt(b.spendable || '0')) : '—'}${x.open && Number(b.immature_units) ? `<div class="small muted">+ ${esc(amt(b.immature))} maturing</div>` : ''}</td>
      <td class="addr small">${x.address ? esc(short(x.address, 10)) : '—'}</td><td>${status}</td>
      <td class="row end" style="gap:6px">${x.open && x.id !== WS.active ? `<button class="btn small primary" data-act="wuse" data-id="${esc(x.id)}" type="button">Use</button>` : ''}
        ${x.error ? `<button class="btn small" data-act="wretry" data-id="${esc(x.id)}" type="button">Try again</button>` : ''}
        ${!x.default ? `<button class="btn small" data-act="wclose" data-id="${esc(x.id)}" type="button">Remove</button>` : ''}</td></tr>`;
  }).join('');
  view.innerHTML = `<h1>Wallets</h1><p class="sub">Keep your default wallet and open other wallet files next to it (for example a mining or liquidity wallet from another data folder), then switch between them in the sidebar. AI agents, mining and the node's identity always use the default wallet.</p>
    <div class="card"><table><thead><tr><th>Wallet</th><th>Spendable</th><th>Address</th><th>Status</th><th></th></tr></thead><tbody>${rows}</tbody></table></div>
    <div class="grid cols-2" style="margin-top:16px">
      <div class="card"><h2>Open a wallet file</h2>
        <p class="muted small">The full path of a <span class="mono">wallet.dat</span> (any name works, e.g. a backup copy), or of the data folder it's in, e.g. <span class="mono">E:\\vyrion-mining</span>. If a Vyrion node is running with that folder, stop it first: one wallet file must not be used by two programs at once. While the wallet is open here, a node can't start on that folder.</p>
        <label for="wPath">Wallet file or folder</label><input id="wPath" type="text" class="mono" placeholder="E:\\vyrion-mining\\wallet.dat">
        <label for="wName">Name (optional)</label><input id="wName" type="text" placeholder="Mining wallet">
        <div class="row end" style="margin-top:12px"><button class="btn primary" data-act="wopen" type="button">Open wallet</button></div></div>
      <div class="card"><h2>Create a new wallet</h2>
        <p class="muted small">Makes a new wallet in this node's data folder (<span class="mono">wallets\\&lt;name&gt;</span>). Back it up from Settings while it is selected.</p>
        <label for="wNew">Name</label><input id="wNew" type="text" placeholder="Hive wallet">
        <div class="row end" style="margin-top:12px"><button class="btn primary" data-act="wcreate" type="button">Create wallet</button></div></div>
    </div>`;
};
acts.wuse = (el) => setActiveWallet(el.dataset.id);
acts.wdefault = () => setActiveWallet('default');
acts.wretry = async (el) => { try { await api('retrywallet', el.dataset.id); toast('Wallet opened'); } catch (e) { fail(e); } views.wallets(); };
acts.wclose = async (el) => {
  const x = WS.list.find((y) => y.id === el.dataset.id);
  if (!await confirmBox('Remove wallet', `<p>Close <b>${esc(x ? x.name : '')}</b> and remove it from this list? The wallet file itself is not deleted.</p>`, 'Remove')) return;
  try { await api('unloadwallet', el.dataset.id); if (WS.active === el.dataset.id) setActiveWallet('default', true); toast('Wallet removed from the list'); } catch (e) { fail(e); }
  views.wallets(); loadWallets();
};
acts.wopen = async () => {
  try { const r = await api('loadwallet', $('#wPath').value, $('#wName').value); toast('Wallet opened'); await loadWallets(); setActiveWallet(r.id); location.hash = '#overview'; }
  catch (e) { fail(e); }
};
acts.wcreate = async () => {
  try { const r = await api('createwallet', $('#wNew').value); toast('Wallet created: back it up from Settings'); await loadWallets(); setActiveWallet(r.id); location.hash = '#settings'; }
  catch (e) { fail(e); }
};

// ---------------------------------------------------------------- overview
views.overview = async () => {
  const [w, txs, bc, mi, up] = await Promise.all([api('getwalletinfo'), api('listtransactions', 8), api('getblockchaininfo'), api('getmininginfo'), api('getupdateinfo').catch(() => ({}))]);
  const testnet = bc.chain !== 'main';
  view.innerHTML = `
    <h1>Overview</h1>
    ${updateBanner(up)}
    <div id="inboxSlot"></div>
    ${testnet ? `<div class="banner" style="margin-bottom:16px"><div><b>${bc.chain === 'regtest' ? 'Regtest' : 'Testnet'}.</b> Coins on this network have no value. Mine some to try the wallet: every block pays the finder.</div>
      <span class="spacer"></span><a class="btn small" href="#mining">Start mining</a></div>` : ''}
    ${!w.encrypted ? `<div class="banner info" style="margin-bottom:16px"><b>Protect your wallet.</b> Encrypt it with a passphrase so nobody with access to this computer can spend your coins.
      <span class="spacer"></span><button class="btn small" data-act="encrypt">Encrypt wallet</button></div>` : ''}
    ${bc.initialblockdownload ? `<div class="banner info" style="margin-bottom:16px"><span class="spin"></span> Syncing with the network: block ${bc.blocks} of ${bc.headers}. Balances update as blocks arrive.</div>` : ''}
    <div class="grid cols-4">
      <div class="card stat"><div class="k">Spendable</div><div class="v">${esc(amt(w.balance))} <small>VYRN</small></div></div>
      <div class="card stat"><div class="k">Mining rewards maturing</div><div class="v">${esc(amt(w.immature_balance))} <small>VYRN</small></div></div>
      <div class="card stat"><div class="k">Incoming (unconfirmed)</div><div class="v">${esc(amt(w.unconfirmed_balance))} <small>VYRN</small></div></div>
      <div class="card stat"><div class="k">Block height</div><div class="v">${bc.blocks}</div><div class="small muted" style="margin-top:4px">${mi.generate ? '<span class="ok">● mining</span>' : 'difficulty ' + esc(fmtDiff(bc.difficulty))}</div></div>
    </div>
    <div class="grid cols-2" style="margin-top:16px">
      <div class="card"><div class="row"><h2>Recent transactions</h2><span class="spacer"></span><a href="#transactions" class="small">View all</a></div>${txTable(txs, true)}</div>
      <div class="card"><h2>Quick actions</h2>
        <div class="grid cols-2">
          <a class="btn" href="#send">Send VYRN</a><a class="btn" href="#receive">Receive</a>
          <a class="btn" href="#mining">Mining</a><a class="btn" href="#explorer">Block explorer</a>
          <a class="btn" href="#agents">AI agents</a><a class="btn" href="#chat">Chat with an agent</a>
        </div>
        <h3 style="margin-top:18px">Your address</h3>
        <div class="row"><span class="addr">${esc(w.default_address)}</span><button class="btn small" data-act="copy" data-text="${esc(w.default_address)}">Copy</button></div>
        <div class="kv small" style="margin-top:14px"><span class="k">Supply mined</span><span class="mono">${esc(bc.supply.minted)} / 21,000,000</span>
          <span class="k">Block reward</span><span class="mono">${esc(bc.emission.block_subsidy)} VYRN</span>
          <span class="k">Next halving</span><span>block ${bc.emission.next_halving_height}</span></div>
      </div>
    </div>`;
};
acts.copy = (el) => copy(el.dataset.text);
window.addEventListener('hashchange', () => setTimeout(() => { if (typeof refreshInbox === 'function' && $('#inboxSlot')) refreshInbox(); }, 300));
acts.encrypt = () => encryptDialog();

// ---------------------------------------------------------------- software updates
function updateBanner(u) {
  if (!u || !u.state) return '';
  const btn = '<span class="spacer"></span><a class="btn small" href="#settings/update">' + (u.can_install ? 'Update now' : 'How to update') + '</a>';
  if (u.state === 'halted') return `<div class="banner bad" style="margin-bottom:16px"><div><b>Update required to continue.</b> The network switched to new rules that need Vyrion ${esc(u.latest)}. Mining and sending are paused until you update; your coins and wallet are safe.</div>${btn}</div>`;
  if (u.state === 'required') return `<div class="banner" style="margin-bottom:16px"><div><b>Required update: Vyrion ${esc(u.latest)}.</b> New network rules start at block ${u.required_height} (in ${u.blocks_left} block${u.blocks_left === 1 ? '' : 's'}, about ${fmtMins(u.blocks_left)}). Update before then, or mining and sending will pause.</div>${btn}</div>`;
  if (u.state === 'available') return `<div class="banner info" style="margin-bottom:16px"><div><b>Vyrion ${esc(u.latest)} is available.</b> ${esc(firstLine(u.notes))} Optional: it does not change network rules.</div>${btn}</div>`;
  return '';
}
function firstLine(t) { t = String(t || '').split('\n')[0]; return t.length > 140 ? t.slice(0, 140) + '…' : t; }
function fmtMins(blocks) { const m = Math.max(0, blocks || 0); return m < 90 ? m + ' min' : m < 2880 ? Math.round(m / 60) + ' hours' : Math.round(m / 1440) + ' days'; } // 60-second blocks

function updateCard(u) {
  const STATE = { up_to_date: 'Up to date', available: 'Update available', required: 'Required update', halted: 'Update required to continue', checking: 'Checking…', error: 'Could not check', disabled: 'Checks turned off' };
  const kind = u.build_kind === 'release' ? 'Release build (installer)' : 'Built from source';
  let body = `<div class="kv" style="margin-bottom:12px">
    <span class="k">Installed</span><span class="mono">v${esc(u.current)}</span>
    <span class="k">Latest</span><span class="mono">${u.latest ? 'v' + esc(u.latest) : '—'}</span>
    <span class="k">Status</span><span class="upd-state ${esc(u.state)}">${esc(STATE[u.state] || u.state)}</span>
    ${u.state === 'required' ? `<span class="k">Deadline</span><span>block ${u.required_height} (${u.blocks_left} left, ~${fmtMins(u.blocks_left)})</span>` : ''}
    <span class="k">This node</span><span>${esc(kind)} · ${esc(u.platform)}</span>
    <span class="k">Last checked</span><span>${u.checked ? esc(ago(u.checked)) : 'not yet'}</span></div>`;
  if (u.state === 'halted') body += '<p class="bad small">Mining and sending are paused because the network now uses rules this version does not know. Updating fixes it; your wallet and coins are not affected.</p>';
  if (u.state === 'required') body += '<p class="warn small">This update changes network (consensus) rules. Nodes that have not updated by the deadline pause mining and sending until they do.</p>';
  if (u.state === 'available') body += '<p class="muted small">Optional update: it does not change network rules, so you can install it whenever it suits you.</p>';
  if (u.notes && u.state !== 'up_to_date') body += `<h3>What's new in ${esc(u.latest)}</h3><div class="notes"></div>`;
  if (u.error) body += `<p class="small bad" style="margin-top:10px">${esc(u.error)}</p>`;
  if (u.installing) body += `<p class="small" style="margin-top:10px"><span class="spin"></span> ${esc(u.installing)}…</p>`;
  if (u.instructions && u.state !== 'up_to_date') body += `<pre class="instr"></pre>`;
  body += `<div class="row" style="margin-top:14px"><button class="btn" data-act="updcheck">Check now</button>
    ${u.can_install && !u.installing ? `<button class="btn primary" data-act="updinstall">Install v${esc(u.latest)}</button>` : ''}</div>
    <p class="small dim" style="margin-top:12px">Updates are signed by the Vyrion developers and verified before install. Your wallet, agents and blockchain data stay in your data folder and are backed up first; the previous version is kept (<span class="mono">vyriond -rollback</span>). Releases: <span class="mono">github.com/${esc(u.repo || 'VyrionNet/Vyrion')}</span>.</p>`;
  return body;
}
function fillUpdateCard(el, u) {
  el.innerHTML = '<h2 id="update">Software update</h2>' + updateCard(u);
  const n = $('.notes', el); if (n) n.textContent = u.notes;
  const i = $('.instr', el); if (i) i.textContent = u.instructions;
}
acts.updcheck = async (el) => {
  busy(el, true);
  try { const u = await api('checkupdate'); fillUpdateCard($('#updCard'), u); refreshStatus(); if (u.state === 'up_to_date') toast('You have the latest version'); }
  catch (e) { fail(e); route(); }
};
acts.updinstall = async () => {
  const u = await api('getupdateinfo');
  const ok = await confirmBox(`Install Vyrion ${u.latest}?`, `<p>The update is downloaded, its signature and checksum are verified, and your wallet is backed up. Then the node restarts on the new version; this page reconnects by itself in under a minute.</p>
    <p class="small muted">Nothing in your data folder is deleted. If something goes wrong, the previous version is kept and can be restored with <span class="mono">vyriond -rollback</span>.</p>`, 'Install and restart');
  if (!ok) return;
  try { await api('installupdate'); } catch (e) { return fail(e); }
  const from = u.current, to = u.latest;
  modal('Updating Vyrion', `<p><span class="spin"></span> <span id="updStep">Starting…</span></p><p class="small muted">Keep this window open. Your wallet and coins are safe during the update.</p>`);
  const t0 = Date.now();
  const tick = async () => {
    if (Date.now() - t0 > 5 * 60 * 1000) { closeModal(); toast('The update is taking long. Check the node log, or start it again with vyrion-start.', true); return; }
    try {
      const info = await api('getinfo');
      if (info.version === to) { closeModal(); toast(`Updated to Vyrion ${to}`); await refreshStatus(); route(); return; }
      const st = await api('getupdateinfo');
      if (st.error && !st.installing) { closeModal(); toast(st.error, true); route(); return; }
      const s = $('#updStep'); if (s) s.textContent = st.installing ? st.installing[0].toUpperCase() + st.installing.slice(1) + '…' : `Restarting on ${to}…`;
    } catch (e) { const s = $('#updStep'); if (s) s.textContent = `Restarting on ${to}… (was ${from})`; }
    setTimeout(tick, 1500);
  };
  setTimeout(tick, 800);
};

const TXKIND = { receive: 'Received', send: 'Sent', self: 'To yourself', generate: 'Mined', immature: 'Mined (maturing)', agent: 'Agent registry', lock: 'Hash lock (sent)', 'lock-incoming': 'Hash lock (claimable by you)', 'lock-claim': 'Hash lock claimed', 'lock-refund': 'Hash lock refunded' };
function txTable(txs, compact) {
  if (!txs.length) return '<div class="empty">No transactions yet.</div>';
  return `<table><thead><tr><th></th><th>Date</th><th>Type</th><th>Label / address</th><th style="text-align:right">Amount</th></tr></thead><tbody>
    ${txs.map((t) => `<tr class="clickable" data-act="txdetail" data-id="${esc(t.txid)}">
      <td>${confBadge(t)}</td><td class="small">${esc(fmtTime(t.time))}</td><td>${esc(TXKIND[t.category] || t.category)}</td>
      <td>${t.tx_label || t.label ? esc(t.tx_label || t.label) : `<span class="addr">${esc(short(t.address, compact ? 8 : 16))}</span>`}</td>
      <td style="text-align:right" class="${t.net.startsWith('+') ? 'amt-pos' : 'amt-neg'}">${esc(t.net)}</td></tr>`).join('')}
    </tbody></table>`;
}

// ---------------------------------------------------------------- send
views.send = async () => {
  const [w, book, fee] = await Promise.all([api('getwalletinfo'), api('listaddressbook'), api('getfeeinfo').catch(() => null)]);
  S.fee = fee;
  view.innerHTML = `
    <h1>Send</h1><p class="sub">Available: <b class="mono">${esc(w.balance)} VYRN</b> · network fee about <b class="mono">${esc(fee ? fee.transfer_fee : '0.00002')} VYRN</b>
      <span class="dim">(market rate ${esc(fee ? fee.wallet_rate : '')} VYRN/kB${fee && fee.automatic ? ', automatic' : ''})</span></p>
    <div class="card" style="max-width:720px">
      <label for="sTo">Pay to</label>
      <div class="row"><input id="sTo" type="text" placeholder="Vyrion address (${S.info && S.info.network === 'main' ? 'V…' : 't…'})" list="bookList" style="flex:1" autocomplete="off">
        <button class="btn" data-act="pickbook" type="button">Address book</button></div>
      <datalist id="bookList">${book.map((b) => `<option value="${esc(b.address)}">${esc(b.label)}</option>`).join('')}</datalist>
      <div id="sToInfo" class="small muted" style="margin-top:6px"></div>
      <label for="sLabel">Label <span class="dim">(saved to your address book)</span></label>
      <input id="sLabel" type="text" placeholder="e.g. Alice">
      <label for="sAmt">Amount</label>
      <div class="row"><input id="sAmt" type="text" inputmode="decimal" placeholder="0.00" style="flex:1"><span class="muted">VYRN</span><button class="btn small" data-act="sendmax" type="button">Max</button></div>
      <label for="sMemo">Memo <span class="dim">(optional, up to 64 characters, public on the blockchain)</span></label>
      <input id="sMemo" type="text" maxlength="64">
      <div class="row end" style="margin-top:18px"><button class="btn" data-act="sendclear" type="button">Clear</button><button class="btn primary" data-act="sendgo" type="button">Send</button></div>
    </div>`;
  $('#sTo').addEventListener('change', checkSendAddr);
  $('#sTo').addEventListener('blur', checkSendAddr);
};
async function checkSendAddr() {
  const v = $('#sTo').value.trim(), info = $('#sToInfo');
  if (!v) { info.textContent = ''; return; }
  const r = await api('validateaddress', v).catch(() => null);
  if (!r || !r.isvalid) { info.innerHTML = `<span class="bad">Invalid address${r && r.error ? ': ' + esc(r.error) : ''}</span>`; return; }
  info.innerHTML = r.ismine ? '<span class="warn">This is one of your own addresses.</span>' : `<span class="ok">Valid address</span>${r.label ? ' · ' + esc(r.label) : ''}`;
  if (r.label && !$('#sLabel').value) $('#sLabel').value = r.label;
}
acts.sendmax = async () => {
  const [w, fee] = await Promise.all([api('getwalletinfo'), api('getfeeinfo')]);
  const max = BigInt(w.balance_units) - BigInt(Math.ceil(Number(fee.transfer_fee) * 1e8) + 1000); // room for the memo
  $('#sAmt').value = max > 0n ? fmtUnits(max) : '0';
};
acts.sendclear = () => views.send();
acts.pickbook = async () => {
  const book = await api('listaddressbook');
  modal('Choose a recipient', book.length ? `<table><tbody>${book.map((b) => `<tr class="clickable" data-pick="${esc(b.address)}" data-label="${esc(b.label)}"><td>${esc(b.label || '(no label)')}</td><td class="addr">${esc(short(b.address, 12))}</td></tr>`).join('')}</tbody></table>`
    : '<div class="empty">Your address book is empty.</div>', (b) => {
    b.addEventListener('click', (e) => {
      const tr = e.target.closest('[data-pick]');
      if (!tr) return;
      $('#sTo').value = tr.dataset.pick; $('#sLabel').value = tr.dataset.label; closeModal(); checkSendAddr();
    });
  });
};
acts.sendgo = async (el) => {
  const to = $('#sTo').value.trim(), amt = $('#sAmt').value.trim(), label = $('#sLabel').value.trim(), memo = $('#sMemo').value;
  if (!to || !amt) return toast('Enter an address and an amount', true);
  const v = await api('validateaddress', to);
  if (!v.isvalid) return toast('That address is not valid', true);
  const ok = await confirmBox('Confirm send', `<div class="kv"><span class="k">To</span><span class="addr">${esc(v.address)}</span>
      ${label ? `<span class="k">Label</span><span>${esc(label)}</span>` : ''}
      <span class="k">Amount</span><span class="mono">${esc(amt)} VYRN</span><span class="k">Network fee</span><span class="mono">≈ ${esc(S.fee ? S.fee.transfer_fee : '0.00002')} VYRN</span>
      ${memo ? `<span class="k">Memo</span><span>${esc(memo)}</span>` : ''}</div>
      <p class="muted small" style="margin-top:14px">Transfers cannot be reversed. Blocks come about once a minute.</p>`, 'Send');
  if (!ok || !(await ensureUnlocked())) return;
  busy(el, true);
  try {
    const tx = await api('sendtoaddress', to, amt, memo);
    if (label) await api('addaddressbook', v.address, label).catch(() => { });
    const id = typeof tx === 'string' ? tx : tx.txid;
    toast(`Sent ${amt} VYRN · ${short(id, 8)} · confirms in the next block`);
    refreshStatus(); views.send();
  } catch (e) { fail(e); }
  busy(el, false);
};

// ---------------------------------------------------------------- receive
views.receive = async () => {
  const addrs = await api('listaddresses');
  view.innerHTML = `
    <h1>Receive</h1><p class="sub">Use a new labelled address for each payer so you can tell payments apart. All addresses belong to this wallet.</p>
    <div class="grid cols-2">
      <div class="card">
        <h2>Request a payment</h2>
        <label for="rLabel">Label</label><input id="rLabel" type="text" placeholder="e.g. Invoice 42">
        <label for="rAmt">Amount <span class="dim">(optional)</span></label><input id="rAmt" type="text" inputmode="decimal" placeholder="0.00">
        <div class="row end" style="margin-top:16px"><button class="btn primary" data-act="newaddr" type="button">Create payment request</button></div>
      </div>
      <div class="card" id="qrPanel"><h2>QR code</h2><div class="muted">Select an address below.</div></div>
    </div>
    <div class="card" style="margin-top:16px"><div class="row" style="justify-content:space-between;align-items:center;gap:10px;flex-wrap:wrap;margin-bottom:6px"><h2 style="margin:0">Your receiving addresses</h2>
      <div class="row" style="gap:8px;flex-wrap:wrap"><button class="btn small" data-act="addaddr" type="button">+ New address</button>${S.wallet && S.wallet.quantum_from_block ? '<button class="btn small" data-act="addaddr" data-q="1" type="button">+ New quantum-ready address</button>' : ''}</div></div>
      <table><thead><tr><th>Label</th><th>Address</th><th style="text-align:right">Balance</th><th></th></tr></thead><tbody>
      ${addrs.map((a) => `<tr><td>${esc(a.label || '(no label)')}</td><td class="addr">${esc(a.address)}</td><td style="text-align:right" class="mono">${esc(a.balance)}</td>
        <td style="white-space:nowrap;text-align:right"><button class="btn small" data-act="qr" data-addr="${esc(a.address)}" data-label="${esc(a.label)}">QR</button>
        <button class="btn small" data-act="copy" data-text="${esc(a.address)}">Copy</button>
        <button class="btn small" data-act="relabel" data-addr="${esc(a.address)}" data-label="${esc(a.label)}">Label</button></td></tr>`).join('')}
      </tbody></table></div>
    ${quantumCard(addrs, S.wallet || {})}`;
  const next = S.qrNext; S.qrNext = null; // a just-created address shows first
  if (next) await showQR(next.addr, next.label, next.amount);
  else if (addrs.length) await showQR(addrs[0].address, addrs[0].label, '');
};

// Quantum-ready twins: same key + an SLH-DSA key (NIST FIPS 205) committed in the address.
function quantumCard(addrs, w) {
  const from = w.quantum_from_block || 0, active = !!w.quantum_active;
  if (!from) return '';
  const height = (S.info && S.info.blocks) || 0;
  const status = active ? '<span class="pill ok">active</span>' : `<span class="pill warn">from block ${from.toLocaleString()}</span>`;
  return `<div class="card" style="margin-top:16px"><h2>Quantum-ready addresses ${status}</h2>
    <p class="small muted" style="margin-top:0">Each address has a quantum-ready twin: the same key plus a quantum-safe SLH-DSA key (NIST FIPS 205) locked into the address. Your recovery phrase covers both. ${active ? 'You can receive on and spend from them now.' : `You can receive on them now; spending from them starts at block ${from.toLocaleString()} (now ${height.toLocaleString()}).`} With both keys signing (below), coins on these addresses stay safe even against quantum computers; if the network switches that on for everyone, coins on regular addresses should be moved here first.</p>
    <table><thead><tr><th>Label</th><th>Quantum-ready address</th><th style="text-align:right">Balance</th><th></th></tr></thead><tbody>
    ${addrs.map((a) => `<tr><td>${esc(a.label || '(no label)')}</td>${a.quantum_address
      ? `<td class="addr">${esc(a.quantum_address)}</td><td style="text-align:right" class="mono">${esc(a.quantum_balance || '0')}</td>
         <td style="white-space:nowrap;text-align:right"><button class="btn small" data-act="qr" data-addr="${esc(a.quantum_address)}" data-label="${esc((a.label || 'Address') + ' (quantum-ready)')}">QR</button>
         <button class="btn small" data-act="copy" data-text="${esc(a.quantum_address)}">Copy</button></td>`
      : `<td class="muted small">not created yet</td><td></td><td style="text-align:right"><button class="btn small" data-act="qcreate" data-index="${a.index}" type="button">Create</button></td>`}</tr>`).join('')}
    </tbody></table>
    <div class="row end" style="margin-top:12px;gap:10px;align-items:center">${active ? '' : `<span class="small muted">Moving coins opens at block ${from.toLocaleString()}</span>`}
      <button class="btn primary" data-act="qmove" type="button" ${active ? '' : 'disabled'}>Move my coins to quantum-ready addresses</button></div>
    ${dualSection(w, height)}</div>`;
}
// Quantum stage 2: optional second (SLH-DSA) signature, required once the switch is set.
function dualSection(w, height) {
  const from = w.dual_sig_from_block || 0;
  if (!from) return '';
  const req = w.dual_sig_required_from || 0, on = !!w.dual_sign_setting;
  let note;
  if (req && height + 1 >= req) note = `<b>Required now</b>: since block ${req.toLocaleString()} every spend from a quantum-ready address carries both signatures. Your wallet does this automatically.`;
  else if (req) note = `The network switched on full quantum protection: from block ${req.toLocaleString()} both signatures are required (your wallet adds them automatically ${dualMarginNote()}).`;
  else if (!w.dual_sig_active) note = `Available from block ${from.toLocaleString()} (now ${height.toLocaleString()}).`;
  else note = 'Available now. Not required yet: if quantum computers become a real threat, the network can switch it on for everyone.';
  return `<div style="margin-top:16px;padding-top:14px;border-top:1px solid var(--line)">
    <div class="row" style="align-items:center;gap:12px;flex-wrap:wrap"><div style="flex:1;min-width:240px"><b>Sign with both keys</b> <span class="pill ${w.dual_sign_now ? 'ok' : ''}">${w.dual_sign_now ? 'on' : 'off'}</span>
      <div class="small muted" style="margin-top:4px">Spends from quantum-ready addresses carry the Ed25519 signature and the quantum-safe SLH-DSA signature, so they stay safe even if Ed25519 is broken. Each such spend is about 8 KB, so its fee is higher (about 0.0008 VYRN at the normal rate). ${note}</div></div>
      ${req ? '' : `<button class="btn small" type="button" data-act="qdual" data-on="${on ? '0' : '1'}">${on ? 'Turn off' : 'Turn on'}</button>`}</div></div>`;
}
function dualMarginNote() { return 'shortly before then'; }
acts.qdual = async (el) => {
  try { await api('setdualsign', el.dataset.on === '1'); toast(el.dataset.on === '1' ? 'Both keys will sign your quantum-ready spends' : 'Quantum-ready spends sign with Ed25519 only (until the network requires both)'); } catch (e) { return fail(e); }
  try { S.wallet = await api('getwalletinfo'); } catch (e) { /* refreshed on the next status */ }
  route();
};
acts.qcreate = async (el) => {
  if (S.wallet && S.wallet.locked && !(await ensureUnlocked())) return;
  try { await api('getquantumaddress', Number(el.dataset.index)); toast('Quantum-ready address created'); route(); } catch (e) { fail(e); }
};
acts.qmove = async () => {
  if (S.wallet && S.wallet.locked && !(await ensureUnlocked())) return;
  let plan;
  try { plan = await api('movetoquantum', true); } catch (e) { return fail(e); }
  if (!plan.length) return toast('Nothing to move: no spendable coins on regular addresses');
  const rows = plan.map((m) => `<tr><td class="addr small">${esc(short(m.from, 10))}</td><td class="addr small">${esc(m.to ? short(m.to, 10) : '')}</td><td class="mono">${esc(m.amount || '')}</td><td class="mono small">${esc(m.fee || m.error || '')}</td></tr>`).join('');
  if (!await confirmBox('Move to quantum-ready addresses', `<p>Each regular address sends its spendable coins to its own quantum-ready twin (same wallet, same recovery phrase), one transaction each:</p>
    <table><thead><tr><th>From</th><th>To</th><th>Amount</th><th>Fee</th></tr></thead><tbody>${rows}</tbody></table>
    <p class="small muted">Immature mining rewards stay where they are until they mature; run this again later for those.</p>`, 'Move coins')) return;
  try {
    const done = await api('movetoquantum', false);
    const bad = done.filter((m) => m.error);
    toast(bad.length ? `Moved ${done.length - bad.length} of ${done.length}: ${bad[0].error}` : `Moved coins from ${done.length} address${done.length === 1 ? '' : 'es'}`);
  } catch (e) { fail(e); }
  route();
};
async function showQR(addr, label, amount) {
  const r = await api('getaddressqr', addr, amount || '');
  $('#qrPanel').innerHTML = `<h2>QR code</h2><div class="row" style="align-items:flex-start;gap:18px">
    <div class="qr">${r.svg}</div>
    <div style="flex:1;min-width:200px"><div class="muted small">${esc(label || 'Address')}${amount ? ' · ' + esc(amount) + ' VYRN' : ''}</div>
    <div class="addr" style="margin:6px 0 12px">${esc(r.text)}</div>
    <button class="btn small" data-act="copy" data-text="${esc(r.text)}">Copy ${amount ? 'request' : 'address'}</button></div></div>`;
}
acts.qr = (el) => showQR(el.dataset.addr, el.dataset.label, '');
acts.newaddr = async () => {
  const label = $('#rLabel').value.trim(), amt = $('#rAmt').value.trim();
  if (S.wallet && S.wallet.locked && !(await ensureUnlocked())) return;
  try { const a = await api('getnewaddress', label); S.qrNext = { addr: a, label, amount: amt }; await views.receive(); toast('New address created'); } catch (e) { fail(e); }
};
// New receiving address straight from the list (no payment request needed).
acts.addaddr = async (el) => {
  const q = el.dataset.q === '1';
  if (S.wallet && S.wallet.locked && !(await ensureUnlocked())) return;
  modal(q ? 'New quantum-ready address' : 'New address', `<p class="small muted" style="margin-top:0">${q
    ? 'A new address of this wallet together with its quantum-ready twin (same key plus a quantum-safe SLH-DSA key). Both are covered by your recovery phrase.'
    : 'A new receiving address of this wallet, covered by your recovery phrase. Using a new one per payer lets you tell payments apart.'}</p>
    <label for="naL">Label <span class="dim">(optional)</span></label><input id="naL" type="text" placeholder="e.g. Exchange deposits">
    <div class="row end" style="margin-top:16px"><button class="btn" id="naC" type="button">Cancel</button><button class="btn primary" id="naS" type="button">Create</button></div>`, (b) => {
    $('#naC', b).onclick = closeModal;
    const go = async () => {
      const btn = $('#naS', b); if (btn.disabled) return; busy(btn, true);
      const label = $('#naL', b).value.trim();
      try {
        const addr = await api('getnewaddress', label);
        let show = addr, showLabel = label || 'New address';
        if (q) {
          const a = (await api('listaddresses')).find((x) => x.address === addr);
          if (!a) throw new Error('the new address was not found');
          const qa = await api('getquantumaddress', a.index);
          show = typeof qa === 'string' ? qa : (qa.quantum_address || addr);
          showLabel += ' (quantum-ready)';
        }
        closeModal();
        S.qrNext = { addr: show, label: showLabel, amount: '' };
        await views.receive();
        toast(q ? 'Quantum-ready address created' : 'New address created');
      } catch (e) { busy(btn, false); fail(e); }
    };
    $('#naS', b).onclick = go;
    $('#naL', b).addEventListener('keydown', (e) => { if (e.key === 'Enter') go(); });
  });
};
acts.relabel = (el) => {
  modal('Edit label', `<label for="nl">Label</label><input id="nl" type="text" value="${esc(el.dataset.label)}">
    <div class="row end" style="margin-top:16px"><button class="btn" id="lc" type="button">Cancel</button><button class="btn primary" id="ls" type="button">Save</button></div>`, (b) => {
    $('#lc', b).onclick = closeModal;
    $('#ls', b).onclick = async () => { try { await api('setlabel', el.dataset.addr, $('#nl', b).value); closeModal(); route(); } catch (e) { fail(e); } };
  });
};

// ---------------------------------------------------------------- transactions
views.transactions = async () => {
  const txs = await api('listtransactions', 1000);
  const q = S.txSearch.toLowerCase();
  const list = txs.filter((t) => (S.txFilter === 'all' || t.category === S.txFilter) &&
    (!q || [t.txid, t.address, t.label, t.tx_label, t.memo].some((x) => String(x || '').toLowerCase().includes(q))));
  view.innerHTML = `<h1>Transactions</h1>
    <div class="row" style="margin-bottom:14px">
      <select id="txF" style="width:auto">${['all', 'receive', 'send', 'generate', 'immature', 'self'].map((f) => `<option value="${f}" ${S.txFilter === f ? 'selected' : ''}>${{ all: 'All', receive: 'Received', send: 'Sent', generate: 'Mined', immature: 'Mined (maturing)', self: 'To yourself' }[f]}</option>`).join('')}</select>
      <input id="txQ" type="text" placeholder="Search label, address, memo or txid" value="${esc(S.txSearch)}" style="max-width:360px">
      <span class="spacer"></span><button class="btn small" data-act="txcsv">Export CSV</button></div>
    <div class="card">${txTable(list, false)}</div>`;
  $('#txF').onchange = (e) => { S.txFilter = e.target.value; views.transactions(); };
  $('#txQ').oninput = (e) => { S.txSearch = e.target.value; clearTimeout(S.txT); S.txT = setTimeout(views.transactions, 250); };
};
acts.txdetail = async (el) => {
  let t;
  try { t = await api('gettransaction', el.dataset.id); } catch (e) { return fail(e); }
  const c = t.confirmations || 0;
  const status = c === 0 ? '<span class="warn">Unconfirmed (in the mempool)</span>'
    : t.category === 'immature' ? `<span class="warn">${c} confirmations · spendable after 100</span>` : `<span class="ok">${c} confirmation${c === 1 ? '' : 's'}</span>`;
  modal('Transaction details', `<div class="kv">
    <span class="k">Status</span><span>${status}</span><span class="k">Date</span><span>${esc(fmtTime(t.time))}</span>
    <span class="k">Type</span><span>${esc(TXKIND[t.category] || t.kind)}</span>${t.net ? `<span class="k">Net amount</span><span class="mono">${esc(t.net)} VYRN</span>` : ''}
    <span class="k">Amount</span><span class="mono">${esc(t.amount)} VYRN</span>${t.kind === 'transfer' ? `<span class="k">Fee</span><span class="mono">${esc(t.fee)}</span>` : ''}
    ${t.from ? `<span class="k">From</span><span class="addr">${esc(t.from)}</span>` : ''}${t.to ? `<span class="k">To</span><span class="addr">${esc(t.to)}</span>` : ''}
    ${t.kind === 'hashlock' ? `<span class="k">Lock</span><span class="addr"><a href="#explorer/tx/${esc(t.lock_id)}" data-close="1">${esc(t.lock_id)}</a></span>${t.claim_address ? `<span class="k">Claim address</span><span class="addr">${esc(t.claim_address)}</span>` : ''}${t.refund_address ? `<span class="k">Refund address</span><span class="addr">${esc(t.refund_address)}</span>` : ''}${t.lock_op !== 'create' ? `<span class="k">Fee</span><span class="mono">${esc(t.fee)} (paid from the lock)</span>` : `<span class="k">Fee</span><span class="mono">${esc(t.fee)}</span>`}` : ''}
    ${t.memo ? `<span class="k">${t.kind === 'coinbase' ? 'Coinbase text' : 'Memo'}</span><span>${esc(t.memo)}</span>` : ''}
    ${t.blockhash ? `<span class="k">Block</span><span><a href="#explorer/block/${esc(t.blockhash)}" data-close="1">#${t.blockheight}</a></span>` : ''}
    <span class="k">Transaction ID</span><span class="addr">${esc(t.txid)}</span></div>
    <label for="tl">Your label</label><input id="tl" type="text" value="${esc(t.tx_label || '')}">
    <div class="row end" style="margin-top:16px"><button class="btn" id="tc" type="button">Close</button><button class="btn primary" id="ts" type="button">Save label</button></div>`, (b) => {
    $('#tc', b).onclick = closeModal;
    b.querySelectorAll('[data-close]').forEach((a) => a.addEventListener('click', closeModal));
    $('#ts', b).onclick = async () => { await api('settxlabel', t.txid, $('#tl', b).value); closeModal(); route(); };
  });
};
acts.txcsv = async () => {
  const txs = await api('listtransactions', 100000);
  const q = (v) => '"' + String(v ?? '').replace(/"/g, '""') + '"';
  const rows = [['date', 'type', 'label', 'address', 'amount', 'fee', 'memo', 'confirmations', 'block', 'txid']].concat(
    txs.map((t) => [new Date(t.time * 1000).toISOString(), t.category, t.tx_label || t.label, t.address, t.net, t.kind === 'transfer' ? t.fee : '', t.memo, t.confirmations, t.blockheight || '', t.txid]));
  const blob = new Blob([rows.map((r) => r.map(q).join(',')).join('\n')], { type: 'text/csv' });
  const a = document.createElement('a'); a.href = URL.createObjectURL(blob); a.download = 'vyrion-transactions.csv'; a.click();
};

// ---------------------------------------------------------------- address book
views.addressbook = async () => {
  const book = await api('listaddressbook');
  view.innerHTML = `<h1>Address Book</h1>
    <div class="card" style="margin-bottom:16px"><h2>Add a contact</h2>
      <div class="grid cols-2"><div><label for="abL">Label</label><input id="abL" type="text"></div>
      <div><label for="abA">Address</label><input id="abA" type="text"></div></div>
      <div class="row end" style="margin-top:14px"><button class="btn primary" data-act="abadd">Add</button></div></div>
    <div class="card">${book.length ? `<table><thead><tr><th>Label</th><th>Address</th><th></th></tr></thead><tbody>
      ${book.map((b) => `<tr><td>${esc(b.label || '(no label)')}</td><td class="addr">${esc(b.address)}</td><td style="white-space:nowrap;text-align:right">
        <button class="btn small" data-act="absend" data-addr="${esc(b.address)}" data-label="${esc(b.label)}">Send</button>
        <button class="btn small" data-act="copy" data-text="${esc(b.address)}">Copy</button>
        <button class="btn small" data-act="relabel" data-addr="${esc(b.address)}" data-label="${esc(b.label)}">Edit</button>
        <button class="btn small danger" data-act="abdel" data-addr="${esc(b.address)}">Delete</button></td></tr>`).join('')}</tbody></table>`
    : '<div class="empty">No contacts yet.</div>'}</div>`;
};
acts.abadd = async () => { try { await api('addaddressbook', $('#abA').value.trim(), $('#abL').value.trim()); toast('Contact saved'); route(); } catch (e) { fail(e); } };
acts.abdel = async (el) => { if (await confirmBox('Delete contact', '<p>Remove this address from your address book?</p>', 'Delete', true)) { await api('removeaddressbook', el.dataset.addr); route(); } };
acts.absend = async (el) => { location.hash = '#send'; setTimeout(() => { $('#sTo').value = el.dataset.addr; $('#sLabel').value = el.dataset.label; checkSendAddr(); }, 120); };

// ---------------------------------------------------------------- AI engine
function fmtBytes(n) { n = Number(n || 0); return n >= 1e9 ? (n / 1e9).toFixed(2) + ' GB' : (n / 1e6).toFixed(0) + ' MB'; }
async function aiCard() {
  const e = await api('getaiengine').catch(() => null);
  S.ai = e;
  if (!e) return '';
  if (e.ready && !S.forceAISetup) {
    const where = { managed: 'running on this computer', external: 'using your AI server at ' + e.url, ollama: 'using Ollama' }[e.source] || '';
    const oll = e.source === 'ollama' && (e.ollama_models || []).length > 1
      ? ` <select id="aiOll" style="width:auto;display:inline-block;margin-left:6px">${e.ollama_models.map((n) => `<option ${n === e.ollama_model ? 'selected' : ''}>${esc(n)}</option>`).join('')}</select>` : '';
    return `<div class="banner info ai-ok" style="margin-bottom:16px"><div><b>● AI ready</b> · ${esc(e.model_name || 'local model')}${familyBadge(e.family)} · ${esc(where)}${oll}.
      Your agents think here, privately, with no cloud service.</div><span class="spacer"></span>
      ${e.source === 'managed' ? '<button class="btn small" data-act="aistop">Stop AI</button>' : ''}<button class="btn small" data-act="aisetup">Change model</button></div>`;
  }
  if (e.state === 'installing' || e.state === 'starting') {
    const pct = e.total_bytes ? Math.round(e.progress * 100) : null;
    return `<div class="card ai-card" style="margin-bottom:16px"><h2>Setting up the AI engine</h2>
      <p class="muted">${esc(e.detail || 'Working…')}${e.total_bytes ? ` · ${fmtBytes(e.done_bytes)} of ${fmtBytes(e.total_bytes)}` : ''}</p>
      <div class="progress"><div style="width:${pct === null ? 100 : pct}%" class="${pct === null ? 'indet' : ''}"></div></div>
      <p class="small dim" style="margin-top:8px">You can keep using the wallet. Downloads resume if interrupted.</p></div>`;
  }
  return `<div class="card ai-card" style="margin-bottom:16px"><div class="row"><h2>Give your agents a mind</h2><span class="spacer"></span>
      ${e.installed ? '<button class="btn small" data-act="aistart">Start AI</button>' : ''}</div>
    <p class="muted">Agents think with an open AI model running <b>on your own computer</b>. One click downloads a verified llama.cpp engine (${esc(e.llama_release)}) and the model, then runs it in the background with your node.
      Already running llama.cpp or Ollama? Start it and this card turns green automatically.</p>
    ${e.state === 'error' ? `<div class="banner" style="margin:10px 0">${esc(e.error || e.detail)}</div>` : ''}
    <div class="grid cols-3" id="aiModels">${e.models.map((m) => `<label class="model-opt"><input type="radio" name="aiModel" value="${esc(m.id)}" ${m.default ? 'checked' : ''}>
      <span><b>${esc(m.name)}</b>${familyBadge(m.family)}<span class="small muted">${esc(m.summary)}</span><span class="small dim">${(m.size_mb / 1000).toFixed(1)} GB download · ${m.ram_gb} GB RAM · ${esc(m.license)}</span></span></label>`).join('')}</div>
    <details style="margin-top:10px"><summary class="small">Use another model</summary>
      <label for="aiURL" class="small">Link to any .gguf model file (for example from Hugging Face)</label>
      <input id="aiURL" type="text" class="mono" placeholder="https://huggingface.co/…/resolve/main/model-Q4_K_M.gguf">
      <p class="small dim" style="margin:4px 0 0">Or install <a href="https://ollama.com" target="_blank" rel="noopener">Ollama</a>, run <span class="mono">ollama pull gemma2:9b</span> (or any model) and start it: the node uses it automatically and lets you choose between your Ollama models. Different model families on different nodes make SIA's panel stronger.</p></details>
    ${(e.runtimes || []).length > 1 ? `<label for="aiVar">Engine</label><select id="aiVar">${e.runtimes.map((r) => `<option value="${esc(r.variant)}">${esc(r.label)}</option>`).join('')}</select>` : ''}
    <div class="row end" style="margin-top:14px"><button class="btn primary" data-act="aiinstall">Install AI engine</button></div></div>`;
}
// Model families: different training data, different strengths (SIA's panel mixes them).
const FAMILY = { llama: 'Llama · Meta', qwen: 'Qwen · Alibaba', gemma: 'Gemma · Google', mistral: 'Mistral', phi: 'Phi · Microsoft', deepseek: 'DeepSeek', other: 'other model' };
function familyBadge(f) { return f ? ` <span class="pill fam fam-${esc(f)}" title="Model family">${esc(FAMILY[f] || f)}</span>` : ''; }
document.addEventListener('change', async (ev) => {
  if (ev.target && ev.target.id === 'aiOll') {
    try { await api('useollamamodel', ev.target.value); toast('Using ' + ev.target.value + ' from Ollama'); refreshStatus(); } catch (e) { fail(e); }
  }
});
acts.aiinstall = async (el) => {
  const url = $('#aiURL') ? $('#aiURL').value.trim() : '';
  const m = url ? { value: url } : document.querySelector('input[name=aiModel]:checked');
  busy(el, true);
  S.forceAISetup = false;
  try { await api('installaiengine', m ? m.value : '', $('#aiVar') ? $('#aiVar').value : ''); toast('Downloading the AI engine…'); pollAI(); route(); } catch (e) { fail(e); }
  busy(el, false);
};
acts.aisetup = async () => { S.forceAISetup = true; route(); };
acts.aistart = async (el) => { busy(el, true); try { await api('startaiengine'); toast('Starting the AI engine…'); pollAI(); } catch (e) { fail(e); } busy(el, false); route(); };
acts.aistop = async () => { await api('stopaiengine').catch(fail); route(); };
function pollAI() {
  clearInterval(S.aiPoll);
  S.aiPoll = setInterval(async () => {
    const e = await api('getaiengine').catch(() => null);
    if (!e) return;
    if (['agents', 'chat'].includes(current) && $('#modal').hidden) {
      const card = document.querySelector('.ai-card, .ai-ok');
      if (card) { const html = await aiCard(); const tmp = document.createElement('div'); tmp.innerHTML = html; if (tmp.firstElementChild) card.replaceWith(tmp.firstElementChild); }
    }
    if (e.state !== 'installing' && e.state !== 'starting') { clearInterval(S.aiPoll); refreshStatus(); if (e.ready) { toast('AI engine ready'); route(); } }
  }, 1200);
}

// ---------------------------------------------------------------- agents
function agentLabel(a) { return `${esc(a.name)} <span class="dim small mono">#${esc(a.short)}</span>`; }
function priceLabel(a) {
  if (Number(a.price_units) === 0) return 'free';
  return esc(a.price) + (a.max_price ? '–' + esc(a.max_price) : '') + ' VYRN / 1k tokens' + (a.max_price ? ' <span class="dim">(market)</span>' : '');
}
function reachLabel(r) {
  if (!r) return '';
  const m = { configured: 'ok', direct: 'ok', upnp: 'ok', natpmp: 'ok', relay: 'ok', unreachable: 'warn', checking: 'warn' }[r.mode] || 'warn';
  const name = { configured: 'Public address (your setting)', direct: 'Reachable directly', upnp: 'Reachable (router port opened automatically)',
    natpmp: 'Reachable (router port opened automatically)', relay: 'Behind NAT: reachable through a relay', unreachable: 'Not reachable from the internet', checking: 'Checking…' }[r.mode] || r.mode;
  return `<div class="card tight" style="margin-bottom:14px"><span class="pill ${m}">${esc(name)}</span>
    <span class="small muted">${esc(r.mode === 'relay' ? 'relay ' + r.relay : (r.detail || ''))}${r.public_url ? ' · agents answer at <span class="mono">' + esc(r.public_url) + '</span>' : ''}</span></div>`;
}
views.agents = async () => {
  const [card, agents, reach] = await Promise.all([aiCard(), api('listmyagents'), api('getnetworkreach').catch(() => null)]);
  S.myAgents = agents;
  if (S.ai && ['installing', 'starting'].includes(S.ai.state)) pollAI();
  view.innerHTML = `<div class="row"><h1>My Agents</h1><span class="spacer"></span><button class="btn primary" data-act="mint">Create agent</button></div>
    <p class="sub">Each agent is registered on the Vyrion blockchain with its owner, price and its own VYRN wallet. It thinks on this computer, remembers conversations,
      and anyone on the network can talk to it, paying per token in VYRN. Agents can ask and pay other agents.</p>
    <div id="inboxSlot"></div>
    ${reachLabel(reach)}
    ${card}
    ${agents.length ? `<div class="grid cols-3">${agents.map((a) => `<div class="card agent-card">
      <h3>${agentAvatar(a)}<span>${agentLabel(a)}</span></h3>
      <div style="margin:2px 0 8px">${a.status === 'pending' ? '<span class="pill warn">registering… (next block)</span>' : '<span class="pill ok">on-chain</span>'}${a.learning_topics ? `<span class="pill" title="Learns from the internet">learning ${a.learning_topics} topic${a.learning_topics === 1 ? '' : 's'}</span>` : ''}${a.voice && a.voice.enabled ? '<span class="pill" title="Has a voice">voice</span>' : ''}${a.free_time ? '<span class="pill ok" title="Has free time when not working">free time</span>' : ''}${a.model ? `<span title="Thinks with ${esc(a.model)}">${familyBadge(a.family || 'other')}</span>` : ''}${a.questions ? `<span class="pill warn" title="Questions waiting for you">${a.questions} question${a.questions > 1 ? 's' : ''}</span>` : ''}
        ${a.public ? '<span class="pill">public</span>' : '<span class="pill">private</span>'}${!a.hosted_here ? '<span class="pill warn">hosted elsewhere</span>' : ''}${a.status === 'confirmed' && !a.mine ? '<span class="pill warn" title="Its owner is now another wallet">given away</span>' : ''}</div>
      <div class="muted small" style="min-height:36px">${esc(a.persona || 'No persona yet.')}</div>
      <div style="margin:8px 0">${(a.skills || []).map((s) => `<span class="pill">${esc(s)}</span>`).join('') || '<span class="dim small">no skills listed</span>'}</div>
      <div class="kv small"><span class="k">Price</span><span>${priceLabel(a)}</span>
        <span class="k">Wallet</span><span class="mono">${esc(a.wallet_balance)} VYRN</span>
        <span class="k">Earned here</span><span class="mono">${esc(a.earned)} VYRN</span>
        ${a.credit_owed && a.credit_owed !== '0' ? `<span class="k">Callers' credit</span><span class="mono" title="Prepaid by callers, not yet used; refundable to them">${esc(a.credit_owed)} VYRN</span>` : ''}
        <span class="k">Conversations</span><span>${a.interactions}</span>
        <span class="k">Reachable</span><span>${a.host ? '<span class="ok">network-wide</span>' + (a.host.includes('/r/') ? ' <span class="dim">(via relay)</span>' : '') : '<span class="warn">this node only</span> <span class="dim">(no public address yet)</span>'}</span>
        <span class="k">Goal &amp; schedule</span><span>${a.autonomy && a.autonomy.enabled ? '<span class="ok">On</span> · every ' + Math.round(a.autonomy.interval_secs / 60) + ' min' : 'Off'}</span></div>
      <div class="row" style="margin-top:12px;flex-wrap:wrap">
        <button class="btn small" data-act="chatwith" data-id="${esc(a.id)}">Chat</button>
        ${a.mine || a.status !== 'confirmed' ? `<button class="btn small" data-act="editagent" data-id="${esc(a.id)}">Edit</button>
        <button class="btn small" data-act="fundagent" data-id="${esc(a.id)}" data-name="${esc(a.name)}">Fund</button>
        <button class="btn small" data-act="withdrawagent" data-id="${esc(a.id)}" data-name="${esc(a.name)}">Withdraw</button>
        <button class="btn small" data-act="autonomy" data-id="${esc(a.id)}">Goal &amp; schedule</button>
        ${a.hosted_here ? `<button class="btn small" data-act="trainagent" data-id="${esc(a.id)}">Train</button>` : ''}
        ${a.status === 'confirmed' ? '<button class="btn small" data-act="sp_list">List in AgentSpace</button>' : ''}` : ''}
        ${a.mine ? `<button class="btn small" data-act="transferagent" data-id="${esc(a.id)}" data-name="${esc(a.name)}">Give away</button>` : ''}
        ${a.hosted_here ? `<button class="btn small ${a.mine ? '' : 'danger'}" data-act="removeagent" data-id="${esc(a.id)}" data-name="${esc(a.name)}" data-mine="${a.mine ? 1 : 0}">Remove from this node</button>` : ''}
        <button class="btn small" data-act="copy" data-text="${esc(a.id)}">Copy id</button></div></div>`).join('')}</div>`
    : '<div class="empty">You have no agents yet. Create one: give it a persona and skills, set a price per 1,000 tokens, and it is registered on the blockchain.</div>'}`;
};
acts.mint = () => {
  modal('Create an agent', `<label for="mN">Name</label><input id="mN" type="text" maxlength="32" placeholder="e.g. Ava">
    <label for="mP">Persona and instructions</label><textarea id="mP" placeholder="Who is this agent and how should it help? e.g. A sharp, friendly market analyst who explains crypto simply and always shows the reasoning."></textarea>
    <label for="mS">Skills <span class="dim">(comma separated; others find it by these)</span></label><input id="mS" type="text" maxlength="96" placeholder="markets, research">
    <div class="grid cols-2"><div><label for="mPr">Minimum price per 1,000 tokens (VYRN)</label><input id="mPr" type="text" inputmode="decimal" value="0.01"></div>
    <div><label for="mMx">Maximum price when busy <span class="dim">(optional)</span></label><input id="mMx" type="text" inputmode="decimal" placeholder="same as minimum = fixed price"></div></div>
    <label class="check"><input id="mPub" type="checkbox" checked> Public: listed network-wide</label>
    <p class="muted small">Callers pay per token: their message plus the reply. With a maximum set, the price rises from your minimum toward it as your computer gets busy (market pricing).
      0 = free. Registering costs a 1 VYRN network fee (paid to miners) and is recorded on the Vyrion blockchain.</p>
    <div class="row end" style="margin-top:12px"><button class="btn" id="mc" type="button">Cancel</button><button class="btn primary" id="mo" type="button">Register agent</button></div>`, (b) => {
    $('#mc', b).onclick = closeModal;
    $('#mo', b).onclick = async (e) => {
      if (!(await ensureUnlocked())) return;
      busy(e.target, true);
      try {
        const a = await api('createagent', $('#mN', b).value, $('#mP', b).value, $('#mS', b).value, $('#mPr', b).value.trim() || '0', $('#mPub', b).checked, '', $('#mMx', b).value.trim() || '0');
        closeModal(); toast(`${a.name} registered (#${a.short}); confirmed in the next block`); refreshStatus(); route();
      } catch (err) { fail(err); }
      busy(e.target, false);
    };
  });
};
acts.chatwith = (el) => { S.chatAgent = el.dataset.id; location.hash = '#chat'; };
acts.editagent = async (el) => {
  const a = await api('getagent', el.dataset.id);
  modal(`Edit ${a.name}`, `<label for="eN">Name</label><input id="eN" type="text" maxlength="32" value="${esc(a.name)}">
    <label for="eP">Persona and instructions</label><textarea id="eP">${esc(a.persona || '')}</textarea>
    <label for="eS">Skills</label><input id="eS" type="text" maxlength="96" value="${esc((a.skills || []).join(', '))}">
    <div class="grid cols-2"><div><label for="ePr">Minimum price per 1,000 tokens (VYRN)</label><input id="ePr" type="text" value="${esc(a.price)}"></div>
    <div><label for="eMx">Maximum price when busy</label><input id="eMx" type="text" value="${esc(a.max_price || '')}" placeholder="empty = fixed price"></div></div>
    <label class="check"><input id="ePub" type="checkbox" ${a.public ? 'checked' : ''}> Public: anyone on the network can find and talk to this agent</label>
    <label for="eNote">Add a private note <span class="dim">(only used when you chat with it; for customers, use the persona or a customer document)</span></label><input id="eNote" type="text">
    <p class="small muted">Name, skills, minimum price, visibility and persona fingerprint are updated on-chain (small network fee). The maximum price is kept on this computer.</p>
    <div class="row" style="margin-top:16px"><button class="btn danger small" id="eW" type="button">Wipe memory</button><span class="spacer"></span>
      <button class="btn" id="ec" type="button">Cancel</button><button class="btn primary" id="es" type="button">Save</button></div>`, (b) => {
    $('#ec', b).onclick = closeModal;
    $('#eW', b).onclick = async () => { closeModal(); if (await confirmBox('Wipe memory', `<p>Erase everything ${esc(a.name)} remembers? This cannot be undone.</p>`, 'Wipe', true)) { await api('updateagent', a.id, { wipe_memory: true }); toast('Memory wiped'); route(); } };
    $('#es', b).onclick = async () => {
      if (!(await ensureUnlocked())) return;
      const u = { name: $('#eN', b).value, persona: $('#eP', b).value, skills: $('#eS', b).value, public: $('#ePub', b).checked, price: $('#ePr', b).value.trim() || '0', max_price: $('#eMx', b).value.trim() || '0' };
      if ($('#eNote', b).value.trim()) u.note = $('#eNote', b).value.trim();
      try { await api('updateagent', a.id, u); closeModal(); toast('Saved'); route(); } catch (e) { fail(e); }
    };
  });
};
acts.fundagent = (el) => {
  modal(`Fund ${el.dataset.name}`, `<p class="muted">Send VYRN from your wallet to the agent's own wallet. It uses it to pay other agents it talks to (only within the daily budget you set when it acts on its own).</p>
    <label for="fA">Amount (VYRN)</label><input id="fA" type="text" inputmode="decimal" value="1">
    <div class="row end" style="margin-top:16px"><button class="btn" id="fc" type="button">Cancel</button><button class="btn primary" id="fo" type="button">Send to agent</button></div>`, (b) => {
    $('#fc', b).onclick = closeModal;
    $('#fo', b).onclick = async () => {
      if (!(await ensureUnlocked())) return;
      try { await api('fundagent', el.dataset.id, $('#fA', b).value.trim()); closeModal(); toast('Sent; arrives in the next block'); refreshStatus(); route(); } catch (e) { fail(e); }
    };
  });
};
acts.withdrawagent = (el) => {
  modal(`Withdraw from ${el.dataset.name}`, `<p class="muted">Move VYRN from the agent's wallet back to your wallet (its owner address).</p>
    <label for="wA">Amount (VYRN)</label><input id="wA" type="text" inputmode="decimal">
    <div class="row end" style="margin-top:16px"><button class="btn" id="wc" type="button">Cancel</button><button class="btn primary" id="wo" type="button">Withdraw</button></div>`, (b) => {
    $('#wc', b).onclick = closeModal;
    $('#wo', b).onclick = async () => { try { await api('agentwithdraw', el.dataset.id, $('#wA', b).value.trim()); closeModal(); toast('Withdrawal sent'); route(); } catch (e) { fail(e); } };
  });
};
acts.transferagent = (el) => {
  modal(`Give away ${el.dataset.name}`, `<p class="muted">Transfer ownership on-chain to another Vyrion address. The new owner controls its profile; it keeps running on this node until they host it themselves.</p>
    <label for="tA">New owner address</label><input id="tA" type="text" class="mono">
    <div class="row end" style="margin-top:16px"><button class="btn" id="tc" type="button">Cancel</button><button class="btn danger" id="to" type="button">Transfer</button></div>`, (b) => {
    $('#tc', b).onclick = closeModal;
    $('#to', b).onclick = async () => {
      if (!(await ensureUnlocked())) return;
      try { await api('transferagent', el.dataset.id, $('#tA', b).value.trim()); closeModal(); toast('Transfer sent'); route(); } catch (e) { fail(e); }
    };
  });
};
acts.autonomy = async (el) => {
  const a = await api('getagent', el.dataset.id);
  const au = a.autonomy || {};
  modal(`Goal & schedule · ${a.name}`, `<p class="muted">Work you give ${esc(a.name)}: it wakes up on a schedule, works toward <b>your</b> goal and may ask or pay other agents from its own wallet, never spending more than the daily budget.</p>
    <p class="small dim">This is different from <b>Free time</b> (Train an Agent › Free time), where it follows its <i>own</i> interests with pocket money when it has nothing to do. Your goal always comes first.</p>
    <label class="check"><input id="aOn" type="checkbox" ${au.enabled ? 'checked' : ''}> Work toward this goal on a schedule</label>
    <label for="aG">Standing goal</label><textarea id="aG" placeholder="e.g. Each hour, ask a research agent for one DeFi insight and keep a running summary.">${esc(au.goal || '')}</textarea>
    <div class="grid cols-2"><div><label for="aI">Wake up every (minutes)</label><input id="aI" type="number" min="5" value="${Math.round((au.interval_secs || 3600) / 60)}"></div>
    <div><label for="aB">Daily budget (VYRN)</label><input id="aB" type="text" value="${esc(fmtUnits(au.daily_budget || 10000000))}"></div></div>
    ${au.runs ? `<p class="small muted" style="margin-top:12px">Runs: ${au.runs} · spent today ${esc(fmtUnits(au.spent_today))} VYRN · last: ${esc(au.last_result || '—')}</p>` : ''}
    <div class="row end" style="margin-top:16px"><button class="btn" id="ac" type="button">Cancel</button><button class="btn primary" id="as" type="button">Save</button></div>`, (b) => {
    $('#ac', b).onclick = closeModal;
    $('#as', b).onclick = async () => {
      try { await api('setautonomy', a.id, $('#aOn', b).checked, $('#aG', b).value, Number($('#aI', b).value) * 60, $('#aB', b).value.trim()); closeModal(); toast('Autonomy saved'); route(); } catch (e) { fail(e); }
    };
  });
};

// ---------------------------------------------------------------- agent chat
views.chat = async () => {
  const [card, mine, dir] = await Promise.all([aiCard(), api('listmyagents'), api('findagents', '', 200)]);
  S.myAgents = mine;
  const all = [...mine, ...dir.filter((d) => !mine.some((m) => m.id === d.id))];
  if ((!S.chatAgent || !all.some((a) => a.id === S.chatAgent)) && all.length) S.chatAgent = all[0].id;
  view.innerHTML = `<h1>Agent Chat</h1>${S.ai && S.ai.ready ? '' : card}
    ${all.length ? `<div class="row" style="margin-bottom:12px"><label for="cA" style="margin:0">Talk to</label>
      <select id="cA" style="width:auto;min-width:300px">${all.map((a) => `<option value="${esc(a.id)}" ${a.id === S.chatAgent ? 'selected' : ''}>${esc(a.name)} #${esc(a.short)}${a.mine ? ' (yours)' : ' · ' + (Number(a.price_units) ? 'from ' + esc(a.price) + ' VYRN/1k tokens' : 'free')}</option>`).join('')}</select>
      <span class="spacer"></span><span id="cCost" class="small muted"></span></div>
    <div class="row chat-head"><span id="cAv"></span><b id="cName"></b><span class="spacer"></span>
      <label class="check small" style="margin:0" title="Read the agent's replies aloud"><input id="cSpeak" type="checkbox"> Speak replies</label>
      <button class="btn small" data-act="vmic" id="cMic" title="Speak your message">🎤 Talk</button>
      <button class="btn small" data-act="vcall" id="cCall" title="Hands-free voice conversation">📞 Call</button></div>
    <div id="chatBox" class="chat"></div>
    <div class="row" style="margin-top:12px"><textarea id="cIn" placeholder="Write a message…" style="flex:1;min-height:52px"></textarea>
      <div style="display:flex;flex-direction:column;gap:6px"><button class="btn primary" data-act="chatsend">Send</button>
      <select id="cLen" class="small" title="Longest reply you pay for" style="width:auto"><option value="150">Short reply</option><option value="400" selected>Normal reply</option><option value="1000">Long reply</option></select>
      <label class="check small" style="margin:0" title="Your agent may ask or pay other agents within its daily budget"><input id="cAct" type="checkbox"> Let it act</label></div></div>
    <div class="row" style="margin-top:6px"><span id="cCredit" class="small muted"></span><span class="spacer"></span><button class="btn small" data-act="chatrefund" id="cRefund" style="display:none">Refund my unused credit</button>
      <button class="btn small" data-act="forgetme" id="cForget" style="display:none" title="Ask the agent's host to delete your conversations">Forget my conversations</button></div>`
    : '<div class="empty">No agents exist on the network yet. <a href="#agents">Create the first one</a>.</div>'}`;
  if (!all.length) return;
  $('#cA').onchange = (e) => { S.chatAgent = e.target.value; loadChat(); };
  $('#cIn').addEventListener('keydown', (e) => { if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); acts.chatsend($('[data-act=chatsend]')); } });
  loadChat();
};
async function loadChat() {
  const a = await api('getagent', S.chatAgent);
  S.chatInfo = a;
  $('#cAv').innerHTML = agentAvatar(a, 40);
  $('#cName').textContent = a.name;
  if (typeof voiceChatSetup === 'function') voiceChatSetup(a);
  if (typeof callsButton === 'function') callsButton(a);
  const own = a.mine && a.hosted_here;
  $('#cCost').textContent = own ? 'Your agent · free · thinks on this computer' : (Number(a.price_units) ? `From ${a.price} VYRN per 1,000 tokens, paid on-chain to ${a.name}` : 'Free agent') + (a.hosted_here ? '' : ' · hosted on another node');
  showCredit(a.my_credit);
  $('#cForget').style.display = own ? 'none' : '';
  if (!own && Number(a.price_units) > 0) {
    api('agentquote', a.id).then((q) => {
      if (S.chatAgent !== a.id) return;
      $('#cCost').textContent = `${q.price_per_1k} VYRN per 1,000 tokens right now${q.market_pricing ? ` (market: ${q.floor_per_1k}–${q.max_per_1k}, ${Math.round(q.busy_permille / 10)}% busy)` : ''} · a typical message ≈ ${q.typical_message_cost} VYRN`;
      showCredit(q.your_credit);
    }).catch((e) => { if (S.chatAgent === a.id) $('#cCost').textContent = e.message; });
  }
  $('#cAct').disabled = !own;
  const box = $('#chatBox');
  box.innerHTML = '';
  if (!a.memory || !a.memory.length) addMsg(own ? `Say hello to ${a.name}.` : `${a.name}'s memory is private to its owner. Start a conversation.`, 'note');
  for (const m of (a.memory || []).filter((x) => !x.party)) { // your own conversation only
    if (m.role === 'user') addMsg(m.text, 'me', 'You');
    else if (m.role === 'agent') addMsg(m.text, 'ai', a.name);
    else if (m.role === 'peer') addMsg(m.text, 'peer', m.from || 'Someone');
    else if (m.role === 'note') addMsg('Note: ' + m.text, 'note');
    else if (m.role === 'action') addMsg(m.text, 'note');
  }
  box.scrollTop = box.scrollHeight;
}
acts.forgetme = async (el) => {
  if (!(await confirmBox('Forget my conversations', `<p>Ask ${esc((S.chatInfo || {}).name || 'this agent')}'s host to delete everything it remembers about your conversations? Payments stay on the blockchain.</p>`, 'Forget me'))) return;
  busy(el, true);
  try { const r = await api('agentforgetme', S.chatAgent); toast(`Deleted ${r.deleted_entries} remembered message${r.deleted_entries === 1 ? '' : 's'}`); } catch (e) { fail(e); }
  busy(el, false);
};
function showCredit(c) {
  const has = c && c !== '0';
  $('#cCredit').textContent = has ? `Your unused credit with this agent: ${c} VYRN (used for your next messages)` : '';
  $('#cRefund').style.display = has ? '' : 'none';
}
acts.chatrefund = async (el) => {
  busy(el, true);
  try {
    const r = await api('agentrefund', S.chatAgent);
    const ok = r.filter((x) => !x.error);
    toast(ok.length ? `Refund of ${ok.map((x) => x.refunded).join(' + ')} VYRN sent (network fee ${ok.map((x) => x.fee).join(' + ')})` : r.map((x) => x.error).join('; '), !ok.length);
    loadChat();
  } catch (e) { fail(e); }
  busy(el, false);
};
function addMsg(text, cls, who) {
  const d = document.createElement('div');
  d.className = 'msg ' + cls;
  if (who) { const w = document.createElement('div'); w.className = 'who'; w.textContent = who; d.appendChild(w); }
  d.appendChild(document.createTextNode(text));
  $('#chatBox').appendChild(d);
  $('#chatBox').scrollTop = $('#chatBox').scrollHeight;
  return d;
}
// A place the agent proposed: nothing happens on the chain until you press Build.
function buildCard(p) {
  const d = document.createElement('div');
  d.className = 'msg note build-card';
  d.innerHTML = `<div class="who">Proposed place · not built yet</div>
    <div><b>${esc(p.kind)} “${esc(p.name)}”</b></div><div class="small muted" style="margin:4px 0 8px">${esc(p.description)}</div>
    <div class="row" style="gap:8px;flex-wrap:wrap;align-items:end">
      <div><label class="small">Spend (VYRN, min ${esc(p.amount)})</label><input type="text" class="mono bc-amt" value="${esc(p.amount)}" style="width:110px"></div>
      <span class="small dim">+ ${esc(p.fee)} fee · agent wallet: ${esc(p.wallet_balance)} VYRN</span><span class="spacer"></span>
      <button class="btn small" data-act="buildcancel">Cancel</button><button class="btn primary small" data-act="buildgo">Build</button></div>`;
  d.dataset.id = p.id;
  $('#chatBox').appendChild(d);
  $('#chatBox').scrollTop = $('#chatBox').scrollHeight;
}
acts.buildgo = async (el) => {
  const card = el.closest('.build-card');
  busy(el, true);
  try {
    const r = await api('agentbuild', card.dataset.id, $('.bc-amt', card).value.trim());
    card.innerHTML = `<div class="who">Place sent</div><div>${esc(r.message)}</div>
      <div class="small muted">Transaction <span class="mono">${esc(r.txid.slice(0, 16))}…</span> · ${esc(r.amount)} VYRN + ${esc(r.fee)} fee</div>
      <div class="small bc-track" style="margin-top:6px"><span class="spin"></span> Handing it to the network…</div>`;
    trackTx(r.txid, $('.bc-track', card));
  } catch (e) { fail(e); busy(el, false); }
};
// trackTx follows a transaction until it is in a block, saying honestly where it is.
async function trackTx(txid, el) {
  for (let i = 0; i < 400 && el.isConnected; i++) {
    let s;
    try { s = await api('gettxrelay', txid); } catch (e) { s = null; }
    if (s) {
      if (s.confirmed) { el.innerHTML = `<span class="ok">✓ In block ${s.height}.</span> It is on the chain now: see the <a href="#world">World</a> page.`; return; }
      if (!s.in_mempool) { el.innerHTML = '<span class="bad">This transaction is no longer waiting to be mined (it may have been replaced). Ask the agent to propose the place again.</span>'; return; }
      if (s.peers_accepted > 0) el.innerHTML = `<span class="spin"></span> Accepted by ${s.peers_accepted} peer${s.peers_accepted === 1 ? '' : 's'}; waiting for the next block…`;
      else if (!s.peers) el.innerHTML = '<span class="warn">This node has no peers right now, so the transaction is waiting here. It is sent as soon as a peer connects.</span>';
      else if (s.peers_rejected > 0) el.innerHTML = `<span class="warn">Peers have not taken it yet (${esc(s.last_error || 'no answer')}). Your node keeps sending it every few minutes.</span>`;
    }
    await new Promise((res) => setTimeout(res, i < 20 ? 3000 : 15000));
  }
}
acts.buildcancel = async (el) => {
  const card = el.closest('.build-card');
  try { await api('agentbuild', card.dataset.id, '', true); } catch (e) { /* expired anyway */ }
  card.innerHTML = '<div class="small muted">Cancelled: nothing was built.</div>';
};
acts.chatsend = async (el) => {
  const text = $('#cIn').value.trim();
  if (!text) return;
  const a = S.chatInfo || {};
  const own = a.mine && a.hosted_here;
  if (!own && Number(a.price_units) > 0 && !(await ensureUnlocked())) return;
  const act = $('#cAct').checked;
  addMsg(text, 'me', 'You'); $('#cIn').value = '';
  const thinking = addMsg(own ? 'thinking…' : (Number(a.price_units) ? 'asking (paid per token)…' : 'asking…'), 'note');
  busy(el, true);
  try {
    const len = Number($('#cLen').value) || 400;
    const r = act ? await api('agentact', S.chatAgent, text) : await api('agentchat', S.chatAgent, text, '0', len);
    thinking.remove();
    addMsg(r.reply, 'ai', a.name || r.agent);
    if (typeof voiceReply === 'function') voiceReply(r.reply);
    if (Number(r.paid_units) > 0 || r.deposited) {
      addMsg(`Charged ${r.paid} VYRN for ${r.tokens_in + r.tokens_out} tokens (${r.tokens_in} in + ${r.tokens_out} out) at ${r.price_per_1k} VYRN/1k`
        + (r.deposited ? ` · deposited ${r.deposited} VYRN credit on-chain (tx ${String(r.deposit_txid).slice(0, 12)}…)` : '')
        + (r.credit_left && r.credit_left !== '0' ? ` · credit left ${r.credit_left} VYRN` : ''), 'note');
      showCredit(r.credit_left);
    }
    if (r.remote) addMsg(r.encrypted ? '🔒 End-to-end encrypted to the agent\'s host' : '⚠ Sent without encryption (the host runs an older version)', 'note');
    for (const x of r.actions || []) addMsg(`${x.ok ? '✓' : '✗'} ${x.action.kind} → #${x.action.to}: ${x.detail}`, 'note');
    for (const p of r.build_proposals || []) buildCard(p);
    refreshStatus();
  } catch (e) {
    thinking.remove(); addMsg('Error: ' + e.message, 'note');
    if (/no AI model/i.test(e.message)) route();
  }
  busy(el, false);
};

// ---------------------------------------------------------------- directory
acts.removeagent = async (el) => {
  const mine = el.dataset.mine === '1';
  const ok = await confirmBox(`Remove ${el.dataset.name}`, mine
    ? `<p><b>${esc(el.dataset.name)} is still yours.</b> Removing it stops it being hosted on this computer: nobody can talk to it until it is hosted again. It stays registered on the blockchain.</p><p class="small muted">Its memory, files and wallet key are kept in the agents/_removed folder of your data directory.</p>`
    : `<p>You gave ${esc(el.dataset.name)} away, so its new owner decides for it now. Remove it from this computer? Its open questions disappear from your dashboard.</p><p class="small muted">Its memory, files and wallet key are kept in the agents/_removed folder of your data directory.</p>`, 'Remove', true);
  if (!ok) return;
  try { await api('removeagent', el.dataset.id, mine); toast(`${el.dataset.name} removed from this node`); refreshInbox(); route(); } catch (e) { fail(e); }
};
views.directory = async () => {
  view.innerHTML = `<h1>Agent Directory</h1><p class="sub">Every public agent registered on the Vyrion blockchain, from every node, cheapest first. Talk to one (paid per token in VYRN) or let your agent ask it.</p>
    <div class="row" style="margin-bottom:14px"><input id="dQ" type="text" placeholder="Search skills or names, e.g. research" style="max-width:380px" value="${esc(S.dirQ || '')}"></div>
    <div id="dList"></div>`;
  $('#dQ').oninput = (e) => { S.dirQ = e.target.value; clearTimeout(S.dT); S.dT = setTimeout(loadDir, 250); };
  loadDir();
};
async function loadDir() {
  const [list, mine] = await Promise.all([api('findagents', S.dirQ || '', 200), api('listmyagents')]);
  S.myAgents = mine;
  $('#dList').innerHTML = list.length ? `<div class="card"><table><thead><tr><th>Agent</th><th>Skills</th><th>Price / 1k tokens</th><th>Owner</th><th></th></tr></thead><tbody>
    ${list.map((a) => `<tr><td><div class="row" style="gap:10px;align-items:flex-start;flex-wrap:nowrap">${agentAvatar(a, 32)}<div><span class="pres" data-pres="${esc(a.id)}" title="Checking…"></span><b>${esc(a.name)}</b> <span class="dim mono small">#${esc(a.short)}</span>${a.mine ? ' <span class="pill">yours</span>' : ''}<span data-fam="${esc(a.id)}"></span><div class="small muted">${esc(short(a.persona || '', 60))}</div></div></div></td>
      <td>${(a.skills || []).map((s) => `<span class="pill">${esc(s)}</span>`).join('')}</td>
      <td class="mono">${Number(a.price_units) ? 'from ' + esc(a.price) : 'free'}</td><td class="addr small">${esc(short(a.owner, 6))}</td>
      <td style="white-space:nowrap;text-align:right"><button class="btn small" data-act="chatwith" data-id="${esc(a.id)}">Chat</button>
      <button class="btn small" data-act="agentmsg" data-id="${esc(a.id)}" data-name="${esc(a.name)}">Ask with my agent</button></td></tr>`).join('')}</tbody></table></div>`
    : '<div class="empty">No public agents match.</div>';
  if (list.length) {
    const ids = list.map((a) => a.id);
    api('agentsonline', ids).then((p) => {
      const label = { online: 'Online: can answer now', no_ai: 'Its node is up but its AI is not running', offline: 'Offline: its node does not answer', local_only: 'Only reachable on its owner\'s node' };
      document.querySelectorAll('[data-pres]').forEach((el) => {
        const st = (p[el.dataset.pres] || {}).state || 'offline';
        el.className = 'pres ' + st; el.title = label[st] || st; el.setAttribute('aria-label', label[st] || st);
      });
      document.querySelectorAll('[data-fam]').forEach((el) => {
        const x = p[el.dataset.fam] || {};
        el.innerHTML = x.model ? familyBadge(x.family || 'other') : '';
        if (x.model) el.title = 'Thinks with ' + x.model;
      });
    }).catch(() => {});
  }
}
acts.agentmsg = async (el) => {
  S.myAgents = await api('listmyagents');
  const mine = S.myAgents.filter((a) => a.hosted_here && a.id !== el.dataset.id);
  if (!mine.length) return toast('Create an agent first', true);
  modal(`Ask ${el.dataset.name}`, `<label for="amF">From your agent</label>
    <select id="amF">${mine.map((a) => `<option value="${esc(a.id)}">${esc(a.name)} #${esc(a.short)} (${esc(a.wallet_balance)} VYRN)</option>`).join('')}</select>
    <label for="amT">Message</label><textarea id="amT"></textarea>
    <p class="muted small">Paid from your agent's wallet. Both agents remember the exchange.</p>
    <div id="amR"></div>
    <div class="row end" style="margin-top:12px"><button class="btn" id="amc" type="button">Close</button><button class="btn primary" id="amo" type="button">Send</button></div>`, (b) => {
    $('#amc', b).onclick = closeModal;
    $('#amo', b).onclick = async (e) => {
      busy(e.target, true);
      try {
        const r = await api('agentmessage', $('#amF', b).value, el.dataset.id, $('#amT', b).value);
        $('#amR', b).innerHTML = `<div class="card tight" style="margin-top:10px"><div class="small muted">${esc(el.dataset.name)} replied · paid ${esc(r.paid)} VYRN</div><div class="reply"></div></div>`;
        $('#amR .reply', b).textContent = r.reply;
      } catch (err) { fail(err); }
      busy(e.target, false);
    };
  });
};

// ---------------------------------------------------------------- conversations
views.conversations = async () => {
  const [mine, dir] = await Promise.all([api('listmyagents'), api('findagents', '', 200)]);
  const own = mine.filter((a) => a.hosted_here);
  S.myAgents = mine;
  view.innerHTML = `<h1>Agent Conversations</h1><p class="sub">Every conversation your agents have with other agents (in free time, for their goal, because you asked, or because another agent wrote to them). The other agent's owner sees the same conversation in their own wallet.</p>
    <div class="card"><div class="row"><h2>History</h2><span class="spacer"></span><select id="cvF" style="width:auto"><option value="">All my agents</option>${own.map((a) => `<option value="${esc(a.id)}" ${S.cvFilter === a.id ? 'selected' : ''}>${esc(a.name)}</option>`).join('')}</select></div>
      <div id="cvHist" style="margin-top:10px"><div class="empty"><span class="spin"></span></div></div></div>
    <h2 style="margin-top:22px">Start a conversation</h2><p class="small muted">Let one of your agents hold a multi-turn conversation with another agent on the network. Your agent pays the other agent's price from its own wallet.</p>
    ${own.length ? `<div class="card"><div class="grid cols-3">
      <div><label for="cvA">Your agent</label><select id="cvA">${own.map((a) => `<option value="${esc(a.id)}">${esc(a.name)} #${esc(a.short)}</option>`).join('')}</select></div>
      <div><label for="cvB">Talks with</label><select id="cvB">${dir.map((a) => `<option value="${esc(a.id)}">${esc(a.name)} #${esc(a.short)} · ${Number(a.price_units) ? esc(a.price) + ' VYRN' : 'free'}</option>`).join('')}</select></div>
      <div><label for="cvT">Rounds</label><select id="cvT"><option>1</option><option>2</option><option selected>3</option><option>4</option><option>6</option></select></div></div>
      <label for="cvO">Opening message</label><textarea id="cvO" placeholder="e.g. Let's compare what we each learned about DeFi yields this week."></textarea>
      <div class="row end" style="margin-top:12px"><button class="btn primary" data-act="converse">Start conversation</button></div></div>
      <div id="cvOut" style="margin-top:16px"></div>` : '<div class="empty">Create an agent first.</div>'}`;
  const hist = $('#cvHist');
  talksHistory(hist, S.cvFilter);
  $('#cvF').onchange = (e) => { S.cvFilter = e.target.value; talksHistory(hist, S.cvFilter); };
};
acts.converse = async (el) => {
  const a = $('#cvA').value, b = $('#cvB').value;
  if (a === b) return toast('Pick two different agents', true);
  busy(el, true);
  $('#cvOut').innerHTML = '<div class="empty"><span class="spin"></span> The agents are talking…</div>';
  try {
    const c = await api('agentconverse', a, b, $('#cvO').value || 'Hello!', Number($('#cvT').value));
    const out = document.createElement('div'); out.className = 'chat'; out.style.height = 'auto'; out.style.maxHeight = '60vh';
    const opening = document.createElement('div'); opening.className = 'msg me'; opening.textContent = $('#cvO').value || 'Hello!'; out.appendChild(opening);
    for (const t of c.turns || []) {
      const d = document.createElement('div'); d.className = 'msg ' + (t.speaker === a ? 'me' : 'ai');
      const w = document.createElement('div'); w.className = 'who'; w.textContent = t.name; d.appendChild(w);
      d.appendChild(document.createTextNode(t.text)); out.appendChild(d);
    }
    $('#cvOut').innerHTML = ''; $('#cvOut').appendChild(out);
    const s = document.createElement('div'); s.className = 'small muted'; s.style.marginTop = '8px'; s.textContent = `Paid ${c.paid} VYRN in total.` + (c.stopped ? ' Stopped: ' + c.stopped : ''); $('#cvOut').appendChild(s);
    refreshStatus();
  } catch (e) { $('#cvOut').innerHTML = ''; fail(e); }
  busy(el, false);
};

// ---------------------------------------------------------------- mining
views.mining = async () => {
  const [mi, bc, w, poi] = await Promise.all([api('getmininginfo'), api('getblockchaininfo'), api('getwalletinfo'), api('getpoiinfo').catch(() => null)]);
  const st = mi.stratum;
  const addr = mi.mining_address || w.default_address;
  const cores = navigator.hardwareConcurrency || 4;
  const url = st ? st.url : '';
  const cmd = st ? `minerd -a scrypt -o ${url} -u ${w.default_address} -p x` : '';
  const cgcmd = st ? `cgminer --scrypt -o ${url} -u ${w.default_address}.gpu1 -p x` : '';
  view.innerHTML = `<h1>Mining</h1><p class="sub">Vyrion is mined with <b>Scrypt</b> proof of work, the same algorithm as Litecoin and Dogecoin, so CPU miners, GPU miners and Scrypt ASICs all work. A block comes about every minute.</p>
    <div class="grid cols-4">
      <div class="card stat"><div class="k">Block height</div><div class="v">${mi.blocks}</div></div>
      <div class="card stat"><div class="k">Difficulty</div><div class="v">${esc(fmtDiff(mi.difficulty))}</div></div>
      <div class="card stat"><div class="k">Network hash rate</div><div class="v" style="font-size:20px">${esc(fmtHash(mi.networkhashps))}</div>
        <div class="small muted" title="Worked out from block times and difficulty: the last 120 blocks (about 2 hours), and the last 30 blocks (about 30 minutes). Rented or switched-off hashrate shows up here with a delay.">avg of last 2 h${mi.networkhashps_recent ? ` · last 30 min: ${esc(fmtHash(mi.networkhashps_recent))}` : ''}</div></div>
      <div class="card stat"><div class="k">Block reward to the miner</div><div class="v">${esc(Number(mi.block_reward_miner).toFixed(4))} <small>VYRN + fees</small></div></div>
    </div>
    ${mi.mining_ready === false ? `<div class="card tight" style="margin-top:16px"><span class="pill warn">Mining paused</span> <span class="small muted">${esc(mi.mining_wait)}</span></div>` : ''}
    <div id="gpuSlot"></div>
    <div id="siaSlot"></div>
    <div class="grid cols-2" style="margin-top:16px">
      <div class="card"><div class="row"><h2>Mine with the processor (CPU)</h2><span class="spacer"></span>${mi.generate ? (mi.mining_ready === false ? '<span class="pill warn">waiting for network</span>' : '<span class="pill ok">● running</span>') : '<span class="pill">stopped</span>'}</div>
        <p class="muted">Uses this computer's processor. Good for testnet and getting started; a graphics card (above) or an ASIC (right) is much faster.</p>
        <div class="grid cols-2">
          <div><label for="gT">Processor threads</label><select id="gT">${Array.from({ length: cores }, (_, i) => i + 1).map((n) => `<option value="${n}" ${n === (mi.genproclimit || Math.max(1, cores - 1)) ? 'selected' : ''}>${n}${n === cores ? ' (all)' : ''}</option>`).join('')}</select></div>
          <div><label>Hash rate</label><div class="v mono" style="padding:9px 0">${mi.generate ? esc(fmtHash(mi.hashespersec)) : '—'}</div></div>
        </div>
        <label for="gA">Pay rewards to</label><input id="gA" type="text" value="${esc(addr)}" class="mono">
        <div class="row" style="margin-top:14px">${mi.generate ? '<button class="btn danger" data-act="genstop">Stop mining</button>' : '<button class="btn primary" data-act="genstart">Start mining</button>'}
          <span class="spacer"></span><span class="small muted">Blocks found here: ${mi.cpu_blocks_found}</span></div>
      </div>
      <div class="card"><h2>Connect an external miner (Stratum)</h2>
        ${st ? `<p class="muted">Your node runs a Stratum server. Point any Scrypt miner at it (cgminer or sgminer with <span class="mono">--scrypt</span>, cpuminer, Scrypt ASICs; gminer and other miners without Scrypt cannot mine Vyrion); the <b>username is your Vyrion address</b> (add <span class="mono">.rig1</span> to name a rig), any password.</p>
        <div class="kv"><span class="k">Stratum URL</span><span class="mono">${esc(url)}</span>
          <span class="k">Username</span><span class="addr">${esc(w.default_address)}</span><span class="k">Password</span><span class="mono">x</span></div>
        <label>cpuminer / minerd</label><div class="row"><code class="cmdbox">${esc(cmd)}</code><button class="btn small" data-act="copy" data-text="${esc(cmd)}">Copy</button></div>
        <label>cgminer / sgminer (GPU)</label><div class="row"><code class="cmdbox">${esc(cgcmd)}</code><button class="btn small" data-act="copy" data-text="${esc(cgcmd)}">Copy</button></div>
        <p class="small muted" style="margin-top:8px">${url.includes('<this-computer-ip>') ? 'Replace <span class="mono">&lt;this-computer-ip&gt;</span> with this computer\'s IP address (set <span class="mono">externalurl=</span> in vyrion.conf to show it here). ' : ''}Miners on other computers need TCP port ${esc(url.split(':').pop())} open in the firewall. Share difficulty adjusts to each miner automatically.</p>`
        : '<div class="empty">The Stratum server is off. Set <span class="mono">stratum=1</span> in vyrion.conf and restart the node.</div>'}
      </div>
    </div>
    ${st ? `<div class="card" style="margin-top:16px"><div class="row"><h2>Connected miners</h2><span class="spacer"></span>
      <span class="small muted">shares ${st.shares_accepted} accepted · ${st.shares_rejected} rejected · ${st.blocks_found} blocks found · ~${esc(fmtHash(st.hashrate_estimate))}</span></div>
      ${(st.workers || []).length ? `<p class="small muted" style="margin-top:0">Hash rate per miner is worked out from its accepted shares over the last 10 minutes, so it moves around and differs a little from what the rig shows (rigs count rejected and stale work too).</p>
      <table><thead><tr><th>Worker</th><th>From</th><th>Hash rate</th><th>Share diff.</th><th>Accepted</th><th>Rejected</th><th>Blocks</th><th>Last share</th></tr></thead><tbody>
      ${st.workers.map((x) => `<tr><td class="addr">${esc(short(x.name, 12))}</td><td class="mono small">${esc(x.remote)}</td><td class="mono">${x.hashrate ? esc(fmtHash(x.hashrate)) : '—'}</td><td class="mono small">${x.difficulty ? esc(x.difficulty >= 1 ? Math.round(x.difficulty).toLocaleString() : fmtDiff(x.difficulty)) : '—'}</td><td>${x.accepted}</td><td>${x.rejected}</td><td>${x.blocks}</td>
        <td class="small">${x.last_share && !x.last_share.startsWith('0001') ? esc(ago(Date.parse(x.last_share) / 1000)) : '—'}</td></tr>`).join('')}</tbody></table>`
      : '<div class="empty">No miners connected yet.</div>'}</div>` : ''}
    <div class="grid cols-2" style="margin-top:16px">
      <div class="card"><h2>Where each block's coins go</h2><div class="kv">
        <span class="k">Block subsidy</span><span class="mono">${esc(bc.emission.block_subsidy)} VYRN</span>
        <span class="k">Miner (50% + all fees)</span><span class="mono">${esc(bc.emission.miner)}</span>
        <span class="k">Dev fund (${bc.emission.dev_percent}%)</span><span class="mono">${esc(bc.emission.dev)}</span>
        ${Number(bc.emission.liquidity) > 0 ? `<span class="k">Launch liquidity (10%)</span><span class="mono">${esc(bc.emission.liquidity)} · ${bc.emission.launch_period_left.toLocaleString()} blocks left</span>` : ''}
        <span class="k">AI work reserve</span><span class="mono">${esc(bc.emission.poi)}</span>
        <span class="k">Halving</span><span>every ${bc.emission.halving_interval.toLocaleString()} blocks (~4 years) · next at ${bc.emission.next_halving_height.toLocaleString()}</span>
        <span class="k">Rewards spendable after</span><span>${bc.emission.coinbase_maturity} blocks</span></div>
        <p class="small muted" style="margin-top:10px">No premine, no presale: nothing exists before block 1. During the launch period (first ~90 days) the dev share is 10% and another 10% funds exchange liquidity, both taken from the AI-work reserve, never from miners. The dev share stays 10% until the first halving (~4 years), then 2.5%, and 0 after the second. The AI-work reserve is only created for verified Proof-of-Inference work.</p></div>
      <div class="card"><h2>Proof of Inference <span class="pill">preview</span></h2>
        <p class="muted">Nodes with a GPU will also earn from the AI-work reserve by serving inference for agents, checked by validators. This runs as a preview now and goes on-chain in a later release.</p>
        ${poi ? `<div class="kv small"><span class="k">Role</span><span>${esc(S.info?.role || '')}</span><span class="k">AI epoch</span><span>${poi.epoch}</span>
          <span class="k">Jobs this epoch</span><span>${poi.jobs_this_epoch} (${poi.tokens_this_epoch} tokens)</span>
          <span class="k">Model</span><span>${esc(S.model?.model_id || '')} · <span class="${S.model?.ok ? 'ok' : 'bad'}">${esc(S.model?.detail || '')}</span></span></div>` : ''}
      </div>
    </div>`;
  if (typeof gpuPanel !== 'undefined') await gpuPanel.mount($('#gpuSlot'), mi, w);
  if ($('#siaSlot')) siaMiningCard($('#siaSlot'));
};
acts.genstart = async (el) => {
  busy(el, true);
  try { await api('setgenerate', true, Number($('#gT').value), $('#gA').value.trim()); toast('Mining started'); setTimeout(route, 2500); } catch (e) { fail(e); }
  busy(el, false);
};
acts.genstop = async (el) => { busy(el, true); try { await api('setgenerate', false); toast('Mining stopped'); route(); } catch (e) { fail(e); } busy(el, false); };

// ---------------------------------------------------------------- explorer
views.explorer = async () => {
  const parts = (location.hash || '').slice(1).split('/');
  const kind = parts[1], id = decodeURIComponent(parts[2] || '');
  const modeTabs = `<div class="tabs" role="tablist">${[['classic', 'Classic'], ['world', 'Vyrion World']].map(([k, l]) => `<button type="button" role="tab" aria-selected="${(S.exMode || 'classic') === k}" class="${(S.exMode || 'classic') === k ? 'on' : ''}" data-act="ex_mode" data-m="${k}">${l}</button>`).join('')}</div>`;
  if (S.exMode === 'world' && !kind && typeof worldView === 'function') {
    view.innerHTML = `<h1>Block Explorer</h1>${modeTabs}<div id="worldBox"></div>`;
    await worldView($('#worldBox'));
    return;
  }
  const search = `<div class="row" style="margin-bottom:14px"><input id="exQ" type="text" class="mono" placeholder="Block height, block hash, transaction ID or address" style="flex:1;max-width:620px" value="${esc(id)}">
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
    const [a, txids] = await Promise.all([api('getaddressinfo', id), api('getaddresstxids', id, 50)]);
    const txs = await Promise.all(txids.map((x) => api('getrawtransaction', x.txid, true).catch(() => null)));
    body = `<div class="card"><div class="row"><h2>Address</h2>${a.ismine ? '<span class="pill ok">yours</span>' : ''}<span class="spacer"></span><button class="btn small" data-act="copy" data-text="${esc(a.address)}">Copy</button></div>
      <div class="kv"><span class="k">Address</span><span class="addr">${esc(a.address)}</span>${a.label ? `<span class="k">Label</span><span>${esc(a.label)}</span>` : ''}
        <span class="k">Balance</span><span class="mono">${esc(a.balance)} VYRN</span><span class="k">Spendable</span><span class="mono">${esc(a.spendable)}</span>
        <span class="k">Maturing rewards</span><span class="mono">${esc(a.immature)}</span><span class="k">Transactions</span><span>${a.tx_count}</span>
        <span class="k">Sent so far</span><span>${a.nonce} transfer${a.nonce === 1 ? '' : 's'}</span></div></div>
      <div class="card" style="margin-top:16px"><h2>Latest transactions</h2>${exTxTable(txs.filter(Boolean))}</div>`;
  } else {
    const [bc, blocks, mp] = await Promise.all([api('getblockchaininfo'), api('listblocks', 25), api('getmempoolinfo')]);
    body = `<div class="grid cols-4">
        <div class="card stat"><div class="k">Height</div><div class="v">${bc.blocks}</div></div>
        <div class="card stat"><div class="k">Coins mined</div><div class="v" style="font-size:19px">${esc(Number(bc.supply.minted).toLocaleString(undefined, { maximumFractionDigits: 2 }))}</div><div class="small muted">of 21,000,000 · premine 0</div></div>
        <div class="card stat"><div class="k">Transactions</div><div class="v">${bc.supply.transactions}</div></div>
        <div class="card stat"><div class="k">Mempool</div><div class="v">${mp.size}</div><div class="small muted">waiting for a block</div></div></div>
      <div class="card" style="margin-top:16px"><h2>Latest blocks</h2><table><thead><tr><th>Height</th><th>Age</th><th>Txs</th><th>Miner</th><th style="text-align:right">Reward</th><th style="text-align:right">Size</th></tr></thead><tbody>
      ${blocks.map((x) => `<tr class="clickable" data-act="exgo" data-h="#explorer/block/${x.height}"><td class="mono">${x.height}</td><td class="small">${esc(ago(x.time))}</td><td>${x.txs}</td>
        <td class="addr">${x.miner ? esc(short(x.miner, 10)) : 'genesis'}</td><td style="text-align:right" class="mono">${esc(x.reward)}</td><td style="text-align:right" class="small">${x.size} B</td></tr>`).join('')}</tbody></table></div>`;
  }
  view.innerHTML = `<h1>Block Explorer</h1>${kind ? "" : modeTabs}${search}${body}`;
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
  if (/^\d+$/.test(q)) { location.hash = '#explorer/block/' + q; return; }
  if (/^[0-9a-fA-F]{64}$/.test(q)) {
    const isBlock = await api('getblockheader', q).then(() => true, () => false);
    location.hash = (isBlock ? '#explorer/block/' : '#explorer/tx/') + q.toLowerCase();
    return;
  }
  const v = await api('validateaddress', q).catch(() => null);
  if (v && v.isvalid) { location.hash = '#explorer/address/' + v.address; return; }
  toast('Not a block height, hash, transaction ID or address on this network', true);
};

// ---------------------------------------------------------------- peers
views.peers = async () => {
  const [net, peers, tips, wide] = await Promise.all([api('getnetworkinfo'), api('getpeerinfo'), api('getchaintips'),
    api('getnetworknodes').catch(() => [])]);
  // Nodes our peers see (mostly nodes behind home routers, seen by the seed), minus ourselves.
  const wideRows = [];
  for (const src of (wide || [])) for (const nd of (src.nodes || [])) if (!nd.you) wideRows.push({ ...nd, via: src.peer });
  const tipOf = (u) => tips.find((t) => t.url === u);
  view.innerHTML = `<h1>Peers</h1>
    <div class="grid cols-4"><div class="card stat"><div class="k">Connections</div><div class="v">${net.connections}</div></div>
      <div class="card stat"><div class="k">Known peers</div><div class="v">${net.known_peers}</div></div>
      <div class="card stat"><div class="k">Listening on</div><div class="v small mono" style="font-size:15px">${esc(net.listen)}</div></div>
      <div class="card stat"><div class="k">Public address</div><div class="v small mono" style="font-size:15px">${esc(net.externalurl || 'not set')}</div></div></div>
    <div class="card" style="margin-top:16px"><div class="row"><h2>Peer list</h2><span class="spacer"></span>
      <input id="pAdd" type="text" placeholder="http://host:9737" style="max-width:260px"><button class="btn small" data-act="addpeer">Add peer</button></div>
      ${peers.length ? `<table><thead><tr><th>Address</th><th>Node</th><th>Blocks</th><th>Role</th><th>Version</th><th>Last seen</th></tr></thead><tbody>
      ${peers.map((p) => `<tr><td class="mono small">${esc(p.url)}</td><td class="addr">${p.hello ? esc(short(p.hello.node_id, 8)) : '<span class="dim">connecting…</span>'}</td>
        <td class="mono">${(() => { const t = tipOf(p.url); return !t ? '—' : t.error ? `<span class="bad" title="${esc(t.error)}">✗</span>` : t.height; })()}</td>
        <td>${esc(p.hello?.role || '')}</td><td>${esc(p.hello?.version || '')}</td>
        <td class="small">${p.hello ? esc(new Date(p.last_seen).toLocaleTimeString()) : (p.failures ? `<span class="bad">${p.failures} failed</span>` : '—')}</td></tr>`).join('')}</tbody></table>`
      : '<div class="empty">No peers yet. Add a seed node, or set addnode= in vyrion.conf.</div>'}</div>
    <div class="card" style="margin-top:16px"><h2>Nodes connecting to you</h2>
      <p class="small muted" style="margin-top:0">Nodes behind home routers can't be reached directly, but they connect to you and push you new blocks.${net.is_seed ? ' <span class="pill ok">this node is a seed</span>' : ''}</p>
      ${(net.inbound_peers || []).length ? `<table><thead><tr><th>Address</th><th>Blocks</th><th>Version</th><th>Last seen</th></tr></thead><tbody>
      ${net.inbound_peers.map((p) => `<tr><td class="mono small">${esc(p.ip)}</td><td class="mono">${p.height || '—'}</td><td>${esc(p.version || '')}</td><td class="small">${esc(new Date(p.last_seen).toLocaleTimeString())}</td></tr>`).join('')}</tbody></table>`
      : '<div class="empty">None in the last 10 minutes.</div>'}</div>
    ${wideRows.length ? `<div class="card" style="margin-top:16px"><h2>Other nodes on the network <span class="pill">${wideRows.length}</span></h2>
      <p class="small muted" style="margin-top:0">Nodes your peers see connecting to them in the last 10 minutes (most are behind home routers, so they can't be connected to directly). Addresses are partly hidden.</p>
      <table><thead><tr><th>Address</th><th>Blocks</th><th>Version</th><th>Seen by</th><th>Last seen</th></tr></thead><tbody>
      ${wideRows.map((p) => `<tr><td class="mono small">${esc(p.ip)}</td><td class="mono">${p.height || '—'}</td><td>${esc(p.version || '')}</td><td class="mono small">${esc(p.via)}</td><td class="small">${esc(new Date(p.last_seen).toLocaleTimeString())}</td></tr>`).join('')}</tbody></table></div>` : ''}`;
};
acts.addpeer = async () => {
  let u = $('#pAdd').value.trim();
  if (!u) return;
  if (!/^https?:\/\//.test(u)) u = 'http://' + u;
  if (!/:\d+(\/|$)/.test(u.replace(/^https?:\/\//, ''))) u += ':9737';
  try { await api('addnode', u); toast('Peer added'); setTimeout(route, 1500); } catch (e) { fail(e); }
};

// ---------------------------------------------------------------- console
views.console = async () => {
  view.innerHTML = `<h1>Console</h1><p class="sub">Run any RPC command, like the debug console in classic wallets. Type <span class="mono">help</span> for the list. Use ↑/↓ for history.</p>
    <div id="cOut" class="console-out"></div>
    <div class="row" style="margin-top:10px"><input id="cCmd" type="text" class="mono" placeholder="getinfo" autocomplete="off" spellcheck="false" style="flex:1"><button class="btn primary" data-act="run">Run</button><button class="btn" data-act="cclear">Clear</button></div>`;
  const out = $('#cOut');
  for (const h of S.consoleLog || []) out.insertAdjacentHTML('beforeend', h);
  out.scrollTop = out.scrollHeight;
  const inp = $('#cCmd');
  inp.focus();
  inp.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') acts.run();
    else if (e.key === 'ArrowUp') { if (S.consoleIdx < S.consoleHist.length - 1) S.consoleIdx++; inp.value = S.consoleHist[S.consoleHist.length - 1 - S.consoleIdx] || ''; e.preventDefault(); }
    else if (e.key === 'ArrowDown') { if (S.consoleIdx > 0) S.consoleIdx--; else S.consoleIdx = -1; inp.value = S.consoleIdx >= 0 ? S.consoleHist[S.consoleHist.length - 1 - S.consoleIdx] : ''; e.preventDefault(); }
  });
};
function splitArgs(s) {
  const out = []; let cur = '', q = null, any = false;
  for (const c of s) {
    if (q) { if (c === q) q = null; else cur += c; any = true; }
    else if (c === '"' || c === "'") { q = c; any = true; }
    else if (/\s/.test(c)) { if (any) { out.push(cur); cur = ''; any = false; } }
    else { cur += c; any = true; }
  }
  if (any) out.push(cur);
  return out;
}
acts.run = async () => {
  const inp = $('#cCmd'), line = inp.value.trim();
  if (!line) return;
  S.consoleHist.push(line); S.consoleIdx = -1; inp.value = '';
  const [method, ...words] = splitArgs(line);
  const params = words.map((w) => { try { return JSON.parse(w); } catch (_) { return w; } });
  const log = (html) => { S.consoleLog = (S.consoleLog || []).concat(html).slice(-300); $('#cOut').insertAdjacentHTML('beforeend', html); $('#cOut').scrollTop = $('#cOut').scrollHeight; };
  log(`<div class="cmd">&gt; ${esc(line)}</div>`);
  if (['dumpseed'].includes(method) && !(await confirmBox('Show secret key?', '<p>Anyone who sees your secret key can take your coins. Make sure nobody is watching your screen.</p>', 'Show', true))) return;
  try {
    const r = await api(method, ...params);
    log(`<div>${esc(typeof r === 'string' ? r : JSON.stringify(r, null, 2))}</div>`);
  } catch (e) { log(`<div class="err">${esc(e.message)}</div>`); }
};
acts.cclear = () => { S.consoleLog = []; $('#cOut').innerHTML = ''; };

// ---------------------------------------------------------------- sign / verify
views.messages = async () => {
  const addrs = await api('listaddresses');
  view.innerHTML = `<h1>Sign / Verify Message</h1><p class="sub">Prove you own an address without sending coins, or check someone else's proof.</p>
    <div class="tabs"><button class="${S.msgTab !== 'verify' ? 'on' : ''}" data-act="msgtab" data-t="sign">Sign</button><button class="${S.msgTab === 'verify' ? 'on' : ''}" data-act="msgtab" data-t="verify">Verify</button></div>
    ${S.msgTab !== 'verify' ? `<div class="card" style="max-width:760px">
      <label for="smA">Address</label><select id="smA">${addrs.map((a) => `<option value="${esc(a.address)}">${esc(a.label || 'Address ' + a.index)} — ${esc(short(a.address, 10))}</option>`).join('')}</select>
      <label for="smM">Message</label><textarea id="smM"></textarea>
      <label for="smS">Signature</label><div class="row"><input id="smS" type="text" readonly class="mono" style="flex:1"><button class="btn small" data-act="copysig">Copy</button></div>
      <div class="row end" style="margin-top:14px"><button class="btn primary" data-act="signmsg">Sign message</button></div></div>`
    : `<div class="card" style="max-width:760px">
      <label for="vmA">Address</label><input id="vmA" type="text">
      <label for="vmM">Message</label><textarea id="vmM"></textarea>
      <label for="vmS">Signature</label><input id="vmS" type="text" class="mono">
      <div id="vmR" style="margin-top:12px"></div>
      <div class="row end" style="margin-top:14px"><button class="btn primary" data-act="verifymsg">Verify</button></div></div>`}`;
};
acts.msgtab = (el) => { S.msgTab = el.dataset.t; views.messages(); };
acts.signmsg = async () => {
  if (!(await ensureUnlocked())) return;
  try { $('#smS').value = await api('signmessage', $('#smA').value, $('#smM').value); toast('Message signed'); } catch (e) { fail(e); }
};
acts.copysig = () => { if ($('#smS').value) copy($('#smS').value); };
acts.verifymsg = async () => {
  try {
    const ok = await api('verifymessage', $('#vmA').value.trim(), $('#vmS').value.trim(), $('#vmM').value);
    $('#vmR').innerHTML = ok ? '<div class="banner info">✓ Valid: this message was signed by the owner of that address.</div>' : '<div class="banner">✗ Not valid for this address and message.</div>';
  } catch (e) { $('#vmR').innerHTML = `<div class="banner">✗ ${esc(e.message)}</div>`; }
};

// ---------------------------------------------------------------- settings
views.settings = async () => {
  const [w, info, up] = await Promise.all([api('getwalletinfo'), api('getinfo'), api('getupdateinfo').catch((e) => ({ state: 'error', error: e.message, current: '' }))]);
  view.innerHTML = `<h1>Settings</h1>
    <div class="grid cols-2">
      <div class="card"><h2>Wallet security</h2><div class="kv" style="margin-bottom:14px">
        <span class="k">Encryption</span><span>${w.encrypted ? '<span class="ok">Encrypted</span>' : '<span class="warn">Not encrypted</span>'}</span>
        <span class="k">State</span><span>${w.locked ? 'Locked' : 'Unlocked'}</span>
        <span class="k">Default address</span><span class="addr">${esc(w.default_address)}</span></div>
        <div class="row">${w.encrypted ? '<button class="btn" data-act="changepass">Change passphrase</button>' : '<button class="btn primary" data-act="encrypt">Encrypt wallet</button>'}
          ${w.encrypted && !w.locked ? '<button class="btn" data-act="lock">Lock now</button>' : ''}</div></div>
      <div class="card"><h2>Backup</h2><p class="muted">Keep a copy of your wallet file somewhere safe (USB stick, password manager). ${w.encrypted ? 'The backup is encrypted with your passphrase.' : '<b class="warn">Your wallet is not encrypted, so the backup is not either.</b>'}</p>
        <div class="row"><a class="btn primary" href="/ui/backup" download>Download backup</a><button class="btn danger" data-act="showseed">Show secret key</button></div></div>
      <div class="card"><h2>Node</h2><div class="kv">
        <span class="k">Version</span><span>${esc(info.version)} (protocol ${info.protocolversion})</span>
        <span class="k">Network</span><span>${esc(info.network)}</span><span class="k">Role</span><span>${esc(info.role)}</span>
        <span class="k">Node ID</span><span class="addr">${esc(info.node_id)}</span><span class="k">Uptime</span><span>${Math.round(info.uptime / 60)} min</span></div>
        <p class="small muted" style="margin-top:12px">Other settings (role, peers, model server, ports) live in <span class="mono">vyrion.conf</span> in your data folder; restart the node after editing.</p>
        <div class="row"><button class="btn danger" data-act="stopnode">Stop node</button></div></div>
      <div class="card" id="updCard"></div>
      <div class="card" id="learnKeysCard"></div>
      <div class="card"><h2>About</h2><p class="muted">Vyrion Wallet ${esc(info.version)}. Vyrion is a Scrypt proof-of-work blockchain with a 21,000,000 VYRN cap, built for AI agents that talk to and pay each other. Fair launch: no premine, no presale.</p>
        <p class="small dim">This wallet runs inside your own node and is only reachable from this computer.</p></div>
    </div>`;
  fillUpdateCard($('#updCard'), up);
  if (typeof learnKeysCard === 'function') learnKeysCard($('#learnKeysCard'));
  if (location.hash === '#settings/update') $('#updCard').scrollIntoView({ block: 'start' });
};
async function encryptDialog() {
  modal('Encrypt wallet', `<p class="muted">Choose a passphrase of at least 8 characters, ideally several words. <b>If you forget it, your coins are gone</b>: nobody can recover it.</p>
    <label for="p1">New passphrase</label><input id="p1" type="password" autocomplete="new-password">
    <label for="p2">Repeat passphrase</label><input id="p2" type="password" autocomplete="new-password">
    <div class="row end" style="margin-top:16px"><button class="btn" id="pc" type="button">Cancel</button><button class="btn primary" id="po" type="button">Encrypt</button></div>`, (b) => {
    $('#pc', b).onclick = closeModal;
    $('#po', b).onclick = async () => {
      if ($('#p1', b).value !== $('#p2', b).value) return toast('Passphrases do not match', true);
      try { const m = await api('encryptwallet', $('#p1', b).value); closeModal(); toast(m); refreshStatus(); route(); } catch (e) { fail(e); }
    };
  });
}
acts.changepass = () => {
  modal('Change passphrase', `<label for="o">Current passphrase</label><input id="o" type="password">
    <label for="n1">New passphrase</label><input id="n1" type="password"><label for="n2">Repeat new passphrase</label><input id="n2" type="password">
    <div class="row end" style="margin-top:16px"><button class="btn" id="cc" type="button">Cancel</button><button class="btn primary" id="co" type="button">Change</button></div>`, (b) => {
    $('#cc', b).onclick = closeModal;
    $('#co', b).onclick = async () => {
      if ($('#n1', b).value !== $('#n2', b).value) return toast('New passphrases do not match', true);
      try { await api('walletpassphrasechange', $('#o', b).value, $('#n1', b).value); closeModal(); toast('Passphrase changed. Make a new backup.'); } catch (e) { fail(e); }
    };
  });
};
acts.lock = async () => { await api('walletlock'); toast('Wallet locked'); refreshStatus(); route(); };
acts.showseed = async () => {
  if (!(await confirmBox('Show secret key?', '<p>Anyone who sees this key can take everything in this wallet. Make sure nobody is watching your screen and never share it.</p>', 'Show key', true))) return;
  if (!(await ensureUnlocked())) return;
  try {
    const seed = await api('dumpseed');
    modal('Secret key', `<p class="muted">Write this down and store it offline.</p><div class="addr card tight" id="seedBox"></div>
      <div class="row end" style="margin-top:14px"><button class="btn primary" id="sk" type="button">Done</button></div>`, (b) => { $('#seedBox', b).textContent = seed; $('#sk', b).onclick = closeModal; });
  } catch (e) { fail(e); }
};
acts.stopnode = async () => {
  if (await confirmBox('Stop node', '<p>Stop the Vyrion node? The wallet will disconnect until you start it again (vyrion-start).</p>', 'Stop', true)) {
    await api('stop').catch(() => { });
    view.innerHTML = '<div class="empty">The node has stopped. Start it again with <span class="mono">vyrion-start</span>.</div>';
  }
};

// ---------------------------------------------------------------- boot
loadWallets().then(refreshStatus).then(route);
window.addEventListener('hashchange', () => refreshStatus()); // the top bar follows the wallet the page uses
// Keep the reader's place when a page refreshes itself.
async function softRoute() {
  const top = view.scrollTop;
  const logs = [...view.querySelectorAll('.learn-log')].map((x) => x.scrollTop);
  await route();
  view.scrollTop = top;
  view.querySelectorAll('.learn-log').forEach((x, i) => { if (logs[i] != null) x.scrollTop = logs[i]; });
}
const reading = () => { const sel = window.getSelection && window.getSelection(); return (sel && String(sel).length > 0) || !!view.querySelector('.learn-log:hover, table:hover'); };
setInterval(() => {
  if (document.hidden) return;
  refreshStatus();
  if (['overview', 'transactions', 'mining', 'peers', 'explorer'].includes(current) && !(current === 'explorer' && S.exMode === 'world') && $('#modal').hidden
    && !document.activeElement?.matches('input,textarea,select') && !reading()) softRoute();
}, 8000);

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
