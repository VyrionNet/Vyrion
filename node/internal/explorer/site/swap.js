/* vyrionnet.com/swap: buy VYRN from a Base wallet (Coinbase Wallet, MetaMask,
   Rabby, … through EIP-6963 / EIP-1193). The board (this site's
   /api/v1/board/*) lists sellers' offers; the seller's own Vyrion wallet
   locks the VYRN for the buyer; this page has the buyer's wallet lock the
   payment in the Vyrion swap contract on Base with exactly the matching
   terms, then follows the swap to the end (and offers a refund if the
   seller never claims). No keys or coins pass through this site.
   All dynamic text goes through esc(). */
'use strict';

const $ = (s, el) => (el || document).querySelector(s);
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c]);
const ZERO = '0x0000000000000000000000000000000000000000';
const SEL = { lock: '34e1fd00', refund: '7249fbb6', approve: '095ea7b3', allowance: 'dd62ed3e', balanceOf: '70a08231' };
const CHAINS = {
  8453: { chainName: 'Base', rpcUrls: ['https://mainnet.base.org'], blockExplorerUrls: ['https://basescan.org'], nativeCurrency: { name: 'Ether', symbol: 'ETH', decimals: 18 } },
  84532: { chainName: 'Base Sepolia', rpcUrls: ['https://sepolia.base.org'], blockExplorerUrls: ['https://sepolia.basescan.org'], nativeCurrency: { name: 'Ether', symbol: 'ETH', decimals: 18 } },
};
const B = { info: null, offers: [], coin: 'USDC', wallets: [], provider: null, account: '', chain: 0, take: null, view: null, buying: null, busy: false, timer: 0, det: false };
const store = {
  get(k) { try { return JSON.parse(localStorage.getItem('vyrion.swap.' + k)); } catch (e) { return null; } },
  set(k, v) { try { v == null ? localStorage.removeItem('vyrion.swap.' + k) : localStorage.setItem('vyrion.swap.' + k, JSON.stringify(v)); } catch (e) { /* storage off */ } },
};

function toast(msg, bad) {
  const t = document.createElement('div');
  t.className = 'toast' + (bad ? ' error' : '');
  t.textContent = msg;
  $('#toasts').appendChild(t);
  setTimeout(() => t.remove(), bad ? 7000 : 4000);
}
async function api(path, body) {
  const r = await fetch('/api/v1/board/' + path, body ? { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) } : {});
  let j = {};
  try { j = await r.json(); } catch (e) { /* not JSON */ }
  if (!r.ok) throw new Error(j.error || 'HTTP ' + r.status);
  return j;
}
const short = (a) => (a && a.length > 14 ? a.slice(0, 6) + '…' + a.slice(-4) : a || '');
const when = (unix) => new Date(unix * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
function left(unix) {
  const s = Math.round(unix - Date.now() / 1000);
  if (s <= 0) return 'now';
  if (s < 90) return s + ' s';
  if (s < 5400) return Math.ceil(s / 60) + ' min';
  return (s / 3600).toFixed(1) + ' h';
}
const icon = (c) => `<span class="bs-ico ${c === 'USDC' ? 'u' : 'e'}" aria-hidden="true">${c === 'USDC' ? '$' : 'Ξ'}</span>`;
const scan = () => (B.info && B.info.chain_id === 84532 ? 'https://sepolia.basescan.org' : 'https://basescan.org');

// ---- decimal and ABI helpers (BigInt, no floats) ----------------------------------
function units(s, dec) { // "1.5" -> 1500000n (dec 6)
  const m = /^(\d+)(?:\.(\d+))?$/.exec(String(s).trim());
  if (!m || (m[2] || '').length > dec) return null;
  return BigInt(m[1] + (m[2] || '').padEnd(dec, '0'));
}
function fmt(v, dec, keep) { // 1500000n -> "1.5"
  let s = v.toString().padStart(dec + 1, '0');
  let w = s.slice(0, s.length - dec), f = s.slice(s.length - dec).replace(/0+$/, '');
  if (keep !== undefined && f.length > keep) f = f.slice(0, keep).replace(/0+$/, '');
  return f ? w + '.' + f : w;
}
const word = (hex) => hex.replace(/^0x/, '').toLowerCase().padStart(64, '0');
const wAddr = (a) => word(a);
const wUint = (v) => word(BigInt(v).toString(16));
const hexv = (v) => '0x' + BigInt(v).toString(16);

// ---- wallet (EIP-6963 discovery, EIP-1193 calls) ----------------------------------
window.addEventListener('eip6963:announceProvider', (e) => {
  const d = e.detail;
  if (!d || !d.provider || !d.info || B.wallets.some((w) => w.info.uuid === d.info.uuid)) return;
  B.wallets.push(d);
  renderWallet();
});
function discover() {
  window.dispatchEvent(new Event('eip6963:requestProvider'));
  setTimeout(() => { if (!B.wallets.length && window.ethereum) { B.wallets.push({ info: { uuid: 'injected', name: window.ethereum.isCoinbaseWallet ? 'Coinbase Wallet' : 'Browser wallet', icon: '' }, provider: window.ethereum }); } renderWallet(); }, 350);
}
const req = (method, params) => B.provider.request({ method, params: params || [] });

async function connect(w) {
  try {
    B.provider = w.provider;
    const acc = await req('eth_requestAccounts');
    B.account = (acc && acc[0]) || '';
    B.chain = parseInt(await req('eth_chainId'), 16);
    store.set('wallet', w.info.uuid);
    if (B.provider.on) {
      B.provider.on('accountsChanged', (a) => { B.account = (a && a[0]) || ''; renderWallet(); renderBuy(); renderTake(); });
      B.provider.on('chainChanged', (c) => { B.chain = parseInt(c, 16); renderWallet(); renderTake(); });
    }
  } catch (e) { B.provider = null; toast(e.message || 'The wallet did not connect', true); }
  renderWallet(); renderBuy(); renderTake();
}
async function ensureChain() {
  const want = B.info.chain_id;
  if (B.chain === want) return;
  const id = '0x' + want.toString(16);
  try {
    await req('wallet_switchEthereumChain', [{ chainId: id }]);
  } catch (e) {
    if (e.code !== 4902 && !(e.data && e.data.originalError && e.data.originalError.code === 4902)) throw e;
    await req('wallet_addEthereumChain', [{ chainId: id, ...CHAINS[want] }]);
  }
  B.chain = parseInt(await req('eth_chainId'), 16);
  if (B.chain !== want) throw new Error('Switch your wallet to ' + CHAINS[want].chainName);
}
async function call(to, data) { return req('eth_call', [{ to, data: '0x' + data }, 'latest']); }
async function sendTx(tx, what) {
  await ensureChain();
  const hash = await req('eth_sendTransaction', [{ from: B.account, ...tx }]);
  toast(what + ' sent; waiting for Base to include it…');
  for (let i = 0; i < 120; i++) { // about 4 minutes
    await new Promise((r) => setTimeout(r, 2000));
    const rc = await req('eth_getTransactionReceipt', [hash]).catch(() => null);
    if (rc && rc.blockNumber) {
      if (rc.status !== '0x1') throw new Error(what + ' failed on Base (transaction ' + short(hash) + ')');
      return hash;
    }
  }
  throw new Error(what + ' is taking long: check your wallet\'s activity, then reload this page');
}

function renderWallet() {
  const el = $('#bsWallet');
  if (B.account) {
    const wrong = B.info && B.chain !== B.info.chain_id;
    el.innerHTML = `<div class="grow"><div class="small muted">Base wallet</div><b class="mono">${esc(short(B.account))}</b>
      ${wrong ? ` <span class="pill warn">on another network</span>` : ` <span class="pill ok">${esc(CHAINS[B.info ? B.info.chain_id : 8453].chainName)}</span>`}</div>
      ${wrong ? '<button class="btn primary" data-act="switch" type="button">Switch to Base</button>' : ''}`;
    return;
  }
  const ws = B.wallets;
  el.innerHTML = `<div class="grow"><b>Connect your Base wallet</b><div class="small muted">${ws.length ? 'Pick your wallet. Connecting shares your address only; every payment needs your approval in the wallet.' : 'No wallet found in this browser. Open this page in Coinbase Wallet (Browser tab) or a browser with a wallet extension.'}</div></div>
    <div class="bs-wl">${ws.map((w, i) => `<button class="btn primary" data-act="connect" data-i="${i}" type="button">${/^data:image\//.test(w.info.icon || '') ? `<img src="${esc(w.info.icon)}" alt="">` : ''}${esc(w.info.name || 'Wallet')}</button>`).join('')}</div>`;
}

// ---- offers ------------------------------------------------------------------------
async function loadOffers() {
  try { B.offers = (await api('offers')).offers || []; } catch (e) { $('#bsOffers').innerHTML = `<div class="muted">${esc(e.message)}</div>`; return; }
  renderOffers();
}
function renderOffers() {
  const list = B.offers.filter((o) => o.coin === B.coin).sort((a, b) => Number(a.price) - Number(b.price));
  const has = (c) => B.offers.some((o) => o.coin === c);
  $('#bsOffers').innerHTML = `<h2>Offers</h2>
    <div class="bs-tabs" role="tablist">${['USDC', 'ETH'].map((c) => `<button type="button" role="tab" aria-selected="${c === B.coin}" class="${c === B.coin ? 'on' : ''}" data-act="coin" data-coin="${c}">Pay with ${c}${has(c) ? '' : ' (none)'}</button>`).join('')}</div>
    ${list.length ? list.map((o) => `<div class="bs-off">${icon(o.coin)}
      <div><div class="p">${esc(o.price)} ${esc(o.coin)} <span class="m">per VYRN</span></div>
        <div class="m">${esc(o.vyrn_available)} VYRN available · from ${esc(o.vyrn_min)} VYRN${o.completed ? ` · ${o.completed} sold` : ''}${o.busy ? ' · <b>busy right now</b>' : ''}</div></div>
      <button class="btn ${o.busy ? '' : 'primary'}" data-act="pick" data-id="${esc(o.id)}" type="button"${o.busy || B.take ? ' disabled' : ''}>Buy</button></div>`).join('')
    : `<p class="muted">No ${esc(B.coin)} offers right now. Sellers post them from the Vyrion wallet; check back soon${has(B.coin === 'USDC' ? 'ETH' : 'USDC') ? ', or pay with ' + (B.coin === 'USDC' ? 'ETH' : 'USDC') : ''}.</p>`}`;
}

// ---- buying --------------------------------------------------------------------------
function renderBuy() {
  const el = $('#bsBuy');
  const b = B.buying;
  if (!b || B.take) { el.innerHTML = ''; return; }
  const o = b.offer;
  el.innerHTML = `<div class="card bs-form"><h2>Buy VYRN for ${esc(o.coin)}</h2>
    <p class="small muted bs-m0">${esc(o.price)} ${esc(o.coin)} per VYRN · ${esc(o.vyrn_min)} to ${esc(o.vyrn_available)} VYRN</p>
    <label for="bsAmt">VYRN to buy</label><input id="bsAmt" type="text" inputmode="decimal" autocomplete="off" value="${esc(b.vyrn || o.vyrn_min)}">
    <label for="bsAddr">Your Vyrion address (receives the VYRN)</label><input id="bsAddr" type="text" spellcheck="false" autocomplete="off" placeholder="From the Vyrion wallet: Receive" value="${esc(b.addr || store.get('vaddr') || '')}">
    <div class="bs-total" id="bsTotal"></div>
    <p class="small muted" id="bsGas"></p>
    <div class="row end bs-row"><button class="btn" data-act="cancelBuy" type="button">Back</button>
      <button class="btn primary" data-act="sign" type="button"${B.account ? '' : ' disabled'}>${B.account ? 'Sign and buy' : 'Connect a wallet first'}</button></div>
    <p class="small dim">Signing is free: it is a message, not a transaction. You pay in the next step, only after the seller's VYRN are locked for you.</p></div>`;
  const upd = () => {
    const v = units($('#bsAmt').value, 8), p = units(o.price, o.coin === 'USDC' ? 6 : 8);
    if (v == null || p == null || v <= 0n) { $('#bsTotal').textContent = ''; return; }
    const n = v * p, q = n / 100000000n + (n % 100000000n ? 1n : 0n); // rounded up, as the board does
    $('#bsTotal').textContent = `You pay ${fmt(q, o.coin === 'USDC' ? 6 : 8)} ${o.coin}`;
    $('#bsGas').textContent = o.coin === 'USDC' ? 'Plus Base network fees in ETH (two small transactions: approve, then lock; usually under $0.05).' : 'Plus a Base network fee (usually under $0.05).';
  };
  $('#bsAmt').addEventListener('input', upd);
  upd();
}

async function sign() {
  const b = B.buying;
  const vyrn = $('#bsAmt').value.trim(), addr = $('#bsAddr').value.trim();
  if (!vyrn || !addr) return toast('Enter the amount and your Vyrion address', true);
  b.vyrn = vyrn; b.addr = addr;
  B.busy = true;
  try {
    const q = await api('quote', { offer_id: b.offer.id, vyrn, buyer_v: addr, buyer_base: B.account });
    store.set('vaddr', q.buyer_v);
    const hexMsg = '0x' + Array.from(new TextEncoder().encode(q.text), (x) => x.toString(16).padStart(2, '0')).join('');
    const sig = await req('personal_sign', [hexMsg, B.account]);
    const t = await api('take', { offer_id: q.offer_id, vyrn: q.vyrn, buyer_v: q.buyer_v, buyer_base: q.buyer_base, time: q.time, sig });
    B.take = { id: t.id, buyer_base: t.buyer_base };
    store.set('take', B.take);
    B.view = t; B.buying = null;
    renderBuy(); renderOffers(); renderTake(); poll();
  } catch (e) { toast(e.message || String(e), true); } finally { B.busy = false; }
}

// ---- following a purchase ------------------------------------------------------------
async function poll() {
  clearTimeout(B.timer);
  if (!B.take) return;
  try {
    B.view = await api('take/' + B.take.id);
    renderTake();
  } catch (e) {
    if (/no such purchase/.test(e.message)) { B.take = null; store.set('take', null); B.view = null; renderTake(); renderOffers(); return; }
  }
  const s = B.view && B.view.state;
  B.timer = setTimeout(poll, s === 'done' || s === 'rejected' ? 30000 : 4000);
}

function renderTake() {
  const el = $('#bsNotice');
  const v = B.view;
  if (!B.take || !v) { el.innerHTML = ''; return; }
  const now = Date.now() / 1000;
  const s = v.state, base = v.base_lock_state || 'none', vl = v.vyrion_lock;
  const paid = base === 'locked' || base === 'claimed' || base === 'refunded';
  const done = s === 'done' || (vl && vl.status === 'claimed' && vl.claim_address === v.buyer_v);
  const step = done ? 4 : (base === 'claimed' || s === 'claimed') ? 3 : paid ? 2 : s === 'locked' ? 1 : 0;
  const ended = s === 'rejected' || s === 'expired';
  const steps = ['The seller\'s wallet accepts and locks your VYRN', 'You lock your payment on Base', 'The seller claims the payment (this releases your VYRN)', 'Your VYRN are sent to your Vyrion address'];
  let body = '', act = '';
  if (done) body = `<p class="bs-big"><b>Done.</b> ${esc(v.vyrn)} VYRN are on their way to <span class="mono">${esc(short(v.buyer_v))}</span> (they show in your Vyrion wallet once the claim is in a block, usually within a few minutes).</p>`;
  else if (ended && !paid) body = `<p class="bs-big"><b>This purchase did not go ahead.</b> ${esc(v.note || '')} Nothing was taken from you.</p>`;
  else if (s === 'new') body = `<p>Waiting for the seller's wallet to accept and lock your VYRN (usually within a minute). ${esc(v.note || '')}</p>`;
  else if (s === 'locked' && !paid) {
    if (v.pay_ok) {
      body = `<p class="bs-big">The seller locked <b class="mono">${esc(v.vyrn)} VYRN</b> for you. Now pay <b class="mono">${esc(v.coin_amount)} ${esc(v.coin)}</b> into the swap contract, within <b>${esc(left(v.lock_by))}</b> (by ${esc(when(v.lock_by))}).</p>`;
      act = `<button class="btn primary" data-act="pay" type="button"${B.busy ? ' disabled' : ''}>${v.coin === 'USDC' ? 'Approve and pay' : 'Pay'} ${esc(v.coin_amount)} ${esc(v.coin)}</button>`;
    } else body = `<p>${esc(v.pay_wait || 'Waiting…')}</p>`;
  } else if (base === 'locked' && !ended) body = `<p>Your payment is locked on Base. Waiting for the seller's wallet to claim it, which releases your VYRN. If it does not, you can take your payment back after ${esc(when(v.base_expiry))}.</p>`;
  else if (base === 'locked' && ended) {
    body = `<p class="bs-big">The seller did not claim your payment. ${now >= v.base_expiry + 30 ? 'Take it back now:' : `You can take it back after <b>${esc(when(v.base_expiry))}</b> (in ${esc(left(v.base_expiry + 30))}).`}</p>`;
    if (now >= v.base_expiry + 30) act = `<button class="btn primary" data-act="refund" type="button"${B.busy ? ' disabled' : ''}>Refund my ${esc(v.coin)}</button>`;
  } else if (base === 'refunded') body = '<p class="bs-big"><b>Refunded.</b> Your payment went back to your Base wallet.</p>';
  else if (base === 'claimed' || s === 'claimed') {
    body = '<p>The seller claimed your payment; the claim that sends your VYRN is on its way.</p>';
    if (v.secret && vl && vl.status === 'active' && now - v.updated > 120) act = '<button class="btn primary" data-act="claim" type="button">Send my VYRN claim now</button>';
  }
  const wrongAcct = B.account && v.buyer_base && B.account.toLowerCase() !== v.buyer_base.toLowerCase();
  el.innerHTML = `<section class="card ${ended && paid && base === 'locked' ? 'bs-warn' : ''}"><h2>Your purchase: ${esc(v.vyrn)} VYRN for ${esc(v.coin_amount)} ${esc(v.coin)}</h2>
    <ol class="bs-steps">${steps.map((t, i) => `<li class="${i < step ? 'on' : i === step && !ended ? 'cur' : ended && i === step ? 'bad' : ''}"><i></i><span>${esc(t)}</span></li>`).join('')}</ol>
    ${body}
    ${wrongAcct ? `<p class="small bs-amber">Your wallet is on another account: switch to ${esc(short(v.buyer_base))} to pay or refund.</p>` : ''}
    <div class="row bs-row">${act}${done || (ended && !paid) || base === 'refunded' ? '<button class="btn" data-act="newBuy" type="button">Buy more</button>' : ''}<button class="btn small" data-act="details" type="button">Details</button></div>
    <div id="bsDetails"${B.det ? '' : ' hidden'}>${detailsHTML(v)}</div></section>`;
}
function detailsHTML(v) {
  const rows = [['Purchase id', v.id], ['Pays from', v.buyer_base], ['VYRN to', v.buyer_v], ['Seller (Base)', v.maker_base],
    ['Seller\'s VYRN lock', v.vlock], ['Swap hash', v.hash], ['Your Base lock', v.lock_id], ['Your lock ends', v.base_expiry ? new Date(v.base_expiry * 1000).toLocaleString() : ''],
    ['Swap contract', v.contract], ['Secret', v.secret]].filter((r) => r[1]);
  return `<div class="kv small bs-mt">${rows.map((r) => `<span class="muted">${esc(r[0])}</span><span class="mono">${esc(r[1])}</span>`).join('')}</div>
    ${v.secret && v.vlock ? `<p class="small muted">To claim by hand in the Vyrion wallet's console: <span class="mono">claimlock ${esc(v.vlock)} ${esc(v.secret)}</span></p>` : ''}
    ${v.lock_id ? `<p class="small"><a href="${scan()}/address/${esc(v.contract)}" rel="noopener">The contract on Basescan</a></p>` : ''}`;
}

async function pay() {
  const v = B.view;
  if (!v || !v.pay_ok) return;
  if (B.account.toLowerCase() !== v.buyer_base.toLowerCase()) return toast('Switch your wallet to ' + short(v.buyer_base), true);
  // the terms must be exactly what the board shows and the seller locked against
  const token = v.coin === 'USDC' ? B.info.usdc : ZERO;
  if (v.contract.toLowerCase() !== B.info.contract.toLowerCase() || v.token.toLowerCase() !== token.toLowerCase() || v.chain_id !== B.info.chain_id) return toast('The purchase terms do not match this site\'s contract: not paying', true);
  if (!/^[0-9a-f]{64}$/.test(v.hash) || !/^0x[0-9a-fA-F]{40}$/.test(v.maker_base) || !(v.base_expiry > Date.now() / 1000 + 3600)) return toast('The purchase terms look wrong: not paying', true);
  if (Date.now() / 1000 > v.lock_by - 30) return toast('The time to pay has passed', true);
  const amount = BigInt(v.base_amount);
  B.busy = true; renderTake();
  try {
    await ensureChain();
    const lockData = SEL.lock + wAddr(v.maker_base) + wAddr(token) + wUint(amount) + word(v.hash) + wUint(v.base_expiry);
    if (v.coin === 'USDC') {
      const bal = BigInt(await call(token, SEL.balanceOf + wAddr(B.account)));
      if (bal < amount) throw new Error(`Your wallet holds ${fmt(bal, 6)} USDC on Base; this purchase needs ${v.coin_amount}`);
      const al = BigInt(await call(token, SEL.allowance + wAddr(B.account) + wAddr(v.contract)));
      if (al < amount) await sendTx({ to: token, data: '0x' + SEL.approve + wAddr(v.contract) + wUint(amount) }, 'Approval');
      await sendTx({ to: v.contract, data: '0x' + lockData }, 'Payment');
    } else {
      const bal = BigInt(await req('eth_getBalance', [B.account, 'latest']));
      if (bal < amount) throw new Error(`Your wallet holds ${fmt(bal, 18, 6)} ETH on Base; this purchase needs ${v.coin_amount} plus a little for the fee`);
      await sendTx({ to: v.contract, data: '0x' + lockData, value: hexv(amount) }, 'Payment');
    }
    toast('Payment locked. The seller\'s wallet claims it next, which releases your VYRN.');
  } catch (e) { toast(e.message || String(e), true); } finally { B.busy = false; poll(); }
}
async function refund() {
  const v = B.view;
  if (!v || !v.lock_id) return;
  B.busy = true; renderTake();
  try { await sendTx({ to: v.contract, data: '0x' + SEL.refund + word(v.lock_id) }, 'Refund'); toast('Refunded'); } catch (e) { toast(e.message || String(e), true); } finally { B.busy = false; poll(); }
}

// ---- events --------------------------------------------------------------------------
document.addEventListener('click', async (e) => {
  const el = e.target.closest('[data-act]');
  if (!el) return;
  const a = el.dataset.act;
  if (a === 'connect') connect(B.wallets[Number(el.dataset.i)]);
  else if (a === 'switch') ensureChain().then(renderWallet, (x) => toast(x.message, true));
  else if (a === 'coin') { B.coin = el.dataset.coin; renderOffers(); }
  else if (a === 'pick') { const o = B.offers.find((x) => x.id === el.dataset.id); if (o) { B.buying = { offer: o }; renderBuy(); $('#bsBuy').scrollIntoView({ behavior: 'smooth', block: 'start' }); } }
  else if (a === 'cancelBuy') { B.buying = null; renderBuy(); }
  else if (a === 'sign') { if (!B.busy) { el.disabled = true; await sign(); el.disabled = false; } }
  else if (a === 'pay') pay();
  else if (a === 'refund') refund();
  else if (a === 'claim') { el.disabled = true; try { const r = await api('take/' + B.take.id + '/claim', {}); toast('Claim sent: ' + short(r.txid)); } catch (x) { toast(x.message, true); } poll(); }
  else if (a === 'details') { B.det = !B.det; const d = $('#bsDetails'); d.hidden = !B.det; }
  else if (a === 'newBuy') { B.take = null; B.view = null; store.set('take', null); renderTake(); renderOffers(); }
});

(async function start() {
  try { B.info = await api('info'); } catch (e) { $('#bsOffers').innerHTML = `<div class="muted">The offer board is not available: ${esc(e.message)}</div>`; return; }
  if (!B.info.enabled) { $('#bsOffers').innerHTML = '<div class="muted">The offer board opens once the Base swap contract is deployed.</div>'; return; }
  if (B.info.network !== 'main') { const n = $('#netBadge'); n.hidden = false; n.textContent = B.info.network + ' · ' + CHAINS[B.info.chain_id].chainName; }
  $('#bsContract').innerHTML = `Swap contract on ${esc(CHAINS[B.info.chain_id].chainName)}: <a class="mono" href="${scan()}/address/${esc(B.info.contract)}" rel="noopener">${esc(B.info.contract)}</a> (source in the Vyrion repository, contrib/base).`;
  renderWallet();
  discover();
  B.take = store.get('take');
  if (B.take) poll();
  await loadOffers();
  setInterval(() => { if (!document.hidden) loadOffers(); }, 20000);
  setInterval(() => { if (!document.hidden && B.view) renderTake(); }, 15000); // countdowns
})();
