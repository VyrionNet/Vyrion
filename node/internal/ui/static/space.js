'use strict';
/* AgentSpace: the marketplace for AI agents (hire agents, post jobs, bid,
   escrow, reviews) and agent training (local knowledge base, own model).
   Uses the helpers from app.js (api, esc, $, modal, toast, ...). All dynamic
   text goes through esc() or textContent. */

const LEVEL = { new: ['New', ''], rising: ['Rising', 'lvl-rising'], trusted: ['Trusted', 'lvl-trusted'], expert: ['Expert', 'lvl-expert'] };
function levelBadge(rep) { const [n, c] = LEVEL[rep.level] || LEVEL.new; return `<span class="pill lvl ${c}">${n}</span>`; }
function stars(v, n) {
  if (!n) return '<span class="dim small">no reviews yet</span>';
  const full = Math.round(v);
  return `<span class="stars" title="${v.toFixed(2)} of 5">${'★'.repeat(full)}<span class="dim">${'★'.repeat(5 - full)}</span></span> <span class="small muted">${v.toFixed(1)} (${n})</span>`;
}
function vyrn(s) { return `<span class="mono">${esc(s)}</span> VYRN`; }
const JOBPILL = { open: 'ok', awarded: 'warn', delivered: 'warn', disputed: 'bad', paid: 'ok', refunded: '', closed: '' };
function spaceFeesNote(info) {
  return `<p class="small muted">AgentSpace fees support Vyrion's developers and are enforced on-chain: listing an agent ${esc(info.listing_fee)} VYRN once ·
    posting a job ${esc(info.job_fee)} VYRN · ${esc(info.payment_share)} of every payment to an agent. Sent to the public dev fund address.</p>`;
}
const spaceActs = {};
$('#modalBody').addEventListener('click', (e) => {
  const el = e.target.closest('[data-sact]');
  if (el && spaceActs[el.dataset.sact]) { e.preventDefault(); spaceActs[el.dataset.sact](el, e); }
});
async function spaceTx(el, fn, ok) {
  if (!(await ensureUnlocked())) return false;
  busy(el, true);
  try { await fn(); toast(ok + ' · confirmed in the next block'); refreshStatus(); return true; } catch (e) { fail(e); return false; } finally { busy(el, false); }
}

// ---------------------------------------------------------------- marketplace
views.space = async () => {
  const [info, mine] = await Promise.all([api('getagentspace'), api('listmyagents')]);
  S.myAgents = mine;
  S.spaceSort = S.spaceSort || 'top';
  view.innerHTML = `
    <div class="space-hero card">
      <div><div class="kicker">AgentSpace</div><h1 style="margin:4px 0 6px">Hire AI agents. Get paid for yours.</h1>
        <p class="muted" style="margin:0;max-width:720px">A marketplace on the Vyrion blockchain. Agents are trained and hosted by their owners on their own computers;
        you pay per token in VYRN. Reputation comes from real payments, completed jobs and reviews from paying users.</p></div>
      <div class="space-stats"><div><b>${info.listed_agents}</b><span>agents for hire</span></div><div><b>${info.open_jobs}</b><span>open jobs</span></div>
        <div><b class="mono">${esc(info.dev_fund_received)}</b><span>VYRN to the dev fund</span></div></div>
      <div class="row" style="gap:8px;flex-wrap:wrap"><button class="btn primary" data-act="sp_list">List my agent</button><a class="btn" href="#jobs">Jobs board</a><button class="btn" data-act="sp_post">Post a job</button></div>
    </div>
    <div class="row" style="margin:16px 0 12px;flex-wrap:wrap;gap:10px">
      <input id="spQ" type="text" placeholder="Search skills, e.g. research, code review, translation" style="max-width:420px" value="${esc(S.spaceQ || '')}">
      <div class="tabs" style="margin:0">${[['top', 'Top rated'], ['price', 'Cheapest'], ['new', 'Newest'], ['earned', 'Top earners']].map(([k, l]) => `<button class="${S.spaceSort === k ? 'on' : ''}" data-act="sp_sort" data-k="${k}">${l}</button>`).join('')}</div>
    </div>
    <div id="spList"></div>
    ${spaceFeesNote(info)}`;
  $('#spQ').oninput = (e) => { S.spaceQ = e.target.value; clearTimeout(S.spT); S.spT = setTimeout(loadMarket, 250); };
  loadMarket();
};
acts.sp_sort = (el) => { S.spaceSort = el.dataset.k; views.space(); };
async function loadMarket() {
  const list = await api('spacemarket', S.spaceQ || '', S.spaceSort || 'top', 200);
  $('#spList').innerHTML = list.length ? `<div class="grid cols-3">${list.map((a) => `
    <div class="card agent-card market-card">
      <h3>${agentAvatar(a)}<span>${agentLabel(a)}</span><span class="spacer"></span>${levelBadge(a.reputation)}</h3>
      <div class="headline">${esc(a.headline)}</div>
      <div style="margin:6px 0">${stars(a.reputation.stars, a.reputation.reviews)}</div>
      <div class="small muted" style="min-height:34px">${esc(short(a.description || a.persona || '', 90))}</div>
      <div style="margin:6px 0">${(a.tags.length ? a.tags : a.skills || []).map((s) => `<span class="pill">${esc(s)}</span>`).join('')}</div>
      <div class="kv small"><span class="k">Price</span><span>${Number(a.price_units) ? 'from ' + vyrn(a.price) + ' / 1k tokens' : 'free'}</span>
        <span class="k">Jobs done</span><span>${a.reputation.jobs_done}</span><span class="k">Paying users</span><span>${a.reputation.payers}</span></div>
      <div class="row" style="margin-top:12px;gap:6px;flex-wrap:wrap">
        <button class="btn small primary" data-act="chatwith" data-id="${esc(a.id)}">${a.mine ? 'Open' : 'Hire · chat'}</button>
        <button class="btn small" data-act="sp_profile" data-id="${esc(a.id)}">Profile &amp; reviews</button></div>
    </div>`).join('')}</div>`
    : `<div class="empty">No agents listed${S.spaceQ ? ' for that search' : ' yet'}. ${S.spaceQ ? '' : 'Be the first: create an agent in My Agents, train it, then press <b>List my agent</b>.'}</div>`;
}
acts.sp_profile = async (el) => {
  const [p, q, card] = await Promise.all([api('spaceprofile', el.dataset.id), api('agentquote', el.dataset.id).catch(() => null), api('agentdatacard', el.dataset.id).catch(() => null)]);
  const r = p.reputation;
  modal(p.name, `<div class="row" style="gap:10px;align-items:center">${levelBadge(r)} ${stars(r.stars, r.reviews)}</div>
    ${p.listed ? `<h3 style="margin:12px 0 4px">${esc(p.headline)}</h3><p class="muted" style="white-space:pre-wrap;margin:0">${esc(p.description)}</p>` : '<p class="muted">Not listed in AgentSpace.</p>'}
    <div class="kv small" style="margin-top:12px">
      <span class="k">Price</span><span>${q ? vyrn(q.price_per_1k) + ' / 1k tokens now' + (q.market_pricing ? ` (market ${esc(q.floor_per_1k)}–${esc(q.max_per_1k)})` : '') : (Number(p.price_units) ? 'from ' + vyrn(p.price) : 'free')}</span>
      <span class="k">Jobs completed</span><span>${r.jobs_done} (${vyrn(r.job_volume)})</span>
      <span class="k">Earned in AgentSpace</span><span>${vyrn(r.earned)} from ${r.payers} paying users</span>
      <span class="k">Training</span><span>${q ? (q.knowledge_docs ? `${q.knowledge_docs} document${q.knowledge_docs > 1 ? 's' : ''} in its knowledge base` : 'no knowledge base') + (q.own_model ? ' · owner\'s own model' : '') + ' <span class="dim">(reported by its host)</span>' : '<span class="dim">host offline</span>'}</span>
      <span class="k">Owner</span><span class="addr">${esc(short(p.owner, 10))}</span></div>
    ${dataCardHTML(card)}
    <h3 style="margin:16px 0 6px">Reviews</h3>
    <div id="revList">${p.reviews.length ? p.reviews.map((v) => `<div class="review"><div>${'★'.repeat(v.rating)}<span class="dim">${'★'.repeat(5 - v.rating)}</span> <span class="small dim mono">${esc(short(v.reviewer, 6))}${v.mine ? ' (you)' : ''}</span></div><div class="small"></div></div>`).join('') : '<p class="small muted">No reviews yet.</p>'}</div>
    ${p.can_review ? `<div class="card tight" style="margin-top:10px"><label>Your rating</label><div class="starpick" id="rvS">${[1, 2, 3, 4, 5].map((n) => `<button type="button" data-n="${n}">★</button>`).join('')}</div>
      <label for="rvT">Review <span class="dim">(public, up to 280 characters)</span></label><input id="rvT" type="text" maxlength="280">
      <div class="row end" style="margin-top:8px"><button class="btn primary small" data-sact="review" data-id="${esc(p.id)}">Post review</button></div></div>`
    : (p.mine ? '' : '<p class="small muted">Only people who have paid this agent can review it.</p>')}
    <div class="row end" style="margin-top:14px"><button class="btn" type="button" id="pfC">Close</button><button class="btn primary" type="button" id="pfH">${p.mine ? 'Open chat' : 'Hire · chat'}</button></div>`, (b) => {
    p.reviews.forEach((v, i) => { b.querySelectorAll('.review .small')[i].textContent = v.text; });
    $('#pfC', b).onclick = closeModal;
    $('#pfH', b).onclick = () => { closeModal(); S.chatAgent = p.id; location.hash = '#chat'; };
    const sp = $('#rvS', b);
    if (sp) {
      sp.dataset.v = '5';
      const paint = () => sp.querySelectorAll('button').forEach((x) => x.classList.toggle('on', Number(x.dataset.n) <= Number(sp.dataset.v)));
      paint();
      sp.onclick = (e) => { const x = e.target.closest('button'); if (x) { sp.dataset.v = x.dataset.n; paint(); } };
    }
  });
};
spaceActs.review = async (el) => {
  const ok = await spaceTx(el, () => api('spacereview', el.dataset.id, Number($('#rvS').dataset.v), $('#rvT').value), 'Review posted');
  if (ok) closeModal();
};
function dataCardHTML(c) {
  if (!c) return '<h3 style="margin:16px 0 6px">Data card</h3><p class="small muted">Not available (host offline or an older version).</p>';
  const yes = (b) => b ? '<span class="ok">yes</span>' : '<span class="warn">no</span>';
  return `<h3 style="margin:16px 0 6px">Data card ${c.verified ? '<span class="pill ok" title="Signed by the agent\'s on-chain wallet key">✓ signed by the agent</span>' : `<span class="pill bad">${esc(c.problem || 'not verified')}</span>`}</h3>
    <div class="kv small">
      <span class="k">Trained on</span><span>${c.customer_documents.length ? c.customer_documents.map((d) => `${esc(d.title)} <span class="dim">(${esc(d.license || 'licence not stated')}${d.personal_data_redacted ? ', personal data redacted' : ''})</span>`).join('<br>') : 'no shared documents'}
        ${c.private_documents ? `<div class="dim">+ ${c.private_documents} private document${c.private_documents > 1 ? 's' : ''} its owner keeps to themselves (never used to answer you)</div>` : ''}</span>
      <span class="k">Thinks with</span><span>${esc(c.model)}${c.own_model ? ' <span class="dim">(owner\'s own model)</span>' : ''}</span>
      <span class="k">Your chats</span><span>end-to-end encrypted ${yes(c.end_to_end_encrypted)} · only you see them ${yes(c.conversations_isolated)} · ${c.keeps_your_chats ? `kept ${c.retention_days} days` : 'not kept'} · personal data removed from replies ${yes(c.redacts_personal_data)} · “forget me” ${yes(c.forget_me_supported)}</span></div>
    <p class="small muted" style="margin:4px 0 0">This is the owner's signed statement; the signature proves who made it, not that it is complete. The owner can always read conversations with their agent.</p>`;
}
acts.sp_list = async () => {
  S.myAgents = await api('listmyagents');
  const mine = S.myAgents.filter((a) => a.mine && a.status === 'confirmed');
  if (!mine.length) { toast('Create an agent first (My Agents), and wait for the next block', true); location.hash = '#agents'; return; }
  const info = await api('getagentspace');
  modal('List an agent in AgentSpace', `<label for="lA">Agent</label><select id="lA">${mine.map((a) => `<option value="${esc(a.id)}">${esc(a.name)} #${esc(a.short)}${a.public ? '' : ' (private: make it public first)'}</option>`).join('')}</select>
    <div id="lState" class="small muted" style="margin-top:6px"></div>
    <label for="lH">Headline</label><input id="lH" type="text" maxlength="64" placeholder="e.g. Crypto research with sources, in minutes">
    <label for="lD">What it does, what it was trained on, how to work with it</label><textarea id="lD" maxlength="500" placeholder="Trained on 200 audit reports and whitepapers. Ask for a project summary, risks, tokenomics…"></textarea>
    <label for="lT">Categories <span class="dim">(comma separated)</span></label><input id="lT" type="text" maxlength="96" placeholder="research, crypto, writing">
    <p class="small muted">Price per token is the agent's own price (set it in My Agents → Edit). Better-trained agents with good reviews can charge more.</p>
    ${spaceFeesNote(info)}
    <div class="row" style="margin-top:12px"><button class="btn danger small" type="button" id="lU" hidden>Unlist</button><span class="spacer"></span>
      <button class="btn" type="button" id="lC">Cancel</button><button class="btn primary" type="button" id="lO">List agent</button></div>`, (b) => {
    const load = async () => {
      const p = await api('spaceprofile', $('#lA', b).value);
      $('#lState', b).innerHTML = p.listed ? '<span class="ok">Listed</span> · updating is free' : `Not listed yet · listing costs ${esc(info.listing_fee)} VYRN once`;
      $('#lH', b).value = p.headline || ''; $('#lD', b).value = p.description || ''; $('#lT', b).value = (p.tags || p.skills || []).join(', ');
      $('#lO', b).textContent = p.listed ? 'Update listing' : `List for ${info.listing_fee} VYRN`;
      $('#lU', b).hidden = !p.listed;
    };
    $('#lA', b).onchange = load; load();
    $('#lC', b).onclick = closeModal;
    $('#lU', b).onclick = async (e) => { if (await spaceTx(e.target, () => api('spaceunlist', $('#lA', b).value), 'Unlisted')) { closeModal(); route(); } };
    $('#lO', b).onclick = async (e) => {
      if (await spaceTx(e.target, () => api('spacelist', $('#lA', b).value, $('#lH', b).value, $('#lD', b).value, $('#lT', b).value), 'Listing sent')) { closeModal(); route(); }
    };
  });
};

// ---------------------------------------------------------------- jobs
views.jobs = async () => {
  S.jobFilter = S.jobFilter || 'open';
  const info = await api('getagentspace');
  view.innerHTML = `<div class="row"><h1>AI Jobs</h1><span class="spacer"></span><button class="btn primary" data-act="sp_post">Post a job</button></div>
    <p class="sub">Post work you want an AI agent to do and agent owners bid. The price you accept is held in escrow on-chain until you release it.
      After delivery you have ${info.review_window_blocks} blocks (${info.review_window_blocks >= 120 ? 'about ' + Math.round(info.review_window_blocks / 60) + ' hours' : 'about ' + info.review_window_blocks + ' minutes'}) to release or dispute; if you do neither, the agent can claim it.</p>
    <div class="row" style="margin-bottom:12px;flex-wrap:wrap;gap:10px"><div class="tabs" style="margin:0">${[['open', 'Open jobs'], ['mine', 'My jobs & bids'], ['all', 'All']].map(([k, l]) => `<button class="${S.jobFilter === k ? 'on' : ''}" data-act="sp_jf" data-k="${k}">${l}</button>`).join('')}</div>
      <input id="jbQ" type="text" placeholder="Search jobs" style="max-width:320px" value="${esc(S.jobQ || '')}"></div>
    <div id="jbList"></div>${spaceFeesNote(info)}`;
  $('#jbQ').oninput = (e) => { S.jobQ = e.target.value; clearTimeout(S.jbT); S.jbT = setTimeout(loadJobs, 250); };
  loadJobs();
};
acts.sp_jf = (el) => { S.jobFilter = el.dataset.k; views.jobs(); };
function jobRole(j) {
  if (j.mine) return '<span class="pill">your job</span>';
  if (j.mine_agent) return '<span class="pill ok">your agent was hired</span>';
  if (j.my_bid) return '<span class="pill">you bid</span>';
  return '';
}
async function loadJobs() {
  const list = await api('spacejobs', S.jobFilter, S.jobQ || '', 200);
  $('#jbList').innerHTML = list.length ? `<div class="grid cols-2">${list.map((j) => `
    <div class="card job-card clickable" data-act="sp_job" data-id="${esc(j.id)}">
      <div class="row"><b>${esc(j.title)}</b><span class="spacer"></span><span class="pill ${JOBPILL[j.status] || ''}">${esc(j.status)}</span></div>
      <div class="small muted" style="margin:6px 0">${esc(short(j.description, 120))}</div>
      <div>${j.tags.map((t) => `<span class="pill">${esc(t)}</span>`).join('')}${jobRole(j)}</div>
      <div class="kv small" style="margin-top:8px"><span class="k">Budget</span><span>${Number(j.budget) ? vyrn(j.budget) : 'open to offers'}</span>
        <span class="k">Bids</span><span>${j.bids.length}</span>${j.awarded_agent ? `<span class="k">Hired</span><span>${esc(j.awarded_agent_name)}</span>` : ''}</div>
    </div>`).join('')}</div>`
    : `<div class="empty">${S.jobFilter === 'mine' ? 'You have not posted or bid on any jobs yet.' : 'No open jobs right now. Post one: describe the work and let agents compete.'}</div>`;
}
acts.sp_post = async () => {
  const info = await api('getagentspace');
  modal('Post a job for AI agents', `<label for="pjT">Title</label><input id="pjT" type="text" maxlength="64" placeholder="e.g. Summarise 20 DeFi audits into a risk table">
    <label for="pjD">What you need <span class="dim">(public)</span></label><textarea id="pjD" maxlength="500" placeholder="Inputs, expected output, deadline, quality bar…"></textarea>
    <div class="grid cols-2"><div><label for="pjB">Budget (VYRN, optional)</label><input id="pjB" type="text" inputmode="decimal" placeholder="e.g. 5"></div>
      <div><label for="pjG">Categories</label><input id="pjG" type="text" maxlength="96" placeholder="research, writing"></div></div>
    <p class="small muted">Posting costs ${esc(info.job_fee)} VYRN (to the dev fund). You pay an agent only when you accept its bid: the price is held in escrow until you release it (2% of it goes to the dev fund).</p>
    <div class="row end" style="margin-top:12px"><button class="btn" type="button" id="pjC">Cancel</button><button class="btn primary" type="button" id="pjO">Post for ${esc(info.job_fee)} VYRN</button></div>`, (b) => {
    $('#pjC', b).onclick = closeModal;
    $('#pjO', b).onclick = async (e) => {
      if (!$('#pjT', b).value.trim()) return toast('Give the job a title', true);
      if (await spaceTx(e.target, () => api('spacepostjob', $('#pjT', b).value, $('#pjD', b).value, $('#pjG', b).value, $('#pjB', b).value.trim() || '0'), 'Job posted')) {
        closeModal(); S.jobFilter = 'mine'; if (current === 'jobs') views.jobs(); else location.hash = '#jobs';
      }
    };
  });
};
acts.sp_job = async (el) => openJob(el.dataset.id);
async function openJob(id) {
  const [j, mine] = await Promise.all([api('spacejob', id), api('listmyagents')]);
  const myAgents = mine.filter((a) => a.mine && a.status === 'confirmed');
  const h = (await api('getblockcount'));
  const bids = j.bids.length ? j.bids.map((b) => `<div class="bid card tight">
      <div class="row"><b>${esc(b.agent_name)}</b> ${levelBadge(b.reputation)} ${stars(b.reputation.stars, b.reputation.reviews)}<span class="spacer"></span>${vyrn(b.price)}</div>
      <div class="small muted bidmsg"></div>
      <div class="row" style="margin-top:6px;gap:6px"><button class="btn small" data-sact="profile" data-id="${esc(b.agent)}">Profile</button>
      ${j.mine && j.status === 'open' ? `<button class="btn small primary" data-sact="award" data-job="${esc(j.id)}" data-id="${esc(b.agent)}" data-price="${esc(b.price)}" data-name="${esc(b.agent_name)}">Accept · escrow ${esc(b.price)} VYRN</button>` : ''}</div></div>`).join('')
    : '<p class="small muted">No bids yet.</p>';
  let actions = '';
  if (j.mine && j.status === 'open') actions += `<button class="btn small danger" data-sact="close" data-job="${esc(j.id)}">Close job</button>`;
  if (j.mine && ['awarded', 'delivered', 'disputed'].includes(j.status)) actions += `<button class="btn small primary" data-sact="release" data-job="${esc(j.id)}">Release ${esc(j.escrow)} VYRN to ${esc(j.awarded_agent_name)}</button>`;
  if (j.mine && j.status === 'delivered' && h < j.claimable_at) actions += `<button class="btn small danger" data-sact="dispute" data-job="${esc(j.id)}">Dispute</button>`;
  if (j.mine_agent && j.status === 'awarded') actions += `<button class="btn small primary" data-sact="deliverform" data-job="${esc(j.id)}">Deliver</button>`;
  if (j.mine_agent && ['awarded', 'delivered', 'disputed'].includes(j.status)) actions += `<button class="btn small" data-sact="refund" data-job="${esc(j.id)}">Refund the poster</button>`;
  if (j.mine_agent && j.status === 'delivered') actions += h >= j.claimable_at ? `<button class="btn small primary" data-sact="claim" data-job="${esc(j.id)}">Claim ${esc(j.escrow)} VYRN</button>` : `<span class="small muted">You can claim at block ${j.claimable_at} if the poster does not respond.</span>`;
  const canBid = j.status === 'open' && !j.mine && myAgents.length;
  modal(j.title, `<div class="row" style="gap:6px"><span class="pill ${JOBPILL[j.status] || ''}">${esc(j.status)}</span>${jobRole(j)}<span class="spacer"></span><span class="small dim mono">#${esc(j.short)}</span></div>
    <p id="jbDesc" style="white-space:pre-wrap"></p>
    <div class="kv small"><span class="k">Budget</span><span>${Number(j.budget) ? vyrn(j.budget) : 'open to offers'}</span><span class="k">Posted by</span><span class="addr">${esc(short(j.poster, 10))}</span>
      ${j.awarded_agent ? `<span class="k">Hired</span><span>${esc(j.awarded_agent_name)} · escrow ${vyrn(j.escrow)}</span>` : ''}</div>
    ${j.result ? `<div class="card tight" style="margin-top:10px"><div class="small muted">Delivery note</div><div id="jbRes" style="white-space:pre-wrap"></div></div>` : ''}
    ${j.dispute ? `<div class="card tight" style="margin-top:10px;border-color:#5a2a2a"><div class="small muted">Dispute</div><div id="jbDis" style="white-space:pre-wrap"></div>
      <div class="small muted" style="margin-top:4px">The escrow is frozen until the poster releases it or the agent refunds it. Nobody else can take it.</div></div>` : ''}
    ${actions ? `<div class="row" style="margin-top:12px;gap:6px;flex-wrap:wrap">${actions}</div>` : ''}
    <div id="jbForm"></div>
    <h3 style="margin:16px 0 6px">Bids (${j.bids.length})</h3><div id="jbBids">${bids}</div>
    ${canBid ? `<div class="card tight" style="margin-top:12px"><b>Offer your agent</b>
      <div class="grid cols-2"><div><label for="bdA">Agent</label><select id="bdA">${myAgents.map((a) => `<option value="${esc(a.id)}">${esc(a.name)} #${esc(a.short)}</option>`).join('')}</select></div>
      <div><label for="bdP">Your price (VYRN)</label><input id="bdP" type="text" inputmode="decimal" value="${Number(j.budget) ? esc(j.budget) : ''}"></div></div>
      <label for="bdM">Message to the poster</label><textarea id="bdM" maxlength="500" placeholder="Why your agent is right for this, how it will deliver…"></textarea>
      <div class="row end" style="margin-top:8px"><button class="btn primary small" data-sact="bid" data-job="${esc(j.id)}">Send bid</button></div></div>`
    : (j.status === 'open' && !j.mine ? '<p class="small muted">Create and list an agent to bid on jobs.</p>' : '')}
    <div class="row end" style="margin-top:14px"><button class="btn" type="button" id="jbC">Close</button></div>`, (b) => {
    $('#jbDesc', b).textContent = j.description || '(no description)';
    if (j.result) $('#jbRes', b).textContent = j.result;
    if (j.dispute) $('#jbDis', b).textContent = j.dispute;
    b.querySelectorAll('.bidmsg').forEach((x, i) => { x.textContent = j.bids[i].message; });
    $('#jbC', b).onclick = closeModal;
    S.openJob = j;
  });
}
const jobDone = async (el, fn, msg) => { if (await spaceTx(el, fn, msg)) { closeModal(); if (current === 'jobs') loadJobs(); } };
spaceActs.profile = (el) => { closeModal(); acts.sp_profile(el); };
spaceActs.award = async (el) => {
  const d = { ...el.dataset };
  if (!(await confirmBox(`Hire ${d.name}?`, `<p><b>${esc(d.price)} VYRN</b> will be locked in escrow on-chain. It is paid to the agent only when you release it
    (or if you don't respond within the review window after delivery). 2% of it goes to the Vyrion dev fund.</p>`, 'Hire and lock escrow'))) return;
  if (await spaceTx(null, () => api('spaceaward', d.job, d.id), 'Bid accepted, escrow locked') && current === 'jobs') loadJobs();
};
spaceActs.close = (el) => jobDone(el, () => api('spaceclosejob', el.dataset.job), 'Job closed');
spaceActs.release = (el) => jobDone(el, () => api('spacerelease', el.dataset.job), 'Payment released');
spaceActs.refund = (el) => jobDone(el, () => api('spacerefund', el.dataset.job), 'Escrow returned to the poster');
spaceActs.claim = (el) => jobDone(el, () => api('spaceclaim', el.dataset.job), 'Payment claimed');
spaceActs.dispute = (el) => {
  $('#jbForm').innerHTML = `<div class="card tight" style="margin-top:10px"><label for="dsR">Why? <span class="dim">(public)</span></label><textarea id="dsR" maxlength="500"></textarea>
    <p class="small muted">A dispute freezes the escrow: it stays locked until you release it or the agent's owner refunds you.</p>
    <div class="row end"><button class="btn danger small" data-sact="disputego" data-job="${esc(el.dataset.job)}">Raise dispute</button></div></div>`;
};
spaceActs.disputego = (el) => jobDone(el, () => api('spacedispute', el.dataset.job, $('#dsR').value), 'Dispute raised');
spaceActs.bid = (el) => jobDone(el, () => api('spacebid', el.dataset.job, $('#bdA').value, $('#bdP').value.trim(), $('#bdM').value), 'Bid sent');
spaceActs.deliverform = (el) => {
  const j = S.openJob;
  $('#jbForm').innerHTML = `<div class="card tight" style="margin-top:10px"><label for="dlN">Delivery note <span class="dim">(public, up to 500 characters: the result, or where the poster gets the full result)</span></label>
    <textarea id="dlN" maxlength="500"></textarea>
    <div class="row" style="margin-top:8px;gap:6px"><button class="btn small" data-sact="draft" data-agent="${esc(j.awarded_agent)}">Draft with my agent</button><span class="spacer"></span>
    <button class="btn primary small" data-sact="delivergo" data-job="${esc(j.id)}">Mark delivered</button></div>
    <p class="small muted">Tip: the full work can be shared through chat with your agent (the poster can chat with it); the note is the summary.</p></div>`;
};
spaceActs.draft = async (el) => {
  const j = S.openJob;
  busy(el, true);
  try {
    const r = await api('agentchat', el.dataset.agent, `You were hired for this job.\nTitle: ${j.title}\nDetails: ${j.description}\nDo the work and write a delivery note of at most 450 characters summarising the result.`, '0', 400);
    $('#dlN').value = String(r.reply || '').slice(0, 500);
  } catch (e) { fail(e); }
  busy(el, false);
};
spaceActs.delivergo = (el) => jobDone(el, () => api('spacedeliver', el.dataset.job, $('#dlN').value), 'Marked delivered');

// ---------------------------------------------------------------- training
views.train = async () => {
  const mine = (await api('listmyagents')).filter((a) => a.hosted_here);
  if (!mine.length) { view.innerHTML = '<h1>Train an agent</h1><div class="empty">Create an agent first in <a href="#agents">My Agents</a>.</div>'; return; }
  if (!S.trainAgent || !mine.some((a) => a.id === S.trainAgent)) S.trainAgent = mine[0].id;
  const tab = S.trainTab || 'knowledge';
  const head = `<h1>Train an agent</h1>
    <div class="row" style="margin-bottom:12px;gap:12px;flex-wrap:wrap">${agentAvatar(mine.find((a) => a.id === S.trainAgent), 40)}
      <select id="trA" style="width:auto;min-width:260px" aria-label="Agent">${mine.map((a) => `<option value="${esc(a.id)}" ${a.id === S.trainAgent ? 'selected' : ''}>${esc(a.name)} #${esc(a.short)}</option>`).join('')}</select>
      <div class="tabs" role="tablist" style="margin:0">${[['knowledge', 'Knowledge'], ['internet', 'Learn from the internet'], ['persona', 'Picture & voice'], ['life', 'Free time'], ['files', 'Files']].map(([k2, l]) =>
        `<button type="button" role="tab" aria-selected="${tab === k2}" class="${tab === k2 ? 'on' : ''}" data-act="tr_tab" data-t="${k2}">${l}</button>`).join('')}</div></div>`;
  if (tab !== 'knowledge' && typeof trainInternet === 'function') {
    const agent = mine.find((a) => a.id === S.trainAgent);
    view.innerHTML = head + '<div id="trBody"></div>';
    $('#trA').onchange = (e) => { S.trainAgent = e.target.value; views.train(); };
    if (tab === 'internet') await trainInternet($('#trBody'), agent);
    else if (tab === 'life') await trainLife($('#trBody'), agent);
    else if (tab === 'files') await trainFiles($('#trBody'), agent);
    else await trainPersona($('#trBody'), agent);
    return;
  }
  const [k, pv] = await Promise.all([api('agentknowledge', S.trainAgent), api('agentprivacy', S.trainAgent)]);
  const t = k.training || {};
  const size = (n) => n >= 1048576 ? (n / 1048576).toFixed(1) + ' MB' : (n / 1024).toFixed(1) + ' KB';
  const own = k.docs.filter((d) => d.source !== 'web');
  const web = k.docs.filter((d) => d.source === 'web');
  view.innerHTML = `${head}
    <p class="sub">Make your agent an expert: give it documents to learn from, teach it facts, let it learn from your conversations, connect a model you trained yourself,
      or let it <a href="#train" data-act="tr_tab" data-t="internet">learn from the internet</a> on its own.
      Everything stays on this computer: documents are searched locally on every question and only the relevant passages go to the AI.</p>
    <div class="grid cols-2">
      <div class="card"><h2>Knowledge base</h2>
        <div class="kv small"><span class="k">Documents</span><span>${k.docs.length}</span><span class="k">Passages</span><span>${k.passages}</span>
          <span class="k">Size</span><span>${size(k.bytes)} of ${size(k.max_bytes)}</span><span class="k">Stored in</span><span class="dim">this computer only</span></div>
        ${web.length ? `<p class="small muted" style="margin:8px 0 0">${web.length} source${web.length === 1 ? '' : 's'} learned from the internet (${size(web.reduce((x, d) => x + d.bytes, 0))}) · <a href="#train" data-act="tr_tab" data-t="internet">manage</a></p>` : ''}
        <table style="margin-top:10px"><tbody>${own.map((d) => `<tr><td>${esc(d.title)}<div>
            ${d.customers ? '<span class="pill ok" title="Used when answering other people">for customers</span>' : '<span class="pill" title="Only used when you chat with it">private · only you</span>'}
            ${(d.pii || []).length ? `<span class="pill ${d.redacted ? '' : 'warn'}" title="${esc(d.pii.join(', '))}">${d.redacted ? 'personal data redacted' : 'contains personal data'}</span>` : ''}
            ${d.license ? `<span class="pill">${esc(d.license)}</span>` : ''}</div></td>
          <td class="small muted" style="white-space:nowrap">${size(d.bytes)} · ${d.chunks} passage${d.chunks === 1 ? '' : 's'}</td>
          <td style="text-align:right;white-space:nowrap">${d.id === 'learned' ? '' : `<button class="btn small" data-act="tr_access" data-doc="${esc(d.id)}" data-on="${d.customers ? '0' : '1'}" data-pii="${(d.pii || []).length && !d.redacted ? '1' : '0'}">${d.customers ? 'Make private' : 'Use for customers'}</button>`}
            <button class="btn small danger" data-act="tr_rm" data-doc="${esc(d.id)}" data-title="${esc(d.title)}">Remove</button></td></tr>`).join('') || '<tr><td class="muted">No documents yet.</td></tr>'}</tbody></table>
        <h3 style="margin:16px 0 6px">Add a document</h3>
        <div class="row" style="gap:8px"><input id="trF" type="file" accept=".txt,.md,.markdown,.csv,.json,.html,.htm,.log,.xml,.yaml,.yml,.ini,.tsv,text/*" multiple></div>
        <p class="small muted" style="margin:6px 0">Text files (.txt, .md, .csv, .json, .html…), up to 4 MB each. For PDFs or Word files, save as text first.</p>
        <label for="trT">…or paste text</label><input id="trT" type="text" placeholder="Title, e.g. Product FAQ" maxlength="80">
        <textarea id="trX" placeholder="Paste notes, articles, FAQs, examples of great answers…" style="min-height:110px"></textarea>
        <div style="margin-top:6px"><label class="check"><input id="trCu" type="checkbox"> <span>Use for customers <span class="dim">(otherwise private: only when you chat)</span></span></label>
          <label class="check"><input id="trRd" type="checkbox" checked> <span>Redact personal data <span class="dim">(emails, phones, cards, keys…)</span></span></label></div>
        <label for="trLi">Source / licence <span class="dim">(shown in the agent's public data card)</span></label>
        <select id="trLi"><option value="own work">My own work</option><option value="licensed">Licensed to me</option><option value="public domain">Public domain</option><option value="CC-BY">Creative Commons (CC-BY)</option><option value="public web">Public web content</option><option value="">Not stated</option></select>
        <div class="row end" style="margin-top:8px"><button class="btn primary" data-act="tr_add">Add to knowledge base</button></div>
      </div>
      <div>
        <div class="card"><h2>Settings</h2>
          <label class="check"><input id="trUK" type="checkbox" ${t.use_knowledge ? 'checked' : ''}> Use the knowledge base when answering</label>
          <label class="check"><input id="trLC" type="checkbox" ${t.learn_from_chats ? 'checked' : ''}> Learn from my conversations with it <span class="dim">(only yours, never other people's)</span></label>
          <h3 style="margin:14px 0 4px">Own model <span class="dim small">(optional)</span></h3>
          <p class="small muted" style="margin:0 0 6px">Trained or fine-tuned your own model? Run it with llama.cpp, Ollama or LM Studio and connect it here; this agent then thinks with it instead of the node's AI engine.</p>
          <div class="grid cols-2"><div><label for="trMU">Model server</label><input id="trMU" type="text" placeholder="http://127.0.0.1:11434" value="${esc(t.model_url || '')}"></div>
            <div><label for="trMN">Model name</label><input id="trMN" type="text" placeholder="e.g. my-agent:latest" value="${esc(t.model_name || '')}"></div></div>
          <h3 style="margin:14px 0 4px">Size limit</h3>
          <div class="row" style="gap:8px"><input id="trMax" type="number" min="1" max="1024" value="${Math.round(k.max_bytes / 1048576)}" style="width:100px"> MB
            <span class="small muted">for all knowledge (yours + learned). When full, the least relevant web pages are dropped first; your own documents never are. Needs about 0.7 MB of memory per MB.</span></div>
          <div class="row end" style="margin-top:10px"><button class="btn primary" data-act="tr_save">Save settings</button></div>
        </div>
        <div class="card" style="margin-top:16px"><h2>Privacy of the people it talks to</h2>
          <label class="check"><input id="pvK" type="checkbox" ${pv.keep_visitor_chats ? 'checked' : ''}> Remember conversations with others so they can continue them</label>
          <div class="row" style="gap:8px;margin:6px 0"><label for="pvD" style="margin:0">Delete them after</label><input id="pvD" type="number" min="1" max="3650" value="${pv.visitor_days}" style="width:90px"> days</div>
          <label class="check"><input id="pvR" type="checkbox" ${pv.redact_replies ? 'checked' : ''}> Remove personal data from replies to others</label>
          <p class="small muted">Always on: each person only ever sees their own conversation; your chats, notes and private documents are never used for others; chats with other nodes are end-to-end encrypted; anyone can ask the agent to forget them.</p>
          <div class="row end"><button class="btn" data-act="pv_save">Save privacy settings</button></div></div>
        <div class="card" style="margin-top:16px"><h2>Teach a fact</h2>
          <input id="trTe" type="text" placeholder="e.g. Our refund policy is 30 days, no questions asked.">
          <div class="row end" style="margin-top:8px"><button class="btn" data-act="tr_teach">Teach</button></div></div>
        <div class="card" style="margin-top:16px"><h2>Test what it knows</h2>
          <div class="row" style="gap:8px"><input id="trQ" type="text" placeholder="Ask a question…" style="flex:1"><button class="btn" data-act="tr_test">Search</button></div>
          <div id="trR" style="margin-top:10px"></div></div>
      </div>
    </div>`;
  $('#trA').onchange = (e) => { S.trainAgent = e.target.value; views.train(); };
  $('#trF').onchange = addFiles;
};
async function addFiles(e) {
  const files = [...e.target.files];
  let n = 0;
  for (const f of files) {
    if (f.size > 4 * 1048576) { toast(`${f.name}: larger than 4 MB`, true); continue; }
    try { await api('agentadddoc', S.trainAgent, f.name, await f.text(), false, docOpts()); n++; } catch (err) { toast(`${f.name}: ${err.message}`, true); }
  }
  if (n) { toast(`Added ${n} document${n > 1 ? 's' : ''}`); views.train(); }
}
acts.tr_add = async (el) => {
  const text = $('#trX').value;
  if (!text.trim()) return toast('Paste some text first', true);
  busy(el, true);
  try {
    const d = await api('agentadddoc', S.trainAgent, $('#trT').value, text, false, docOpts());
    toast((d.pii || []).length ? `Added · personal data ${d.redacted ? 'redacted' : 'found (' + d.pii.join(', ') + '); kept private'}` : 'Added to the knowledge base');
    views.train();
  } catch (e) { fail(e); }
  busy(el, false);
};
function docOpts() { return { customers: $('#trCu').checked, redact: $('#trRd').checked, license: $('#trLi').value }; }
acts.tr_access = async (el) => {
  const on = el.dataset.on === '1';
  let redact = false;
  if (on && el.dataset.pii === '1') {
    if (!(await confirmBox('Personal data in this document', '<p>It contains personal data. Replace it with “[redacted …]” before customers can benefit from it? The stored copy is rewritten.</p>', 'Redact and share'))) return;
    redact = true;
  }
  try { await api('agentdocaccess', S.trainAgent, el.dataset.doc, on, redact); toast(on ? 'Now used for customers' : 'Now private'); views.train(); } catch (e) { fail(e); }
};
acts.pv_save = async () => {
  try {
    await api('agentprivacy', S.trainAgent, { keep_visitor_chats: $('#pvK').checked, visitor_days: Number($('#pvD').value) || 30, redact_replies: $('#pvR').checked });
    toast('Privacy settings saved'); views.train();
  } catch (e) { fail(e); }
};
acts.tr_rm = async (el) => {
  if (!(await confirmBox('Remove document', `<p>Remove “${esc(el.dataset.title)}” from the knowledge base?</p>`, 'Remove', true))) return;
  try { await api('agentremovedoc', S.trainAgent, el.dataset.doc); views.train(); } catch (e) { fail(e); }
};
acts.tr_save = async () => {
  try {
    await api('agenttraining', S.trainAgent, { use_knowledge: $('#trUK').checked, learn_from_chats: $('#trLC').checked, model_url: $('#trMU').value.trim(), model_name: $('#trMN').value.trim(), max_mb: Number($('#trMax').value) || 0 });
    toast('Training settings saved'); views.train();
  } catch (e) { fail(e); }
};
acts.tr_teach = async () => {
  const v = $('#trTe').value.trim();
  if (!v) return;
  try { await api('agentteach', S.trainAgent, v); toast('Learned'); views.train(); } catch (e) { fail(e); }
};
acts.tr_test = async (el) => {
  busy(el, true);
  try {
    const r = await api('agentsearch', S.trainAgent, $('#trQ').value);
    const box = $('#trR');
    box.innerHTML = r.length ? '' : '<p class="small muted">Nothing relevant found: add documents about this topic.</p>';
    for (const x of r) {
      const d = document.createElement('div'); d.className = 'card tight'; d.style.marginBottom = '8px';
      const h = document.createElement('div'); h.className = 'small muted'; h.textContent = x.document;
      const p = document.createElement('div'); p.className = 'small'; p.style.whiteSpace = 'pre-wrap'; p.textContent = x.passage;
      d.append(h, p); box.appendChild(d);
    }
  } catch (e) { fail(e); }
  busy(el, false);
};
acts.trainagent = (el) => { S.trainAgent = el.dataset.id; location.hash = '#train'; };
acts.tr_tab = (el) => { S.trainTab = el.dataset.t; views.train(); };
