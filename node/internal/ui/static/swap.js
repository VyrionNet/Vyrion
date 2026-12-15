/* Atomic swaps VYRN <-> DOGE: a guided page. Two copy-paste codes, then the
   wallets do the rest; everything shown here comes from the node (swap*,
   doge* RPCs). All dynamic text goes through esc(). */
'use strict';

const SW = { flow: null, timer: null, open: new Set() };

function swCoin(c) { return c === 'VYRN' ? '<b class="swc v">VYRN</b>' : '<b class="swc d">DOGE</b>'; }
function swWhen(unix) { if (!unix) return '—'; const d = new Date(unix * 1000); return d.toLocaleString([], { weekday: 'short', hour: '2-digit', minute: '2-digit' }); }
function swLeft(unix) {
  const s = Math.round(unix - Date.now() / 1000);
  if (s <= 0) return 'now';
  if (s < 3600) return Math.ceil(s / 60) + ' min';
  return (s / 3600).toFixed(s < 36000 ? 1 : 0) + ' h';
}

views.swap = async () => {
  clearInterval(SW.timer);
  let doge = null, dogeErr = '';
  try { doge = await api('dogeinfo'); } catch (e) { dogeErr = e.message; }
  view.innerHTML = `
    <h1>Atomic Swap <span class="pill">VYRN ⇄ DOGE</span></h1>
    <p class="sub">Trade directly with another person. No exchange holds your coins: both sides lock their coins on their own chains, and either both trades go through or both sides get their coins back automatically.</p>
    ${dogeErr ? `<div class="card swarn"><b>Swaps are not available right now.</b> ${esc(dogeErr)}</div>` : ''}
    ${S.wallet && S.wallet.locked ? '<div class="card swarn"><b>Unlock your wallet.</b> Swaps need it unlocked to lock, claim and refund, and the wallet should stay open until a swap finishes.</div>' : ''}
    <div class="swap-acts">
      <button class="card swap-act" data-act="swSell" type="button"><span class="swi">${swCoin('VYRN')} → ${swCoin('DOGE')}</span><h3>Sell VYRN for DOGE</h3><p class="small muted">Make an offer: you give VYRN, you get DOGE.</p></button>
      <button class="card swap-act" data-act="swBuy" type="button"><span class="swi">${swCoin('DOGE')} → ${swCoin('VYRN')}</span><h3>Buy VYRN with DOGE</h3><p class="small muted">Make an offer: you give DOGE, you get VYRN.</p></button>
      <button class="card swap-act" data-act="swCode" type="button"><span class="swi">⧉</span><h3>I have a code</h3><p class="small muted">Paste an offer someone sent you, or the accept code for your offer.</p></button>
    </div>
    <div id="swFlow"></div>
    <div class="grid cols-2" style="margin-top:16px">
      <div class="card" id="swDoge">${dogeCard(doge, dogeErr)}</div>
      <div class="card"><h2>How it works</h2>
        <ol class="swhow">
          <li><b>Agree.</b> One person makes an offer and sends the <i>offer code</i>; the other accepts and sends back an <i>accept code</i>.</li>
          <li><b>The offer maker locks first.</b> Their coins are locked so that only the other person can take them, and only with a secret.</li>
          <li><b>The other side locks second,</b> after the first lock has enough confirmations.</li>
          <li><b>Claims.</b> The maker claims, which reveals the secret; the other wallet sees it and claims too. Done.</li>
        </ol>
        <p class="small muted">If someone stops halfway, nobody can take your coins: each lock has a deadline (12 or 26 hours) after which it returns to its owner. Keep your wallet open and unlocked until your swap shows <i>Done</i>. Network fees: a small VYRN fee and about 0.2–0.4 DOGE per Dogecoin transaction.</p>
      </div>
    </div>
    <h2 style="margin-top:22px">Your swaps</h2>
    <div id="swList"><div class="muted">Loading…</div></div>`;
  if (SW.flow) renderFlow();
  await swRefresh();
  SW.timer = setInterval(() => { if (current === 'swap' && !document.hidden) swRefresh(); else if (current !== 'swap') clearInterval(SW.timer); }, 5000);
};

function dogeCard(d, err) {
  if (!d) return `<h2>Your Dogecoin</h2><div class="muted small">${esc(err || 'Not available')}</div>`;
  return `<h2>Your Dogecoin</h2>
    <p class="small muted" style="margin-top:0">This wallet's Dogecoin address, made from your recovery phrase (your backup covers it). Send DOGE here to sell it in a swap; DOGE you buy arrives here.</p>
    <div class="kv"><span class="muted">Address</span><span class="addr">${esc(d.address)} <button class="btn small" data-act="copy" data-text="${esc(d.address)}">Copy</button></span>
    <span class="muted">Balance</span><span class="mono">${esc(d.balance)} DOGE${Number(d.pending) ? ` <span class="pill warn">+${esc(d.pending)} pending</span>` : ''}</span>
    <span class="muted">Data from</span><span class="small">${esc(d.service)}${d.error ? ` <span class="pill warn">${esc(d.error)}</span>` : ''}</span></div>
    <details style="margin-top:10px"><summary class="small">Send DOGE out</summary>
      <label for="dsTo">To Dogecoin address</label><input id="dsTo" type="text" placeholder="D…" spellcheck="false">
      <label for="dsAmt">Amount (DOGE)</label><input id="dsAmt" type="text" inputmode="decimal" placeholder="0">
      <div class="row end" style="margin-top:10px"><button class="btn" data-act="dogeSend" type="button">Send DOGE</button></div>
    </details>`;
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
    <div class="row" style="justify-content:space-between"><div class="swtrade">You give <b class="mono">${esc(s.you_give)}</b> → you get <b class="mono">${esc(s.you_get)}</b></div><div>${outcome}</div></div>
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
  const rows = [
    ['Swap id', s.id], ['Your role', s.role === 'maker' ? 'You made the offer (you lock first)' : 'You accepted the offer (you lock second)'],
    ['Price', `${Number(s.price_doge_per_vyrn).toPrecision(6)} DOGE per VYRN`],
    ['Offer maker locks until', s.maker_lock_expires && swWhen(s.maker_lock_expires)], ['Taker locks until', s.taker_lock_expires && swWhen(s.taker_lock_expires)],
    ['Dogecoin contract', s.doge_contract], ['Your VYRN lock', s.vyrn_lock], ['Their VYRN lock', s.vyrn_other_lock],
    ['DOGE lock transaction', s.doge_fund_tx], ['DOGE claim / refund', s.doge_spend_tx],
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
    const give = f.kind === 'sell' ? 'VYRN' : 'DOGE', get = f.kind === 'sell' ? 'DOGE' : 'VYRN';
    el.innerHTML = `<div class="card swflow"><h2>${f.kind === 'sell' ? 'Sell VYRN for DOGE' : 'Buy VYRN with DOGE'}</h2>
      <div class="grid cols-2"><div><label for="swV">VYRN ${f.kind === 'sell' ? 'you give' : 'you get'}</label><input id="swV" type="text" inputmode="decimal" placeholder="e.g. 100"></div>
      <div><label for="swD">DOGE ${f.kind === 'sell' ? 'you get' : 'you give'}</label><input id="swD" type="text" inputmode="decimal" placeholder="e.g. 250"></div></div>
      <p class="small muted" id="swPrice">Agree the amounts with the other person first. Smallest swap: 1 VYRN and 10 DOGE.</p>
      <p class="small muted">You give ${swCoin(give)} and get ${swCoin(get)}. As the offer maker you lock first; your coins come back automatically after 26 hours if the other person does not go through.</p>
      <div class="row end" style="gap:8px"><button class="btn" data-act="swClose" type="button">Cancel</button><button class="btn primary" data-act="swMake" type="button">Create offer</button></div></div>`;
    const upd = () => { const v = Number($('#swV').value), d = Number($('#swD').value); $('#swPrice').textContent = v > 0 && d > 0 ? `Price: ${(d / v).toPrecision(6)} DOGE per VYRN (${(v / d).toPrecision(6)} VYRN per DOGE).` : 'Agree the amounts with the other person first. Smallest swap: 1 VYRN and 10 DOGE.'; };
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
  return `<div class="swpreview">
    <div class="swbig">You give <b class="mono">${esc(p.you_give)}</b><br>You get <b class="mono">${esc(p.you_get)}</b></div>
    <p class="small muted">Price ${Number(p.price_doge_per_vyrn).toPrecision(6)} DOGE per VYRN. Offer valid until ${swWhen(p.offer_expires)}.</p>
    <ul class="small">
      <li>The other person locks their ${esc(p.get_coin)} first. Your wallet waits for ${esc(p.get_coin === 'VYRN' ? p.vyrn_confirmations + ' Vyrion' : p.doge_confirmations + ' Dogecoin')} confirmations before it locks your ${esc(p.give_coin)}.</li>
      <li>If they do not lock within 6 hours, nothing happens and nothing of yours is locked.</li>
      <li>Once yours are locked, they come back automatically after 12 hours if the other person does not claim.</li>
      <li>Keep this wallet open and unlocked until the swap shows <i>Done</i> (usually well under an hour).</li>
    </ul>
    <div class="row end"><button class="btn primary" data-act="swAccept" data-code="${esc(code)}" type="button">Accept and get my accept code</button></div></div>`;
}

acts.swSell = () => { SW.flow = { kind: 'sell' }; renderFlow(); $('#swV').focus(); };
acts.swBuy = () => { SW.flow = { kind: 'buy' }; renderFlow(); $('#swV').focus(); };
acts.swCode = () => { SW.flow = { kind: 'code' }; renderFlow(); };
acts.swClose = () => { SW.flow = null; renderFlow(); };
acts.swToggle = (el) => { const id = el.dataset.id; SW.open.has(id) ? SW.open.delete(id) : SW.open.add(id); swRefresh(); };
acts.swMake = async (el) => {
  const v = $('#swV').value.trim(), d = $('#swD').value.trim();
  if (!(Number(v) > 0 && Number(d) > 0)) return toast('Enter both amounts', true);
  el.disabled = true;
  try {
    const s = await api('swapoffer', SW.flow.kind === 'sell' ? 'sell_vyrn' : 'sell_doge', v, d);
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
acts.dogeSend = async (el) => {
  const to = $('#dsTo').value.trim(), a = $('#dsAmt').value.trim();
  if (!to || !a) return toast('Enter an address and an amount', true);
  if (!(await confirmBox('Send DOGE', `<p>Send <b class="mono">${esc(a)} DOGE</b> to</p><p class="addr">${esc(to)}</p><p class="small muted">Dogecoin payments cannot be undone. The network fee (about 0.2 DOGE) is added.</p>`, 'Send'))) return;
  el.disabled = true;
  try { const r = await api('dogesend', to, a); toast(`Sent (network fee ${r.fee} DOGE)`); $('#swDoge').innerHTML = dogeCard(await api('dogeinfo')); } catch (e) { fail(e); } finally { el.disabled = false; }
};
