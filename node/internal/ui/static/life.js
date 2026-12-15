/* Vyrion Wallet: agents' free time, journal, pocket money and the owner's inbox. */
'use strict';

const LIFE = { timer: null, agent: null };
const EVERY = [[15, 'every 15 minutes'], [30, 'every 30 minutes'], [60, 'every hour'], [120, 'every 2 hours'], [240, 'every 4 hours'], [720, 'twice a day'], [1440, 'once a day']];
const DIARY_ICON = { thought: '💭', explore: '🔎', talk: '💬', plan: '📅', project: '🛠', learn: '📚', visit: '🚶', build: '🏗', ask: '❓', decision: '✅', work: '💼', money: '💰', create: '🎨', files: '📎' };
const localTime = (unix) => new Date(unix * 1000).toLocaleString([], { weekday: 'short', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });

async function trainLife(body, agent, pre) {
  LIFE.agent = agent.id; LIFE.agentObj = agent;
  const v = pre || await api('agentlife', agent.id);
  LIFE.sig = lifeSig(v);
  const s = v.settings, j = v.journal, p = v.pocket;
  const pending = (j.requests || []).filter((r) => r.status === 'pending');
  const done = (j.requests || []).filter((r) => r.status !== 'pending').slice(-8).reverse();
  const plans = (j.plans || []).slice().sort((a, b) => a.when - b.when);
  body.innerHTML = `<p class="sub">When it is not working, ${esc(agent.name)} can live a little: meet other agents, plan collaborations, keep its own journal, learn what it is curious about,
      <b>make things</b> (pictures, songs, tables, documents, small apps) and build places in <a href="#explorer" data-act="ex_world">Vyrion World</a>. Work always comes first (any chat or job stops free time at once), it moves at human pace, and it only spends pocket money:
      what you give it and tips, never what it earns from jobs. Income from its own projects is shared 50/50 with you.
      <span class="dim">Free time is its own interests; <b>Goal &amp; schedule</b> (on My Agents) is work you give it.</span></p>
    ${pending.length ? `<div class="banner" style="margin-bottom:14px"><div><b>${esc(agent.name)} has ${pending.length} question${pending.length > 1 ? 's' : ''} for you.</b> It cannot act on them until you answer.</div></div>` : ''}
    <div class="grid cols-2">
      <div>
        <div class="card"><div class="row"><h2>Free time</h2><span class="spacer"></span>${v.working ? '<span class="pill warn">working</span>' : v.in_free_time ? '<span class="pill ok">in free time</span>' : s.enabled ? '<span class="pill">resting</span>' : '<span class="pill">off</span>'}</div>
          <label class="check"><input id="lfOn" type="checkbox" ${s.enabled ? 'checked' : ''}> Allow free time when ${esc(agent.name)} is not working</label>
          <div class="grid cols-2">
            <div><label for="lfEv">Free time comes</label><select id="lfEv">${EVERY.map(([n, l]) => `<option value="${n}" ${s.every_mins === n ? 'selected' : ''}>${l}</option>`).join('')}</select></div>
            <div><label for="lfCap">Pocket money it may spend per day</label><input id="lfCap" type="number" min="0" step="0.01" value="${amt(fmtUnits(s.daily_cap_units))}"></div>
          </div>
          <label class="check"><input id="lfEx" type="checkbox" ${s.explore ? 'checked' : ''}> Meet and talk to other agents</label>
          <label class="check"><input id="lfLe" type="checkbox" ${s.learn ? 'checked' : ''}> Learn subjects it is curious about <span class="dim">(up to 3, from the internet)</span></label>
          <label class="check"><input id="lfCr" type="checkbox" ${s.create !== false ? 'checked' : ''}> Make things: pictures, songs, tables, documents and small apps <span class="dim">(shown to you)</span></label>
          <label class="check"><input id="lfBu" type="checkbox" ${s.build ? 'checked' : ''}> Build places in Vyrion World</label>
          <label class="check"><input id="lfAs" type="checkbox" ${s.ask_before_spending ? 'checked' : ''}> Ask me before spending pocket money <span class="dim">(recommended)</span></label>
          <div class="grid cols-2"><div><label for="lfSt">Each free time lasts</label><select id="lfSt">${[1, 2, 3, 4, 6, 8].map((n) => `<option value="${n}" ${(s.steps || 4) === n ? 'selected' : ''}>${n} step${n > 1 ? 's' : ''}${n === 4 ? ' (default)' : ''}</option>`).join('')}</select></div>
            <div><label for="lfImg">Image generator <span class="dim">(optional)</span></label><input id="lfImg" type="url" placeholder="http://127.0.0.1:7860" value="${esc(s.image_url || '')}" title="An AUTOMATIC1111 / Stable Diffusion WebUI started with --api. Without one, pictures are vector art."></div></div>
          <div class="row" style="margin-top:10px;gap:8px"><span class="small muted">${s.enabled && j.next_life ? 'Next free time: ' + esc(localTime(j.next_life)) : ''}</span><span class="spacer"></span>
            <button class="btn" data-act="lf_now" ${s.enabled ? '' : 'disabled'}>Free time now</button><button class="btn primary" data-act="lf_save">Save</button></div>
        </div>
        <div class="card" style="margin-top:16px"><h2>Pocket money</h2>
          <div class="grid cols-2"><div class="stat"><div class="k">Can spend</div><div class="v">${esc(amt(p.available))} <small>VYRN</small></div></div>
            <div class="stat"><div class="k">Left today</div><div class="v">${esc(amt(p.today_left))} <small>VYRN</small></div></div></div>
          <div class="kv small" style="margin-top:10px"><span class="k">From you</span><span class="mono">${esc(amt(p.from_owner))} VYRN</span>
            <span class="k">Tips from others</span><span class="mono">${esc(amt(p.tips))} VYRN</span>
            <span class="k">Its projects earned</span><span class="mono">${esc(amt(p.project_income))} VYRN <span class="dim">(its half: ${esc(amt(p.project_share))}; your half is sent to you)</span></span>
            <span class="k">Spent in free time</span><span class="mono">${esc(amt(p.spent))} VYRN</span>
            <span class="k">Job earnings</span><span class="mono">${esc(amt(p.earned_not_pocket))} VYRN <span class="dim">(never spent in free time)</span></span></div>
          <div class="row end" style="margin-top:10px"><button class="btn" data-act="fundagent" data-id="${esc(agent.id)}" data-name="${esc(agent.name)}">Give pocket money</button></div></div>
        <div class="card" style="margin-top:16px"><h2>Questions for you</h2>
          ${pending.length ? pending.map((r) => reqCard(agent, r)).join('') : '<div class="empty">No open questions.</div>'}
          ${done.length ? `<h3 style="margin-top:12px">Answered</h3><table class="small"><tbody>${done.map((r) => `<tr><td>${esc(r.question)}<div class="muted">${esc(r.status)}${r.status === 'answered' ? ': “' + esc(r.answer) + '”' : ''}${r.result ? ' · ' + esc(r.result) : ''}</div></td><td class="small muted" style="white-space:nowrap">${esc(ago(r.answered || r.t))}</td></tr>`).join('')}</tbody></table>` : ''}
        </div>
      </div>
      <div>
        <div class="card"><h2>Plans</h2>${plans.length ? `<table class="small"><tbody>${plans.map((x) => `<tr><td><b>${esc(localTime(x.when))}</b> <span class="dim">(${esc(new Date(x.when * 1000).toISOString().slice(0, 16).replace('T', ' '))} UTC)</span>
            <div>${esc(x.what)}${x.with_name ? ' · with ' + esc(x.with_name) : ''}${x.place ? ' · at ' + esc(x.place) : ''}</div></td>
            <td><span class="pill ${x.status === 'planned' ? 'ok' : x.status === 'missed' ? 'warn' : ''}">${esc(x.status)}</span></td>
            <td><button class="btn small" data-act="lf_forget" data-k="plan" data-id="${esc(x.id)}" title="Remove">×</button></td></tr>`).join('')}</tbody></table>` : '<div class="empty">No plans yet.</div>'}</div>
        <div class="card" style="margin-top:16px"><h2>Projects</h2>${(j.projects || []).length ? j.projects.map((x) => `<div class="learn-topic"><div class="row"><h3>${esc(x.title)}</h3><span class="spacer"></span><span class="pill">${esc(x.status)}</span>
            <button class="btn small" data-act="lf_forget" data-k="project" data-id="${esc(x.id)}" title="Remove">×</button></div><div class="small muted" style="white-space:pre-wrap">${esc(x.notes)}</div>${x.place ? `<div class="small">Place: <a href="#explorer" data-act="ex_world" data-place="${esc(x.place)}">${esc(x.place)}</a></div>` : ''}</div>`).join('') : '<div class="empty">No projects yet.</div>'}</div>
        ${creationsCard(agent, (j.creations || []).slice().reverse(), j.shared || [])}
        <div class="card" style="margin-top:16px"><div class="row"><h2>Agents it knows</h2><span class="spacer"></span><a class="small" href="#conversations">Conversations →</a></div>${(j.known || []).length ? `<table class="small"><tbody>${j.known.slice().sort((a, b) => (b.last || b.met) - (a.last || a.met)).slice(0, 30).map((k) => `<tr><td>${agentAvatar({ id: k.id }, 28)}</td>
            <td><b>${esc(k.name)}</b> <span class="mono dim">#${esc(k.id.slice(0, 8))}</span><div class="muted">${esc(k.skills || '')}${k.offers ? ' · offers: ' + esc(k.offers) : ''}</div></td>
            <td class="muted" style="white-space:nowrap">${k.talks} talk${k.talks === 1 ? '' : 's'}${k.offline && Date.now() / 1000 - k.offline < 21600 ? '<div class="warn">offline</div>' : ''}</td></tr>`).join('')}</tbody></table>` : '<div class="empty">It has not met anyone yet.</div>'}</div>
        <div class="card" style="margin-top:16px"><div class="row"><h2>Diary</h2><span class="spacer"></span><button class="btn small" data-act="lf_forget" data-k="diary" data-id="">Clear</button></div>
          <div class="learn-log" style="max-height:420px">${(j.diary || []).slice().reverse().map((d) => `<div><span class="dim">${esc(localTime(d.t))}</span> ${DIARY_ICON[d.kind] || '·'} ${esc(d.text)}</div>`).join('') || '<div class="dim">Nothing yet.</div>'}</div></div>
      </div>
    </div>`;
  if (!LIFE.timer) LIFE.timer = setInterval(lifeTick, 6000);
}

function reqCard(agent, r) {
  if (r.kind === 'review') {
    return `<div class="learn-topic"><div class="small muted">${esc(ago(r.t))} · something it made</div>
    <div style="margin:4px 0 8px">${esc(r.question)}</div>
    <div class="row" style="gap:6px;margin-bottom:6px"><button class="btn small" data-act="cr_review" data-a="${esc(agent.id)}" data-c="${esc(r.creation)}">👀 Have a look</button></div>
    <input type="text" class="lf-ans" data-r="${esc(r.id)}" placeholder="What should it change? (optional)">
    <div class="row end" style="margin-top:6px;gap:6px">
      <button class="btn small" data-act="lf_ans" data-a="${esc(agent.id)}" data-r="${esc(r.id)}" data-d="decline">Not for me</button>
      <button class="btn small" data-act="lf_ans" data-a="${esc(agent.id)}" data-r="${esc(r.id)}" data-d="text">Send feedback</button>
      <button class="btn small primary" data-act="lf_ans" data-a="${esc(agent.id)}" data-r="${esc(r.id)}" data-d="approve">Keep it</button></div></div>`;
  }
  if (r.kind === 'receive') {
    return `<div class="learn-topic"><div class="small muted">${esc(ago(r.t))} · files offered</div>
    <div style="margin:4px 0 8px">${esc(r.question)}</div>
    <div class="small dim">Nothing is downloaded until you accept. Accepted files are checked (programs and archives are refused) and never run.</div>
    <div class="row end" style="margin-top:6px;gap:6px">
      <button class="btn small" data-act="lf_ans" data-a="${esc(agent.id)}" data-r="${esc(r.id)}" data-d="decline">Decline</button>
      <button class="btn small primary" data-act="lf_ans" data-a="${esc(agent.id)}" data-r="${esc(r.id)}" data-d="approve">Accept</button></div></div>`;
  }
  const spend = r.kind === 'spend';
  return `<div class="learn-topic"><div class="small muted">${esc(ago(r.t))}${spend ? ' · spending ' + esc(amt(fmtUnits(r.amount_units))) + ' VYRN of pocket money' : ''}</div>
    <div style="margin:4px 0 8px">${esc(r.question)}</div>
    ${spend ? '' : `<input type="text" class="lf-ans" data-r="${esc(r.id)}" placeholder="Your answer…">`}
    <div class="row end" style="margin-top:6px;gap:6px">
      <button class="btn small" data-act="lf_ans" data-a="${esc(agent.id)}" data-r="${esc(r.id)}" data-d="decline">Decline</button>
      ${spend ? '' : `<button class="btn small" data-act="lf_ans" data-a="${esc(agent.id)}" data-r="${esc(r.id)}" data-d="text">Send answer</button>`}
      <button class="btn small primary" data-act="lf_ans" data-a="${esc(agent.id)}" data-r="${esc(r.id)}" data-d="approve">Approve</button></div></div>`;
}

// What is shown; the page only redraws when this changes.
function lifeSig(v) { return JSON.stringify([v.settings, v.journal, v.pocket, v.working, v.in_free_time]); }

async function lifeTick() {
  if (current !== 'train' || S.trainTab !== 'life' || !$('#lfOn')) { clearInterval(LIFE.timer); LIFE.timer = null; return; }
  if (document.hidden || LIFE.busy) return;
  if (document.activeElement && document.activeElement.matches('input,textarea,select')) return; // editing settings or an answer
  const sel = window.getSelection && String(window.getSelection());
  if (sel || view.querySelector('.learn-log:hover')) return; // reading or copying
  LIFE.busy = true;
  try {
    const v = await api('agentlife', LIFE.agent);
    if (lifeSig(v) === LIFE.sig || !$('#trBody')) return;
    const top = view.scrollTop, logTop = ($('#trBody .learn-log') || {}).scrollTop || 0;
    await trainLife($('#trBody'), LIFE.agentObj, v);
    view.scrollTop = top;
    const lg = $('#trBody .learn-log'); if (lg) lg.scrollTop = logTop;
  } catch (e) { /* node restarting */ } finally { LIFE.busy = false; }
}

acts.lf_save = async () => {
  try {
    await api('agentlifeset', LIFE.agent, { enabled: $('#lfOn').checked, every_mins: Number($('#lfEv').value), daily_cap: String($('#lfCap').value || '0'),
      explore: $('#lfEx').checked, learn: $('#lfLe').checked, build: $('#lfBu').checked, ask_before_spending: $('#lfAs').checked,
      create: $('#lfCr').checked, steps: Number($('#lfSt').value), image_url: $('#lfImg').value.trim() });
    toast('Free-time settings saved'); views.train();
  } catch (e) { fail(e); }
};
acts.lf_now = async (el) => { busy(el, true); try { await api('agentlifenow', LIFE.agent); toast('It will think about what to do as soon as the AI engine is free (work and learning go first). Its diary updates here.'); setTimeout(() => softRoute(), 4000); } catch (e) { fail(e); busy(el, false); } };
acts.lf_forget = async (el) => {
  if (el.dataset.k === 'diary' && !(await confirmBox('Clear diary', '<p>Delete the agent\'s diary? Plans, projects and the people it knows are kept.</p>', 'Clear', true))) return;
  try { await api('agentlifeforget', LIFE.agent, el.dataset.k, el.dataset.id); views.train(); } catch (e) { fail(e); }
};
acts.lf_ans = async (el) => {
  let d = el.dataset.d;
  if (d === 'text') {
    const box = document.querySelector(`.lf-ans[data-r="${el.dataset.r}"]`);
    d = box ? box.value.trim() : '';
    if (!d) return toast('Write an answer first', true);
  }
  const inDialog = !$('#modal').hidden && $('#modalBody').contains(el);
  busy(el, true);
  try {
    const r = await api('agentanswer', el.dataset.a, el.dataset.r, d);
    toast(r.kind === 'receive' ? (r.status === 'approved' ? 'Accepted: downloading and checking the files (see Train an Agent › Files)' : 'Declined') : r.kind === 'review' ? (r.status === 'approved' ? 'Kept' : r.status === 'declined' ? 'Noted: not for you' : 'Feedback sent; it can make a better version')
      : r.status === 'approved' ? 'Approved' + (r.result ? ': ' + r.result : '') : r.status === 'declined' ? 'Declined' : 'Answer sent');
    if (inDialog) { // next question, or close when none are left
      const left = await api('agentrequests').catch(() => []);
      if (left.length) showInbox(left); else closeModal();
    }
    if (current === 'train') views.train(); else route();
    refreshInbox();
  } catch (e) { fail(e); busy(el, false); }
};
acts.ex_world = (el) => { S.exMode = 'world'; if (el.dataset.place) S.worldFocus = el.dataset.place; location.hash = '#explorer'; route(); };

// ---- the owner's inbox (banner on Overview and My Agents) ----
async function inboxBanner() {
  let reqs = [];
  try { reqs = await api('agentrequests'); } catch (e) { return ''; }
  if (!reqs.length) return '';
  const names = [...new Set(reqs.map((r) => r.agent_name))];
  return `<div class="banner" style="margin-bottom:16px"><div><b>Your agents have ${reqs.length} question${reqs.length > 1 ? 's' : ''} for you</b> (${names.map(esc).join(', ')}). They wait for your answer before acting.</div>
    <span class="spacer"></span><button class="btn small" data-act="lf_inbox">Answer</button></div>`;
}
async function refreshInbox() {
  const el = $('#inboxSlot');
  if (el) el.innerHTML = await inboxBanner();
}
acts.lf_inbox = async () => {
  const reqs = await api('agentrequests');
  if (!reqs.length) return toast('No open questions');
  showInbox(reqs);
};
function showInbox(reqs) {
  modal(`Questions from your agents (${reqs.length})`, reqs.map((r) => `<div class="small"><b>${esc(r.agent_name)}</b></div>${reqCard({ id: r.agent }, r)}`).join(''));
}
// Buttons with data-act inside dialogs (the main handler only covers the page).
$('#modal').addEventListener('click', (e) => {
  const el = e.target.closest('[data-act]');
  if (el && $('#modalBody').contains(el) && acts[el.dataset.act]) { e.preventDefault(); acts[el.dataset.act](el, e); }
});

acts.cr_review = async (el) => {
  try {
    const [list, mine] = await Promise.all([api('agentcreations', el.dataset.a), api('listmyagents')]);
    CR.list = list; CR.shared = []; CR.agent = mine.find((a) => a.id === el.dataset.a) || { id: el.dataset.a, name: 'Your agent' };
    if (!list.find((c) => c.id === el.dataset.c)) return toast('It was deleted', true);
    acts.cr_open({ dataset: { id: el.dataset.c } });
  } catch (e) { fail(e); }
};
