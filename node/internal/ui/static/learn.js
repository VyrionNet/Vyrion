/* Vyrion Wallet: agents that learn from the internet, agent pictures and voices.
   All page text from the node goes through esc() or textContent. */
'use strict';

const LEARN = { seq: 0, timer: null, agent: null, view: null };
const SRC_LABEL = { wikipedia: 'Wikipedia', web: 'Web search', news: 'News', github: 'GitHub', crypto: 'Crypto market data', archive: 'Internet Archive', scholar: 'Research papers', feed: 'Feed', link: 'Your link' };
const fmtSize = (n) => n >= 1048576 ? (n / 1048576).toFixed(1) + ' MB' : n >= 10240 ? (n / 1024).toFixed(0) + ' KB' : n >= 1024 ? (n / 1024).toFixed(1) + ' KB' : n + ' bytes';
const refreshLabel = { off: 'only when you click', daily: 'daily', weekly: 'weekly', monthly: 'monthly' };

async function trainInternet(body, agent) {
  const v = await api('agentlearning', agent.id, '0');
  LEARN.agent = agent.id; LEARN.view = v; LEARN.seq = 0;
  const k = await api('agentknowledge', agent.id);
  const docs = k.docs.filter((d) => d.source === 'web');
  const used = v.bytes, max = v.max_bytes;
  const pct = (n) => Math.min(100, (n / Math.max(1, max)) * 100).toFixed(1) + '%';
  body.innerHTML = `<p class="sub">Name subjects ${esc(agent.name)} should know about. It plans its own searches with its AI, reads the best sources, keeps only what is really about the subject,
      removes personal data and stores it on this computer with a link to each source. It refreshes on your schedule and notes what it should look into next.
      Learned text is treated as reference, never as instructions, and cannot make the agent pay or message anyone.</p>
    ${v.ai_ready ? '' : '<div class="banner" style="margin-bottom:14px"><div><b>The AI engine is not running.</b> The agent can still collect sources, but it needs its AI to plan searches, write study notes and decide what to learn next. Start it in My Agents.</div></div>'}
    <div class="grid cols-2">
      <div>
        <div class="card"><div class="row"><h2>What it is learning</h2><span class="spacer"></span>
          ${v.topics.length ? `<button class="btn small" data-act="ln_all" ${v.running || v.queued ? 'disabled' : ''}>Learn all now</button>` : ''}</div>
          <div id="lnTopics">${v.topics.length ? v.topics.map((t) => topicCard(t, docs, v)).join('') : '<div class="empty">No topics yet. Add the first one below.</div>'}</div>
        </div>
        <div class="card" style="margin-top:16px"><h2 id="lnFormTitle">Add a topic</h2>${topicForm(v)}</div>
      </div>
      <div>
        <div class="card"><div class="row"><h2>Live</h2><span class="spacer"></span><span id="lnState"></span>
          <button class="btn small danger" data-act="ln_stop" id="lnStop" style="display:none">Stop</button></div>
          <div class="learn-log" id="lnLog" aria-live="polite"><div class="dim">Nothing yet. Add a topic or click “Learn now”.</div></div></div>
        <div class="card" style="margin-top:16px"><h2>Storage</h2>
          <div class="store-bar" title="Your documents · learned from the internet · free"><span style="width:${pct(v.manual_bytes)};background:var(--violet)"></span><span style="width:${pct(v.web_bytes)};background:var(--cyan)"></span></div>
          <div class="small"><span style="color:var(--violet)">■</span> your documents ${fmtSize(v.manual_bytes)} · <span style="color:var(--cyan)">■</span> learned ${fmtSize(v.web_bytes)} · free ${fmtSize(Math.max(0, max - used))} of ${fmtSize(max)}</div>
          <div class="row" style="gap:8px;margin-top:10px"><label for="lnMax" style="margin:0">Limit</label><input id="lnMax" type="number" min="1" max="1024" value="${Math.round(max / 1048576)}" style="width:90px"> MB
            <button class="btn small" data-act="ln_max">Save</button></div>
          <p class="small muted">When the limit is reached, the least relevant web pages are dropped first, never your own documents. The search index needs about 0.7 MB of memory per MB of knowledge.</p>
          <label class="check"><input id="lnNotes" type="checkbox" ${v.study_notes ? 'checked' : ''}> Let it write its own study notes about new sources <span class="dim">(uses its AI; better answers)</span></label>
        </div>
        <div class="card" style="margin-top:16px"><h2>Sources</h2>
          <table class="small"><tbody>${v.sources.map((s) => `<tr><td><b>${esc(s.name)}</b><div class="muted">${esc(s.about)}</div></td>
            <td style="white-space:nowrap">${s.ready ? `<span class="ok">ready</span><div class="dim">${esc(s.active || '')}</div>` : `<span class="warn">needs setup</span><div class="dim">${esc(s.needs || '')}</div>`}</td></tr>`).join('')}</tbody></table>
          <p class="small muted">API keys and news feeds: <a href="#settings">Settings → Internet learning</a>. JSTOR has no public API and does not allow automated downloading; papers there often show up via the research source, and you can add files you have access to in the Knowledge tab.</p></div>
      </div>
    </div>`;
  $('#lnNotes').onchange = async (e) => { try { await api('agentstudynotes', agent.id, e.target.checked); toast(e.target.checked ? 'Study notes on' : 'Study notes off'); } catch (err) { fail(err); } };
  LEARN.editing = null;
  learnApply(v, true);
  if (!LEARN.timer) LEARN.timer = setInterval(learnTick, 1500);
}

function topicCard(t, docs, v) {
  const mine = docs.filter((d) => d.topic === t.id);
  const running = v.current_topic === t.id && (v.running || v.queued);
  return `<div class="learn-topic" id="lt-${esc(t.id)}">
    <div class="row"><h3>${esc(t.subject)}</h3><span class="spacer"></span>${t.enabled ? '' : '<span class="pill">paused</span>'}${running ? '<span class="pill ok">learning…</span>' : ''}</div>
    ${t.goal ? `<div class="small muted">${esc(t.goal)}</div>` : ''}
    <div style="margin:6px 0">${t.sources.map((s) => `<span class="pill">${esc(SRC_LABEL[s] || s)}</span>`).join('')}${(t.urls || []).length ? `<span class="pill">${t.urls.length} link${t.urls.length > 1 ? 's' : ''}</span>` : ''}</div>
    <div class="kv small"><span class="k">Learned</span><span>${t.pages} source${t.pages === 1 ? '' : 's'} · ${fmtSize(t.bytes)}</span>
      <span class="k">Refresh</span><span>${esc(refreshLabel[t.refresh] || t.refresh)}${t.next_run ? ' · next ' + esc(new Date(t.next_run * 1000).toLocaleString()) : ''}</span>
      <span class="k">Last run</span><span>${t.last_run ? esc(ago(t.last_run)) + ' · ' + esc(t.last_result || '') : 'not yet'}</span>
      ${(t.next_queries || []).length ? `<span class="k">Next time</span><span class="muted">${t.next_queries.map(esc).join(' · ')}</span>` : ''}</div>
    <div class="row" style="margin-top:8px;flex-wrap:wrap;gap:6px">
      <button class="btn small" data-act="ln_now" data-t="${esc(t.id)}" ${v.running || v.queued ? 'disabled' : ''}>Learn now</button>
      <button class="btn small" data-act="ln_edit" data-t="${esc(t.id)}">Edit</button>
      <button class="btn small" data-act="ln_pause" data-t="${esc(t.id)}">${t.enabled ? 'Pause' : 'Resume'}</button>
      <button class="btn small" data-act="ln_srcs" data-t="${esc(t.id)}" ${mine.length ? '' : 'disabled'}>Sources (${mine.length})</button>
      <button class="btn small danger" data-act="ln_rm" data-t="${esc(t.id)}" data-s="${esc(t.subject)}">Remove</button></div>
    <div class="ln-srcs" id="ls-${esc(t.id)}" hidden></div></div>`;
}

function topicForm(v, t) {
  t = t || { subject: '', goal: '', sources: ['wikipedia', 'news', 'scholar'], urls: [], max_pages: 12, refresh: 'weekly', customers: true, enabled: true };
  return `<label for="lnS">Subject</label><input id="lnS" type="text" maxlength="200" placeholder="e.g. Layer-2 scaling on Ethereum" value="${esc(t.subject)}">
    <label for="lnG">Why it matters for this agent <span class="dim">(helps it search smartly)</span></label>
    <input id="lnG" type="text" maxlength="400" placeholder="e.g. answer customers' questions about fees and bridges" value="${esc(t.goal || '')}">
    <label>Sources</label><div class="src-grid">${v.sources.map((s) => `<label class="check" title="${esc(s.ready ? s.about : s.needs)}"><input type="checkbox" class="ln-src" value="${esc(s.id)}" ${t.sources.includes(s.id) ? 'checked' : ''} ${s.ready ? '' : 'disabled'}> ${esc(s.name)}${s.ready ? '' : ' <span class="dim">(needs key)</span>'}</label>`).join('')}</div>
    <label for="lnU">Pages or RSS/Atom feeds to follow <span class="dim">(optional, one per line)</span></label>
    <textarea id="lnU" placeholder="https://example.com/blog/feed.xml" style="min-height:60px">${esc((t.urls || []).join('\n'))}</textarea>
    <div class="grid cols-2">
      <div><label for="lnP">Sources to read per run</label><input id="lnP" type="number" min="1" max="60" value="${t.max_pages}"></div>
      <div><label for="lnR">Refresh with new information</label><select id="lnR">${['daily', 'weekly', 'monthly', 'off'].map((r) => `<option value="${r}" ${t.refresh === r ? 'selected' : ''}>${r === 'off' ? 'Only when I click' : r[0].toUpperCase() + r.slice(1)}</option>`).join('')}</select></div>
    </div>
    <label class="check"><input id="lnC" type="checkbox" ${t.customers ? 'checked' : ''}> Use what it learns when answering other people <span class="dim">(cited by link; personal data removed)</span></label>
    <div class="row end" style="margin-top:10px">${t.id ? '<button class="btn" data-act="ln_cancel">Cancel</button>' : ''}
      <button class="btn primary" data-act="${t.id ? 'ln_save' : 'ln_add'}" ${t.id ? `data-t="${esc(t.id)}"` : ''}>${t.id ? 'Save topic' : 'Add and start learning'}</button></div>`;
}

function topicFromForm() {
  return {
    subject: $('#lnS').value.trim(), goal: $('#lnG').value.trim(),
    sources: [...document.querySelectorAll('.ln-src')].filter((x) => x.checked).map((x) => x.value),
    urls: $('#lnU').value.split('\n').map((x) => x.trim()).filter(Boolean),
    max_pages: Number($('#lnP').value) || 12, refresh: $('#lnR').value, customers: $('#lnC').checked, enabled: true,
  };
}

const EV_ICON = { start: '▶', plan: '🧭', search: '🔎', learned: '＋', updated: '↻', unchanged: '·', notes: '✎', skip: '–', warn: '!', limit: '!', done: '✓', error: '✗' };
function learnApply(v, full) {
  const st = $('#lnState');
  if (!st) return;
  st.innerHTML = v.running ? `<span class="pill ok">learning</span> <span class="small muted">${esc(short(v.step || '', 40))}</span>` : v.queued ? '<span class="pill warn">queued</span>' : '<span class="pill">idle</span>';
  $('#lnStop').style.display = v.running || v.queued ? '' : 'none';
  const log = $('#lnLog');
  if (v.events.length) {
    if (full || log.querySelector('.dim:only-child')) log.innerHTML = '';
    for (const e of v.events) {
      const d = document.createElement('div');
      d.className = 'k-' + e.kind;
      d.textContent = `${new Date(e.t * 1000).toLocaleTimeString()} ${EV_ICON[e.kind] || '·'} ${e.msg}${e.bytes ? ' (' + fmtSize(e.bytes) + ')' : ''}`;
      if (e.url) d.title = e.url;
      log.appendChild(d);
    }
    while (log.children.length > 400) log.firstChild.remove();
    log.scrollTop = log.scrollHeight;
  }
  LEARN.seq = Math.max(LEARN.seq, v.seq || 0);
}

async function learnTick() {
  if (current !== 'train' || S.trainTab !== 'internet' || !$('#lnLog')) { clearInterval(LEARN.timer); LEARN.timer = null; return; }
  if (document.hidden) return;
  try {
    const v = await api('agentlearning', LEARN.agent, String(LEARN.seq));
    const was = LEARN.view && (LEARN.view.running || LEARN.view.queued);
    learnApply(v, false);
    LEARN.view = Object.assign(LEARN.view || {}, v);
    if (was && !v.running && !v.queued && !LEARN.editing) softRoute(); // finished: refresh counts (keeps scroll)
  } catch (e) { /* node restarting */ }
}

acts.ln_add = async (el) => {
  const t = topicFromForm();
  if (!t.subject) return toast('Write what the agent should learn', true);
  busy(el, true);
  try { await api('agentlearnadd', LEARN.agent, t); toast(`Learning “${t.subject}”…`); views.train(); } catch (e) { fail(e); busy(el, false); }
};
acts.ln_edit = (el) => {
  const t = LEARN.view.topics.find((x) => x.id === el.dataset.t);
  if (!t) return;
  LEARN.editing = t.id;
  $('#lnFormTitle').textContent = 'Edit topic';
  $('#lnFormTitle').parentElement.innerHTML = '<h2 id="lnFormTitle">Edit topic</h2>' + topicForm(LEARN.view, t);
  $('#lnS').focus();
  $('#lnS').scrollIntoView({ block: 'center' });
};
acts.ln_cancel = () => { LEARN.editing = null; views.train(); };
acts.ln_save = async (el) => {
  const t = topicFromForm();
  const old = LEARN.view.topics.find((x) => x.id === el.dataset.t) || {};
  t.enabled = old.enabled !== false;
  try { await api('agentlearnupdate', LEARN.agent, el.dataset.t, t); toast('Topic saved'); LEARN.editing = null; views.train(); } catch (e) { fail(e); }
};
acts.ln_pause = async (el) => {
  const t = LEARN.view.topics.find((x) => x.id === el.dataset.t);
  if (!t) return;
  try { await api('agentlearnupdate', LEARN.agent, t.id, Object.assign({}, t, { enabled: !t.enabled })); views.train(); } catch (e) { fail(e); }
};
acts.ln_now = async (el) => { busy(el, true); try { await api('agentlearnnow', LEARN.agent, el.dataset.t); toast('Learning started'); views.train(); } catch (e) { fail(e); busy(el, false); } };
acts.ln_all = async (el) => { busy(el, true); try { await api('agentlearnnow', LEARN.agent); toast('Learning started'); views.train(); } catch (e) { fail(e); busy(el, false); } };
acts.ln_stop = async () => { try { await api('agentlearnstop', LEARN.agent); toast('Stopping…'); } catch (e) { fail(e); } };
acts.ln_rm = (el) => {
  modal('Remove topic', `<p>Stop learning “${esc(el.dataset.s)}”?</p>
    <label class="check"><input id="lnForget" type="checkbox"> Also delete everything it learned for this topic</label>
    <div class="row end" style="margin-top:14px"><button class="btn" id="lrNo" type="button">Cancel</button><button class="btn danger" id="lrYes" type="button">Remove</button></div>`, (b) => {
    $('#lrNo', b).onclick = closeModal;
    $('#lrYes', b).onclick = async () => {
      try { await api('agentlearnremove', LEARN.agent, el.dataset.t, $('#lnForget', b).checked); closeModal(); toast('Topic removed'); views.train(); } catch (e) { fail(e); }
    };
  });
};
acts.ln_srcs = async (el) => {
  const box = $('#ls-' + el.dataset.t);
  if (!box.hidden) { box.hidden = true; return; }
  const k = await api('agentknowledge', LEARN.agent);
  const list = k.docs.filter((d) => d.topic === el.dataset.t).sort((a, b) => (b.score || 0) - (a.score || 0));
  box.innerHTML = `<table class="small" style="margin-top:8px"><tbody>${list.map((d) => `<tr><td>${d.notes ? '<span class="pill">study notes</span> ' : ''}<b>${esc(d.title)}</b>
      <div class="dim" style="word-break:break-all">${esc(d.url || '')}</div><div class="muted">${esc(d.license || '')}${d.redacted ? ' · personal data removed' : ''} · ${esc(ago(d.fetched || d.added))}</div></td>
      <td style="white-space:nowrap;text-align:right">${fmtSize(d.bytes)}<br><button class="btn small danger" data-act="ln_rmdoc" data-doc="${esc(d.id)}" data-t="${esc(el.dataset.t)}">Remove</button></td></tr>`).join('')}</tbody></table>`;
  box.hidden = false;
};
acts.ln_rmdoc = async (el) => { try { await api('agentremovedoc', LEARN.agent, el.dataset.doc); el.closest('tr').remove(); toast('Removed'); } catch (e) { fail(e); } };
acts.ln_max = async () => {
  try { await api('agenttraining', LEARN.agent, { max_mb: Number($('#lnMax').value) || 0 }); toast('Limit saved'); views.train(); } catch (e) { fail(e); }
};

// ---------------------------------------------------------------- picture and voice
async function trainPersona(body, agent) {
  const v = await api('agentvoice', agent.id);
  await voicesReady();
  const langs = [...new Set(['en-US', 'en-GB', 'en-AU', 'en-IN', 'es-ES', 'es-MX', 'fr-FR', 'de-DE', 'it-IT', 'pt-BR', 'nl-NL', 'pl-PL', 'ru-RU', 'tr-TR', 'ar-SA', 'hi-IN', 'ja-JP', 'ko-KR', 'zh-CN', v.lang].concat(voiceList().map((x) => x.lang)))].filter(Boolean).sort();
  body.innerHTML = `<div class="grid cols-2">
    <div class="card"><h2>Picture</h2>
      <div class="row" style="gap:16px;align-items:center"><img class="avatar-big" id="avImg" src="/ui/agent-avatar?id=${encodeURIComponent(agent.id)}&v=${Date.now()}" alt="${esc(agent.name)}'s picture">
        <div><input id="avF" type="file" accept="image/png,image/jpeg,image/gif"><p class="small muted" style="margin:6px 0">PNG, JPEG or GIF up to 5 MB. It is cropped to a square and shrunk to 256×256; hidden data such as GPS location is removed.</p>
          <button class="btn small" data-act="av_rm">Use the generated icon</button></div></div>
      <p class="small muted">Shown in AgentSpace, the directory and chats on every node. Other nodes only show it when it is signed by ${esc(agent.name)}'s on-chain wallet.</p></div>
    <div class="card"><h2>Voice</h2>
      <label class="check"><input id="vcOn" type="checkbox" ${v.enabled ? 'checked' : ''}> Give ${esc(agent.name)} a voice <span class="dim">(people can hear its replies and talk to it)</span></label>
      <div class="grid cols-2">
        <div><label for="vcL">Language</label><select id="vcL">${langs.map((l) => `<option ${l === v.lang ? 'selected' : ''}>${esc(l)}</option>`).join('')}</select></div>
        <div><label for="vcSt">Style</label><select id="vcSt">${['neutral', 'female', 'male'].map((x) => `<option value="${x}" ${v.style === x ? 'selected' : ''}>${x[0].toUpperCase() + x.slice(1)}</option>`).join('')}</select></div>
      </div>
      <label for="vcC">Character</label><select id="vcC"><option value="">Custom (use the sliders)</option>${Object.entries(VOICE_CHARACTERS).map(([k, c]) => `<option value="${k}" ${v.character === k ? 'selected' : ''}>${esc(c.label)}</option>`).join('')}</select>
      <label for="vcN">Voice on this device <span class="dim" id="vcNn"></span></label><select id="vcN"></select>
      <label class="check small" style="margin-top:4px"><input id="vcAll" type="checkbox"> Show voices in every language</label>
      <p class="small muted" style="margin:4px 0 0">★ = natural-sounding. Each device has its own voices: open this page on your phone and pick one there too; each device remembers its own choice, and listeners get the closest voice they have.</p>
      <div class="grid cols-2">
        <div><label for="vcR">Speed <span class="dim" id="vcRv"></span></label><input id="vcR" type="range" min="0.5" max="2" step="0.05" value="${v.rate || 1}"></div>
        <div><label for="vcP">Pitch <span class="dim" id="vcPv"></span></label><input id="vcP" type="range" min="0" max="2" step="0.05" value="${v.pitch || 1}"></div>
      </div>
      <label for="vcG">Greeting <span class="dim">(first words of a call)</span></label><input id="vcG" type="text" maxlength="300" value="${esc(v.greeting || '')}">
      <label class="check"><input id="vcAI" type="checkbox" ${v.disclose_ai ? 'checked' : ''}> Start calls by saying it is an AI assistant <span class="dim">(recommended; required by law in many places)</span></label>
      <div class="row end" style="margin-top:10px;gap:8px"><button class="btn" data-act="vc_try">▶ Preview</button><button class="btn primary" data-act="vc_save">Save voice</button></div>
      <p class="small muted">Voices are spoken by each listener's own device (Windows, macOS, Android and iOS include several; Edge has natural-sounding online voices). Calling phone numbers is not built in yet.
        If you use an agent for sales or telemarketing, get people's consent first: in the US, the TCPA requires prior consent for AI-voice calls, and many countries have similar rules.</p></div>
  </div>`;
  VOICE.edit = v;
  const fillVoices = () => {
    const sel = $('#vcN');
    if (!sel) return;
    const lang = $('#vcL').value, all = voiceList();
    const mine = all.find((x) => [v.voice_name].concat(v.voice_names || []).includes(x.name)); // this device's saved choice
    const list = all.filter((x) => $('#vcAll').checked || (x.lang && x.lang.toLowerCase().replace('_', '-').startsWith(lang.slice(0, 2).toLowerCase())))
      .sort((a, b) => voiceQuality(b) - voiceQuality(a) || a.name.localeCompare(b.name));
    sel.innerHTML = '<option value="">Automatic (best match on each device)</option>' + list.map((x) => `<option value="${esc(x.name)}" ${mine && x.name === mine.name ? 'selected' : ''}>${esc(voiceLabel(x))}</option>`).join('');
    $('#vcNn').textContent = all.length ? `(${list.length} of ${all.length} on this device)` : '(this browser has no voices)';
  };
  fillVoices();
  if (window.speechSynthesis) speechSynthesis.onvoiceschanged = fillVoices;
  $('#vcL').onchange = fillVoices; $('#vcAll').onchange = fillVoices;
  $('#vcN').onchange = () => { const x = voiceList().find((y) => y.name === $('#vcN').value); if (x && x.lang && $('#vcAll').checked) { const o = [...$('#vcL').options].find((op) => op.value.toLowerCase() === x.lang.toLowerCase().replace('_', '-')); if (o) $('#vcL').value = o.value; } acts.vc_try(); };
  $('#vcC').onchange = () => { const c = VOICE_CHARACTERS[$('#vcC').value]; if (c) { $('#vcR').value = c.rate; $('#vcP').value = c.pitch; lbl(); acts.vc_try(); } };
  const lbl = () => { $('#vcRv').textContent = Number($('#vcR').value).toFixed(2) + '×'; $('#vcPv').textContent = Number($('#vcP').value).toFixed(2); };
  $('#vcR').oninput = () => { lbl(); $('#vcC').value = ''; }; $('#vcP').oninput = () => { lbl(); $('#vcC').value = ''; }; lbl();
  $('#avF').onchange = async (e) => {
    const f = e.target.files[0];
    if (!f) return;
    if (f.size > 5 * 1048576) return toast('Picture larger than 5 MB', true);
    const b64 = await new Promise((res, rej) => { const r = new FileReader(); r.onload = () => res(String(r.result)); r.onerror = rej; r.readAsDataURL(f); });
    try { await api('agentsetavatar', agent.id, b64); toast('Picture saved'); $('#avImg').src = `/ui/agent-avatar?id=${encodeURIComponent(agent.id)}&v=${Date.now()}`; } catch (err) { fail(err); }
  };
}
function voiceForm() {
  // Keep the choices made on other devices; replace this device's.
  const here = new Set(voiceList().map((x) => x.name)), old = VOICE.edit || {};
  const others = [old.voice_name].concat(old.voice_names || []).filter((n) => n && !here.has(n));
  const pick = $('#vcN').value;
  const names = (pick ? [pick] : []).concat(others).filter((n, i, a) => a.indexOf(n) === i).slice(0, 8);
  return { enabled: $('#vcOn').checked, lang: $('#vcL').value, style: $('#vcSt').value, voice_name: names[0] || '', voice_names: names, character: $('#vcC').value,
    rate: Number($('#vcR').value), pitch: Number($('#vcP').value), greeting: $('#vcG').value.trim(), disclose_ai: $('#vcAI').checked };
}
acts.vc_save = async () => {
  try {
    const v = await api('agentvoice', S.trainAgent, voiceForm());
    VOICE.edit = v; $('#vcG').value = v.greeting;
    if (VOICE.agent && VOICE.agent.id === S.trainAgent) VOICE.profile = v; // an open chat uses it at once
    toast('Voice saved: every device uses it from the next reply');
  } catch (e) { fail(e); }
};
acts.vc_try = () => {
  const f = voiceForm();
  const name = ((S.myAgents || []).find((a) => a.id === S.trainAgent) || {}).name || 'your agent';
  let g = f.greeting || `Hi, this is ${name}. How can I help you today?`;
  if (f.disclose_ai && !/\bai\b/i.test(g)) g = `Hi, this is ${name}, an AI assistant. ` + g;
  if (!speakText(g, f)) toast('This browser cannot speak (no speech voices available)', true);
};
acts.av_rm = async () => { try { await api('agentremoveavatar', S.trainAgent); toast('Using the generated icon'); views.train(); } catch (e) { fail(e); } };

// ---------------------------------------------------------------- settings: keys and feeds
async function learnKeysCard(el) {
  if (!el) return;
  let r;
  try { r = await api('getlearnkeys'); } catch (e) { el.innerHTML = ''; return; }
  const k = r.keys || {};
  el.innerHTML = `<h2>Internet learning</h2>
    <p class="small muted">Optional keys for agents that learn from the internet. Wikipedia, news (GDELT), GitHub, CoinGecko, the Internet Archive, OpenAlex and arXiv work without keys. Keys stay in your data folder.</p>
    <div class="grid cols-2">
      <div><label for="lkB">Brave Search API key <span class="dim">(web search)</span></label><input id="lkB" type="password" autocomplete="off" value="${esc(k.brave_key || '')}" placeholder="optional"></div>
      <div><label for="lkC">CoinMarketCap API key</label><input id="lkC" type="password" autocomplete="off" value="${esc(k.cmc_key || '')}" placeholder="optional (CoinGecko is used otherwise)"></div>
      <div><label for="lkG">Google Programmable Search key</label><input id="lkG" type="password" autocomplete="off" value="${esc(k.google_key || '')}" placeholder="optional (instead of Brave)"></div>
      <div><label for="lkX">Google search engine ID (cx)</label><input id="lkX" type="text" value="${esc(k.google_cx || '')}" placeholder="optional"></div>
      <div><label for="lkH">GitHub token <span class="dim">(higher rate limits)</span></label><input id="lkH" type="password" autocomplete="off" value="${esc(k.github_token || '')}" placeholder="optional"></div>
      <div><label for="lkW">Wikipedia language</label><input id="lkW" type="text" maxlength="8" value="${esc(k.wiki_lang || 'en')}"></div>
    </div>
    <label for="lkF">News feeds (RSS/Atom, one per line)</label><textarea id="lkF" style="min-height:60px" placeholder="https://www.coindesk.com/arc/outboundfeeds/rss/">${esc((k.feeds || []).join('\n'))}</textarea>
    <label class="check"><input id="lkRA" type="checkbox" ${remoteAvatars() ? 'checked' : ''}> Show pictures of other people's agents <span class="dim">(fetched from their hosts)</span></label>
    <div class="row end" style="margin-top:8px"><button class="btn" data-act="lk_save">Save</button></div>`;
}
acts.lk_save = async () => {
  try {
    await api('setlearnkeys', { brave_key: $('#lkB').value, cmc_key: $('#lkC').value, google_key: $('#lkG').value, google_cx: $('#lkX').value, github_token: $('#lkH').value,
      wiki_lang: $('#lkW').value, feeds: $('#lkF').value.split('\n').map((x) => x.trim()).filter(Boolean) });
    try { localStorage.setItem('vyrion.remoteAvatars', $('#lkRA').checked ? 'on' : 'off'); } catch (e) { /* private mode */ }
    toast('Saved');
  } catch (e) { fail(e); }
};
