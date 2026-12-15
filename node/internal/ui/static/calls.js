// Call links: people call your agent from a phone browser (no app, no website).
'use strict';

function callsButton(a) {
  const head = $('.chat-head');
  if (!head) return;
  let b = $('#cLinks');
  if (!b) {
    b = document.createElement('button');
    b.id = 'cLinks'; b.className = 'btn small'; b.dataset.act = 'calllinks';
    b.title = 'Make a link people can open on their phone to talk to this agent';
    b.textContent = '🔗 Call link';
    head.appendChild(b);
  }
  b.style.display = a && a.mine && a.hosted_here ? '' : 'none';
}

const callFmtMode = { 'hands-free': 'hands-free', keyboard: 'keyboard mic', typed: 'typed' };

async function callsOpen(agentId) {
  let v, h;
  try { [v, h] = await Promise.all([api('calllinks', agentId), api('gethttps').catch(() => null)]); } catch (e) { return fail(e); }
  const a = S.chatInfo || {};
  const how = v.base
    ? `<div class="notice ${v.secure ? 'ok' : ''}">${v.secure ? '✅ <b>Hands-free calls</b>: callers just talk, like a phone call.' : '⌨️ <b>Keyboard-mic calls</b>: callers tap the microphone key on their phone keyboard to talk; replies are spoken aloud.'}
        <div class="small muted">${esc(v.how)}</div></div>`
    : `<div class="notice warn">${esc(v.how)}. Links will work once the node is reachable (see Peers → reachability).</div>`;
  const links = v.links.length ? v.links.map((l) => `
    <div class="card tight call-link ${l.disabled ? 'off' : ''}" data-id="${esc(l.id)}">
      <div class="row"><b>${esc(l.label)}</b>
        <span class="pill">${l.paid ? esc(l.price_per_min) + ' VYRN/min' : 'free'}</span>
        ${l.live_calls ? `<span class="pill live">● ${l.live_calls} on a call</span>` : ''}
        ${l.disabled ? '<span class="pill">off</span>' : ''}
        <span class="spacer"></span>
        <span class="small muted">${l.calls} calls · ${l.minutes_used_today} min today${l.max_minutes_day ? ' of ' + l.max_minutes_day : ''}${l.expires ? ' · until ' + esc(new Date(l.expires * 1000).toLocaleDateString()) : ''}</span></div>
      ${l.url ? `<div class="row call-url" style="align-items:flex-start;gap:14px;margin-top:8px">
        <div class="qr small-qr">${l.qr || ''}</div>
        <div style="flex:1;min-width:200px"><div class="addr">${esc(l.url)}</div>
          <div class="row" style="margin-top:8px;gap:6px">
            <button class="btn small" data-act="copy" data-text="${esc(l.url)}">Copy link</button>
            <a class="btn small" href="sms:?&body=${encodeURIComponent((l.greeting ? '' : 'Talk to ' + (a.name || 'our agent') + ': ') + l.url)}">Text it</a>
            <button class="btn small" data-act="callshare" data-url="${esc(l.url)}" data-name="${esc(a.name || '')}">Share…</button>
            <a class="btn small" href="${esc(l.url)}" target="_blank" rel="noopener">Try it</a></div></div></div>` : ''}
      <div class="row" style="margin-top:8px;gap:6px"><span class="spacer"></span>
        <button class="btn small" data-act="calltoggle" data-agent="${esc(agentId)}" data-link="${esc(l.id)}" data-off="${l.disabled ? '0' : '1'}">${l.disabled ? 'Switch on' : 'Switch off'}</button>
        <button class="btn small" data-act="calledit" data-agent="${esc(agentId)}" data-link="${esc(l.id)}">Edit</button>
        <button class="btn small danger" data-act="calldelete" data-agent="${esc(agentId)}" data-link="${esc(l.id)}">Delete</button></div>
    </div>`).join('') : '<p class="muted">No call links yet.</p>';
  const log = v.log.length ? v.log.slice(0, 15).map((c) => `
    <details class="call-rec"><summary>${esc(fmtTime(c.start))} · ${c.end ? Math.max(1, Math.round((c.end - c.start) / 60)) + ' min' : '<b>live</b>'} · ${esc(callFmtMode[c.mode] || c.mode)}${c.paid ? ' · paid ' + esc(c.paid) + ' VYRN' : ''} · ${esc(((v.links.find((l) => l.id === c.link) || {}).label) || 'deleted link')}</summary>
      ${(c.turns || []).map((t) => `<div class="call-turn ${t.who === 'agent' ? 'agent' : ''}"><b>${t.who === 'agent' ? esc(a.name || 'Agent') : 'Caller'}:</b> ${esc(t.text)}</div>`).join('') || '<div class="muted small">Nothing said.</div>'}
    </details>`).join('') : '<p class="muted small">No calls yet.</p>';
  modal(`Call links · ${a.name || ''}`, `
    <p class="muted">Anyone who opens a link can talk to ${esc(a.name || 'this agent')} from their phone's browser: no app, no website, it goes straight to this computer. Text it, put it on a card as a QR code, or use it as a help-desk line.</p>
    ${how}
    <div class="row" style="margin:12px 0"><button class="btn primary" data-act="calledit" data-agent="${esc(agentId)}">+ New call link</button><span class="spacer"></span>
      <button class="btn small" data-act="httpssetup">${h && h.state === 'ready' ? '🔒 ' + esc(h.domain) : 'Hands-free setup (https)'}</button></div>
    ${links}
    <h3 style="margin-top:18px">Recent calls</h3>${log}`);
  $('#modal .modal').classList.add('wide');
}

acts.calllinks = () => { if (S.chatAgent) callsOpen(S.chatAgent); };

acts.callshare = async (el) => {
  const url = el.dataset.url;
  if (navigator.share) {
    try { await navigator.share({ title: 'Talk to ' + (el.dataset.name || 'our agent'), url }); return; } catch (e) { if (e.name === 'AbortError') return; }
  }
  copy(url);
};

acts.calltoggle = async (el) => {
  try { await api('callupdate', el.dataset.agent, el.dataset.link, { disabled: el.dataset.off === '1' }); } catch (e) { return fail(e); }
  callsOpen(el.dataset.agent);
};

acts.calldelete = async (el) => {
  if (!(await confirmBox('Delete this call link?', '<p>Anyone who has it will no longer be able to call. This cannot be undone.</p>', 'Delete', true))) return callsOpen(el.dataset.agent);
  try { await api('callupdate', el.dataset.agent, el.dataset.link, 'delete'); toast('Link deleted'); } catch (e) { fail(e); }
  callsOpen(el.dataset.agent);
};

acts.calledit = async (el) => {
  const agentId = el.dataset.agent, linkId = el.dataset.link;
  let l = { label: '', paid: false, price_per_min: '0.1', max_minutes_day: 60, max_calls: 2, max_minutes_call: 15, greeting: '', notes: '' };
  if (linkId) {
    try { const v = await api('calllinks', agentId); l = v.links.find((x) => x.id === linkId) || l; } catch (e) { return fail(e); }
  }
  const name = (S.chatInfo && S.chatInfo.name) || 'the agent';
  modal(linkId ? 'Edit call link' : 'New call link', `
    <label for="clL">Name (for you)</label><input id="clL" type="text" maxlength="60" value="${esc(l.label)}" placeholder="e.g. Help desk, Business card, Mom">
    <label>Who pays</label>
    <div class="row" style="gap:16px"><label class="check" style="margin:0"><input type="radio" name="clP" value="0" ${l.paid ? '' : 'checked'}> Free for callers</label>
      <label class="check" style="margin:0"><input type="radio" name="clP" value="1" ${l.paid ? 'checked' : ''}> Callers pay per minute</label></div>
    <div id="clPaid" ${l.paid ? '' : 'hidden'}><label for="clR">Price per minute (VYRN)</label><input id="clR" type="text" value="${esc(l.paid ? l.price_per_min : '0.1')}">
      <p class="small muted">Before talking, callers send the minutes they want to ${esc(name)}'s wallet with a code shown on their screen; the call starts when the payment is seen.</p></div>
    <div class="grid3">
      <div><label for="clD">Minutes per day ${l.paid ? '' : '(all callers)'}</label><input id="clD" type="number" min="0" max="1440" value="${l.max_minutes_day || 0}"></div>
      <div><label for="clC">Calls at once</label><input id="clC" type="number" min="1" max="8" value="${l.max_calls || 2}"></div>
      <div><label for="clM">Longest call (min)</label><input id="clM" type="number" min="0" max="240" value="${l.max_minutes_call || 0}"></div></div>
    <p class="small muted">0 = no limit (free links always keep a daily limit, so a shared link can't keep your computer busy all day).</p>
    <label for="clG">Greeting (spoken when the call starts)</label><input id="clG" type="text" maxlength="300" value="${esc(l.greeting)}" placeholder="Hi, this is ${esc(name)}. How can I help?">
    <label for="clN">Instructions for these calls (help desk)</label><textarea id="clN" maxlength="2000" style="min-height:90px" placeholder="e.g. You answer questions about our shop: open 9–5 Mon–Sat, returns within 30 days. If you can't help, ask for their name and number and say someone will call back.">${esc(l.notes)}</textarea>
    <p class="small muted">Callers are strangers: ${esc(name)} answers them politely, never spends your coins or acts for them, and only uses what it has learned publicly plus these instructions.</p>
    ${linkId ? '' : `<label for="clX">Link stops working after</label><select id="clX"><option value="0">Never</option><option value="1">1 day</option><option value="7">1 week</option><option value="30">30 days</option><option value="365">1 year</option></select>`}
    <div class="row end" style="margin-top:16px"><button class="btn" data-act="callback" data-agent="${esc(agentId)}">Back</button><button class="btn primary" id="clSave">${linkId ? 'Save' : 'Make link'}</button></div>`, (body) => {
    body.querySelectorAll('[name=clP]').forEach((r) => { r.onchange = () => { $('#clPaid').hidden = $('[name=clP]:checked').value !== '1'; }; });
    $('#clSave').onclick = async () => {
      const args = {
        label: $('#clL').value, paid: $('[name=clP]:checked').value === '1', price_per_min: $('#clR').value.trim(),
        max_minutes_day: Number($('#clD').value) || 0, max_calls: Number($('#clC').value) || 1, max_minutes_call: Number($('#clM').value) || 0,
        greeting: $('#clG').value, notes: $('#clN').value,
      };
      $('#clSave').disabled = true;
      try {
        if (linkId) await api('callupdate', agentId, linkId, args);
        else { args.expires_days = Number($('#clX').value) || 0; await api('callcreate', agentId, args); }
        toast(linkId ? 'Saved' : 'Call link made');
        callsOpen(agentId);
      } catch (e) { $('#clSave').disabled = false; fail(e); }
    };
  });
};
acts.callback = (el) => callsOpen(el.dataset.agent);

acts.httpssetup = async () => {
  let h;
  try { h = await api('gethttps'); } catch (e) { return fail(e); }
  const st = { off: 'Off', getting: '⏳ Getting a certificate (takes about a minute)…', ready: '✅ Ready', error: '⚠️ ' + (h.error || 'failed') }[h.state] || h.state;
  modal('Hands-free calls (https)', `
    <p class="muted">Phones only allow hands-free talking on <b>https</b> pages. Most nodes get this <b>automatically</b> through a relay node that has https, so you can skip this. Set it up here if you want your own address (recommended for seed and relay nodes: every node nearby can then use it).</p>
    <ol class="small">
      <li>Go to <b>duckdns.org</b> and sign in (free).</li>
      <li>Add a name, e.g. <i>mynode</i> → mynode.duckdns.org.</li>
      <li>Copy the <b>token</b> shown at the top and paste both below.</li></ol>
    <p class="small muted">Nothing else to open: the certificate comes from Let's Encrypt through DuckDNS, and https is served on your usual Vyrion port (no port 80/443). The token stays on this computer and is never shown again.</p>
    <label for="hN">DuckDNS name</label><input id="hN" type="text" value="${esc(h.name || '')}" placeholder="mynode">
    <label for="hT">Token</label><input id="hT" type="password" placeholder="${h.has_token ? '(saved; leave empty to keep)' : 'xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx'}">
    <div class="kv small" style="margin-top:10px"><div>Status</div><div>${esc(st)}</div>
      ${h.url ? `<div>Address</div><div class="addr">${esc(h.url)}</div>` : ''}
      ${h.expires ? `<div>Renews</div><div>automatically (valid until ${esc(new Date(h.expires * 1000).toLocaleDateString())})</div>` : ''}</div>
    ${h.note ? `<p class="small notice warn">${esc(h.note)}</p>` : ''}
    <div class="row end" style="margin-top:16px">${h.name ? '<button class="btn danger" id="hOff">Turn off</button>' : ''}<span class="spacer"></span>
      ${S.chatAgent ? '<button class="btn" id="hBack">Back</button>' : ''}<button class="btn primary" id="hSave">Save</button></div>`, () => {
    const save = async (name, token) => {
      try { await api('sethttps', { name, token }); toast(name ? 'Saved: getting the certificate…' : 'https turned off'); acts.httpssetup(); } catch (e) { fail(e); }
    };
    $('#hSave').onclick = () => save($('#hN').value.trim(), $('#hT').value.trim());
    if ($('#hOff')) $('#hOff').onclick = () => save('', '');
    if ($('#hBack')) $('#hBack').onclick = () => callsOpen(S.chatAgent);
  });
};
