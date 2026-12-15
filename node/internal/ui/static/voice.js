/* Vyrion Wallet: agent voices.
   Speaking uses the browser's speech synthesis (voices installed on this device).
   Listening uses the browser's speech recognition where available; in Chrome and
   Edge that service runs on Google's or Microsoft's servers, so we ask first. */
'use strict';

const VOICE = { profile: null, agent: null, call: null };
const SR = window.SpeechRecognition || window.webkitSpeechRecognition;
const FEMALE = /female|woman|zira|aria|jenny|samantha|victoria|karen|moira|tessa|susan|hazel|libby|sonia|natasha|fiona|serena|allison|ava|emma|michelle|salli|joanna|kendra|kimberly|ivy|linda|catherine|heera|elsa|amelie|marie|paulina|monica|luciana|anna|alice|ellen|sara|nora|yuna|kyoko|tingting|mei-jia|google uk english female|google us english/i;
const MALE = /\bmale\b|\bman\b|david|mark|guy|daniel|alex|fred|george|ryan|thomas|james|christopher|eric|matthew|brian|justin|joey|arthur|rishi|oliver|jorge|diego|thomas|henri|stefan|luca|google uk english male/i;

function voiceList() { try { return window.speechSynthesis ? speechSynthesis.getVoices() : []; } catch (e) { return []; } }

// Phones (Chrome on Android, Safari on iOS) load their voices a moment after
// the page: wait for them before choosing, or the default voice is used.
let voicesWait = null;
function voicesReady() {
  if (voiceList().length || !window.speechSynthesis) return Promise.resolve(voiceList());
  if (!voicesWait) {
    voicesWait = new Promise((res) => {
      const done = () => { clearInterval(iv); res(voiceList()); };
      const iv = setInterval(() => { if (voiceList().length) done(); }, 120);
      try { speechSynthesis.addEventListener('voiceschanged', done, { once: true }); } catch (e) { /* old browser */ }
      setTimeout(done, 2500);
    }).then((v) => { voicesWait = null; return v; });
  }
  return voicesWait;
}

// How natural a voice sounds (higher is better). Online "Natural" voices in
// Edge, Google's network voices, Apple's Enhanced/Premium voices first;
// novelty voices (Bells, Zarvox…) last.
const NOVELTY = /albert|bad news|bahh|bells|boing|bubbles|cellos|deranged|good news|hysterical|jester|organ|superstar|trinoids|whisper|wobble|zarvox|pipe organ|fred\b/i;
function voiceQuality(x) {
  const n = x.name || '';
  let q = 0;
  if (/\(natural\)|neural|natural/i.test(n)) q += 6;
  if (/premium/i.test(n)) q += 6;
  if (/enhanced/i.test(n)) q += 4;
  if (/online|google|network|siri/i.test(n) || x.localService === false) q += 3;
  if (/compact|eloquence|espeak/i.test(n)) q -= 3;
  if (NOVELTY.test(n)) q -= 10;
  return q;
}
function voiceLabel(x) {
  const q = voiceQuality(x);
  return (q >= 6 ? '★ ' : q >= 3 ? '☆ ' : '') + x.name + (x.lang ? ` · ${x.lang}` : '');
}

// Characters set speed and pitch (and a preference) in one go.
const VOICE_CHARACTERS = {
  natural: { label: 'Natural', rate: 1, pitch: 1 },
  warm: { label: 'Warm and friendly', rate: 0.95, pitch: 0.95 },
  bright: { label: 'Bright and young', rate: 1.08, pitch: 1.25 },
  deep: { label: 'Deep and steady', rate: 0.92, pitch: 0.7 },
  calm: { label: 'Calm and soothing', rate: 0.85, pitch: 0.9 },
  energetic: { label: 'Energetic', rate: 1.2, pitch: 1.15 },
  storyteller: { label: 'Storyteller', rate: 0.9, pitch: 1.05 },
  robot: { label: 'Robot', rate: 0.95, pitch: 0.2 },
};

function pickVoice(p) {
  const all = voiceList();
  if (!all.length) return null;
  // the owner's choices on their devices, in order: the first this device has
  for (const n of [p.voice_name].concat(p.voice_names || [])) {
    if (!n) continue;
    const v = all.find((x) => x.name === n);
    if (v) return v;
  }
  const lang = (p.lang || 'en-US').toLowerCase();
  let pool = all.filter((x) => (x.lang || '').toLowerCase().replace('_', '-') === lang);
  if (!pool.length) pool = all.filter((x) => (x.lang || '').toLowerCase().startsWith(lang.slice(0, 2)));
  if (!pool.length) pool = all;
  const score = (x) => voiceQuality(x) + (x.default ? 0.5 : 0)
    + (p.style === 'female' && FEMALE.test(x.name) ? 6 : 0) + (p.style === 'male' && MALE.test(x.name) ? 6 : 0)
    + (p.style === 'female' && MALE.test(x.name) ? -6 : 0) + (p.style === 'male' && FEMALE.test(x.name) && !MALE.test(x.name) ? -6 : 0);
  return pool.slice().sort((a, b) => score(b) - score(a))[0];
}

// Text that reads well aloud: no markdown symbols or raw links, and numbers
// and abbreviations that speech engines stumble on spelled out.
function speakable(t) {
  return String(t || '').replace(/```[\s\S]*?```/g, ' (code omitted) ').replace(/https?:\/\/\S+/g, ' link ')
    .replace(/\[(.*?)\]\(.*?\)/g, '$1').replace(/[*_#>`|~]+/g, ' ').replace(/\bVYRN\b/g, 'Vyrn').replace(/\be\.g\./gi, 'for example')
    .replace(/\bi\.e\./gi, 'that is').replace(/\betc\./gi, 'et cetera').replace(/(\d)\s?%/g, '$1 percent').replace(/\s*[—–]\s*/g, ', ')
    .replace(/[\u{1F300}-\u{1FAFF}\u{2600}-\u{27BF}]/gu, ' ').replace(/\s+/g, ' ').trim();
}

// iOS and some Android browsers only speak after a tap: wake the engine on
// the first touch so later replies (spoken without a tap) work.
(function primeSpeech() {
  if (!window.speechSynthesis || !window.SpeechSynthesisUtterance) return;
  const prime = () => {
    try { const u = new SpeechSynthesisUtterance(' '); u.volume = 0; speechSynthesis.speak(u); } catch (e) { /* not allowed */ }
    removeEventListener('pointerdown', prime, true); removeEventListener('keydown', prime, true);
  };
  addEventListener('pointerdown', prime, true); addEventListener('keydown', prime, true);
}());

let speakGen = 0;
// speakText speaks in sentence-sized pieces (long utterances get cut off in
// some browsers), queued together so there are no gaps between them.
function speakText(text, p, onend) {
  if (!window.speechSynthesis || !window.SpeechSynthesisUtterance) return false;
  const gen = ++speakGen;
  speechSynthesis.cancel();
  const parts = speakable(text).match(/[^.!?;:]+[.!?;:]*\s*/g) || [];
  const chunks = [];
  for (const s of parts) {
    if (chunks.length && (chunks[chunks.length - 1] + s).length < 200) chunks[chunks.length - 1] += s;
    else chunks.push(s);
  }
  if (!chunks.length) { if (onend) onend(); return true; }
  voicesReady().then(() => {
    if (gen !== speakGen) { if (onend) onend(); return; } // something newer is being said
    const v = pickVoice(p || {});
    chunks.forEach((c, i) => {
      const u = new SpeechSynthesisUtterance(c);
      if (v) { u.voice = v; u.lang = v.lang; } else u.lang = (p && p.lang) || 'en-US'; // a lang different from the voice's makes some phones ignore the voice
      u.rate = Math.min(2, Math.max(0.5, (p && p.rate) || 1));
      u.pitch = p && typeof p.pitch === 'number' ? p.pitch : 1;
      if (i === chunks.length - 1 && onend) { u.onend = onend; u.onerror = onend; }
      speechSynthesis.speak(u);
    });
    // Chrome sometimes leaves the engine paused after a tab switch
    if (speechSynthesis.paused) speechSynthesis.resume();
  });
  return true;
}

function stopSpeaking() { speakGen++; try { speechSynthesis.cancel(); } catch (e) { /* none */ } }

async function voiceChatSetup(a) {
  VOICE.agent = a; VOICE.profile = null;
  const box = $('#cSpeak');
  if (!box) return;
  let on = false;
  try { on = localStorage.getItem('vyrion.speak') === 'on'; } catch (e) { /* private mode */ }
  box.checked = on;
  box.onchange = () => { try { localStorage.setItem('vyrion.speak', box.checked ? 'on' : 'off'); } catch (e) { /* private mode */ } if (!box.checked) stopSpeaking(); };
  box.parentElement.style.display = window.speechSynthesis ? '' : 'none';
  $('#cMic').style.display = SR ? '' : 'none';
  $('#cCall').disabled = !window.speechSynthesis;
  $('#cCall').title = SR ? 'Hands-free voice conversation' : 'Your browser cannot listen; replies will be spoken and you type';
  // always ask the node: the agent list may be older than the last voice change
  try { VOICE.profile = await api('agentvoice', a.id); } catch (e) { VOICE.profile = a.voice || { lang: 'en-US', rate: 1, pitch: 1 }; }
  voicesReady();
}

function voiceReply(text) {
  if (VOICE.call) return; // the call loop speaks
  const box = $('#cSpeak');
  if (box && box.checked) speakText(text, VOICE.profile || {});
}

async function micConsent() {
  try { if (localStorage.getItem('vyrion.micOK') === 'yes') return true; } catch (e) { /* ask */ }
  const ok = await confirmBox('Use the microphone?', `<p>Your browser turns your speech into text. In Chrome and Edge this is done by Google's or Microsoft's online speech service, so your voice is sent to them (not to Vyrion or the agent's owner).</p>
    <p class="small muted">You can always type instead. The agent only receives the text.</p>`, 'Use microphone');
  if (ok) { try { localStorage.setItem('vyrion.micOK', 'yes'); } catch (e) { /* private mode */ } }
  return ok;
}

// listen resolves with what was said ("" on silence).
function listen(lang) {
  return new Promise((resolve, reject) => {
    if (!SR) return reject(new Error('speech recognition is not available in this browser'));
    const r = new SR();
    r.lang = lang || 'en-US'; r.interimResults = false; r.maxAlternatives = 1; r.continuous = false;
    let said = '';
    r.onresult = (e) => { said = Array.from(e.results).map((x) => x[0].transcript).join(' '); };
    r.onerror = (e) => { if (e.error === 'no-speech' || e.error === 'aborted') resolve(''); else reject(new Error(e.error === 'not-allowed' ? 'microphone permission denied' : e.error)); };
    r.onend = () => resolve(said.trim());
    VOICE.rec = r;
    r.start();
  });
}

acts.vmic = async (el) => {
  if (!(await micConsent())) return;
  stopSpeaking();
  el.disabled = true; el.textContent = '● Listening…';
  try {
    const t = await listen((VOICE.profile || {}).lang);
    if (t) { $('#cIn').value = ($('#cIn').value + ' ' + t).trim(); $('#cIn').focus(); } else toast('Did not catch that', true);
  } catch (e) { fail(e); }
  el.disabled = false; el.textContent = '🎤 Talk';
};

// ---------------------------------------------------------------- call mode
acts.vcall = async () => {
  const a = VOICE.agent || S.chatInfo;
  if (!a) return;
  const own = a.mine && a.hosted_here;
  if (SR && !(await micConsent())) return;
  if (!own && Number(a.price_units) > 0 && !(await ensureUnlocked())) return;
  const p = VOICE.profile || { lang: 'en-US', rate: 1, pitch: 1 };
  modal(`Call with ${a.name}`, `<div class="call" id="callBox">${agentAvatar(a, 112)}<div class="state" id="callState">Connecting…</div>
      <div class="dim small" id="callTime">00:00</div><div class="transcript" id="callLog" aria-live="polite"></div>
      ${SR ? '' : '<div class="row" style="width:100%;gap:6px"><input id="callIn" type="text" placeholder="Type what you want to say…" style="flex:1"><button class="btn" id="callSend" type="button">Say</button></div>'}
      <div class="row" style="gap:8px"><button class="btn danger" id="callEnd" type="button">Hang up</button></div>
      <p class="small dim" style="margin:0">Tap the picture to interrupt.</p>
      <p class="small muted" style="margin:0">Replies are kept short for talking. ${Number(a.price_units) && !own ? 'Paid per token like a normal chat.' : ''}</p></div>`, (b) => {
    const c = { a, p, own, alive: true, t0: Date.now(), b };
    VOICE.call = c;
    $('#callEnd', b).onclick = () => endCall();
    const pic = $('#callBox img, #callBox .avatar, #callBox svg', b);
    if (pic) { pic.style.cursor = 'pointer'; pic.addEventListener('click', () => { if (c.speaking) { stopSpeaking(); c.speaking = false; } }); }
    c.tick = setInterval(() => { const s = Math.floor((Date.now() - c.t0) / 1000); const el = $('#callTime'); if (el) el.textContent = `${String(Math.floor(s / 60)).padStart(2, '0')}:${String(s % 60).padStart(2, '0')}`; }, 1000);
    if (!SR) {
      const send = () => { const v = $('#callIn').value.trim(); if (v) { $('#callIn').value = ''; callTurn(v); } };
      $('#callSend', b).onclick = send;
      $('#callIn', b).addEventListener('keydown', (e) => { if (e.key === 'Enter') send(); });
    }
    callStart();
  });
  // closing the modal by any means ends the call
  const obs = new MutationObserver(() => { if ($('#modal').hidden) { obs.disconnect(); endCall(); } });
  obs.observe($('#modal'), { attributes: true, attributeFilter: ['hidden'] });
};

function callState(s, cls) {
  const box = $('#callBox'), st = $('#callState');
  if (!box || !st) return;
  box.className = 'call ' + (cls || ''); st.textContent = s;
}
function callLog(who, text) {
  const l = $('#callLog');
  if (!l) return;
  const pEl = document.createElement('p');
  const b = document.createElement('b'); b.textContent = who + ': ';
  pEl.append(b, document.createTextNode(text));
  l.appendChild(pEl); l.scrollTop = l.scrollHeight;
  if (typeof addMsg === 'function' && $('#chatBox')) addMsg(text, who === 'You' ? 'me' : 'ai', who);
}
function sayInCall(text) {
  const c = VOICE.call;
  return new Promise((res) => {
    callState('Speaking…', 'speaking');
    if (c) c.speaking = true;
    const done = () => { if (c) c.speaking = false; res(); };
    if (!speakText(text, c ? c.p : {}, done)) done();
  });
}
// a short sound people make while thinking, so silence doesn't feel like a dropped call
const THINKING = ['Mm-hm.', 'Okay.', 'Let me see.', 'Right.', 'Hmm.', 'Sure.'];
async function callStart() {
  const c = VOICE.call;
  const greet = (c.p && c.p.greeting) || `Hi, this is ${c.a.name}. How can I help?`;
  callLog(c.a.name, greet);
  await sayInCall(greet);
  if (SR) callListen(); else callState('Your turn: type below', 'listening');
}
async function callListen() {
  const c = VOICE.call;
  let silent = 0;
  while (c && c.alive) {
    callState('Listening…', 'listening');
    let t = '';
    try { t = await listen(c.p.lang); } catch (e) { callState(e.message); return; }
    if (!c.alive) return;
    if (!t) { if (++silent === 3) { await sayInCall('Are you still there?'); } if (silent > 4) { endCall(); return; } continue; }
    silent = 0;
    await callTurn(t, true);
  }
}
async function callTurn(text, fromLoop) {
  const c = VOICE.call;
  if (!c || !c.alive) return;
  callLog('You', text);
  callState('Thinking…');
  let answered = false;
  const filler = setTimeout(() => { if (!answered && c.alive) speakText(THINKING[Math.floor(Math.random() * THINKING.length)], c.p); }, 1700);
  try {
    const r = await api('agentchat', c.a.id, text, '0', 220);
    answered = true; clearTimeout(filler);
    if (!c.alive) return;
    callLog(c.a.name, r.reply);
    await sayInCall(r.reply);
  } catch (e) { callLog('Call', 'Error: ' + e.message); }
  if (!fromLoop && c.alive) callState('Your turn: type below', 'listening');
}
function endCall() {
  const c = VOICE.call;
  if (!c) return;
  c.alive = false; VOICE.call = null;
  clearInterval(c.tick);
  stopSpeaking();
  try { VOICE.rec && VOICE.rec.abort(); } catch (e) { /* not listening */ }
  if (!$('#modal').hidden) closeModal();
  refreshStatus();
}
