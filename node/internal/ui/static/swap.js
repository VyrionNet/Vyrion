/* Atomic swaps of VYRN against Dogecoin, Litecoin, Dash, Bitcoin Cash, XRP
   and Stellar: a guided page.
   Two copy-paste codes, then the wallets do the rest; everything shown here
   comes from the node (swap*, coininfo, coinsend RPCs). All dynamic text
   goes through esc(). */
'use strict';

const SW = { flow: null, timer: null, open: new Set(), coin: 'DOGE', coins: [] };
const SW_NAMES = { DOGE: 'Dogecoin', LTC: 'Litecoin', DASH: 'Dash', BCH: 'Bitcoin Cash', XRP: 'XRP', XLM: 'Stellar', VYRN: 'Vyrion' };
const SW_EG = { DOGE: ['100', '250'], LTC: ['100', '0.8'], DASH: ['100', '2.5'], BCH: ['100', '0.3'], XRP: ['100', '40'], XLM: ['100', '300'] };
try { const c = localStorage.getItem('vyrion.swapcoin'); if (SW_NAMES[c] && c !== 'VYRN') SW.coin = c; } catch (e) { /* storage off */ }

// A coin's round mark: Vyrion's own logo, and for the other coins an
// original monogram disc in the coin's colour (not their logo artwork).
const SW_MARK = { DOGE: ['Ð', 'd'], LTC: ['Ł', 'l'], DASH: ['D', 's'], BCH: ['B', 'b'], XRP: ['X', 'x'], XLM: ['S', 'g'] };
function swIcon(c, big) {
  const cls = big ? 'swico big' : 'swico';
  if (c === 'VYRN') return `<img class="${cls} v" src="logo.png" alt="" aria-hidden="true">`;
  const m = SW_MARK[c] || [c.slice(0, 1), 'd'];
  return `<span class="${cls} ${m[1]}" aria-hidden="true">${esc(m[0])}</span>`;
}
// mark and ticker, for inline use ("you give [mark] XRP")
function swCoin(c) { return `<span class="swin">${swIcon(c)}<b>${esc(c)}</b></span>`; }
function swWhen(unix) { if (!unix) return '—'; const d = new Date(unix * 1000); return d.toLocaleString([], { weekday: 'short', hour: '2-digit', minute: '2-digit' }); }
function swLeft(unix) {
  const s = Math.round(unix - Date.now() / 1000);
  if (s <= 0) return 'now';
  if (s < 3600) return Math.ceil(s / 60) + ' min';
  return (s / 3600).toFixed(s < 36000 ? 1 : 0) + ' h';
}
function swInfo(t) { return SW.coins.find((c) => c.coin === t); }

views.swap = async () => {
  clearInterval(SW.timer);
  let err = '';
  try { SW.coins = await api('coininfo'); } catch (e) { err = e.message; SW.coins = []; }
  if (SW.coins.length && !swInfo(SW.coin)) SW.coin = SW.coins[0].coin;
  view.innerHTML = `
    <h1>Atomic Swap <span class="pill">VYRN ⇄ DOGE · LTC · DASH · BCH · XRP · XLM</span></h1>
    <p class="sub">Trade directly with another person. No exchange holds your coins: both sides lock their coins on their own chains, and either both trades go through or both sides get their coins back automatically.</p>
    ${err ? `<div class="card swarn"><b>Swaps are not available right now.</b> ${esc(err)}</div>` : ''}
    ${S.wallet && S.wallet.locked ? '<div class="card swarn"><b>Unlock your wallet.</b> Swaps need it unlocked to lock, claim and refund, and the wallet should stay open until a swap finishes.</div>' : ''}
    <div class="swpick" role="radiogroup" aria-label="Coin to trade VYRN with"><span class="small muted">Trade VYRN with</span>
      ${SW.coins.map((c) => `<button type="button" role="radio" aria-checked="${c.coin === SW.coin}" class="swpk ${c.coin === SW.coin ? 'on' : ''}" data-act="swPick" data-coin="${esc(c.coin)}" title="${esc(c.name)} (${esc(c.coin)})">${swIcon(c.coin)}<span>${esc(c.name)}</span></button>`).join('')}
    </div>
    <div class="swap-acts" id="swActs">${actsHTML()}</div>
    <div id="swFlow"></div>
    <div class="grid cols-2" style="margin-top:16px">
      <div class="card" id="swCoins">${coinsCard()}</div>
      <div class="card"><h2>How it works</h2>
        <ol class="swhow">
          <li><b>Agree.</b> One person makes an offer and sends the <i>offer code</i>; the other accepts and sends back an <i>accept code</i>.</li>
          <li><b>The offer maker locks first.</b> Their coins are locked so that only the other person can take them, and only with a secret.</li>
          <li><b>The other side locks second,</b> after the first lock has enough confirmations.</li>
          <li><b>Claims.</b> The maker claims, which reveals the secret; the other wallet sees it and claims too. Done.</li>
        </ol>
        <p class="small muted">If someone stops halfway, nobody can take your coins: each lock has a deadline (12 or 26 hours) after which it returns to its owner. Keep your wallet open and unlocked until your swap shows <i>Done</i>. Each chain charges a small network fee.</p>
      </div>
    </div>
    <h2 style="margin-top:22px">Your swaps</h2>
    <div id="swList"><div class="muted">Loading…</div></div>`;
  if (SW.flow) renderFlow();
  await swRefresh();
  SW.timer = setInterval(() => { if (current === 'swap' && !document.hidden) swRefresh(); else if (current !== 'swap') clearInterval(SW.timer); }, 5000);
};

function actsHTML() {
  const c = SW.coin;
  return `<button class="card swap-act" data-act="swSell" type="button"${SW.coins.length ? '' : ' disabled'}><span class="swi">${swIcon('VYRN', true)}<i>→</i>${swIcon(c, true)}</span><h3>Sell VYRN for ${esc(c)}</h3><p class="small muted">Make an offer: you give VYRN, you get ${esc(SW_NAMES[c])}.</p></button>
      <button class="card swap-act" data-act="swBuy" type="button"${SW.coins.length ? '' : ' disabled'}><span class="swi">${swIcon(c, true)}<i>→</i>${swIcon('VYRN', true)}</span><h3>Buy VYRN with ${esc(c)}</h3><p class="small muted">Make an offer: you give ${esc(SW_NAMES[c])}, you get VYRN.</p></button>
      <button class="card swap-act" data-act="swCode" type="button"><span class="swi">⧉</span><h3>I have a code</h3><p class="small muted">Paste an offer someone sent you (any coin), or the accept code for your offer.</p></button>`;
}

function coinsCard() {
  if (!SW.coins.length) return '<h2>Your coins</h2><div class="muted small">Not available</div>';
  return `<h2>Your coins</h2>
    <p class="small muted" style="margin-top:0">This wallet's own address on each chain, made from your recovery phrase (your backup covers them). Send coins here to sell them in a swap; coins you buy arrive here.</p>
    ${SW.coins.map((c) => `<div class="swrow">
      <div class="swrow-h">${swIcon(c.coin)}<b>${esc(c.name)}</b>
        <span class="mono swbal">${esc(c.balance)} ${esc(c.coin)}${Number(c.pending) ? ` <span class="pill warn">+${esc(c.pending)} pending</span>` : ''}</span></div>
      <div class="swrow-a"><span class="addr small">${esc(c.address || '—')}</span>
        ${c.address ? `<button class="btn small" data-act="copy" data-text="${esc(c.address)}" type="button">Copy</button><button class="btn small" data-act="coinSend" data-coin="${esc(c.coin)}" type="button">Send</button>` : ''}</div>
      ${c.coin === 'XRP' && !c.error ? '<div class="small dim">Shown: what is free above the XRP Ledger\'s account reserve.</div>' : ''}
      ${c.coin === 'XLM' && !c.error ? '<div class="small dim">Shown: what is free above the Stellar minimum balance.</div>' : ''}
      ${c.error ? `<div class="small" style="color:var(--amber)">${esc(c.error)}</div>` : ''}
    </div>`).join('')}
    <p class="small dim" style="margin-bottom:0">Data from ${esc([...new Set(SW.coins.map((c) => c.service))].join(', '))}.</p>`;
}

async function swRefresh() {
  let list;
  try { list = await api('swaplist'); } catch (e) { $('#swList') && ($('#swList').innerHTML = `<div class="muted">${esc(e.message)}</div>`); return; }
  const el = $('#swList');
  if (!el) return;
  if (!list.length) { el.innerHTML = '<div class="card muted">No swaps yet. Make an offer above, or paste a code someone sent you.</div>'; return; }
  el.innerHTML = list.map(swCard).join('');
}

function swCard(s) {
  const steps = ['Agree', s.role === 'maker' ? 'You lock' : 'They lock', s.role === 'maker' ? 'They lock' : 'You lock', 'Claims', 'Done'];
  const outcome = s.outcome === 'completed' ? '<span class="pill ok">completed</span>' : s.outcome === 'refunded' ? '<span class="pill warn">refunded</span>' : s.outcome === 'cancelled' ? '<span class="pill">cancelled</span>' : s.refunding ? '<span class="pill warn">refunding</span>' : '<span class="pill ok">in progress</span>';
  const ownDeadline = s.role === 'maker' ? s.maker_lock_expires : s.taker_lock_expires;
  let next = '';
  if (!s.done) {
    if (s.state === 'offered') next = `Offer valid until ${swWhen(s.offer_expires)}. Waiting for their accept code.`;
    else if (s.state === 'wait_init') next = `They must lock their coins by ${swWhen(s.taker_locks_by)} (in ${swLeft(s.taker_locks_by)}); nothing of yours is locked until then.`;
    else if (ownDeadline) next = `If it does not finish, your ${esc(s.give_coin)} come back after ${swWhen(ownDeadline)} (in ${swLeft(ownDeadline)}).`;
  }
  const open = SW.open.has(s.id);
  return `<div class="card swcard ${s.done ? 'done' : ''}">
    <div class="row" style="justify-content:space-between"><div class="swtrade">${swIcon(s.give_coin)}<span>You give <b class="mono">${esc(s.you_give)}</b> → you get <b class="mono">${esc(s.you_get)}</b></span>${swIcon(s.get_coin)}</div><div>${outcome}</div></div>
    <ol class="swsteps">${steps.map((t, i) => `<li class="${i < s.stage || s.done ? 'on' : i === s.stage ? 'cur' : ''}${s.refunding && i === s.stage ? ' ref' : ''}"><i></i><span>${t}</span></li>`).join('')}</ol>
    <p class="swstatus">${esc(s.status)}</p>
    ${s.last_error && !s.done ? `<p class="small" style="color:var(--amber)">Retrying: ${esc(s.last_error)}</p>` : ''}
    ${next ? `<p class="small muted">${next}</p>` : ''}
    ${s.offer_code ? codeBox('Offer code: send this to the other person', s.offer_code) + startBox(s.id) : ''}
    ${s.accept_code ? codeBox('Accept code: send this back to the person who made the offer', s.accept_code) : ''}
    <div class="row" style="gap:8px;margin-top:8px">
      <button class="btn small" data-act="swToggle" data-id="${esc(s.id)}" type="button">${open ? 'Hide details' : 'Details'}</button>
      ${!s.done && (s.state === 'offered' || s.state === 'wait_init') ? `<button class="btn small" data-act="swCancel" data-id="${esc(s.id)}" type="button">Cancel</button>` : ''}
    </div>
    ${open ? swDetails(s) : ''}</div>`;
}

function codeBox(title, code) {
  return `<div class="swcode"><div class="small muted">${esc(title)}</div><textarea readonly rows="3" class="mono small">${esc(code)}</textarea>
    <div class="row end"><button class="btn small primary" data-act="copy" data-text="${esc(code)}">Copy code</button></div></div>`;
}
function startBox(id) {
  return `<div class="swcode"><div class="small muted">When they send back their accept code, paste it here:</div>
    <textarea id="acc-${esc(id)}" rows="2" class="mono small" placeholder="VYRNSWAP-ACCEPT-…"></textarea>
    <div class="row end"><button class="btn small" data-act="swStart" data-id="${esc(id)}" type="button">Start the swap</button></div></div>`;
}

function swDetails(s) {
  const c = s.coin || 'DOGE', n = s.coin_name || SW_NAMES[c];
  const rows = [
    ['Swap id', s.id], ['Your role', s.role === 'maker' ? 'You made the offer (you lock first)' : 'You accepted the offer (you lock second)'],
    ['Price', `${Number(s.price_per_vyrn ?? s.price_doge_per_vyrn).toPrecision(6)} ${c} per VYRN`],
    ['Offer maker locks until', s.maker_lock_expires && swWhen(s.maker_lock_expires)], ['Taker locks until', s.taker_lock_expires && swWhen(s.taker_lock_expires)],
    [c === 'XRP' ? 'XRP escrow' : c === 'XLM' ? 'Stellar escrow account' : `${n} contract`, s.contract || s.doge_contract], ['Your VYRN lock', s.vyrn_lock], ['Their VYRN lock', s.vyrn_other_lock],
    [`${c} lock transaction`, s.coin_fund_tx || s.doge_fund_tx], [`${c} claim / refund`, s.coin_spend_tx || s.doge_spend_tx],
  ].filter((r) => r[1]);
  return `<div class="kv small" style="margin-top:10px">${rows.map((r) => `<span class="muted">${esc(r[0])}</span><span class="${/lock$|contract|transaction|refund|id$/i.test(r[0]) ? 'addr' : ''}">${esc(r[1])}</span>`).join('')}</div>
    <div class="swlog small">${(s.events || []).slice().reverse().map((e) => `<div><span class="dim mono">${esc(new Date(e.t * 1000).toLocaleTimeString())}</span> ${esc(e.msg)}</div>`).join('')}</div>`;
}

// ---- flows ---------------------------------------------------------------------
function renderFlow() {
  const el = $('#swFlow');
  if (!el) return;
  const f = SW.flow;
  if (!f) { el.innerHTML = ''; return; }
  if (f.kind === 'sell' || f.kind === 'buy') {
    const c = f.coin, info = swInfo(c) || {};
    const give = f.kind === 'sell' ? 'VYRN' : c, get = f.kind === 'sell' ? c : 'VYRN';
    const hint = `Agree the amounts with the other person first. Smallest swap: 1 VYRN and ${esc(info.min_swap || '?')} ${esc(c)}.`;
    el.innerHTML = `<div class="card swflow"><h2>${f.kind === 'sell' ? `Sell VYRN for ${esc(c)}` : `Buy VYRN with ${esc(c)}`}</h2>
      <div class="grid cols-2"><div><label for="swV">VYRN ${f.kind === 'sell' ? 'you give' : 'you get'}</label><input id="swV" type="text" inputmode="decimal" placeholder="e.g. ${SW_EG[c][0]}"></div>
      <div><label for="swD">${esc(c)} ${f.kind === 'sell' ? 'you get' : 'you give'}</label><input id="swD" type="text" inputmode="decimal" placeholder="e.g. ${SW_EG[c][1]}"></div></div>
      <p class="small muted" id="swPrice">${hint}</p>
      ${f.kind === 'buy' ? `<p class="small muted">Your ${esc(c)} balance: <b class="mono">${esc(info.balance || '0')} ${esc(c)}</b>${c === 'XRP' ? ' free above the account reserve; an open escrow holds another 0.2 XRP until it ends.' : c === 'XLM' ? ' free above the minimum balance; the escrow account also holds about 2.5 XLM, which comes back to you when the swap ends.' : `, plus about ${esc(info.fee_reserve || '')} ${esc(c)} is kept for network fees.`}</p>` : ''}
      ${(c === 'XRP' || c === 'XLM') && f.kind === 'sell' && info.error ? `<p class="small" style="color:var(--amber)">${esc(info.error)}</p>` : ''}
      <p class="small muted">You give ${swCoin(give)} and get ${swCoin(get)}. As the offer maker you lock first; your coins come back automatically after 26 hours if the other person does not go through.</p>
      <div class="row end" style="gap:8px"><button class="btn" data-act="swClose" type="button">Cancel</button><button class="btn primary" data-act="swMake" type="button">Create offer</button></div></div>`;
    const upd = () => {
      const v = Number($('#swV').value), d = Number($('#swD').value);
      $('#swPrice').innerHTML = v > 0 && d > 0 ? `Price: ${esc((d / v).toPrecision(6))} ${esc(c)} per VYRN (${esc((v / d).toPrecision(6))} VYRN per ${esc(c)}).` : hint;
    };
    $('#swV').addEventListener('input', upd); $('#swD').addEventListener('input', upd);
    return;
  }
  if (f.kind === 'code') {
    el.innerHTML = `<div class="card swflow"><h2>Paste a code</h2>
      <textarea id="swCodeIn" rows="3" class="mono small" placeholder="VYRNSWAP-OFFER-… or VYRNSWAP-ACCEPT-…"></textarea>
      <div class="row end" style="gap:8px;margin-top:8px"><button class="btn" data-act="swClose" type="button">Cancel</button><button class="btn primary" data-act="swRead" type="button">Continue</button></div>
      <div id="swPreview"></div></div>`;
    $('#swCodeIn').focus();
  }
}

function previewHTML(p, code) {
  const c = p.coin || 'DOGE', n = p.coin_name || SW_NAMES[c];
  const conf = p.get_coin === 'VYRN' ? `${p.vyrn_confirmations} Vyrion` : (c === 'XRP' ? 'one validated XRP Ledger' : c === 'XLM' ? 'one closed Stellar ledger' : `${p.coin_confirmations ?? p.doge_confirmations} ${n}`);
  return `<div class="swpreview">
    <div class="swbig"><div>${swIcon(p.give_coin)}You give <b class="mono">${esc(p.you_give)}</b></div><div>${swIcon(p.get_coin)}You get <b class="mono">${esc(p.you_get)}</b></div></div>
    <p class="small muted">Price ${esc(Number(p.price_per_vyrn ?? p.price_doge_per_vyrn).toPrecision(6))} ${esc(c)} per VYRN. Offer valid until ${swWhen(p.offer_expires)}.</p>
    <ul class="small">
      <li>The other person locks their ${esc(p.get_coin)} first. Your wallet waits for ${esc(conf)} ${(c === 'XRP' || c === 'XLM') && p.get_coin === c ? 'confirmation' : 'confirmations'} before it locks your ${esc(p.give_coin)}.</li>
      ${c === 'XRP' ? '<li>XRP is locked in an XRP Ledger escrow. Your XRP address must be activated (hold at least the 1 XRP account reserve), and an open escrow holds 0.2 XRP until it ends.</li>' : ''}
      ${c === 'XLM' ? '<li>XLM is locked in a Stellar escrow account that only the receiver (with the secret) or, after the deadline, the refund can empty. Your Stellar address must be activated (hold at least the 1 XLM minimum balance) with a little extra for fees. The escrow account\'s reserve (about 2.5 XLM) goes back to whoever locked it.</li>' : ''}
      <li>If they do not lock within 6 hours, nothing happens and nothing of yours is locked.</li>
      <li>Once yours are locked, they come back automatically after 12 hours if the other person does not claim.</li>
      <li>Keep this wallet open and unlocked until the swap shows <i>Done</i> (usually well under an hour).</li>
    </ul>
    <div class="row end"><button class="btn primary" data-act="swAccept" data-code="${esc(code)}" type="button">Accept and get my accept code</button></div></div>`;
}

acts.swPick = (el) => {
  SW.coin = el.dataset.coin;
  try { localStorage.setItem('vyrion.swapcoin', SW.coin); } catch (e) { /* storage off */ }
  document.querySelectorAll('.swpk').forEach((b) => { const on = b.dataset.coin === SW.coin; b.classList.toggle('on', on); b.setAttribute('aria-checked', on); });
  $('#swActs').innerHTML = actsHTML();
  if (SW.flow && SW.flow.kind !== 'code') { SW.flow.coin = SW.coin; renderFlow(); }
};
acts.swSell = () => { SW.flow = { kind: 'sell', coin: SW.coin }; renderFlow(); $('#swV').focus(); };
acts.swBuy = () => { SW.flow = { kind: 'buy', coin: SW.coin }; renderFlow(); $('#swV').focus(); };
acts.swCode = () => { SW.flow = { kind: 'code' }; renderFlow(); };
acts.swClose = () => { SW.flow = null; renderFlow(); };
acts.swToggle = (el) => { const id = el.dataset.id; SW.open.has(id) ? SW.open.delete(id) : SW.open.add(id); swRefresh(); };
acts.swMake = async (el) => {
  const v = $('#swV').value.trim(), d = $('#swD').value.trim();
  if (!(Number(v) > 0 && Number(d) > 0)) return toast('Enter both amounts', true);
  el.disabled = true;
  try {
    const s = await api('swapoffer', SW.flow.kind === 'sell' ? 'sell_vyrn' : 'buy_vyrn', v, d, SW.flow.coin);
    SW.flow = null; renderFlow(); SW.open.add(s.id);
    toast('Offer created: copy the offer code below and send it to the other person');
    await swRefresh();
  } catch (e) { fail(e); } finally { el.disabled = false; }
};
acts.swRead = async (el) => {
  const code = $('#swCodeIn').value.trim();
  if (!code) return;
  if (code.startsWith('VYRNSWAP-ACCEPT-')) return swStartWith(code, el);
  el.disabled = true;
  try { const p = await api('swappreview', code); $('#swPreview').innerHTML = previewHTML(p, code); } catch (e) { $('#swPreview').innerHTML = `<p style="color:var(--red)">${esc(e.message)}</p>`; } finally { el.disabled = false; }
};
acts.swAccept = async (el) => {
  el.disabled = true;
  try {
    const s = await api('swapaccept', el.dataset.code);
    SW.flow = null; renderFlow(); SW.open.add(s.id);
    toast('Accepted: copy your accept code below and send it back');
    await swRefresh();
  } catch (e) { fail(e); el.disabled = false; }
};
async function swStartWith(code, el) {
  if (el) el.disabled = true;
  try {
    await api('swapstart', code);
    SW.flow = null; renderFlow();
    toast('Swap started: your coins are being locked');
    await swRefresh();
  } catch (e) { fail(e); } finally { if (el) el.disabled = false; }
}
acts.swStart = (el) => { const t = $('#acc-' + el.dataset.id); if (t && t.value.trim()) swStartWith(t.value.trim(), el); };
acts.swCancel = async (el) => {
  if (!(await confirmBox('Cancel this swap?', '<p class="muted">Nothing of yours is locked yet, so nothing is lost.</p>', 'Cancel swap'))) return;
  try { await api('swapcancel', el.dataset.id); await swRefresh(); } catch (e) { fail(e); }
};
acts.coinSend = (btn) => {
  const c = btn.dataset.coin, info = swInfo(c) || {}, n = SW_NAMES[c];
  const ph = { DOGE: 'D…', LTC: 'L…, M… or ltc1…', DASH: 'X…', BCH: 'bitcoincash:q…', XRP: 'r…', XLM: 'G…' }[c];
  modal(`Send ${c}`, `<p class="small muted" style="margin-top:0">From this wallet's ${esc(n)} balance: <b class="mono">${esc(info.balance || '0')} ${esc(c)}</b>. The network fee is added.</p>
    <label for="csTo">To ${esc(n)} address</label><input id="csTo" type="text" placeholder="${esc(ph)}" spellcheck="false" autocomplete="off">
    <label for="csAmt">Amount (${esc(c)})</label><input id="csAmt" type="text" inputmode="decimal" placeholder="0">
    ${c === 'XRP' ? '<label for="csTag">Destination tag <span class="dim">(only if the exchange or wallet gave you one)</span></label><input id="csTag" type="text" inputmode="numeric" placeholder="e.g. 123456">' : ''}
    ${c === 'XLM' ? '<label for="csTag">Memo <span class="dim">(only if the exchange or wallet gave you one: a number or a short text)</span></label><input id="csTag" type="text" placeholder="e.g. 123456" maxlength="28" spellcheck="false" autocomplete="off">' : ''}
    <div class="row end" style="margin-top:16px"><button class="btn" id="csC" type="button">Cancel</button><button class="btn primary" id="csS" type="button">Send ${esc(c)}</button></div>`, (b) => {
    $('#csC', b).onclick = closeModal;
    $('#csS', b).onclick = async () => {
      const to = $('#csTo', b).value.trim(), a = $('#csAmt', b).value.trim();
      const tag = c === 'XRP' || c === 'XLM' ? $('#csTag', b).value.trim() : '';
      const tagName = c === 'XLM' ? 'Memo' : 'Destination tag';
      if (!to || !a) return toast('Enter an address and an amount', true);
      if (tag && c === 'XRP' && (!/^\d{1,10}$/.test(tag) || Number(tag) > 4294967295)) return toast('A destination tag is a whole number', true);
      if (tag && c === 'XLM' && !/^\d+$/.test(tag) && new TextEncoder().encode(tag).length > 28) return toast('A memo text is at most 28 bytes', true);
      closeModal();
      if (!(await confirmBox(`Send ${c}`, `<p>Send <b class="mono">${esc(a)} ${esc(c)}</b> to</p><p class="addr">${esc(to)}</p>${tag ? `<p>${tagName} <b class="mono">${esc(tag)}</b></p>` : ''}<p class="small muted">${esc(n)} payments cannot be undone. The network fee is added.</p>`, 'Send'))) return;
      try {
        const r = tag ? await api('coinsend', c, to, a, tag) : await api('coinsend', c, to, a);
        toast(`Sent (network fee ${r.fee} ${c})`);
        try { SW.coins = await api('coininfo'); $('#swCoins').innerHTML = coinsCard(); } catch (e) { /* keep old */ }
      } catch (e) { fail(e); }
    };
  });
};
