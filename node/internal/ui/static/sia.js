/* Vyrion Wallet: SIA, the pooled AI (ask it, and mine it). */
'use strict';

const SIA = { history: [], busy: false, status: null };
try { SIA.history = JSON.parse(sessionStorage.getItem('vyrion.siaChat') || '[]'); } catch (e) { /* new chat */ }
const siaSave = () => { try { sessionStorage.setItem('vyrion.siaChat', JSON.stringify(SIA.history.slice(-20))); } catch (e) { /* private mode */ } };

function siaCoverage(cov) {
  if (!cov || !cov.length) return '';
  const cell = (c) => `<i class="c${Math.min(c, 3)}" title="${c} cop${c === 1 ? 'y' : 'ies'}"></i>`;
  return `<div class="sia-cov" aria-label="Copies of each layer">${cov.map(cell).join('')}</div>`;
}

function siaPooledCard(p) {
  if (!p || (!p.workers && !p.model)) {
    return `<div class="sia-pooled"><div class="row"><b>Pooled model</b><span class="spacer"></span><span class="pill">no workers yet</span></div>
      <div class="small muted">Nodes that lend memory (Mining page) run one large model together, a few layers each. It starts once 3 or more hold every layer between them.</div></div>`;
  }
  const state = p.online ? '<span class="pill ok">● online</span>' : p.complete ? '<span class="pill warn">needs 3 workers</span>' : '<span class="pill warn">filling in layers</span>';
  return `<div class="sia-pooled"><div class="row"><b>Pooled model${p.model ? ': ' + esc(p.model) : ''}</b><span class="spacer"></span>${state}</div>
    <div class="small muted" style="margin:4px 0 6px">${p.layers ? `${p.layers} layers spread over ${p.ready} node${p.ready === 1 ? '' : 's'}` : `${p.workers} node${p.workers === 1 ? '' : 's'} getting ready`} · ${p.lent_gb} GB lent in total${p.complete ? (p.spares ? ' · every layer has a spare' : ' · some layers have no spare yet') : ''}</div>
    ${siaCoverage(p.coverage)}
    ${p.coverage && p.coverage.length ? '<div class="sia-cov-key small dim"><i class="c0"></i>missing <i class="c1"></i>1 copy <i class="c2"></i>2 <i class="c3"></i>3+</div>' : ''}</div>`;
}

function siaBizCard(b) {
  if (!b || !b.known) return '';
  if (!b.enabled) return '<div class="small muted" style="margin-top:10px">Business mode is off (announcement #' + b.seq + ').</div>';
  return `<div class="sia-biz"><div class="row"><b>Business mode is on</b><span class="spacer"></span><span class="pill">announcement #${b.seq} · signed by ${b.signers} of 3 business keys</span></div>
    <div class="small muted" style="margin-top:4px">${b.customers.length} business customer${b.customers.length === 1 ? '' : 's'} rent SIA's pooled model from the nodes whose owners opted in. They pay at least ${esc(b.min_price_per_1k)} VYRN per 1,000 tokens; the serving nodes keep ${100 - b.fee_bps / 100}% and ${esc(b.fee)} goes to the treasury (<span class="addr">${esc(short(b.treasury, 6))}</span>).
      ${b.customer ? `<br><span class="ok">This node is a business customer: ${esc(b.customer.name)}</span>${b.customer.reserved ? ` (${b.customer.reserved} reserved session${b.customer.reserved === 1 ? '' : 's'} on each serving node)` : ''}.` : ''}
      ${b.serving ? '<br><span class="ok">This node serves business customers.</span>' : ''}</div>
    <details class="small" style="margin-top:6px"><summary>Read the signed announcement</summary><pre class="mono" style="white-space:pre-wrap;max-height:240px;overflow:auto">${esc(JSON.stringify(b.terms, null, 2))}</pre></details></div>`;
}

function siaPoolCard(s, compact) {
  const y = s.you;
  const nodes = `${s.live} of ${s.min_nodes} needed`;
  const p = s.pooled || {};
  return `<div class="card sia-pool ${s.online ? 'on' : ''}"><div class="row"><h2>${s.online ? '<span class="dot ok"></span>SIA is online' : '<span class="dot"></span>SIA is waiting for nodes'}</h2><span class="spacer"></span>
      <span class="small muted">${s.registered} pooled node${s.registered === 1 ? '' : 's'} registered</span></div>
    ${siaPooledCard(p)}
    <div class="row" style="margin-top:12px"><b>Panel of nodes</b><span class="spacer"></span>${s.panel ? '<span class="pill ok">● online</span>' : `<span class="pill">${esc(nodes)}</span>`}</div>
    <div class="grid cols-4 sia-stats">
      <div><div class="k">Panel nodes online</div><div class="v">${s.live}</div></div>
      <div><div class="k">Answering slots</div><div class="v">${s.busy}/${s.slots} busy</div></div>
      <div><div class="k">Questions at once</div><div class="v">${s.concurrent_questions || 0}</div></div>
      <div><div class="k">Wait</div><div class="v">${s.queue ? '~' + Math.max(1, Math.round(s.est_wait_secs / 60)) + ' min' : 'none'}</div></div>
    </div>
    ${(s.nodes || []).length ? `<div class="sia-nodes small" style="margin-top:8px">${s.nodes.map((n) => `<span class="sia-node${n.you ? ' you' : ''}" title="${esc(n.addr)}${n.reliability ? ' · ' + esc(n.reliability) : ''}"><span class="mono">${esc(short(n.addr, 5))}</span> ${esc(n.model || 'unnamed model')}${familyBadge(n.family)}</span>`).join('')}</div>
      <div class="small ${(s.families || []).length > 1 ? 'ok' : 'muted'}" style="margin-top:6px">${(s.families || []).length > 1 ? `${s.families.length} model families on the panel: drafts come from different training data and check each other.` : 'One model family on the panel so far. Nodes running Gemma, Mistral, Qwen, Llama or Phi make SIA\'s answers stronger.'}</div>` : ''}
    ${siaBizCard(s.business)}
    ${compact ? '' : `<div class="small" style="margin-top:8px">${y.free ? '<span class="ok">Free for you</span>: this node contributes to the pool.' : `You pay the nodes that answer (median ${esc(s.median_price_per_1k || '—')} VYRN per 1,000 tokens). <a href="#mining">Mine SIA</a> to use it free.`}</div>`}</div>`;
}

views.sia = async () => {
  view.innerHTML = `<div class="row"><h1>SIA <span class="dim" style="font-weight:400">· pooled AI</span></h1></div>
    <p class="sub">SIA is Vyrion's decentralized AI. Its <b>pooled model</b> is one large model split across many nodes: each holds a few layers, and your question passes through them in turn, encrypted from node to node.
      Every layer is kept on two or more nodes, so any node can drop out mid-answer and another takes over; random spot checks catch nodes that cheat. The model grows as more memory joins.
      When the pooled model is not online, a <b>panel</b> of nodes answers with their own models and the strongest merges the drafts. All parts are used, no single part is needed.</p>
    <div id="siaPool"><div class="card"><span class="spin"></span> Checking the pool…</div></div>
    <div class="card" style="margin-top:16px">
      <div class="chat sia-chat" id="siaChat"></div>
      <div class="sia-ask">
        <textarea id="siaQ" placeholder="Ask SIA anything…" rows="3"></textarea>
        <div class="row" style="gap:10px;flex-wrap:wrap;margin-top:8px">
          <div class="seg" role="group" aria-label="Mode"><button type="button" class="${SIA.mode !== 'deep' ? 'on' : ''}" data-act="sia_mode" data-m="standard">Standard</button><button type="button" class="${SIA.mode === 'deep' ? 'on' : ''}" data-act="sia_mode" data-m="deep" title="Up to 5 panel nodes answer and improve their drafts; the pooled model (when online) merges them. Slower, costs more.">Deep</button></div>
          <label class="check" style="margin:0"><input type="checkbox" id="siaPri"> Skip the queue <span class="dim">(double price)</span></label>
          <span class="spacer"></span><button class="btn small" data-act="sia_clear">New chat</button><button class="btn primary" id="siaGo">Ask SIA</button></div>
        <p class="small dim" style="margin:8px 0 0">The nodes that compute your answer can see it (the first and last nodes of the pooled model see the words), so don't include passwords or private details.</p>
      </div></div>`;
  siaDrawChat();
  $('#siaGo').onclick = siaAsk;
  $('#siaQ').addEventListener('keydown', (e) => { if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) siaAsk(); });
  try { SIA.status = await api('siastatus'); if ($('#siaPool')) $('#siaPool').innerHTML = (SIA.status.stale ? '<div class="notice warn small">This node is busy with SIA work right now; showing the last known status.</div>' : '') + siaPoolCard(SIA.status); } catch (e) { $('#siaPool').innerHTML = `<div class="card bad">${esc(e.message)}</div>`; }
};

function siaDrawChat() {
  const box = $('#siaChat');
  if (!box) return;
  box.innerHTML = SIA.history.length ? SIA.history.map((m) => m.role === 'user' ? `<div class="msg me">${esc(m.content)}</div>` : `<div class="msg ai${m.pending ? ' pending' : ''}"><div class="who">SIA${m.meta ? ' · ' + esc(m.meta) : ''}${m.pending ? ' <button class="btn small" data-act="sia_stop" style="margin-left:8px;padding:2px 10px">Stop</button>' : ''}</div>${esc(m.content)}${m.pending && m.content ? '<span class="sia-caret">▍</span>' : ''}${m.pooled ? siaRoute(m.pooled, m.note, m.drafts) : m.drafts ? siaDrafts(m.drafts, m.note) : ''}</div>`).join('')
    : '<div class="empty" style="border:0">Ask a question. SIA works best on things that benefit from several opinions: explanations, analysis, plans, code reviews, research questions.</div>';
  box.scrollTop = box.scrollHeight;
}

function siaDrafts(ds, note) {
  return `<details class="sia-how"><summary>How SIA answered</summary>${note ? `<div class="small warn" style="margin:6px 0">${esc(note)}</div>` : ''}
    ${ds.map((d) => `<div class="sia-draft"><div class="small"><b>${esc({ proposer: 'Answered', refiner: 'Improved', aggregator: 'Merged' }[d.role] || d.role)}</b> by node <span class="mono">${esc(d.node)}</span> · ${esc(d.model || 'unnamed model')}${familyBadge(d.family)}${d.error ? ` · <span class="bad">${esc(d.error)}</span>` : ` · ${Math.round(d.secs)} s${d.charge !== '0' ? ' · ' + esc(d.charge) + ' VYRN' : ''}`}</div>
      ${d.text && d.role !== 'aggregator' ? `<div class="small muted sia-draft-text">${esc(d.text)}</div>` : ''}</div>`).join('')}</details>`;
}

function siaRoute(p, note, drafts) {
  const guess = p.guessed ? ` · ${p.accepted} of ${p.guessed} guessed tokens were right (${p.passes} passes for ${p.tokens} tokens)` : '';
  return `<details class="sia-how"><summary>How SIA answered</summary>${note ? `<div class="small warn" style="margin:6px 0">${esc(note)}</div>` : ''}
    <div class="small muted" style="margin:6px 0">${esc(p.model)} · ${p.layers} layers · ${p.prompt_tokens} tokens read, ${p.tokens} written at ${p.tokens_per_sec} tokens/s${guess}${p.failovers ? ` · ${p.failovers} node${p.failovers === 1 ? '' : 's'} replaced mid-answer` : ''}</div>
    <div class="sia-route">${(p.route || []).map((h) => `<div class="sia-hop ${h.note ? 'gone' : ''}"><div class="small"><b>Layers ${esc(h.layers)}</b></div><div class="small mono">${esc(h.node)}</div>
      <div class="small dim">${Math.round(h.ms / 100) / 10} s${h.charge !== '0' ? ' · ' + esc(h.charge) + ' VYRN' : ''}${h.via ? ' · via relay' : ''}${h.note ? ' · ' + esc(h.note) : ''}</div></div>`).join('<span class="sia-arrow">→</span>')}</div>
    ${p.audit ? `<div class="small ${/^FAILED/.test(p.audit) ? 'bad' : 'muted'}" style="margin-top:6px">Spot check: ${esc(p.audit)}</div>` : ''}
    ${drafts && drafts.length ? `<div class="small muted" style="margin-top:8px">Panel drafts merged by the pooled model:</div>${siaDrafts(drafts, '').replace('<details class="sia-how"><summary>How SIA answered</summary>', '').replace(/<\/details>$/, '')}` : ''}</details>`;
}

acts.sia_mode = (el) => { SIA.mode = el.dataset.m; document.querySelectorAll('[data-act=sia_mode]').forEach((b) => b.classList.toggle('on', b === el)); };
acts.sia_clear = () => { SIA.history = []; siaSave(); siaDrawChat(); };

async function siaAsk() {
  const q = $('#siaQ').value.trim();
  if (!q || SIA.busy) return;
  SIA.busy = true;
  const hist = SIA.history.filter((m) => !m.pending).map((m) => ({ role: m.role, content: m.content }));
  SIA.history.push({ role: 'user', content: q });
  const pend = { role: 'assistant', content: '', pending: true, meta: 'asking the pool…' };
  SIA.history.push(pend);
  $('#siaQ').value = '';
  siaDrawChat();
  const btn = $('#siaGo');
  busy(btn, true);
  const restore = (msg) => {
    SIA.history.pop(); SIA.history.pop();
    if (!$('#siaQ').value) $('#siaQ').value = q;
    if (msg) fail(new Error(msg));
  };
  try {
    const { id } = await api('siaaskstart', q, SIA.mode || 'standard', $('#siaPri') ? $('#siaPri').checked : false, hist);
    SIA.asking = id;
    let a = null, misses = 0;
    for (;;) {
      await new Promise((r) => setTimeout(r, 1000));
      let st;
      try { st = await api('siaaskstatus', id); misses = 0; } catch (e) {
        if (/no such question/.test(e.message) || ++misses > 20) throw e; // node restarted, or gone for good
        continue;
      }
      if (st.done) {
        if (st.error) { if (st.error === 'stopped') { if (pend.content) { pend.pending = false; pend.meta = 'stopped'; } else restore(); } else throw new Error(st.error); break; }
        a = st.answer; break;
      }
      pend.content = st.partial || '';
      pend.meta = `${st.stage} ${Math.round(st.secs)} s`;
      if (SIA.history[SIA.history.length - 1] === pend) siaDrawChat();
    }
    if (a) {
      SIA.history[SIA.history.length - 1] = { role: 'assistant', content: a.answer, drafts: a.drafts, note: a.note, pooled: a.pooled,
        meta: `${a.pooled ? (a.pooled.business ? 'business · ' : '') + 'pooled ' + a.pooled.model + ' · ' : ''}${a.nodes} nodes · ${Math.round(a.secs)} s · ${a.free ? 'free' : a.fee + ' VYRN'}` };
    }
  } catch (e) {
    restore(e.message || String(e));
  }
  SIA.asking = null;
  SIA.busy = false;
  siaSave();
  if ($('#siaGo')) { busy($('#siaGo'), false); siaDrawChat(); }
}
acts.sia_stop = async (el) => {
  if (!SIA.asking) return;
  el.disabled = true; el.textContent = 'Stopping…';
  try { await api('siaaskcancel', SIA.asking); } catch (e) { fail(e); }
};

// ---- the SIA mining card (Mining page) ------------------------------------------------------
const SIA_MEM = [0, 2, 4, 8, 12, 16, 24, 32, 48, 64, 96, 128];

function siaWorkerLine(wk, set) {
  if (!set.enabled || !set.shard_mb) return '<span class="dim">not lending memory</span>';
  const st = { ready: '<span class="ok">serving</span>', downloading: 'downloading its layers', loading: 'loading its layers', waiting: 'waiting', error: '<span class="bad">problem</span>', off: 'starting' }[wk.state] || esc(wk.state);
  let s = `${st}${wk.model ? ' · ' + esc(wk.model) : ''}${wk.layers ? ' · layers ' + esc(wk.layers) + (wk.total_layers ? ' of ' + wk.total_layers : '') : ''}`;
  if (wk.state === 'downloading') s += ` · ${wk.have_mb} of ${wk.need_mb} MB<div class="progress" style="margin-top:4px"><div style="width:${Math.round((wk.progress || 0) * 100)}%"></div></div>`;
  if (wk.gpu) s += ` · graphics card: ${esc(wk.gpu)} (${wk.gpu_matrices} matrices)`;
  if (wk.state === 'ready') s += ` · ${wk.sessions} conversation${wk.sessions === 1 ? '' : 's'} now`;
  if (wk.detail) s += `<div class="small ${wk.state === 'error' ? 'bad' : 'muted'}">${esc(wk.detail)}</div>`;
  return s;
}

async function siaMiningCard(slot) {
  let s;
  try { s = await api('siastatus'); } catch (e) { slot.innerHTML = ''; return; }
  const y = s.you, set = y.settings, wk = s.worker || {};
  const memGB = Math.round((set.shard_mb || 0) / 1024);
  slot.innerHTML = `<div class="card" style="margin-top:16px"><div class="row"><h2>Mine SIA: lend your computer to the pooled AI</h2><span class="spacer"></span>
      ${set.enabled ? (y.contributing || wk.state === 'ready' ? '<span class="pill ok">● contributing</span>' : y.registration_pending ? '<span class="pill warn">joining (next block)</span>' : '<span class="pill warn">not contributing yet</span>') : '<span class="pill">off</span>'}</div>
    <p class="muted">Instead of hashing, your computer helps run <a href="#sia">SIA</a>, the network's pooled AI, in two ways: lend <b>memory</b> (and optionally your graphics card) to hold a few layers of the pooled model, and/or lend your <b>AI engine</b> to the panel.
      Your own agents always come first. While you contribute, you use SIA for free; others pay you per 1,000 tokens at your price. Joining is a tiny on-chain registration from your SIA wallet.</p>
    ${y.problem && !(set.shard_mb && !y.ai_ready) ? `<div class="banner warn" style="margin-bottom:10px"><div>${esc(y.problem)}</div></div>` : ''}
    <div class="grid cols-3">
      <div><label for="siaMem">Memory to lend to the pooled model</label><select id="siaMem">${SIA_MEM.map((g) => `<option value="${g}" ${g === memGB ? 'selected' : ''}>${g ? g + ' GB' : 'None'}</option>`).join('')}</select>
        <div class="small dim" style="margin-top:4px">About half your computer's memory is a good choice. The layers are downloaded once and kept on disk.</div></div>
      <div><label class="check" style="margin-top:22px"><input type="checkbox" id="siaGPU" ${set.shard_gpu ? 'checked' : ''}> Use my graphics card for those layers</label>
        <div class="small dim" style="margin-top:4px">Faster. Shares the card with GPU mining and the AI engine; falls back to the processor if it runs out of card memory.</div></div>
      <div><label for="siaSlots">Panel questions at once</label><select id="siaSlots">${[1, 2, 3, 4].map((n) => `<option value="${n}" ${set.slots === n ? 'selected' : ''}>${n}${n === 1 ? ' (recommended)' : ''}</option>`).join('')}</select>
        <div class="small dim" style="margin-top:4px">${y.ai_ready ? 'Uses your AI engine.' : 'Start the AI engine (AI Agents page) to answer for the panel too.'}</div></div>
      <div><label for="siaPrice">Your price per 1,000 tokens</label><input id="siaPrice" type="text" class="mono" value="${esc(y.price_per_1k)}"></div>
      <div><label class="check" style="margin-top:22px"><input type="checkbox" id="siaBiz" ${set.business ? 'checked' : ''}> Serve business customers</label>
        <div class="small dim" style="margin-top:4px">${s.business && s.business.enabled ? `Business mode is on: companies listed in the signed announcement rent capacity; ${esc(s.business.fee)} of what they pay goes to the treasury, the rest to you.` : 'Applies when business mode is switched on by a signed public announcement. Nothing is used without this tick.'}</div></div>
      <div><label for="siaBizMin">Least you charge businesses per 1,000 tokens</label><input id="siaBizMin" type="text" class="mono" value="${esc(y.business_min_per_1k || '0')}"></div>
      <div style="align-self:end">${set.enabled ? '<button class="btn danger" data-act="sia_mine" data-on="0">Stop SIA mining</button> <button class="btn" data-act="sia_mine" data-on="1">Save</button>' : '<button class="btn primary" data-act="sia_mine" data-on="1">Start SIA mining</button>'}</div>
    </div>
    <div class="kv small" style="margin-top:12px"><span class="k">Pooled model</span><span>${siaWorkerLine(wk, set)}</span>
      <span class="k">SIA wallet</span><span><span class="mono">${esc(y.balance)} VYRN</span> · <span class="addr">${esc(short(y.addr, 8))}</span>
        <button class="btn small" data-act="sia_fund">Fund</button> <button class="btn small" data-act="sia_withdraw" data-bal="${esc(y.balance)}">Withdraw</button></span>
      <span class="k">Answered for the panel</span><span>${y.served}${y.failed ? ` <span class="dim">(${y.failed} failed)</span>` : ''}</span>
      <span class="k">Earned</span><span class="mono">${esc(y.billed)} VYRN billed · ${esc(y.received)} VYRN received</span>
      <span class="k">You owe the pool</span><span class="mono">${esc(y.owe)} VYRN <span class="dim">(paid automatically)</span></span>
      <span class="k">Pool</span><span>${s.pooled && s.pooled.online ? `<span class="ok">pooled model online</span> (${esc(s.pooled.model)})` : 'pooled model not online'} · ${s.panel ? `<span class="ok">panel online</span> · ${s.live} nodes` : `panel: ${s.live} of ${s.min_nodes} nodes`}</span></div></div>`;
}

acts.sia_mine = async (el) => {
  busy(el, true);
  const on = el.dataset.on === '1';
  const mem = Number($('#siaMem').value) || 0;
  try {
    await api('siasettings', { enabled: on, slots: Number($('#siaSlots').value), price_per_1k: $('#siaPrice').value.trim(), shard_mb: mem * 1024, shard_gpu: $('#siaGPU').checked, business: $('#siaBiz').checked, business_min_per_1k: $('#siaBizMin').value.trim() || '0' });
    toast(on ? (mem ? `SIA mining on: lending ${mem} GB to the pooled model (it fetches its layers, then joins)` : 'SIA mining on: joining the panel (it appears after the next block)') : 'SIA mining off: leaving the pool');
  } catch (e) { fail(e); }
  route();
};
acts.sia_fund = () => {
  modal('Fund the SIA wallet', `<p class="muted small">Pays for the pool registration (tiny) and, while you do not contribute, for answers from SIA.</p>
    <label for="sfA">Amount (VYRN)</label><input id="sfA" type="text" value="0.05" class="mono">
    <div class="row end" style="margin-top:12px"><button class="btn primary" id="sfGo">Send</button></div>`, (b) => {
    $('#sfGo', b).onclick = async () => { try { await api('siafund', $('#sfA', b).value); closeModal(); toast('Sent to the SIA wallet (spendable after the next block)'); } catch (e) { fail(e); } };
  });
};
acts.sia_withdraw = (el) => {
  modal('Withdraw from the SIA wallet', `<label for="swA">Amount (VYRN)</label><input id="swA" type="text" value="${esc(el.dataset.bal)}" class="mono">
    <div class="row end" style="margin-top:12px"><button class="btn primary" id="swGo">Withdraw</button></div>`, (b) => {
    $('#swGo', b).onclick = async () => { try { await api('siawithdraw', $('#swA', b).value); closeModal(); toast('Sent to your wallet'); } catch (e) { fail(e); } };
  });
};
