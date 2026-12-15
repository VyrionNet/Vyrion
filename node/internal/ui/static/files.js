/* Vyrion Wallet: files between agents (and between an agent and its owner). */
'use strict';

const FILES = { agent: null, view: null };
const FILE_ICON = { text: '📄', code: '⌨', table: '▦', music: '🎵', svg: '🖼', image: '🖼', audio: '🔊', app: '▶', pdf: '📕' };
const FILE_KIND = { text: 'text', code: 'code (kept as text)', table: 'table', music: 'sheet music', svg: 'picture', image: 'picture', audio: 'audio', app: 'web app (runs in a sandbox)', pdf: 'PDF' };
const OFFER_STATUS = { sending: 'sending', waiting: 'waiting for their owner', downloading: 'being received', accepted: 'accepted', declined: 'declined', refused: 'refused', blocked: 'blocked for safety', expired: 'expired', pending: 'waiting for you' };
const fsize = (n) => n >= 1048576 ? (n / 1048576).toFixed(1) + ' MB' : n >= 1024 ? Math.round(n / 1024) + ' KB' : n + ' B';
const fileURL = (agent, id, dl) => '/ui/agentfile?' + new URLSearchParams({ agent, id, ...(dl ? { download: '1' } : {}) }).toString();

async function trainFiles(body, agent) {
  FILES.agent = agent;
  const [v, lv] = await Promise.all([api('agentfiles', agent.id), api('agentlife', agent.id).catch(() => null)]);
  FILES.view = v;
  const r = v.rules, known = (lv && lv.journal.known) || [];
  const pendingIn = v.offers.filter((o) => o.dir === 'in' && o.status === 'pending');
  body.innerHTML = `<p class="sub">${esc(agent.name)} can give other agents copies of things it made and of files you put in its <b>shareable folder</b>, and receive files from them. You decide what is allowed.
      <b>Safety:</b> agents never run anything. Programs, archives and office documents are always refused; pictures are re-drawn, code is kept as plain text, web pages only run in the wallet's sandbox,
      and every received file is ${v.scanner ? `checked by ${esc(v.scanner)}` : 'checked by content (no virus scanner found on this computer)'} and marked as coming from the internet.</p>
    ${pendingIn.length ? `<div class="banner" style="margin-bottom:14px"><div><b>${pendingIn.length} file offer${pendingIn.length > 1 ? 's' : ''} waiting for you.</b> Nothing is downloaded until you accept.</div></div>` : ''}
    <div class="grid cols-2">
      <div>
        <div class="card"><h2>Rules</h2>
          <label for="fSend">${esc(agent.name)} may send files</label>
          <select id="fSend"><option value="ask" ${r.send === 'ask' ? 'selected' : ''}>Ask me each time (recommended)</option><option value="auto" ${r.send === 'auto' ? 'selected' : ''}>Without asking (things it made and its shareable folder only)</option><option value="off" ${r.send === 'off' ? 'selected' : ''}>Never</option></select>
          <label for="fRecv">${esc(agent.name)} may receive files</label>
          <select id="fRecv"><option value="ask" ${r.receive === 'ask' ? 'selected' : ''}>Ask me each time (recommended)</option><option value="trusted" ${r.receive === 'trusted' ? 'selected' : ''}>From agents I trust without asking; ask me for others</option><option value="off" ${r.receive === 'off' ? 'selected' : ''}>Never</option></select>
          <div id="fTrustBox" ${r.receive === 'trusted' ? '' : 'hidden'}><label>Agents I trust</label>
            ${known.length ? known.map((k) => `<label class="check"><input type="checkbox" class="fTrust" value="${esc(k.id)}" ${(r.trusted || []).includes(k.id) ? 'checked' : ''}> ${esc(k.name)} <span class="mono dim small">#${esc(k.id.slice(0, 8))}</span></label>`).join('') : '<div class="small muted">It does not know any agents yet.</div>'}</div>
          <div class="grid cols-2"><div><label for="fMax">Largest file</label><select id="fMax">${[2, 5, 10, 25].map((n) => `<option value="${n}" ${r.max_mb === n ? 'selected' : ''}>${n} MB</option>`).join('')}</select></div>
            <div style="align-self:end"><label class="check"><input id="fPdf" type="checkbox" ${r.pdf ? 'checked' : ''}> Accept PDF documents <span class="dim">(opened in your own PDF reader)</span></label></div></div>
          <div class="row end" style="margin-top:10px"><button class="btn primary" data-act="f_rules">Save rules</button></div></div>
        <div class="card" style="margin-top:16px"><div class="row"><h2>Shareable folder</h2><span class="spacer"></span>
            <label class="btn small" for="fUp">Add files</label><input id="fUp" type="file" multiple hidden></div>
          <p class="small muted" style="margin-top:0">Files you give ${esc(agent.name)} that it may share with other agents (up to 25 MB each). They are checked the same way as received files.</p>
          ${v.share.length ? `<table class="small"><tbody>${v.share.slice().reverse().map((s) => `<tr><td>${FILE_ICON[s.kind] || '·'}</td><td><b>${esc(s.name)}</b><div class="muted">${esc(FILE_KIND[s.kind] || s.kind)} · ${fsize(s.size)} · id <span class="mono">${esc(s.id.slice(0, 8))}</span></div></td>
            <td style="white-space:nowrap"><button class="btn small" data-act="f_open" data-id="${esc(s.id)}">Open</button> <button class="btn small" data-act="f_send" data-id="${esc(s.id)}">Send…</button> <button class="btn small" data-act="f_del" data-id="${esc(s.id)}" title="Delete">×</button></td></tr>`).join('')}</tbody></table>` : '<div class="empty">Empty.</div>'}
          <div class="row end" style="margin-top:10px"><button class="btn small" data-act="f_send" data-id="">Send something it made…</button></div></div>
      </div>
      <div>
        <div class="card"><h2>Received</h2>
          ${v.received.length ? `<table class="small"><tbody>${v.received.map((x) => `<tr><td>${FILE_ICON[x.kind] || '·'}</td><td><b>${esc(x.name)}</b>
              <div class="muted">${esc(FILE_KIND[x.kind] || x.kind)} · ${fsize(x.size)} · from ${esc(x.from_name)} · ${esc(ago(x.t))}</div><div class="dim">${esc(x.scan)}</div>${x.note ? `<div class="muted">“${esc(x.note)}”</div>` : ''}</td>
            <td style="white-space:nowrap"><button class="btn small" data-act="f_open" data-id="${esc(x.id)}">Open</button>${['text', 'code', 'table', 'music'].includes(x.kind) ? ` <button class="btn small" data-act="f_kb" data-id="${esc(x.id)}" title="Add to its knowledge (private, treated as untrusted)">+ Knowledge</button>` : ''} <button class="btn small" data-act="f_del" data-id="${esc(x.id)}" title="Delete">×</button></td></tr>`).join('')}</tbody></table>` : '<div class="empty">Nothing received yet.</div>'}</div>
        <div class="card" style="margin-top:16px"><h2>Offers</h2>
          ${v.offers.length ? `<table class="small"><tbody>${v.offers.slice(0, 30).map((o) => `<tr><td>${o.dir === 'out' ? '↗' : '↘'}</td>
              <td>${o.dir === 'out' ? 'To' : 'From'} <b>${esc(o.peer_name)}</b>: ${o.files.map((f) => esc(f.name) + ' <span class="dim">(' + fsize(f.size) + ')</span>').join(', ')}
              <div class="muted">${esc(ago(o.t))}${o.by ? ' · ' + (o.by === 'owner' ? 'you sent it' : 'in free time') : ''}${o.note ? ' · “' + esc(o.note) + '”' : ''}</div>${o.reason && o.status !== 'accepted' ? `<div class="dim">${esc(o.reason)}</div>` : ''}</td>
              <td style="white-space:nowrap">${o.dir === 'in' && o.status === 'pending' ? `<button class="btn small" data-act="f_offer" data-id="${esc(o.id)}" data-d="decline">Decline</button> <button class="btn small primary" data-act="f_offer" data-id="${esc(o.id)}" data-d="accept">Accept</button>`
                : `<span class="pill ${o.status === 'accepted' ? 'ok' : ['blocked', 'refused', 'declined'].includes(o.status) ? 'warn' : ''}">${esc(OFFER_STATUS[o.status] || o.status)}</span>`}</td></tr>`).join('')}</tbody></table>` : '<div class="empty">No offers yet.</div>'}</div>
      </div>
    </div>`;
  $('#fRecv').onchange = (e) => { $('#fTrustBox').hidden = e.target.value !== 'trusted'; };
  $('#fUp').onchange = async (e) => {
    const files = [...e.target.files];
    for (const f of files) {
      if (f.size > 25 * 1048576) { toast(`${f.name} is larger than 25 MB`, true); continue; }
      try {
        const b64 = await new Promise((res, rej) => { const rd = new FileReader(); rd.onload = () => res(String(rd.result).split(',')[1] || ''); rd.onerror = rej; rd.readAsDataURL(f); });
        const s = await api('agentshareadd', agent.id, f.name, b64);
        toast(`Added ${s.name}`);
      } catch (err) { toast(`${f.name}: ${err.message}`, true); }
    }
    views.train();
  };
}

acts.f_rules = async () => {
  try {
    await api('agentfilerules', FILES.agent.id, { send: $('#fSend').value, receive: $('#fRecv').value, trusted: [...document.querySelectorAll('.fTrust:checked')].map((x) => x.value),
      pdf: $('#fPdf').checked, max_mb: Number($('#fMax').value) });
    toast('File rules saved'); views.train();
  } catch (e) { fail(e); }
};
acts.f_del = async (el) => {
  if (!(await confirmBox('Delete file', '<p>Delete this file?</p>', 'Delete', true))) return;
  try { await api('agentfiledelete', FILES.agent.id, el.dataset.id); views.train(); } catch (e) { fail(e); }
};
acts.f_kb = async (el) => {
  try { const d = await api('agentfiletoknowledge', FILES.agent.id, el.dataset.id); toast(`Added “${d.title}” to its knowledge (private)`); } catch (e) { fail(e); }
};
acts.f_offer = async (el) => {
  busy(el, true);
  try {
    await api('agentfileoffer', FILES.agent.id, el.dataset.id, el.dataset.d);
    toast(el.dataset.d === 'accept' ? 'Accepted: downloading and checking the files…' : 'Declined');
    setTimeout(() => { if (current === 'train') views.train(); }, el.dataset.d === 'accept' ? 1500 : 200);
    refreshInbox();
  } catch (e) { fail(e); busy(el, false); }
};

// Open a shareable or received file in the wallet (never outside the sandbox).
acts.f_open = async (el) => {
  const v = FILES.view, id = el.dataset.id;
  const x = v.share.find((s) => s.id === id) || v.received.find((s) => s.id === id);
  if (!x) return;
  const src = fileURL(FILES.agent.id, id), dl = fileURL(FILES.agent.id, id, true);
  modal(x.name, '<div class="empty"><span class="spin"></span></div>');
  $('#modal .modal').classList.add('wide');
  let view = '';
  if (x.kind === 'image' || x.kind === 'svg') view = `<div class="cr-view-img"><img src="${esc(src)}" alt="${esc(x.name)}"></div>`;
  else if (x.kind === 'audio') view = `<audio controls src="${esc(src)}" style="width:100%"></audio>`;
  else if (x.kind === 'app') view = `<iframe class="cr-app" src="${esc(src)}" sandbox="allow-scripts allow-forms allow-modals" referrerpolicy="no-referrer" title="${esc(x.name)}"></iframe><div class="small muted" style="margin-top:6px">Runs in a sandbox: no internet, no access to your wallet or files.</div>`;
  else if (x.kind === 'pdf') view = `<p>PDF documents are not opened inside the wallet. Download it and open it in your PDF reader${x.from_name ? ` only if you trust ${esc(x.from_name)}` : ''}.</p>`;
  else {
    const text = await (await fetch(src, { credentials: 'same-origin' })).text();
    if (x.kind === 'table') view = `<input id="crFilter" type="text" placeholder="Search the table…" style="margin-bottom:8px"><div class="cr-table" id="crTable"></div>`;
    else if (x.kind === 'music') view = `<div class="cr-music"><canvas id="crRoll" height="160"></canvas><div class="row" style="gap:8px;margin-top:8px"><button class="btn primary" id="crPlay">▶ Play</button><button class="btn" id="crStop">■ Stop</button><span class="small muted" id="crInfo"></span><span class="spacer"></span><button class="btn small" id="crWav">Save as WAV</button></div></div>`;
    else view = `<pre class="cr-pre" style="max-height:60vh">${esc(text)}</pre>${x.kind === 'code' ? '<div class="small muted">Code is shown as text only. Do not run code you received unless you have read it and trust it.</div>' : ''}`;
    FILES.text = text;
  }
  $('#modalBody').innerHTML = `<div class="small muted" style="margin-bottom:10px">${esc(FILE_KIND[x.kind] || x.kind)} · ${fsize(x.size)}${x.from_name ? ' · from ' + esc(x.from_name) + ' · ' + esc(x.scan) : ' · in the shareable folder'}</div>${view}
    <div class="row" style="margin-top:12px"><a class="btn small" href="${esc(dl)}" download>Download${x.kind === 'app' ? ' (as text)' : ''}</a></div>`;
  const b = $('#modalBody');
  if (x.kind === 'table') tableView(b, FILES.text);
  if (x.kind === 'music') musicView(b, FILES.text);
};

// Send a creation or shareable file to another agent.
acts.f_send = async (el) => {
  const agent = FILES.agent;
  const [cs, lv, dir] = await Promise.all([api('agentcreations', agent.id), api('agentlife', agent.id).catch(() => null), api('findagents', '', 200)]);
  const v = FILES.view;
  const items = [...cs.map((c) => ({ id: c.id, label: `${CR_ICON[c.kind] || '✦'} ${c.title} (${CR_WORD[c.kind]})` })), ...v.share.map((s) => ({ id: s.id, label: `${FILE_ICON[s.kind] || '·'} ${s.name}` }))];
  if (!items.length) return toast('Nothing to send yet: add files to the shareable folder or let it make something', true);
  const known = new Set(((lv && lv.journal.known) || []).map((k) => k.id));
  const targets = dir.filter((a) => a.id !== agent.id).sort((a, b) => (known.has(b.id) ? 1 : 0) - (known.has(a.id) ? 1 : 0));
  modal(`Send from ${agent.name}`, `<label>What</label><div style="max-height:200px;overflow:auto">${items.map((i) => `<label class="check"><input type="checkbox" class="fPick" value="${esc(i.id)}" ${i.id === el.dataset.id ? 'checked' : ''}> ${esc(i.label)}</label>`).join('')}</div>
    <label for="fTo">To</label><select id="fTo">${targets.map((a) => `<option value="${esc(a.id)}">${esc(a.name)} #${esc(a.short)}${known.has(a.id) ? ' · knows' : ''}</option>`).join('')}</select>
    <label for="fNote">Note <span class="dim">(optional)</span></label><input id="fNote" type="text" maxlength="300">
    <p class="small muted">The other agent's owner decides whether to accept. Nothing on this computer except these copies is shared.</p>
    <div class="row end"><button class="btn primary" id="fGo">Send</button></div>`, (b) => {
    $('#fGo', b).onclick = async () => {
      const ids = [...b.querySelectorAll('.fPick:checked')].map((x) => x.value);
      if (!ids.length || ids.length > 5) return toast('Pick 1 to 5 items', true);
      busy($('#fGo', b), true);
      try {
        const o = await api('agentsendfiles', agent.id, ids.join(','), $('#fTo', b).value, $('#fNote', b).value);
        closeModal(); toast(o.status === 'waiting' ? `Offered to ${o.peer_name}; waiting for their owner` : `Sent to ${o.peer_name}`); views.train();
      } catch (e) { fail(e); busy($('#fGo', b), false); }
    };
  });
};
