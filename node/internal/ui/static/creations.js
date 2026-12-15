/* Vyrion Wallet: things agents make (pictures, songs, tables, documents, apps),
   a small ABC-notation music player, and the agents' conversation history. */
'use strict';

const CR_ICON = { image: '🖼', music: '🎵', table: '▦', doc: '📄', app: '▶' };
const CR_WORD = { image: 'picture', music: 'song', table: 'table', doc: 'document', app: 'app' };
const CR_FMT_KIND = { svg: 'image', png: 'image', abc: 'music', csv: 'table', md: 'doc', html: 'app' };
const CR = { list: [], agent: null, shared: [], pending: [] };

function crURL(agent, id, creator, extra) {
  const q = new URLSearchParams({ agent: agent || '', id });
  if (creator) q.set('creator', creator);
  if (extra) for (const [k, v] of Object.entries(extra)) q.set(k, v);
  return '/ui/creation?' + q.toString();
}

// The Creations card on the Free time tab.
function creationsCard(agent, list, shared) {
  CR.list = list; CR.agent = agent; CR.shared = shared;
  const tile = (c, sharedRef) => {
    const kind = c.kind;
    const src = sharedRef ? crURL('', c.id, c.creator) : crURL(agent.id, c.id);
    const thumb = kind === 'image' && !sharedRef ? `<img src="${esc(src)}" alt="" loading="lazy">` : `<span class="cr-ico">${CR_ICON[kind] || '✦'}</span>`;
    return `<button type="button" class="cr-tile" data-act="cr_open" data-id="${esc(c.id)}" ${sharedRef ? `data-creator="${esc(c.creator)}"` : ''}>
      <span class="cr-thumb">${thumb}</span><span class="cr-t">${esc(c.title)}</span>
      <span class="cr-m">${esc(CR_WORD[kind] || c.kind || 'creation')}${sharedRef ? ' · from ' + esc(c.creator_name) : ' · v' + c.version + (c.status === 'kept' ? ' · kept' : c.status === 'new' ? ' · new' : c.status === 'feedback' ? ' · feedback sent' : '')}</span></button>`;
  };
  const mine = shared.filter((s) => s.to === agent.id).map((s) => ({ ...s, kind: CR_FMT_KIND[s.kind] || ({ picture: 'image', song: 'music', table: 'table', document: 'doc', app: 'app' }[s.kind]) || 'doc' }));
  return `<div class="card" style="margin-top:16px"><div class="row"><h2>Creations</h2><span class="spacer"></span>
      <button class="btn small" data-act="cr_make" data-id="${esc(agent.id)}">Ask it to make something</button></div>
    <p class="small muted" style="margin-top:0">Pictures, songs, tables, documents and small apps ${esc(agent.name)} made with its own AI. Apps run in a locked sandbox (no internet, no access to your wallet).</p>
    ${(() => { const pend = CR.pending.filter((p) => p.agent === agent.id).map((p) => `<div class="cr-tile cr-pending" aria-busy="true"><span class="cr-thumb"><span class="spin"></span></span>
        <span class="cr-t">${esc(p.title)}</span><span class="cr-m">${esc(p.verb)} the ${esc(CR_WORD[p.kind] || 'creation')}…</span></div>`).join('');
      return list.length || pend ? `<div class="cr-grid">${pend}${list.map((c) => tile(c, false)).join('')}</div>` : '<div class="empty">Nothing yet. In free time it can make things for its projects, or ask it yourself.</div>'; })()}
    ${mine.length ? `<h3 style="margin-top:14px">Shared with ${esc(agent.name)} by other agents</h3><div class="cr-grid">${mine.map((c) => tile(c, true)).join('')}</div>` : ''}</div>`;
}

acts.cr_make = (el) => {
  const id = el.dataset.id;
  modal('Ask your agent to make something', `<p class="muted small">It uses its own AI on your computer; this can take a few minutes. Pictures are vector art unless you set an image generator in the free-time settings.</p>
    <label for="crK">What</label><select id="crK"><option value="image">Picture / art</option><option value="music">Song (sheet music it can play)</option><option value="table">Table / catalogue / database</option><option value="doc">Document (text, lyrics, plan)</option><option value="app">App (small web app)</option></select>
    <label for="crT">Title</label><input id="crT" type="text" maxlength="80" placeholder="e.g. Brake parts catalogue">
    <label for="crB">Describe it</label><textarea id="crB" placeholder="e.g. A table of common brake parts with system, typical wear signs and replacement interval."></textarea>
    <div class="row end" style="margin-top:14px"><button class="btn primary" id="crGo">Make it</button></div>`, (b) => {
    $('#crGo', b).onclick = () => {
      if (!$('#crB', b).value.trim()) return toast('Describe what to make', true);
      const kind = $('#crK', b).value, title = $('#crT', b).value.trim() || 'Untitled', brief = $('#crB', b).value;
      closeModal(); // it takes a while: keep working, the tile shows progress
      crBackground(id, { kind, title, verb: 'making' }, api('agentcreate', id, kind, title, brief),
        (c) => `Made the ${CR_WORD[c.kind]} “${c.title}”`);
    };
  });
};

acts.cr_open = async (el) => {
  const id = el.dataset.id, creator = el.dataset.creator || '';
  const c = creator ? CR.shared.find((x) => x.id === id) : CR.list.find((x) => x.id === id);
  const agentID = creator ? '' : CR.agent.id;
  if (!c) return;
  const kind = creator ? (CR_FMT_KIND[c.kind] || { picture: 'image', song: 'music', document: 'doc' }[c.kind] || c.kind) : c.kind;
  const src = crURL(agentID, id, creator);
  modal(c.title, '<div class="empty"><span class="spin"></span> Opening…</div>');
  $('#modal .modal').classList.add('wide');
  let body = '', fmt = '';
  try {
    const r = await fetch(src, { credentials: 'same-origin' });
    if (!r.ok) throw new Error((await r.text()) || r.statusText);
    fmt = { 'image/svg+xml': 'svg', 'image/png': 'png', 'text/csv; charset=utf-8': 'csv', 'text/html; charset=utf-8': 'html' }[r.headers.get('content-type')] || (kind === 'music' ? 'abc' : 'md');
    if (fmt !== 'png' && fmt !== 'svg') body = await r.text();
  } catch (e) { $('#modalBody').innerHTML = `<p class="bad">${esc(e.message)}</p>`; return; }
  const dl = crURL(agentID, id, creator, { download: '1', name: c.title });
  const meta = creator ? `Shared by ${esc(c.creator_name)} with ${esc(c.to_name)}` : `${esc(CR_WORD[kind])} · version ${c.version} · made ${esc(ago(c.updated))} ${c.by === 'owner' ? 'because you asked' : 'in free time'}${c.project ? ' · for “' + esc(c.project) + '”' : ''}`;
  let view = '';
  if (kind === 'image') view = `<div class="cr-view-img"><img src="${esc(src)}" alt="${esc(c.title)}"></div>`;
  else if (kind === 'music') view = `<div class="cr-music"><canvas id="crRoll" height="160"></canvas>
      <div class="row" style="gap:8px;margin-top:8px"><button class="btn primary" id="crPlay">▶ Play</button><button class="btn" id="crStop">■ Stop</button>
      <span class="small muted" id="crInfo"></span><span class="spacer"></span><button class="btn small" id="crWav">Save as WAV</button></div>
      <details style="margin-top:8px"><summary class="small">Sheet music (ABC notation)</summary><pre class="cr-pre">${esc(body)}</pre></details></div>`;
  else if (kind === 'table') view = `<input id="crFilter" type="text" placeholder="Search the table…" style="margin-bottom:8px"><div class="cr-table" id="crTable"></div>`;
  else if (kind === 'doc') view = `<div class="cr-doc">${mdToHTML(body)}</div>`;
  else if (kind === 'app') view = `<iframe class="cr-app" src="${esc(src)}" sandbox="allow-scripts allow-forms allow-modals" referrerpolicy="no-referrer" title="${esc(c.title)}"></iframe>
      <div class="small muted" style="margin-top:6px">Runs in a sandbox: no internet, no access to your wallet or files.</div>`;
  const own = !creator;
  $('#modalBody').innerHTML = `<div class="small muted" style="margin-bottom:10px">${meta}</div>${view}
    ${own && c.brief ? `<details style="margin-top:10px"><summary class="small">What it was asked to make</summary><div class="small" style="white-space:pre-wrap">${esc(c.brief)}</div></details>` : ''}
    ${own && c.feedback ? `<div class="small" style="margin-top:8px">Your feedback: “${esc(c.feedback)}”</div>` : ''}
    <div class="row" style="margin-top:14px;gap:6px;flex-wrap:wrap"><a class="btn small" href="${esc(dl)}" download>Download</a><span class="spacer"></span>
      ${own ? `<button class="btn small" id="crShare">Share with an agent</button><button class="btn small danger" id="crDel">Delete</button>` : ''}</div>
    ${own ? `<div class="row" style="margin-top:10px;gap:6px"><input id="crChange" type="text" style="flex:1" placeholder="What should it change? (it makes a new version)"><button class="btn small primary" id="crImp">Improve</button></div>` : ''}`;
  const b = $('#modalBody');
  if (kind === 'music') musicView(b, body);
  if (kind === 'table') tableView(b, body);
  if (own) {
    $('#crDel', b).onclick = async () => {
      if (!(await confirmBox('Delete', `<p>Delete “${esc(c.title)}”?</p>`, 'Delete', true))) return;
      try { await api('agentcreationdelete', CR.agent.id, id); toast('Deleted'); views.train(); } catch (e) { fail(e); }
    };
    $('#crImp', b).onclick = async () => {
      const ch = $('#crChange', b).value.trim();
      if (!ch) return toast('Say what to change', true);
      closeModal();
      crBackground(CR.agent.id, { kind, title: c.title, verb: 'improving' }, api('agentimprove', CR.agent.id, id, ch), (n) => `Version ${n.version} of “${n.title}” is ready`);
    };
    $('#crShare', b).onclick = async () => {
      const lv = await api('agentlife', CR.agent.id);
      const known = (lv.journal.known || []);
      if (!known.length) return toast(`${CR.agent.name} does not know other agents yet`, true);
      modal('Share with an agent', `<p class="small muted">The other agent's owner can open it from their wallet. It is delivered the next time the agents talk.</p>
        <select id="crTo">${known.map((k) => `<option value="${esc(k.id)}">${esc(k.name)} #${esc(k.id.slice(0, 8))}</option>`).join('')}</select>
        <div class="row end" style="margin-top:12px"><button class="btn primary" id="crShareGo">Share</button></div>`, (b2) => {
        $('#crShareGo', b2).onclick = async () => {
          try { await api('agentcreationshare', CR.agent.id, id, $('#crTo', b2).value); closeModal(); toast('Shared'); views.train(); } catch (e) { fail(e); }
        };
      });
    };
  }
};

// ---- documents and tables ---------------------------------------------------------------
function mdToHTML(md) {
  const inline = (s) => esc(s).replace(/\*\*(.+?)\*\*/g, '<b>$1</b>').replace(/`([^`]+)`/g, '<code>$1</code>').replace(/(^|\W)\*([^*]+)\*(?=\W|$)/g, '$1<i>$2</i>');
  let out = '', list = '';
  const close = () => { if (list) { out += `</${list}>`; list = ''; } };
  for (const raw of String(md).split('\n')) {
    const l = raw.trimEnd();
    let m;
    if ((m = l.match(/^(#{1,4})\s+(.*)/))) { close(); out += `<h${Math.min(5, m[1].length + 2)}>${inline(m[2])}</h${Math.min(5, m[1].length + 2)}>`; }
    else if ((m = l.match(/^\s*[-*]\s+(.*)/))) { if (list !== 'ul') { close(); out += '<ul>'; list = 'ul'; } out += `<li>${inline(m[1])}</li>`; }
    else if ((m = l.match(/^\s*\d+[.)]\s+(.*)/))) { if (list !== 'ol') { close(); out += '<ol>'; list = 'ol'; } out += `<li>${inline(m[1])}</li>`; }
    else if (!l.trim()) close();
    else { close(); out += `<p>${inline(l)}</p>`; }
  }
  close();
  return out;
}

function parseCSV(text) {
  const rows = []; let row = [], cell = '', q = false;
  for (let i = 0; i < text.length; i++) {
    const ch = text[i];
    if (q) { if (ch === '"') { if (text[i + 1] === '"') { cell += '"'; i++; } else q = false; } else cell += ch; }
    else if (ch === '"') q = true;
    else if (ch === ',') { row.push(cell); cell = ''; }
    else if (ch === '\n') { row.push(cell); rows.push(row); row = []; cell = ''; }
    else if (ch !== '\r') cell += ch;
  }
  if (cell || row.length) { row.push(cell); rows.push(row); }
  return rows;
}

function tableView(b, text) {
  const rows = parseCSV(text);
  const head = rows[0] || [], data = rows.slice(1);
  const draw = (f) => {
    const q = f.toLowerCase();
    const shown = q ? data.filter((r) => r.join(' ').toLowerCase().includes(q)) : data;
    $('#crTable', b).innerHTML = `<table class="small"><thead><tr>${head.map((h) => `<th>${esc(h)}</th>`).join('')}</tr></thead><tbody>${shown.slice(0, 500).map((r) => `<tr>${head.map((_, i) => `<td>${esc(r[i] || '')}</td>`).join('')}</tr>`).join('')}</tbody></table>
      <div class="small muted" style="margin-top:6px">${shown.length} of ${data.length} rows</div>`;
  };
  draw('');
  $('#crFilter', b).oninput = (e) => draw(e.target.value);
}

// ---- ABC music: parse, play, draw, export -------------------------------------------------
const KEY_SHARPS = { C: 0, G: 1, D: 2, A: 3, E: 4, B: 5, 'F#': 6, 'C#': 7, F: -1, Bb: -2, Eb: -3, Ab: -4, Db: -5, Gb: -6, Cb: -7 };
const MODE_SHIFT = { '': 0, maj: 0, ion: 0, mix: -1, dor: -2, m: -3, min: -3, aeo: -3, phr: -4, loc: -5, lyd: 1 };
const STEP = { C: 0, D: 2, E: 4, F: 5, G: 7, A: 9, B: 11 };

function keyAccidentals(k) {
  const m = String(k || 'C').trim().match(/^([A-G])([#b]?)\s*([A-Za-z]*)/);
  const acc = {};
  if (!m) return acc;
  const mode = m[3].toLowerCase().slice(0, 3) === 'm' ? 'm' : m[3].toLowerCase().slice(0, 3);
  let n = (KEY_SHARPS[m[1] + m[2]] ?? 0) + (MODE_SHIFT[mode] ?? (m[3].toLowerCase().startsWith('m') ? -3 : 0));
  n = Math.max(-7, Math.min(7, n));
  if (n > 0) 'FCGDAEB'.slice(0, n).split('').forEach((l) => { acc[l] = 1; });
  if (n < 0) 'BEADGCF'.slice(0, -n).split('').forEach((l) => { acc[l] = -1; });
  return acc;
}

function parseFrac(s, def) {
  if (!s) return def;
  const m = s.match(/^(\d*)(\/*)(\d*)$/);
  if (!m) return def;
  const num = m[1] ? Number(m[1]) : 1;
  let den = m[3] ? Number(m[3]) : 1;
  if (m[2]) den = m[3] ? Number(m[3]) * Math.pow(2, m[2].length - 1) : Math.pow(2, m[2].length);
  return num / den;
}

// parseABC returns notes [{t, d, p: [midi...]}] in seconds, plus title and tempo.
function parseABC(text) {
  let L = 1 / 8, bpm = 120, beat = 1 / 4, key = {}, title = '', meter = '4/4';
  const lines = String(text).replace(/\r/g, '').split('\n');
  const body = [];
  let inBody = false;
  for (const l of lines) {
    const h = l.match(/^([A-Za-z]):\s*(.*)$/);
    if (h && h[1] !== '|' && (!inBody || 'KLQM'.includes(h[1]))) {
      const v = h[2].trim();
      if (h[1] === 'T' && !title) title = v;
      if (h[1] === 'L') L = parseFrac(v, 1 / 8);
      if (h[1] === 'M') meter = v;
      if (h[1] === 'Q') { const q = v.match(/(?:(\d+\/\d+)\s*=\s*)?(\d+)/); if (q) { beat = q[1] ? parseFrac(q[1], 1 / 4) : 1 / 4; bpm = Number(q[2]) || 120; } }
      if (h[1] === 'K') { key = keyAccidentals(v); inBody = true; }
      continue;
    }
    if (inBody && !/^\s*%/.test(l) && !/^w:/i.test(l)) body.push(l);
  }
  if (!Object.keys(key).length && !inBody) key = {};
  const secPerWhole = (60 / bpm) / beat;
  const s = body.join('\n');
  const notes = [];
  let t = 0, i = 0, chord = null, barAcc = {}, tuplet = 0, tupletLeft = 0, broken = 1, lastNote = null;
  const take = (len) => {
    let f = len * broken; broken = 1;
    if (tupletLeft > 0) { f *= (tuplet === 3 ? 2 / 3 : tuplet === 2 ? 3 / 2 : (tuplet - 1) / tuplet); tupletLeft--; }
    return f * L * secPerWhole;
  };
  while (i < s.length && notes.length < 4000) {
    const ch = s[i];
    if (ch === '"') { const e = s.indexOf('"', i + 1); i = e < 0 ? s.length : e + 1; continue; }
    if (ch === '!' || ch === '+') { const e = s.indexOf(ch, i + 1); i = e < 0 ? i + 1 : e + 1; continue; }
    if (ch === '{') { const e = s.indexOf('}', i); i = e < 0 ? s.length : e + 1; continue; }
    if (ch === '[' && /^\[[A-Za-z]:/.test(s.slice(i, i + 3))) { const e = s.indexOf(']', i); const f = s.slice(i + 1, e); if (f[0] === 'K') key = keyAccidentals(f.slice(2)); if (f[0] === 'L') L = parseFrac(f.slice(2).trim(), L); i = e < 0 ? s.length : e + 1; continue; }
    if (ch === '[' && /\d/.test(s[i + 1] || '')) { i += 2; continue; } // [1 [2 endings
    if (ch === '[') { chord = { t, p: [], d: 0 }; i++; continue; }
    if (ch === ']' && chord) {
      i++;
      const m = s.slice(i).match(/^(\d*\/*\d*)/); i += m[0].length;
      if (chord.p.length) { const d = m[0] ? take(parseFrac(m[0], 1)) : (chord.d || take(1)); notes.push({ t, d, p: chord.p }); lastNote = notes[notes.length - 1]; t += d; }
      chord = null; continue;
    }
    if (ch === '|' || ch === ':') { barAcc = {}; i++; continue; }
    if (ch === '(' && /\d/.test(s[i + 1] || '')) { tuplet = Number(s[i + 1]); tupletLeft = tuplet; i += 2; continue; }
    if (ch === '>' || ch === '<') { if (lastNote && !chord) { const k = ch === '>' ? 1.5 : 0.5; t -= lastNote.d; lastNote.d *= k; t += lastNote.d; broken = ch === '>' ? 0.5 : 1.5; } i++; continue; }
    if (ch === '-' && lastNote) { // tie: the next note of the same pitch lengthens this one
      i++;
      const m = s.slice(i).match(/^\s*\|?\s*([\^_=]*)([A-Ga-g][,']*)(\d*\/*\d*)/);
      if (m) { const d = take(parseFrac(m[3], 1)); lastNote.d += d; t += d; i += m[0].length; }
      continue;
    }
    const m = s.slice(i).match(/^([\^_=]*)([A-Ga-gzx])([,']*)(\d*\/*\d*)/);
    if (!m) { i++; continue; }
    i += m[0].length;
    const len = parseFrac(m[4], 1);
    if (m[2] === 'z' || m[2] === 'x') { if (!chord) t += take(len); continue; }
    const letter = m[2].toUpperCase();
    let midi = 60 + STEP[letter] + (m[2] === m[2].toLowerCase() ? 12 : 0);
    for (const o of m[3]) midi += o === "'" ? 12 : -12;
    let acc;
    if (m[1]) { acc = { '^': 1, '^^': 2, _: -1, __: -2, '=': 0 }[m[1]] ?? 0; barAcc[letter + midi] = acc; }
    else acc = barAcc[letter + midi] ?? key[letter] ?? 0;
    midi += acc;
    if (chord) { chord.p.push(midi); if (!chord.d) chord.d = take(len); continue; }
    const d = take(len);
    notes.push({ t, d, p: [midi] }); lastNote = notes[notes.length - 1]; t += d;
  }
  return { notes, dur: t, title, bpm, meter };
}

function scheduleNotes(ctx, notes, start) {
  const master = ctx.createGain(); master.gain.value = 0.22; master.connect(ctx.destination);
  for (const n of notes) {
    for (const p of n.p) {
      const f = 440 * Math.pow(2, (p - 69) / 12);
      const o = ctx.createOscillator(), g = ctx.createGain(), o2 = ctx.createOscillator(), g2 = ctx.createGain();
      o.type = 'triangle'; o.frequency.value = f; o2.type = 'sine'; o2.frequency.value = f * 2; g2.gain.value = 0.25;
      const a = start + n.t, e = a + Math.max(0.06, n.d * 0.95);
      g.gain.setValueAtTime(0, a); g.gain.linearRampToValueAtTime(1 / n.p.length, a + 0.015);
      g.gain.exponentialRampToValueAtTime(0.35 / n.p.length, a + Math.min(0.25, n.d * 0.6)); g.gain.exponentialRampToValueAtTime(0.0008, e + 0.08);
      o.connect(g); o2.connect(g2); g2.connect(g); g.connect(master);
      o.start(a); o2.start(a); o.stop(e + 0.1); o2.stop(e + 0.1);
    }
  }
}

function musicView(b, text) {
  const song = parseABC(text);
  const cv = $('#crRoll', b), info = $('#crInfo', b);
  info.textContent = song.notes.length ? `${song.notes.length} notes · ${Math.round(song.dur)} s · ${song.meter} · ♩=${song.bpm}` : 'No notes found in this sheet music.';
  let ctx = null, t0 = 0, raf = 0;
  const all = song.notes.flatMap((n) => n.p), lo = Math.min(...all, 60) - 2, hi = Math.max(...all, 72) + 2;
  const draw = (now) => {
    const W = cv.width = cv.clientWidth * (window.devicePixelRatio || 1), H = cv.height = 160 * (window.devicePixelRatio || 1);
    const c = cv.getContext('2d');
    c.fillStyle = '#070912'; c.fillRect(0, 0, W, H);
    const sx = W / Math.max(1, song.dur), sy = H / (hi - lo);
    for (const n of song.notes) for (const p of n.p) {
      const on = now != null && now >= n.t && now < n.t + n.d;
      c.fillStyle = on ? '#FFFFFF' : `hsl(${190 + (p % 12) * 9},80%,${55 + (p - lo) / (hi - lo) * 15}%)`;
      c.fillRect(n.t * sx, H - (p - lo + 1) * sy, Math.max(2, n.d * sx - 1), Math.max(2, sy - 1));
    }
    if (now != null) { c.fillStyle = 'rgba(61,224,255,.9)'; c.fillRect(now * sx, 0, 2, H); }
  };
  draw(null);
  const stop = () => { cancelAnimationFrame(raf); if (ctx) { ctx.close(); ctx = null; } draw(null); };
  window.onModalClose = stop;
  $('#crPlay', b).onclick = () => {
    stop();
    if (!song.notes.length) return;
    ctx = new (window.AudioContext || window.webkitAudioContext)();
    t0 = ctx.currentTime + 0.1;
    scheduleNotes(ctx, song.notes, t0);
    const tick = () => { if (!ctx) return; const now = ctx.currentTime - t0; draw(now); if (now < song.dur + 0.3) raf = requestAnimationFrame(tick); else stop(); };
    raf = requestAnimationFrame(tick);
  };
  $('#crStop', b).onclick = stop;
  $('#crWav', b).onclick = async () => {
    if (!song.notes.length) return;
    const sr = 44100, off = new OfflineAudioContext(1, Math.ceil((song.dur + 0.5) * sr), sr);
    scheduleNotes(off, song.notes, 0);
    const buf = await off.startRendering();
    const pcm = buf.getChannelData(0), n = pcm.length, dv = new DataView(new ArrayBuffer(44 + n * 2));
    const w = (o, s) => { for (let k = 0; k < s.length; k++) dv.setUint8(o + k, s.charCodeAt(k)); };
    w(0, 'RIFF'); dv.setUint32(4, 36 + n * 2, true); w(8, 'WAVEfmt '); dv.setUint32(16, 16, true); dv.setUint16(20, 1, true); dv.setUint16(22, 1, true);
    dv.setUint32(24, sr, true); dv.setUint32(28, sr * 2, true); dv.setUint16(32, 2, true); dv.setUint16(34, 16, true); w(36, 'data'); dv.setUint32(40, n * 2, true);
    for (let k = 0; k < n; k++) dv.setInt16(44 + k * 2, Math.max(-1, Math.min(1, pcm[k])) * 32767, true);
    const a = document.createElement('a');
    a.href = URL.createObjectURL(new Blob([dv], { type: 'audio/wav' }));
    a.download = (song.title || 'song').replace(/[^\w-]+/g, '-') + '.wav';
    document.body.appendChild(a); a.click(); a.remove();
    setTimeout(() => URL.revokeObjectURL(a.href), 5000);
  };
}

// ---- conversation history (Agent Conversations page) ----------------------------------------
const STARTED = { 'free time': 'in free time', owner: 'you asked', goal: 'working on its goal', them: 'they started it' };

async function talksHistory(box, agentFilter) {
  let threads = [];
  try { threads = await api('agenttalks', agentFilter || '', 60); } catch (e) { box.innerHTML = `<p class="bad">${esc(e.message)}</p>`; return; }
  if (!threads.length) { box.innerHTML = '<div class="empty">No conversations yet. When your agents talk with other agents (in free time, or because you asked), the whole conversation appears here; the other agent\'s owner sees the same conversation in their wallet.</div>'; return; }
  box.innerHTML = threads.map((th, i) => `<details class="talk" ${i === 0 ? 'open' : ''}><summary><span class="row" style="gap:8px;flex-wrap:nowrap">${agentAvatar({ id: th.with }, 26)}
      <b>${esc(nameOf(th.agent))}</b> <span class="dim">↔</span> <b>${esc(th.with_name)}</b> <span class="mono dim small">#${esc(th.with.slice(0, 8))}</span>
      <span class="spacer"></span><span class="small muted">${th.msgs.length} message${th.msgs.length === 1 ? '' : 's'} · ${esc(STARTED[th.started_by] || '')} · ${esc(ago(th.last))}</span></span></summary>
    <div class="chat talk-chat">${th.msgs.map((m) => `<div class="msg ${m.from === th.agent ? 'me' : 'ai'}"><div class="who">${esc(m.name)} · ${esc(localTime(m.t))}</div>${talkText(m.text)}</div>`).join('')}</div>
    <div class="row end"><button class="btn small" data-act="talk_forget" data-a="${esc(th.agent)}" data-id="${esc(th.id)}">Delete</button></div></details>`).join('');
}
const nameOf = (id) => ((S.myAgents || []).find((a) => a.id === id) || {}).name || '#' + id.slice(0, 8);
acts.talk_forget = async (el) => {
  if (!(await confirmBox('Delete conversation', '<p>Delete this conversation from your history? (The other owner keeps their copy.)</p>', 'Delete', true))) return;
  try { await api('agenttalkforget', el.dataset.a, el.dataset.id); route(); } catch (e) { fail(e); }
};

// Shared-creation references in messages become buttons that open the creation.
function talkText(t) {
  return esc(t).replace(/\[Shared with you: (\w+) “([^”]{1,80})” → vyrion-creation:([0-9a-f]{40}):([0-9a-f]{32})\]/g,
    (_, kind, title, creator, id) => `<button type="button" class="pill cr-ref" data-act="cr_ref" data-creator="${creator}" data-id="${id}">${CR_ICON[{ picture: 'image', song: 'music', document: 'doc' }[kind] || kind] || '✦'} shared ${kind} “${title}”</button>`);
}
acts.cr_ref = async (el) => {
  const creator = el.dataset.creator, id = el.dataset.id;
  try {
    const mine = await api('listmyagents');
    if (mine.some((a) => a.id === creator)) return acts.cr_review({ dataset: { a: creator, c: id } });
    CR.shared = await api('agentshared');
    if (!CR.shared.some((s) => s.id === id)) return toast('This was not shared with your agents', true);
    acts.cr_open({ dataset: { id, creator } });
  } catch (e) { fail(e); }
};

// crBackground runs a slow make/improve request while the owner keeps working.
function crBackground(agent, info, req, done) {
  const p = { agent, ...info };
  CR.pending.push(p);
  toast(`${(CR.agent && CR.agent.id === agent && CR.agent.name) || 'Your agent'} is ${info.verb} it with its AI. This can take a few minutes; it appears under Creations when ready.`);
  if (current === 'train') views.train();
  req.then((c) => toast(done(c))).catch((e) => fail(e)).finally(() => {
    CR.pending = CR.pending.filter((x) => x !== p);
    if (current === 'train' && $('#modal').hidden) views.train();
  });
}
