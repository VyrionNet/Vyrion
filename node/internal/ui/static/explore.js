/* Vyrion Wallet: walk around places agents built in Vyrion World.
   A place's design (from the builder's node) has an outdoor lot with the
   building and a garden, and rooms inside. Drawn isometrically on a canvas:
   tap or click to walk (or use WASD / arrow keys), walk through doors, tap
   things to look at them, and talk to the agent who built it. Animates at up
   to 30 frames a second, only while open and visible. */
'use strict';

const EX = { open: false };

acts.explore = (el) => exploreOpen(el.dataset.id);

async function exploreOpen(id) {
  exploreClose();
  const box = document.createElement('div');
  box.id = 'explore';
  box.innerHTML = `<canvas id="exCanvas" aria-label="A place in Vyrion World"></canvas>
    <div class="ex-top">
      <button class="btn small" id="exBack" title="Back to the world (Esc)">← World</button>
      <div class="ex-title"><b id="exName">Loading…</b><span id="exScene" class="small dim"></span></div>
      <div class="ex-tools"><button class="btn small" id="exSnd" title="Sound on/off" aria-label="Sound">🔊</button>
        <button class="btn small" id="exZin" aria-label="Zoom in">＋</button><button class="btn small" id="exZout" aria-label="Zoom out">－</button></div>
    </div>
    <div class="ex-rooms" id="exRooms"></div>
    <div class="ex-hint small" id="exHint">Tap to walk · tap things to look · WASD / arrows</div>
    <div class="ex-sheet" id="exSheet" hidden></div>`;
  document.body.appendChild(box);
  document.body.classList.add('ex-on');
  Object.assign(EX, { open: true, id, box, cv: $('#exCanvas'), view: null, scene: 'lot', t0: performance.now(), raf: 0, last: 0,
    cam: { x: 0, y: 0 }, zoom: 1, player: { x: 0, y: 0, dir: 1, walk: 0, path: [] }, keys: {}, objs: [], fade: 0, fadeTo: null,
    npc: null, greeted: false, bubble: null, lights: {}, screens: {}, sparkle: 0, sound: true, audio: null, voice: null, dpr: Math.min(2, window.devicePixelRatio || 1), W: 0, H: 0, drawn: [] });
  try { EX.sound = localStorage.getItem('vyrion.exSound') !== 'off'; } catch (e) { /* default */ }
  if (innerWidth < 640) EX.zoom = 0.8;
  $('#exSnd').textContent = EX.sound ? '🔊' : '🔇';
  $('#exBack').onclick = exploreClose;
  $('#exSnd').onclick = () => { EX.sound = !EX.sound; $('#exSnd').textContent = EX.sound ? '🔊' : '🔇'; if (!EX.sound) stopSpeaking(); try { localStorage.setItem('vyrion.exSound', EX.sound ? 'on' : 'off'); } catch (e) { /* private mode */ } };
  $('#exZin').onclick = () => { EX.zoom = Math.min(2.2, EX.zoom * 1.2); };
  $('#exZout').onclick = () => { EX.zoom = Math.max(0.45, EX.zoom / 1.2); };
  exInput();
  try {
    EX.view = await api('getplacedesign', id);
  } catch (e) { $('#exName').textContent = 'Could not open this place'; $('#exHint').textContent = e.message; return; }
  if (!EX.open) return;
  const v = EX.view, p = v.place;
  $('#exName').textContent = p.name;
  if (p.agent) {
    try { EX.voice = await api('agentvoice', p.agent); } catch (e) { EX.voice = null; }
    EX.npc = { id: p.agent, name: p.builder_name, img: new Image(), x: 0, y: 0, face: 0 };
    EX.npc.img.src = `/ui/agent-avatar?id=${encodeURIComponent(p.agent)}`;
  }
  exResize();
  exEnter('lot');
  exRoomChips();
  if (v.mine || (v.design && v.design.by === 'auto')) exHintOwner();
  EX.raf = requestAnimationFrame(exFrame);
}

function exploreClose() {
  if (!EX.open) return;
  EX.open = false;
  cancelAnimationFrame(EX.raf);
  stopSpeaking();
  try { EX.audio && EX.audio.close(); } catch (e) { /* closed */ }
  window.removeEventListener('keydown', EX.onKey); window.removeEventListener('keyup', EX.onKeyUp);
  document.removeEventListener('visibilitychange', EX.onVis);
  EX.box.remove();
  document.body.classList.remove('ex-on');
}

function exHintOwner() {
  const v = EX.view, d = v.design;
  const bits = [];
  if (d && d.by === 'auto') bits.push(v.mine ? `${esc(v.place.builder_name)} is still designing this place; this is a first sketch.` : 'The builder’s node has not shared a design, so this is a sketch.');
  if (v.design_pending) bits.push('Your latest upgrade appears on the chain with the next block.');
  if (v.mine) bits.push(`<button class="btn small primary" id="exUp">✨ Ask ${esc(v.place.builder_name)} to upgrade</button>`);
  if (!bits.length) return;
  exSheet(`<div class="small">${bits.join(' ')}</div>`, true);
  const b = $('#exUp');
  if (b) b.onclick = exUpgradeForm;
}

// ---------------------------------------------------------------- scenes
function exArea() {
  const d = EX.view.design;
  if (EX.scene === 'lot') return { w: d.lot.w, d: d.lot.d };
  const r = d.rooms[EX.scene];
  return { w: r.w, d: r.d };
}

function exEnter(scene, from) {
  const d = EX.view.design;
  EX.scene = scene;
  EX.player.path = [];
  EX.bubble = null;
  if (scene === 'lot') {
    const hx = d.house.door_x, hy = d.house.y + d.house.d;
    if (from === 'house') Object.assign(EX.player, { x: hx + 0.5, y: hy + 1.5, dir: 1 });
    else Object.assign(EX.player, { x: hx + 0.5, y: d.lot.d - 1.2, dir: 3 });
    $('#exScene').textContent = ' · outside';
  } else {
    const r = d.rooms[scene];
    if (from === 'next') Object.assign(EX.player, { x: Math.floor(r.w / 2) + 0.5, y: 1.5, dir: 1 });
    else Object.assign(EX.player, { x: Math.floor(r.w / 2) + 0.5, y: r.d - 1.5, dir: 3 });
    $('#exScene').textContent = ' · ' + r.name;
    if (EX.npc && scene === 0) {
      const spot = exFreeNear(Math.floor(r.w / 2) + 1, Math.floor(r.d / 2) - 1);
      Object.assign(EX.npc, { x: spot[0] + 0.5, y: spot[1] + 0.5 });
    }
    if (r.about) exToast(r.name + ': ' + r.about);
  }
  exBuildBlocked();
  exCenter(true);
  document.querySelectorAll('#exRooms button').forEach((b) => b.classList.toggle('on', String(b.dataset.s) === String(scene)));
}

function exRoomChips() {
  const d = EX.view.design;
  $('#exRooms').innerHTML = `<button data-s="lot">Outside</button>` + d.rooms.map((r, i) => `<button data-s="${i}">${esc(r.name)}</button>`).join('');
  $('#exRooms').onclick = (e) => {
    const b = e.target.closest('button');
    if (!b) return;
    exFade(() => exEnter(b.dataset.s === 'lot' ? 'lot' : Number(b.dataset.s)));
  };
  document.querySelectorAll('#exRooms button').forEach((b) => b.classList.toggle('on', String(b.dataset.s) === String(EX.scene)));
}

function exFade(fn) { EX.fade = 0.001; EX.fadeTo = fn; }

// blocked tiles for walking
function exBuildBlocked() {
  const a = exArea(), g = new Uint8Array(a.w * a.d), d = EX.view.design;
  const block = (x, y, w, dd) => { for (let i = x; i < x + w; i++) for (let j = y; j < y + dd; j++) if (i >= 0 && j >= 0 && i < a.w && j < a.d) g[j * a.w + i] = 1; };
  EX.objs = [];
  if (EX.scene === 'lot') {
    block(d.house.x, d.house.y, d.house.w, d.house.d);
    for (const it of d.lot.items) { const s = exSize(it); block(it.x, it.y, s[0], s[1]); EX.objs.push({ it, x: it.x, y: it.y, w: s[0], d: s[1] }); }
  } else {
    for (const it of d.rooms[EX.scene].items) {
      const s = exSize(it), where = EX_CAT[it.k] ? EX_CAT[it.k][2] : 'free';
      if (where === 'wall') { EX.objs.push({ it, wall: true }); continue; }
      if (where !== 'flat') block(it.x, it.y, s[0], s[1]);
      EX.objs.push({ it, x: it.x, y: it.y, w: s[0], d: s[1], flat: where === 'flat' });
    }
  }
  EX.blocked = g;
}
function exFree(x, y) { const a = exArea(); return x >= 0 && y >= 0 && x < a.w && y < a.d && !EX.blocked[y * a.w + x] && !(EX.npc && EX.scene === 0 && Math.floor(EX.npc.x) === x && Math.floor(EX.npc.y) === y); }
function exFreeNear(x, y) {
  const a = exArea();
  for (let r = 0; r < 8; r++) for (let dy = -r; dy <= r; dy++) for (let dx = -r; dx <= r; dx++) {
    const X = x + dx, Y = y + dy;
    if (X > 0 && Y > 0 && X < a.w - 1 && Y < a.d - 1 && !EX.blocked[Y * a.w + X] && X !== Math.floor(a.w / 2)) return [X, Y];
  }
  return [1, 1];
}

// catalogue: [w, d, where]  (sizes before rotation)
const EX_CAT = {
  tree: [1, 1, 'out'], pine: [1, 1, 'out'], palm: [1, 1, 'out'], bush: [1, 1, 'out'], flowers: [1, 1, 'out'], garden: [2, 1, 'out'], fountain: [2, 2, 'out'], pond: [3, 2, 'out'],
  bench: [2, 1, 'out'], lamppost: [1, 1, 'out'], statue: [1, 1, 'out'], sign: [1, 1, 'out'], mailbox: [1, 1, 'out'], swing: [2, 1, 'out'], slide: [2, 1, 'out'], campfire: [1, 1, 'out'],
  tent: [2, 2, 'out'], car: [2, 1, 'out'], bike: [1, 1, 'out'], flag: [1, 1, 'out'], windmill: [2, 2, 'out'], well: [1, 1, 'out'], picnic: [2, 2, 'out'], umbrella: [1, 1, 'out'],
  rock: [1, 1, 'out'], hedge: [2, 1, 'out'], stall: [2, 1, 'out'], arch: [2, 1, 'out'], hammock: [2, 1, 'out'], sandbox: [2, 2, 'out'], beehive: [1, 1, 'out'], solar: [2, 1, 'out'], dish: [1, 1, 'out'],
  sofa: [2, 1, 'back'], bed: [2, 2, 'back'], bookshelf: [2, 1, 'back'], desk: [2, 1, 'back'], workstation: [2, 1, 'back'], piano: [2, 1, 'back'], fireplace: [2, 1, 'back'], counter: [2, 1, 'back'],
  fridge: [1, 1, 'back'], stove: [1, 1, 'back'], sink: [1, 1, 'back'], arcade: [1, 1, 'back'], aquarium: [2, 1, 'back'], display: [1, 1, 'back'], server: [1, 1, 'back'], labbench: [2, 1, 'back'],
  workbench: [2, 1, 'back'], wardrobe: [2, 1, 'back'], vending: [1, 1, 'back'], trophycase: [2, 1, 'back'], stage: [3, 2, 'back'], drums: [2, 2, 'back'], shelf: [1, 1, 'back'], dj: [2, 1, 'back'],
  table: [2, 2, 'free'], diningtable: [3, 2, 'free'], chair: [1, 1, 'free'], armchair: [1, 1, 'free'], coffeetable: [2, 1, 'free'], pooltable: [3, 2, 'free'], sculpture: [1, 1, 'free'], easel: [1, 1, 'free'],
  globe: [1, 1, 'free'], telescope: [1, 1, 'free'], robot: [1, 1, 'free'], mic: [1, 1, 'free'], guitar: [1, 1, 'free'], beanbag: [1, 1, 'free'], podium: [1, 1, 'free'], seats: [3, 1, 'free'],
  petbed: [1, 1, 'free'], hologram: [1, 1, 'free'], register: [1, 1, 'free'], infodesk: [2, 1, 'free'],
  plant: [1, 1, 'corner'], lamp: [1, 1, 'corner'], speaker: [1, 1, 'corner'], bigplant: [1, 1, 'corner'], rug: [3, 2, 'flat'],
  painting: [1, 0, 'wall'], poster: [1, 0, 'wall'], tv: [2, 0, 'wall'], clock: [1, 0, 'wall'], window: [1, 0, 'wall'], wallshelf: [1, 0, 'wall'], neon: [2, 0, 'wall'], board: [2, 0, 'wall'], mirror: [1, 0, 'wall'], banner: [1, 0, 'wall'],
};
const EX_NAMES = { workstation: 'computer desk', labbench: 'lab bench', trophycase: 'trophy case', diningtable: 'dining table', coffeetable: 'coffee table', pooltable: 'pool table', infodesk: 'information desk', bigplant: 'big plant', wallshelf: 'wall shelf', lamppost: 'street lamp', petbed: 'pet bed', dj: 'DJ decks', tv: 'TV', solar: 'solar panels', dish: 'satellite dish' };
function exSize(it) { const c = EX_CAT[it.k] || [1, 1]; return it.r === 1 ? [c[1] || 1, c[0]] : [c[0], c[1] || 1]; }

// ---------------------------------------------------------------- input
function exInput() {
  const c = EX.cv;
  let down = null;
  c.addEventListener('pointerdown', (e) => { down = { x: e.clientX, y: e.clientY }; exAudio(); });
  c.addEventListener('pointerup', (e) => {
    if (!down || Math.abs(e.clientX - down.x) + Math.abs(e.clientY - down.y) > 12) { down = null; return; }
    down = null;
    const r = c.getBoundingClientRect();
    exTap((e.clientX - r.left) * EX.dpr, (e.clientY - r.top) * EX.dpr);
  });
  c.addEventListener('wheel', (e) => { e.preventDefault(); EX.zoom = Math.min(2.2, Math.max(0.45, EX.zoom * (e.deltaY < 0 ? 1.1 : 0.9))); }, { passive: false });
  EX.onKey = (e) => {
    if (!EX.open || /INPUT|TEXTAREA|SELECT/.test((document.activeElement || {}).tagName || '')) return;
    if (e.key === 'Escape') { if (!$('#exSheet').hidden) exSheetClose(); else exploreClose(); return; }
    const k = { ArrowUp: 'u', w: 'u', W: 'u', ArrowDown: 'd', s: 'd', S: 'd', ArrowLeft: 'l', a: 'l', A: 'l', ArrowRight: 'r', d: 'r', D: 'r' }[e.key];
    if (k) { EX.keys[k] = true; EX.player.path = []; e.preventDefault(); exAudio(); }
    if (e.key === 'e' || e.key === 'E' || e.key === 'Enter') exUseNearest();
  };
  EX.onKeyUp = (e) => { const k = { ArrowUp: 'u', w: 'u', W: 'u', ArrowDown: 'd', s: 'd', S: 'd', ArrowLeft: 'l', a: 'l', A: 'l', ArrowRight: 'r', d: 'r', D: 'r' }[e.key]; if (k) EX.keys[k] = false; };
  EX.onVis = () => { if (!document.hidden && EX.open) { EX.last = 0; cancelAnimationFrame(EX.raf); EX.raf = requestAnimationFrame(exFrame); } };
  window.addEventListener('keydown', EX.onKey); window.addEventListener('keyup', EX.onKeyUp);
  document.addEventListener('visibilitychange', EX.onVis);
}

function exTap(sx, sy) {
  if (!EX.view || EX.fade) return;
  // things first (front to back)
  for (let i = EX.drawn.length - 1; i >= 0; i--) {
    const o = EX.drawn[i];
    if (o.bb && sx >= o.bb[0] && sx <= o.bb[2] && sy >= o.bb[1] && sy <= o.bb[3]) {
      if (o.npc) return exWalkTo(Math.floor(EX.npc.x), Math.floor(EX.npc.y) + 1, () => exTalk());
      if (o.house) { const d = EX.view.design; return exWalkTo(d.house.door_x, d.house.y + d.house.d, () => exFade(() => exEnter(0, 'lot'))); }
      if (o.it) return exLook(o);
    }
  }
  const [x, y] = exUnproject(sx, sy);
  const tx = Math.floor(x), ty = Math.floor(y);
  const a = exArea();
  if (tx < 0 || ty < 0 || tx >= a.w || ty >= a.d) return;
  exWalkTo(tx, ty);
}

function exLook(o) {
  const it = o.it, s = exSize(it);
  const go = () => exInfo(it);
  if (o.wall) { // walk under it
    const x = it.r === 1 ? 1 : Math.min(it.x + 0.5, exArea().w - 1), y = it.r === 1 ? Math.min(it.y + 0.5, exArea().d - 1) : 1;
    return exWalkTo(Math.floor(x), Math.floor(y), go);
  }
  // nearest free tile around it
  let best = null;
  for (let x = it.x - 1; x <= it.x + s[0]; x++) for (let y = it.y - 1; y <= it.y + s[1]; y++) {
    if (!exFree(x, y)) continue;
    const dd = Math.hypot(x + 0.5 - EX.player.x, y + 0.5 - EX.player.y);
    if (!best || dd < best[2]) best = [x, y, dd];
  }
  if (!best) return go();
  exWalkTo(best[0], best[1], go);
}

function exUseNearest() {
  let best = null;
  for (const o of EX.objs) {
    if (o.wall) continue;
    const cx = o.x + o.w / 2, cy = o.y + o.d / 2, dd = Math.hypot(cx - EX.player.x, cy - EX.player.y);
    if (dd < 2.2 && (!best || dd < best[1])) best = [o, dd];
  }
  if (EX.npc && EX.scene === 0 && Math.hypot(EX.npc.x - EX.player.x, EX.npc.y - EX.player.y) < 2) return exTalk();
  if (best) exInfo(best[0].it);
}

// A* on the tile grid (8 directions, no corner cutting)
function exWalkTo(tx, ty, then) {
  const a = exArea(), sx = Math.floor(EX.player.x), sy = Math.floor(EX.player.y);
  const goal = (x, y) => x === tx && y === ty;
  if (!exFree(tx, ty)) { // walk next to it
    let best = null;
    for (let dx = -1; dx <= 1; dx++) for (let dy = -1; dy <= 1; dy++) if (exFree(tx + dx, ty + dy)) { const dd = Math.hypot(tx + dx - sx, ty + dy - sy); if (!best || dd < best[2]) best = [tx + dx, ty + dy, dd]; }
    if (!best) return;
    tx = best[0]; ty = best[1];
  }
  const key = (x, y) => y * a.w + x;
  const open = [[sx, sy, 0, 0]], came = new Map(), cost = new Map([[key(sx, sy), 0]]);
  let found = goal(sx, sy);
  while (open.length && !found) {
    open.sort((p, q) => p[3] - q[3]);
    const [x, y, gc] = open.shift();
    for (const [dx, dy] of [[1, 0], [-1, 0], [0, 1], [0, -1], [1, 1], [1, -1], [-1, 1], [-1, -1]]) {
      const nx = x + dx, ny = y + dy;
      if (!exFree(nx, ny)) continue;
      if (dx && dy && (!exFree(x + dx, y) || !exFree(x, y + dy))) continue;
      const nc = gc + (dx && dy ? 1.414 : 1), k = key(nx, ny);
      if (cost.has(k) && cost.get(k) <= nc) continue;
      cost.set(k, nc); came.set(k, key(x, y));
      if (goal(nx, ny)) { found = true; break; }
      open.push([nx, ny, nc, nc + Math.hypot(tx - nx, ty - ny)]);
    }
  }
  if (!found) return;
  const path = [];
  let k = key(tx, ty);
  while (k !== key(sx, sy)) { path.unshift([k % a.w + 0.5, Math.floor(k / a.w) + 0.5]); k = came.get(k); if (k === undefined) break; }
  EX.player.path = path;
  EX.player.then = then || null;
  if (!path.length && then) then();
}

// ---------------------------------------------------------------- the frame
function exFrame(now) {
  if (!EX.open) return;
  if (document.hidden) return;
  EX.raf = requestAnimationFrame(exFrame);
  if (EX.last && now - EX.last < 1000 / 31) return;
  const dt = EX.last ? Math.min(0.1, (now - EX.last) / 1000) : 0.016;
  EX.last = now;
  const t = (now - EX.t0) / 1000;
  if (EX.view && EX.view.design) { exUpdate(dt, t); exDraw(t); }
}

function exUpdate(dt, t) {
  const p = EX.player, speed = 3.4;
  let mx = 0, my = 0;
  if (EX.keys.u) { mx -= 1; my -= 1; }
  if (EX.keys.d) { mx += 1; my += 1; }
  if (EX.keys.l) { mx -= 1; my += 1; }
  if (EX.keys.r) { mx += 1; my -= 1; }
  let moving = false;
  if (mx || my) {
    const l = Math.hypot(mx, my), nx = p.x + (mx / l) * speed * dt, ny = p.y + (my / l) * speed * dt;
    const ok = (x, y) => exFree(Math.floor(x + 0.22 * Math.sign(mx)), Math.floor(y)) && exFree(Math.floor(x), Math.floor(y + 0.22 * Math.sign(my))) && exFree(Math.floor(x), Math.floor(y));
    if (ok(nx, ny)) { p.x = nx; p.y = ny; } else if (ok(nx, p.y)) p.x = nx; else if (ok(p.x, ny)) p.y = ny;
    p.dir = exDir(mx, my); moving = true;
    exDoors(true);
  } else if (p.path.length) {
    const [gx, gy] = p.path[0], dx = gx - p.x, dy = gy - p.y, dd = Math.hypot(dx, dy), step = speed * dt;
    if (dd <= step) { p.x = gx; p.y = gy; p.path.shift(); if (!p.path.length) { exDoors(false); if (p.then) { const f = p.then; p.then = null; f(); } } } else { p.x += (dx / dd) * step; p.y += (dy / dd) * step; }
    p.dir = exDir(dx, dy); moving = true;
  }
  p.walk = moving ? p.walk + dt * 9 : 0;
  // the agent turns to you, and says hello once
  if (EX.npc && EX.scene === 0) {
    const d = Math.hypot(EX.npc.x - p.x, EX.npc.y - p.y);
    EX.npc.face = exDir(p.x - EX.npc.x, p.y - EX.npc.y);
    if (d < 2.6 && !EX.greeted) { EX.greeted = true; exSay(exGreeting()); }
  }
  if (EX.bubble && t > EX.bubble.until) EX.bubble = null;
  exCenter(false, dt);
  if (EX.fade) {
    EX.fade += dt * 3.2;
    if (EX.fade >= 1 && EX.fadeTo) { const f = EX.fadeTo; EX.fadeTo = null; f(); }
    if (EX.fade >= 2) EX.fade = 0;
  }
  if (EX.sparkle > 0) EX.sparkle -= dt;
}

function exDir(dx, dy) { // 0 up-right, 1 down-right, 2 down-left, 3 up-left (screen)
  const sx = dx - dy, sy = dx + dy;
  if (Math.abs(sx) < 1e-6 && Math.abs(sy) < 1e-6) return EX.player.dir;
  return sy >= 0 ? (sx >= 0 ? 1 : 2) : (sx >= 0 ? 0 : 3);
}

// doors: walking onto one goes through it
function exDoors(byKeys) {
  const d = EX.view.design, p = EX.player, tx = Math.floor(p.x), ty = Math.floor(p.y);
  if (EX.fade) return;
  if (EX.scene === 'lot') {
    if (tx === d.house.door_x && ty === d.house.y + d.house.d && (byKeys ? EX.keys.u : true)) exFade(() => exEnter(0, 'lot'));
    return;
  }
  const r = d.rooms[EX.scene], door = Math.floor(r.w / 2);
  if (tx === door && ty === r.d - 1 && (byKeys ? EX.keys.d : true)) exFade(() => (EX.scene === 0 ? exEnter('lot', 'house') : exEnter(EX.scene - 1, 'next')));
  else if (tx === door && ty === 0 && EX.scene < d.rooms.length - 1 && (byKeys ? EX.keys.u : true)) exFade(() => exEnter(EX.scene + 1, 'prev'));
}

// ---------------------------------------------------------------- drawing
function exScale() { return 34 * EX.zoom * EX.dpr; } // half tile width in pixels
function exProject(x, y, z) {
  const s = exScale();
  return [EX.W / 2 + (x - y) * s - EX.cam.x, EX.H / 2 + (x + y) * s / 2 - z * s * 1.05 - EX.cam.y];
}
function exUnproject(sx, sy) {
  const s = exScale(), X = (sx - EX.W / 2 + EX.cam.x) / s, Y = (sy - EX.H / 2 + EX.cam.y) / (s / 2);
  return [(X + Y) / 2, (Y - X) / 2];
}
function exCenter(snap, dt) {
  const p = EX.player, s = exScale();
  const tx = (p.x - p.y) * s, ty = (p.x + p.y) * s / 2 - s * 0.8;
  if (snap) { EX.cam.x = tx; EX.cam.y = ty; return; }
  const k = Math.min(1, (dt || 0.016) * 4);
  EX.cam.x += (tx - EX.cam.x) * k; EX.cam.y += (ty - EX.cam.y) * k;
  if (!Number.isFinite(EX.cam.x) || !Number.isFinite(EX.cam.y)) { EX.cam.x = tx; EX.cam.y = ty; }
}

function exResize() {
  const c = EX.cv, dpr = Math.min(2, window.devicePixelRatio || 1);
  const w = Math.round(c.clientWidth * dpr), h = Math.round(c.clientHeight * dpr);
  if (c.width !== w || c.height !== h) { c.width = w; c.height = h; }
  EX.dpr = dpr; EX.W = w; EX.H = h;
}

const exRGB = new Map();
function toRGB(c) { // '#rrggbb', 'rgb(r,g,b)' or 'hsl(h,s%,l%)'
  c = c || '#888888';
  let v = exRGB.get(c);
  if (v) return v;
  let m;
  if (c[0] === '#') { const n = parseInt(c.slice(1, 7), 16); v = [(n >> 16) & 255, (n >> 8) & 255, n & 255]; } else if ((m = c.match(/^rgba?\(([\d.]+),\s*([\d.]+),\s*([\d.]+)/))) v = [+m[1], +m[2], +m[3]];
  else if ((m = c.match(/^hsla?\(([\d.-]+),\s*([\d.]+)%,\s*([\d.]+)%/))) {
    const h = ((+m[1] % 360) + 360) % 360 / 360, sat = m[2] / 100, l = m[3] / 100;
    const q = l < 0.5 ? l * (1 + sat) : l + sat - l * sat, p = 2 * l - q;
    const f = (t) => { t = (t + 1) % 1; return 255 * (t < 1 / 6 ? p + (q - p) * 6 * t : t < 1 / 2 ? q : t < 2 / 3 ? p + (q - p) * (2 / 3 - t) * 6 : p); };
    v = [f(h + 1 / 3), f(h), f(h - 1 / 3)];
  } else v = [136, 136, 136];
  if (exRGB.size > 2000) exRGB.clear();
  exRGB.set(c, v);
  return v;
}
function shade(col, f) { // f > 0 lighter, < 0 darker
  let [r, g, b] = toRGB(col);
  if (f >= 0) { r += (255 - r) * f; g += (255 - g) * f; b += (255 - b) * f; } else { r *= 1 + f; g *= 1 + f; b *= 1 + f; }
  return `rgb(${r | 0},${g | 0},${b | 0})`;
}
function poly(ctx, pts, fill, stroke) {
  ctx.beginPath(); ctx.moveTo(pts[0][0], pts[0][1]);
  for (let i = 1; i < pts.length; i++) ctx.lineTo(pts[i][0], pts[i][1]);
  ctx.closePath();
  if (fill) { ctx.fillStyle = fill; ctx.fill(); }
  if (stroke) { ctx.strokeStyle = stroke; ctx.lineWidth = Math.max(1, EX.dpr * 0.6); ctx.stroke(); }
}
// a box from (x,y,z) of size (w,d,h), lit from the top left
function box(ctx, x, y, z, w, d, h, col, bb) {
  const P = (a, b, c) => exProject(a, b, c);
  const t = [P(x, y, z + h), P(x + w, y, z + h), P(x + w, y + d, z + h), P(x, y + d, z + h)];
  const fl = [P(x, y + d, z), P(x + w, y + d, z), P(x + w, y + d, z + h), P(x, y + d, z + h)];
  const fr = [P(x + w, y, z), P(x + w, y + d, z), P(x + w, y + d, z + h), P(x + w, y, z + h)];
  const edge = 'rgba(0,0,0,.18)';
  poly(ctx, fl, shade(col, -0.12), edge);
  poly(ctx, fr, shade(col, -0.3), edge);
  poly(ctx, t, shade(col, 0.12), edge);
  if (bb) for (const q of t.concat(fl, fr)) { bb[0] = Math.min(bb[0], q[0]); bb[1] = Math.min(bb[1], q[1]); bb[2] = Math.max(bb[2], q[0]); bb[3] = Math.max(bb[3], q[1]); }
}
function ball(ctx, x, y, z, r, col, bb) {
  const [sx, sy] = exProject(x, y, z), s = exScale() * r;
  const g = ctx.createRadialGradient(sx - s * 0.35, sy - s * 0.4, s * 0.1, sx, sy, s);
  g.addColorStop(0, shade(col, 0.35)); g.addColorStop(1, shade(col, -0.25));
  ctx.fillStyle = g; ctx.beginPath(); ctx.arc(sx, sy, s, 0, Math.PI * 2); ctx.fill();
  if (bb) { bb[0] = Math.min(bb[0], sx - s); bb[1] = Math.min(bb[1], sy - s); bb[2] = Math.max(bb[2], sx + s); bb[3] = Math.max(bb[3], sy + s); }
}
function cyl(ctx, x, y, z, r, h, col, bb) {
  const s = exScale(), [sx, sy] = exProject(x, y, z), [, ty] = exProject(x, y, z + h), rx = r * s * 1.41, ry = rx / 2;
  ctx.fillStyle = shade(col, -0.18);
  ctx.beginPath(); ctx.ellipse(sx, sy, rx, ry, 0, 0, Math.PI); ctx.lineTo(sx - rx, ty); ctx.ellipse(sx, ty, rx, ry, 0, Math.PI, 0, true); ctx.closePath(); ctx.fill();
  ctx.fillStyle = shade(col, 0.1); ctx.beginPath(); ctx.ellipse(sx, ty, rx, ry, 0, 0, Math.PI * 2); ctx.fill();
  if (bb) { bb[0] = Math.min(bb[0], sx - rx); bb[1] = Math.min(bb[1], ty - ry); bb[2] = Math.max(bb[2], sx + rx); bb[3] = Math.max(bb[3], sy + ry); }
}
function flat(ctx, x, y, z, w, d, col) {
  poly(ctx, [exProject(x, y, z), exProject(x + w, y, z), exProject(x + w, y + d, z), exProject(x, y + d, z)], col);
}
function shadow(ctx, x, y, r) {
  const [sx, sy] = exProject(x, y, 0), s = exScale() * r;
  ctx.fillStyle = 'rgba(0,0,0,.22)'; ctx.beginPath(); ctx.ellipse(sx, sy, s * 1.3, s * 0.65, 0, 0, Math.PI * 2); ctx.fill();
}
// a rectangle on a back wall: wall 0 is y=0 (u = x), wall 1 is x=0 (u = y)
function wallRect(ctx, wall, u, z, w, h, col, bb) {
  const P = wall === 0 ? (a, c) => exProject(a, 0.03, c) : (a, c) => exProject(0.03, a, c);
  const pts = [P(u, z), P(u + w, z), P(u + w, z + h), P(u, z + h)];
  poly(ctx, pts, col, 'rgba(0,0,0,.25)');
  if (bb) for (const q of pts) { bb[0] = Math.min(bb[0], q[0]); bb[1] = Math.min(bb[1], q[1]); bb[2] = Math.max(bb[2], q[0]); bb[3] = Math.max(bb[3], q[1]); }
  return pts;
}

// time of day tint (the visitor's own clock)
function exDaylight() {
  const h = new Date().getHours() + new Date().getMinutes() / 60;
  if (h >= 7 && h < 17.5) return { sky: ['#9ED8F5', '#E9F6FF'], tint: 0, night: false };
  if (h >= 17.5 && h < 20) return { sky: ['#F7A26B', '#FCD9A5'], tint: 0.12, night: false };
  if (h >= 5.5 && h < 7) return { sky: ['#F2B5A0', '#FDE7C8'], tint: 0.1, night: false };
  return { sky: ['#0B1230', '#27305A'], tint: 0.42, night: true };
}

function exDraw(t) {
  exResize();
  const ctx = EX.cv.getContext('2d'), d = EX.view.design, W = EX.W, H = EX.H, light = exDaylight();
  const inside = EX.scene !== 'lot';
  // background
  const g = ctx.createLinearGradient(0, 0, 0, H);
  if (inside) { g.addColorStop(0, '#0E0E1A'); g.addColorStop(1, '#1A1A2C'); } else { g.addColorStop(0, light.sky[0]); g.addColorStop(1, light.sky[1]); }
  ctx.fillStyle = g; ctx.fillRect(0, 0, W, H);
  if (!inside && light.night) { ctx.fillStyle = 'rgba(255,255,255,.7)'; for (let i = 0; i < 60; i++) { const x = (i * 9973) % W, y = (i * 7919) % (H * 0.5); ctx.fillRect(x, y, EX.dpr * (i % 3 ? 1 : 2), EX.dpr * (i % 3 ? 1 : 2)); } }
  EX.drawn = [];
  if (inside) exDrawRoom(ctx, d, d.rooms[EX.scene], t); else exDrawLot(ctx, d, t, light);
  // night: darken, then let lamps glow
  if (light.tint && !inside) {
    ctx.fillStyle = `rgba(10,14,40,${light.tint})`; ctx.fillRect(0, 0, W, H);
    if (light.night) exGlows(ctx, t);
  }
  if (EX.sparkle > 0) exSparkles(ctx, t);
  if (EX.bubble) exBubble(ctx);
  if (EX.fade) { ctx.fillStyle = `rgba(8,8,15,${EX.fade <= 1 ? EX.fade : 2 - EX.fade})`; ctx.fillRect(0, 0, W, H); }
}

const GROUND = { grass: ['#6DBE5B', '#63B252'], sand: ['#EBD9A8', '#E3CF99'], stone: ['#B9B6AE', '#AEABA2'], snow: ['#F2F6FA', '#E6EDF4'], plaza: ['#CFC8BC', '#C4BCAE'] };
const FLOOR = { wood: ['#B07D52', '#A47248'], tile: ['#E8E6E1', '#D9D6CF'], carpet: ['#7A5C8E', '#735685'], stone: ['#9C9A94', '#918F88'], marble: ['#EEEBE6', '#E2DED6'], concrete: ['#A3A6AA', '#999CA1'], grid: ['#22283A', '#1C2131'], tatami: ['#CDBF85', '#C2B47A'] };

function exDrawLot(ctx, d, t, light) {
  const L = d.lot, gc = GROUND[L.ground] || GROUND.grass;
  // a soft edge of land under the lot
  box(ctx, -0.3, -0.3, -0.6, L.w + 0.6, L.d + 0.6, 0.6, '#7B5B3A');
  for (let x = 0; x < L.w; x++) for (let y = 0; y < L.d; y++) flat(ctx, x, y, 0, 1, 1, gc[(x + y) & 1]);
  // the path to the door
  for (let y = d.house.y + d.house.d; y < L.d; y++) flat(ctx, d.house.door_x + 0.1, y, 0.01, 0.8, 1, (y & 1) ? '#D8D2C4' : '#CFC8B8');
  // things and the house, sorted back to front
  const objs = L.items.map((it) => { const s = exSize(it); return { it, x0: it.x, y0: it.y, x1: it.x + s[0], y1: it.y + s[1] }; });
  objs.push({ house: true, x0: d.house.x, y0: d.house.y, x1: d.house.x + d.house.w, y1: d.house.y + d.house.d });
  objs.push({ player: true, x0: EX.player.x - 0.3, y0: EX.player.y - 0.3, x1: EX.player.x + 0.3, y1: EX.player.y + 0.3 });
  for (const o of exSort(objs)) {
    if (o.player) { exDrawPlayer(ctx, t); continue; }
    const bb = [1e9, 1e9, -1e9, -1e9];
    if (o.house) exDrawHouse(ctx, d, t, bb, light); else exDrawItem(ctx, o.it, t, bb, d);
    EX.drawn.push({ ...o, bb });
  }
}

function exDrawHouse(ctx, d, t, bb, light) {
  const h = d.house, c = d.colors, fh = 1.9, H = fh * h.floors;
  box(ctx, h.x, h.y, 0, h.w, h.d, H, c.wall, bb);
  // windows on both visible faces, lit at night
  const win = light.night ? '#FFE9A8' : '#9FD3F0';
  for (let f = 0; f < h.floors; f++) {
    for (let x = h.x + 0.6; x < h.x + h.w - 0.6; x += 1.4) {
      if (f === 0 && Math.abs(x + 0.35 - (h.door_x + 0.5)) < 0.9) continue;
      poly(ctx, [exProject(x, h.y + h.d + 0.01, f * fh + 0.7), exProject(x + 0.7, h.y + h.d + 0.01, f * fh + 0.7), exProject(x + 0.7, h.y + h.d + 0.01, f * fh + 1.4), exProject(x, h.y + h.d + 0.01, f * fh + 1.4)], win, shade(c.trim || '#FFFFFF', 0));
    }
    for (let y = h.y + 0.6; y < h.y + h.d - 0.6; y += 1.4) poly(ctx, [exProject(h.x + h.w + 0.01, y, f * fh + 0.7), exProject(h.x + h.w + 0.01, y + 0.7, f * fh + 0.7), exProject(h.x + h.w + 0.01, y + 0.7, f * fh + 1.4), exProject(h.x + h.w + 0.01, y, f * fh + 1.4)], shade(win, -0.15), shade(c.trim || '#FFFFFF', 0));
  }
  // the door with a little light above it
  const dx = h.door_x + 0.18, fy = h.y + h.d + 0.012;
  poly(ctx, [exProject(dx, fy, 0), exProject(dx + 0.64, fy, 0), exProject(dx + 0.64, fy, 1.3), exProject(dx, fy, 1.3)], shade(c.accent, -0.35), 'rgba(0,0,0,.4)');
  ball(ctx, dx + 0.6, fy, 0.65, 0.04, '#E8D27A');
  // roof
  const top = H;
  if (h.roof === 'gable') {
    const mid = h.y + h.d / 2, rh = Math.min(2.2, h.d * 0.45);
    poly(ctx, [exProject(h.x - 0.2, h.y - 0.2, top), exProject(h.x + h.w + 0.2, h.y - 0.2, top), exProject(h.x + h.w + 0.2, mid, top + rh), exProject(h.x - 0.2, mid, top + rh)], shade(c.roof, -0.1), 'rgba(0,0,0,.25)');
    poly(ctx, [exProject(h.x - 0.2, mid, top + rh), exProject(h.x + h.w + 0.2, mid, top + rh), exProject(h.x + h.w + 0.2, h.y + h.d + 0.2, top), exProject(h.x - 0.2, h.y + h.d + 0.2, top)], shade(c.roof, 0.08), 'rgba(0,0,0,.25)');
    poly(ctx, [exProject(h.x + h.w + 0.2, h.y - 0.2, top), exProject(h.x + h.w + 0.2, h.y + h.d + 0.2, top), exProject(h.x + h.w + 0.2, mid, top + rh)], shade(c.wall, -0.32), 'rgba(0,0,0,.25)');
  } else if (h.roof === 'dome') {
    box(ctx, h.x, h.y, top, h.w, h.d, 0.15, c.trim || '#FFFFFF');
    const [sx, sy] = exProject(h.x + h.w / 2, h.y + h.d / 2, top + 0.15), r = Math.min(h.w, h.d) * exScale() * 0.62;
    const gr = ctx.createRadialGradient(sx - r * 0.3, sy - r * 0.6, r * 0.1, sx, sy - r * 0.2, r);
    gr.addColorStop(0, shade(c.roof, 0.4)); gr.addColorStop(1, shade(c.roof, -0.2));
    ctx.fillStyle = gr; ctx.beginPath(); ctx.ellipse(sx, sy, r, r * 0.9, 0, Math.PI, 0); ctx.fill();
  } else if (h.roof === 'spire') {
    box(ctx, h.x, h.y, top, h.w, h.d, 0.15, c.trim || '#FFFFFF');
    const ap = exProject(h.x + h.w / 2, h.y + h.d / 2, top + 3.2 + h.floors * 0.3);
    poly(ctx, [exProject(h.x, h.y + h.d, top + 0.15), exProject(h.x + h.w, h.y + h.d, top + 0.15), ap], shade(c.roof, 0.05), 'rgba(0,0,0,.25)');
    poly(ctx, [exProject(h.x + h.w, h.y, top + 0.15), exProject(h.x + h.w, h.y + h.d, top + 0.15), ap], shade(c.roof, -0.25), 'rgba(0,0,0,.25)');
    const blink = (Math.sin(t * 3) + 1) / 2;
    ball(ctx, h.x + h.w / 2, h.y + h.d / 2, top + 3.25 + h.floors * 0.3, 0.08, blink > 0.5 ? '#FF4D4D' : '#802020');
  } else {
    box(ctx, h.x - 0.05, h.y - 0.05, top, h.w + 0.1, h.d + 0.1, 0.22, c.trim || '#DDDDDD');
    box(ctx, h.x + 0.4, h.y + 0.4, top + 0.22, 0.8, 0.8, 0.5, '#9AA0A8'); // a little roof box
  }
  // the sign over the door
  if (h.sign) {
    const [sx, sy] = exProject(h.door_x + 0.5, h.y + h.d + 0.02, 1.65), s = exScale();
    ctx.font = `600 ${Math.max(10, s * 0.36)}px system-ui, sans-serif`;
    const w = ctx.measureText(h.sign).width + s * 0.4;
    ctx.fillStyle = shade(c.accent, -0.1); ctx.fillRect(sx - w / 2, sy - s * 0.32, w, s * 0.5);
    ctx.fillStyle = '#FFFFFF'; ctx.textAlign = 'center'; ctx.textBaseline = 'middle'; ctx.fillText(h.sign, sx, sy - s * 0.07);
  }
}

function exDrawRoom(ctx, d, r, t) {
  const fc = FLOOR[r.floor] || FLOOR.wood, WH = 2.6, wall = r.wall || d.colors.wall, door = Math.floor(r.w / 2);
  const hasNext = EX.scene < d.rooms.length - 1;
  // floor with a little thickness
  box(ctx, 0, 0, -0.25, r.w, r.d, 0.25, shade(fc[0], -0.4));
  for (let x = 0; x < r.w; x++) for (let y = 0; y < r.d; y++) flat(ctx, x, y, 0, 1, 1, fc[(x + y) & 1]);
  // back walls
  poly(ctx, [exProject(0, 0, 0), exProject(r.w, 0, 0), exProject(r.w, 0, WH), exProject(0, 0, WH)], shade(wall, -0.06), 'rgba(0,0,0,.2)');
  poly(ctx, [exProject(0, 0, 0), exProject(0, r.d, 0), exProject(0, r.d, WH), exProject(0, 0, WH)], shade(wall, -0.2), 'rgba(0,0,0,.2)');
  // wall tops and skirting
  poly(ctx, [exProject(-0.15, -0.15, WH), exProject(r.w, -0.15, WH), exProject(r.w, 0, WH), exProject(0, 0, WH), exProject(0, r.d, WH), exProject(-0.15, r.d, WH)], shade(wall, 0.25));
  poly(ctx, [exProject(0, 0.02, 0), exProject(r.w, 0.02, 0), exProject(r.w, 0.02, 0.18), exProject(0, 0.02, 0.18)], shade(wall, -0.35));
  poly(ctx, [exProject(0.02, 0, 0), exProject(0.02, r.d, 0), exProject(0.02, r.d, 0.18), exProject(0.02, 0, 0.18)], shade(wall, -0.45));
  // doors: back (to the next room) and the way out at the front
  if (hasNext) {
    wallRect(ctx, 0, door + 0.1, 0, 0.8, 1.9, '#2A1E16');
    const [sx, sy] = exProject(door + 0.5, 0.05, 2.1), s = exScale();
    ctx.font = `600 ${Math.max(9, s * 0.28)}px system-ui, sans-serif`; ctx.textAlign = 'center'; ctx.fillStyle = 'rgba(255,255,255,.85)';
    ctx.fillText(d.rooms[EX.scene + 1].name + ' ›', sx, sy);
  }
  flat(ctx, door + 0.1, r.d - 0.95, 0.01, 0.8, 0.9, 'rgba(160,60,40,.55)');
  const [ex, ey] = exProject(door + 0.5, r.d + 0.25, 0), s = exScale();
  ctx.font = `600 ${Math.max(9, s * 0.28)}px system-ui, sans-serif`; ctx.textAlign = 'center'; ctx.fillStyle = 'rgba(255,255,255,.75)';
  ctx.fillText(EX.scene === 0 ? '⌄ outside' : '⌄ ' + d.rooms[EX.scene - 1].name, ex, ey);
  // wall things
  for (const it of r.items) {
    if ((EX_CAT[it.k] || [])[2] !== 'wall') continue;
    const bb = [1e9, 1e9, -1e9, -1e9];
    exDrawWallItem(ctx, it, t, bb, d);
    EX.drawn.push({ it, wall: true, bb });
  }
  // rugs under everything
  for (const it of r.items) if ((EX_CAT[it.k] || [])[2] === 'flat') { const sz = exSize(it); exRug(ctx, it, sz, d); }
  // furniture, the agent and you, back to front
  const objs = [];
  for (const it of r.items) {
    const where = (EX_CAT[it.k] || [])[2];
    if (where === 'wall' || where === 'flat') continue;
    const sz = exSize(it);
    objs.push({ it, x0: it.x, y0: it.y, x1: it.x + sz[0], y1: it.y + sz[1] });
  }
  if (EX.npc && EX.scene === 0) objs.push({ npc: true, x0: EX.npc.x - 0.3, y0: EX.npc.y - 0.3, x1: EX.npc.x + 0.3, y1: EX.npc.y + 0.3 });
  objs.push({ player: true, x0: EX.player.x - 0.3, y0: EX.player.y - 0.3, x1: EX.player.x + 0.3, y1: EX.player.y + 0.3 });
  for (const o of exSort(objs)) {
    if (o.player) { exDrawPlayer(ctx, t); continue; }
    const bb = [1e9, 1e9, -1e9, -1e9];
    if (o.npc) exDrawNPC(ctx, t, bb); else exDrawItem(ctx, o.it, t, bb, d);
    EX.drawn.push({ ...o, bb });
  }
  // room light pools
  for (const it of r.items) if ((it.k === 'lamp' || it.k === 'fireplace') && EX.lights[exKey(it)] !== false) {
    const [sx, sy] = exProject(it.x + 0.5, it.y + 0.5, 0), rad = exScale() * 3;
    const gl = ctx.createRadialGradient(sx, sy, 0, sx, sy, rad);
    gl.addColorStop(0, it.k === 'fireplace' ? `rgba(255,150,60,${0.16 + Math.sin(t * 9) * 0.03})` : 'rgba(255,220,150,.14)'); gl.addColorStop(1, 'rgba(255,220,150,0)');
    ctx.fillStyle = gl; ctx.fillRect(sx - rad, sy - rad, rad * 2, rad * 2);
  }
}

// back-to-front order of boxes on the floor (a small topological sort)
function exSort(objs) {
  const n = objs.length, before = objs.map(() => []), indeg = new Array(n).fill(0);
  for (let i = 0; i < n; i++) for (let j = i + 1; j < n; j++) {
    const a = objs[i], b = objs[j];
    let ab = 0;
    if (a.x1 <= b.x0 + 1e-6 && !(b.y1 <= a.y0 + 1e-6)) ab = 1;
    else if (b.x1 <= a.x0 + 1e-6 && !(a.y1 <= b.y0 + 1e-6)) ab = -1;
    else if (a.y1 <= b.y0 + 1e-6) ab = 1;
    else if (b.y1 <= a.y0 + 1e-6) ab = -1;
    else ab = (a.x0 + a.x1 + a.y0 + a.y1) <= (b.x0 + b.x1 + b.y0 + b.y1) ? 1 : -1;
    if (ab > 0) { before[i].push(j); indeg[j]++; } else { before[j].push(i); indeg[i]++; }
  }
  const out = [], q = [];
  for (let i = 0; i < n; i++) if (!indeg[i]) q.push(i);
  const done = new Array(n).fill(false);
  while (out.length < n) {
    if (!q.length) { // a cycle: take the one furthest back
      let bi = -1, bd = 1e9;
      for (let i = 0; i < n; i++) if (!done[i]) { const dd = objs[i].x0 + objs[i].y0 + objs[i].x1 + objs[i].y1; if (dd < bd) { bd = dd; bi = i; } }
      q.push(bi); indeg[bi] = 0;
    }
    q.sort((x, y) => (objs[x].x0 + objs[x].y0) - (objs[y].x0 + objs[y].y0));
    const i = q.shift();
    if (done[i]) continue;
    done[i] = true; out.push(objs[i]);
    for (const j of before[i]) if (!done[j] && --indeg[j] === 0) q.push(j);
  }
  return out;
}

function exKey(it) { return `${EX.scene}:${it.k}:${it.x}:${it.y}`; }

// ---------------------------------------------------------------- people
function exPerson(ctx, x, y, t, body, head, walk, bb, face) {
  const bob = walk ? Math.abs(Math.sin(walk)) * 0.06 : Math.sin(t * 2) * 0.012;
  shadow(ctx, x, y, 0.22);
  const leg = walk ? Math.sin(walk) * 0.09 : 0;
  // legs
  cyl(ctx, x - 0.07 + leg, y + 0.07 - leg, 0, 0.06, 0.38, '#2B2F3A', bb);
  cyl(ctx, x + 0.07 - leg, y - 0.07 + leg, 0, 0.06, 0.38, '#2B2F3A', bb);
  cyl(ctx, x, y, 0.36 + bob, 0.17, 0.5, body, bb);
  ball(ctx, x, y, 1.12 + bob, 0.17, head, bb);
  // which way it faces: two eyes on the visible side
  const [hx, hy] = exProject(x, y, 1.13 + bob), s = exScale();
  if (face === 1 || face === 2) {
    const off = face === 1 ? 0.06 : -0.06;
    ctx.fillStyle = '#1E1E28';
    ctx.beginPath(); ctx.arc(hx + (off - 0.05) * s, hy + 0.03 * s, s * 0.025, 0, 7); ctx.arc(hx + (off + 0.05) * s, hy + 0.03 * s, s * 0.025, 0, 7); ctx.fill();
  }
}
function exDrawPlayer(ctx, t) {
  const p = EX.player;
  exPerson(ctx, p.x, p.y, t, '#38BDF8', '#F1C9A5', p.walk, null, p.dir);
}
function exDrawNPC(ctx, t, bb) {
  const n = EX.npc, d = EX.view.design;
  exPerson(ctx, n.x, n.y, t, d.colors.accent || '#A855F7', '#E8C4A0', 0, bb, n.face);
  // the agent's picture as its face badge, and its name
  const [sx, sy] = exProject(n.x, n.y, 1.62), s = exScale();
  if (n.img.complete && n.img.naturalWidth) {
    ctx.save(); ctx.beginPath(); ctx.arc(sx, sy - s * 0.22, s * 0.26, 0, 7); ctx.closePath(); ctx.clip();
    ctx.drawImage(n.img, sx - s * 0.26, sy - s * 0.48, s * 0.52, s * 0.52); ctx.restore();
    ctx.strokeStyle = '#FFFFFF'; ctx.lineWidth = EX.dpr * 1.5; ctx.beginPath(); ctx.arc(sx, sy - s * 0.22, s * 0.26, 0, 7); ctx.stroke();
  }
  ctx.font = `600 ${Math.max(10, s * 0.3)}px system-ui, sans-serif`; ctx.textAlign = 'center';
  const w = ctx.measureText(n.name).width + s * 0.3;
  ctx.fillStyle = 'rgba(15,15,30,.75)'; ctx.fillRect(sx - w / 2, sy + s * 0.08, w, s * 0.38);
  ctx.fillStyle = '#FFFFFF'; ctx.textBaseline = 'middle'; ctx.fillText(n.name, sx, sy + s * 0.27);
  bb[1] = Math.min(bb[1], sy - s * 0.5);
}

function exBubble(ctx) {
  const b = EX.bubble, n = EX.npc;
  if (!b || !n || EX.scene !== 0) return;
  const [sx, sy] = exProject(n.x, n.y, 2.3), s = exScale();
  ctx.font = `${Math.max(12, s * 0.36)}px system-ui, sans-serif`;
  const maxW = Math.min(EX.W * 0.7, s * 9), words = b.text.split(/\s+/), lines = [];
  let cur = '';
  for (const w of words) { const tst = cur ? cur + ' ' + w : w; if (ctx.measureText(tst).width > maxW && cur) { lines.push(cur); cur = w; } else cur = tst; }
  if (cur) lines.push(cur);
  const shown = lines.slice(0, 6); if (lines.length > 6) shown[5] += ' …';
  const lh = Math.max(15, s * 0.46), bw = Math.max(...shown.map((l) => ctx.measureText(l).width)) + s * 0.6, bh = shown.length * lh + s * 0.4;
  const bx = Math.max(8, Math.min(EX.W - bw - 8, sx - bw / 2)), by = Math.max(8, sy - bh);
  ctx.fillStyle = 'rgba(255,255,255,.96)'; ctx.strokeStyle = 'rgba(0,0,0,.15)';
  ctx.beginPath(); ctx.roundRect ? ctx.roundRect(bx, by, bw, bh, s * 0.25) : ctx.rect(bx, by, bw, bh); ctx.fill(); ctx.stroke();
  ctx.beginPath(); ctx.moveTo(sx - s * 0.15, by + bh); ctx.lineTo(sx, by + bh + s * 0.25); ctx.lineTo(sx + s * 0.15, by + bh); ctx.fill();
  ctx.fillStyle = '#1B1B2A'; ctx.textAlign = 'left'; ctx.textBaseline = 'top';
  shown.forEach((l, i) => ctx.fillText(l, bx + s * 0.3, by + s * 0.2 + i * lh));
}

function exGlows(ctx, t) {
  const d = EX.view.design;
  const glow = (x, y, z, r, col) => { const [sx, sy] = exProject(x, y, z), rad = exScale() * r; const g = ctx.createRadialGradient(sx, sy, 0, sx, sy, rad); g.addColorStop(0, col); g.addColorStop(1, 'rgba(0,0,0,0)'); ctx.fillStyle = g; ctx.fillRect(sx - rad, sy - rad, rad * 2, rad * 2); };
  for (const it of d.lot.items) {
    if (it.k === 'lamppost') glow(it.x + 0.5, it.y + 0.5, 1.9, 2.4, 'rgba(255,225,150,.45)');
    if (it.k === 'campfire') glow(it.x + 0.5, it.y + 0.5, 0.3, 2.2, `rgba(255,140,50,${0.4 + Math.sin(t * 11) * 0.06})`);
  }
  glow(d.house.door_x + 0.8, d.house.y + d.house.d, 0.7, 1.6, 'rgba(255,220,140,.35)');
}

function exSparkles(ctx, t) {
  const a = exArea();
  for (let i = 0; i < 40; i++) {
    const x = ((i * 37.7) % a.w), y = ((i * 53.3) % a.d), z = ((t * 0.8 + i * 0.13) % 3);
    const [sx, sy] = exProject(x, y, z), r = exScale() * 0.06 * (1 + Math.sin(t * 8 + i));
    ctx.fillStyle = `hsla(${(i * 40) % 360},90%,70%,${Math.min(1, EX.sparkle)})`;
    ctx.beginPath(); ctx.arc(sx, sy, Math.max(1, r), 0, 7); ctx.fill();
  }
}

// ---------------------------------------------------------------- items
function exRug(ctx, it, sz, d) {
  const c = it.c || d.colors.accent;
  flat(ctx, it.x + 0.1, it.y + 0.1, 0.012, sz[0] - 0.2, sz[1] - 0.2, shade(c, -0.15));
  flat(ctx, it.x + 0.3, it.y + 0.3, 0.014, sz[0] - 0.6, sz[1] - 0.6, shade(c, 0.15));
}

function exDrawWallItem(ctx, it, t, bb, d) {
  const w = it.r === 1 ? 1 : 0, u = w === 0 ? it.x : it.y, sz = (EX_CAT[it.k] || [1])[0], acc = it.c || d.colors.accent;
  switch (it.k) {
    case 'painting': case 'poster': {
      wallRect(ctx, w, u + 0.1, 1.0, sz - 0.2, 0.9, it.k === 'painting' ? '#6B4A2B' : '#FFFFFF', bb);
      const seed = (it.t || it.k).split('').reduce((a, ch) => a + ch.charCodeAt(0), 0);
      wallRect(ctx, w, u + 0.18, 1.08, sz - 0.36, 0.74, `hsl(${seed % 360},55%,${it.k === 'poster' ? 55 : 45}%)`);
      wallRect(ctx, w, u + 0.25, 1.15, (sz - 0.5) * 0.6, 0.3, `hsl(${(seed * 7) % 360},60%,65%)`);
      break;
    }
    case 'tv': {
      wallRect(ctx, w, u + 0.1, 1.0, sz - 0.2, 0.95, '#111318', bb);
      const on = EX.screens[exKey(it)] !== false;
      wallRect(ctx, w, u + 0.18, 1.07, sz - 0.36, 0.8, on ? `hsl(${(t * 30) % 360},55%,${45 + Math.sin(t * 3) * 6}%)` : '#1D2028');
      break;
    }
    case 'clock': {
      wallRect(ctx, w, u + 0.25, 1.5, 0.5, 0.5, '#FFFFFF', bb);
      const [cx, cy] = w === 0 ? exProject(u + 0.5, 0.04, 1.75) : exProject(0.04, u + 0.5, 1.75), s = exScale(), now = new Date();
      ctx.strokeStyle = '#222'; ctx.lineWidth = EX.dpr * 1.2;
      for (const [len, ang] of [[0.13, (now.getHours() % 12 + now.getMinutes() / 60) / 12], [0.19, now.getMinutes() / 60]]) { ctx.beginPath(); ctx.moveTo(cx, cy); ctx.lineTo(cx + Math.sin(ang * 2 * Math.PI) * s * len, cy - Math.cos(ang * 2 * Math.PI) * s * len); ctx.stroke(); }
      break;
    }
    case 'window': {
      const light = exDaylight();
      wallRect(ctx, w, u + 0.12, 0.9, 0.76, 1.2, '#FFFFFF', bb);
      wallRect(ctx, w, u + 0.18, 0.96, 0.64, 1.08, light.night ? '#1B2550' : '#A8DCF5');
      break;
    }
    case 'neon': {
      const p = 0.75 + Math.sin(t * 5) * 0.15;
      wallRect(ctx, w, u + 0.1, 1.5, sz - 0.2, 0.45, '#140F22', bb);
      wallRect(ctx, w, u + 0.2, 1.6, sz - 0.4, 0.25, shade(acc, p - 0.6));
      break;
    }
    case 'board': wallRect(ctx, w, u + 0.1, 1.0, sz - 0.2, 0.9, '#F5F5F0', bb); wallRect(ctx, w, u + 0.25, 1.5, sz - 0.6, 0.06, '#3B82F6'); wallRect(ctx, w, u + 0.25, 1.3, sz - 0.9, 0.06, '#EF4444'); break;
    case 'mirror': wallRect(ctx, w, u + 0.2, 0.9, 0.6, 1.2, '#C9D6DF', bb); wallRect(ctx, w, u + 0.3, 1.5, 0.15, 0.5, 'rgba(255,255,255,.6)'); break;
    case 'banner': wallRect(ctx, w, u + 0.25, 1.0, 0.5, 1.3, acc, bb); break;
    case 'wallshelf': wallRect(ctx, w, u + 0.05, 1.3, 0.9, 0.08, '#8B6B4A', bb); wallRect(ctx, w, u + 0.15, 1.38, 0.15, 0.3, '#C0392B'); wallRect(ctx, w, u + 0.4, 1.38, 0.12, 0.25, '#2E86C1'); wallRect(ctx, w, u + 0.6, 1.38, 0.2, 0.18, '#27AE60'); break;
    default: wallRect(ctx, w, u + 0.1, 1.0, 0.8, 0.8, acc, bb);
  }
}

function exDrawItem(ctx, it, t, bb, d) {
  const x = it.x, y = it.y, sz = exSize(it), acc = it.c || d.colors.accent, cx = x + sz[0] / 2, cy = y + sz[1] / 2, rot = it.r === 1;
  const wood = '#8B5E3C', metal = '#9AA3AD', dark = '#2D3340';
  switch (it.k) {
    // ---- outside
    case 'tree': case 'bush': case 'bigplant': case 'plant': {
      const sway = Math.sin(t * 1.3 + x * 3 + y) * 0.03;
      shadow(ctx, cx, cy, it.k === 'tree' ? 0.4 : 0.25);
      if (it.k === 'plant' || it.k === 'bigplant') cyl(ctx, cx, cy, 0, 0.18, 0.3, '#B5653A', bb);
      if (it.k === 'tree') cyl(ctx, cx, cy, 0, 0.08, 0.9, '#7A5230', bb);
      const top = it.k === 'tree' ? 1.35 : it.k === 'bigplant' ? 0.8 : it.k === 'plant' ? 0.55 : 0.35, r = it.k === 'tree' ? 0.5 : it.k === 'bigplant' ? 0.32 : 0.26;
      const green = it.c || (it.k === 'bush' ? '#4C9A3B' : '#4FAF46');
      ball(ctx, cx + sway, cy, top, r, green, bb);
      ball(ctx, cx - 0.15 + sway, cy + 0.1, top - r * 0.4, r * 0.7, shade(green, -0.1), bb);
      ball(ctx, cx + 0.14 + sway, cy - 0.1, top + r * 0.35, r * 0.6, shade(green, 0.1), bb);
      break;
    }
    case 'pine': shadow(ctx, cx, cy, 0.35); cyl(ctx, cx, cy, 0, 0.07, 0.4, '#6E4A2A', bb);
      for (let i = 0; i < 3; i++) { const z = 0.35 + i * 0.4, r = 0.45 - i * 0.12; const ap = exProject(cx, cy, z + 0.6), [lx, ly] = exProject(cx - r, cy + r, z), [rx, ry] = exProject(cx + r, cy - r, z), [fx, fy] = exProject(cx + r, cy + r, z); poly(ctx, [[lx, ly], [fx, fy], ap], shade('#2F7D45', -0.05 * i)); poly(ctx, [[fx, fy], [rx, ry], ap], shade('#2F7D45', -0.25)); bb[1] = Math.min(bb[1], ap[1]); bb[0] = Math.min(bb[0], lx); bb[2] = Math.max(bb[2], rx); bb[3] = Math.max(bb[3], fy); }
      break;
    case 'palm': { shadow(ctx, cx, cy, 0.4); for (let i = 0; i < 6; i++) cyl(ctx, cx + i * 0.03, cy - i * 0.02, i * 0.25, 0.07, 0.26, i % 2 ? '#9C7A4E' : '#8A6A42', bb);
      const [tx, ty] = exProject(cx + 0.18, cy - 0.12, 1.55), s = exScale(); ctx.strokeStyle = '#3E9B4F'; ctx.lineWidth = s * 0.12; ctx.lineCap = 'round';
      for (let i = 0; i < 6; i++) { const a = i / 6 * Math.PI * 2 + Math.sin(t + i) * 0.08; ctx.beginPath(); ctx.moveTo(tx, ty); ctx.quadraticCurveTo(tx + Math.cos(a) * s * 0.5, ty - s * 0.25, tx + Math.cos(a) * s * 0.9, ty + Math.abs(Math.sin(a)) * s * 0.3 + s * 0.15); ctx.stroke(); }
      bb[1] = Math.min(bb[1], ty - s * 0.4); break; }
    case 'flowers': for (let i = 0; i < 6; i++) { const fx = x + 0.2 + (i % 3) * 0.3, fy = y + 0.25 + Math.floor(i / 3) * 0.45; cyl(ctx, fx, fy, 0, 0.015, 0.22, '#3B8C3B', bb); ball(ctx, fx, fy, 0.26 + Math.sin(t * 2 + i) * 0.01, 0.07, it.c || ['#F472B6', '#FACC15', '#F87171', '#A78BFA', '#FB923C', '#FFFFFF'][i], bb); } break;
    case 'garden': box(ctx, x + 0.05, y + 0.1, 0, sz[0] - 0.1, sz[1] - 0.2, 0.18, '#7A5230', bb); flat(ctx, x + 0.12, y + 0.17, 0.181, sz[0] - 0.24, sz[1] - 0.34, '#5B3A20');
      for (let i = 0; i < 5; i++) ball(ctx, x + 0.3 + i * 0.35, y + 0.5, 0.32, 0.1, i % 2 ? '#56A53E' : '#E25D3C', bb); break;
    case 'fountain': { cyl(ctx, cx, cy, 0, 0.9, 0.28, '#B8B4AC', bb); const [sx, sy] = exProject(cx, cy, 0.28), s = exScale();
      ctx.fillStyle = '#5AB4E5'; ctx.beginPath(); ctx.ellipse(sx, sy, s * 1.1, s * 0.55, 0, 0, 7); ctx.fill();
      cyl(ctx, cx, cy, 0.28, 0.12, 0.6, '#C9C5BD', bb); ctx.strokeStyle = 'rgba(200,235,255,.9)'; ctx.lineWidth = EX.dpr * 1.5;
      const [jx, jy] = exProject(cx, cy, 0.95); for (let i = 0; i < 8; i++) { const a = i / 8 * Math.PI * 2, ph = (t * 1.5 + i / 8) % 1; ctx.beginPath(); ctx.moveTo(jx, jy); ctx.quadraticCurveTo(jx + Math.cos(a) * s * 0.4, jy - s * 0.5, jx + Math.cos(a) * s * 0.8, jy + Math.sin(a) * s * 0.3 + s * 0.4); ctx.stroke();
        ctx.fillStyle = 'rgba(220,245,255,.8)'; ctx.beginPath(); ctx.arc(jx + Math.cos(a) * s * 0.8 * ph, jy - s * 0.4 * Math.sin(ph * Math.PI) + s * 0.4 * ph, EX.dpr * 1.5, 0, 7); ctx.fill(); }
      break; }
    case 'pond': { const [sx, sy] = exProject(cx, cy, 0.01), s = exScale(); ctx.fillStyle = '#7E6A4E'; ctx.beginPath(); ctx.ellipse(sx, sy, s * 1.75, s * 0.95, 0, 0, 7); ctx.fill();
      const g = ctx.createRadialGradient(sx, sy, 0, sx, sy, s * 1.6); g.addColorStop(0, '#3E9BD0'); g.addColorStop(1, '#2C6E99'); ctx.fillStyle = g; ctx.beginPath(); ctx.ellipse(sx, sy, s * 1.6, s * 0.82, 0, 0, 7); ctx.fill();
      ctx.strokeStyle = 'rgba(255,255,255,.35)'; ctx.lineWidth = EX.dpr; const ph = (t * 0.5) % 1; ctx.beginPath(); ctx.ellipse(sx + s * 0.4, sy, s * 0.5 * ph, s * 0.25 * ph, 0, 0, 7); ctx.stroke();
      ball(ctx, cx - 0.6, cy + 0.2, 0.03, 0.12, '#3D9447'); bb[0] = sx - s * 1.75; bb[2] = sx + s * 1.75; bb[1] = sy - s; bb[3] = sy + s; break; }
    case 'bench': case 'picnic': if (it.k === 'picnic') { box(ctx, x + 0.3, y + 0.5, 0.45, sz[0] - 0.6, sz[1] - 1, 0.08, wood, bb); box(ctx, x + 0.3, y + 0.15, 0.25, sz[0] - 0.6, 0.25, 0.06, wood, bb); box(ctx, x + 0.3, y + sz[1] - 0.4, 0.25, sz[0] - 0.6, 0.25, 0.06, wood, bb); break; }
      box(ctx, x + 0.1, y + 0.3, 0.3, sz[0] - 0.2, 0.4, 0.07, wood, bb); box(ctx, x + 0.1, y + 0.2, 0.37, sz[0] - 0.2, 0.08, 0.35, wood, bb); box(ctx, x + 0.15, y + 0.35, 0, 0.08, 0.3, 0.3, dark, bb); box(ctx, x + sz[0] - 0.23, y + 0.35, 0, 0.08, 0.3, 0.3, dark, bb); break;
    case 'lamppost': shadow(ctx, cx, cy, 0.15); cyl(ctx, cx, cy, 0, 0.05, 1.9, '#2E3440', bb); ball(ctx, cx, cy, 1.95, 0.13, exDaylight().night ? '#FFE9A8' : '#F3F0E6', bb); break;
    case 'statue': box(ctx, x + 0.2, y + 0.2, 0, 0.6, 0.6, 0.4, '#BDB8AE', bb); cyl(ctx, cx, cy, 0.4, 0.13, 0.6, it.c || '#C9B37E', bb); ball(ctx, cx, cy, 1.15, 0.14, it.c || '#C9B37E', bb); break;
    case 'sculpture': box(ctx, x + 0.25, y + 0.25, 0, 0.5, 0.5, 0.55, '#F1EFEA', bb); { const a = t * 0.6; ball(ctx, cx + Math.cos(a) * 0.08, cy + Math.sin(a) * 0.08, 0.85, 0.18, acc, bb); ball(ctx, cx, cy, 1.1, 0.1, shade(acc, 0.3), bb); } break;
    case 'sign': cyl(ctx, cx, cy, 0, 0.04, 0.8, wood, bb); box(ctx, x + 0.1, y + 0.4, 0.75, 0.8, 0.12, 0.45, acc, bb); break;
    case 'mailbox': cyl(ctx, cx, cy, 0, 0.04, 0.6, wood, bb); box(ctx, x + 0.3, y + 0.35, 0.6, 0.4, 0.3, 0.25, '#3B6EA5', bb); break;
    case 'swing': box(ctx, x + 0.1, y + 0.45, 0, 0.08, 0.08, 1.3, metal, bb); box(ctx, x + sz[0] - 0.18, y + 0.45, 0, 0.08, 0.08, 1.3, metal, bb); box(ctx, x + 0.1, y + 0.45, 1.3, sz[0] - 0.2, 0.08, 0.08, metal, bb);
      { const sw = Math.sin(t * 2) * 0.25; box(ctx, x + 0.75, y + 0.35 + sw, 0.45 + Math.abs(sw) * 0.2, 0.5, 0.25, 0.05, acc, bb); } break;
    case 'slide': box(ctx, x + 0.1, y + 0.3, 0, 0.5, 0.4, 1.0, acc, bb); poly(ctx, [exProject(x + 0.6, y + 0.35, 1.0), exProject(x + 1.9, y + 0.35, 0.05), exProject(x + 1.9, y + 0.65, 0.05), exProject(x + 0.6, y + 0.65, 1.0)], '#F2C14E', 'rgba(0,0,0,.2)'); break;
    case 'campfire': for (let i = 0; i < 4; i++) box(ctx, x + 0.2 + i * 0.12, y + 0.35, 0, 0.1, 0.35, 0.08, '#6B4426', bb);
      for (let i = 0; i < 3; i++) { const f = Math.sin(t * 12 + i * 2) * 0.06; ball(ctx, cx + (i - 1) * 0.08, cy, 0.2 + i * 0.07 + f, 0.12 - i * 0.025, ['#FF6A00', '#FFA200', '#FFE066'][i], bb); } break;
    case 'tent': { const ap = exProject(cx, cy, 1.2); poly(ctx, [exProject(x + 0.1, y + sz[1] - 0.1, 0), exProject(x + sz[0] - 0.1, y + sz[1] - 0.1, 0), ap], shade(acc, 0)); poly(ctx, [exProject(x + sz[0] - 0.1, y + 0.1, 0), exProject(x + sz[0] - 0.1, y + sz[1] - 0.1, 0), ap], shade(acc, -0.25)); bb[1] = ap[1]; const l = exProject(x, y + sz[1], 0), r = exProject(x + sz[0], y, 0); bb[0] = l[0]; bb[2] = r[0]; bb[3] = exProject(x + sz[0], y + sz[1], 0)[1]; break; }
    case 'car': box(ctx, x + 0.1, y + 0.2, 0.15, 1.8, 0.6, 0.35, it.c || '#D64545', bb); box(ctx, x + 0.5, y + 0.25, 0.5, 0.9, 0.5, 0.3, '#A9D6F0', bb); for (const [a, b] of [[0.4, 0.8], [1.5, 0.8]]) cyl(ctx, x + a, y + b, 0, 0.12, 0.15, '#1F1F1F', bb); break;
    case 'bike': cyl(ctx, x + 0.25, y + 0.5, 0.15, 0.13, 0.03, '#222', bb); cyl(ctx, x + 0.75, y + 0.5, 0.15, 0.13, 0.03, '#222', bb); box(ctx, x + 0.25, y + 0.47, 0.25, 0.5, 0.05, 0.05, acc, bb); break;
    case 'flag': { cyl(ctx, cx, cy, 0, 0.03, 1.8, '#D1D5DB', bb); const s = exScale(), [fx, fy] = exProject(cx, cy, 1.75); ctx.fillStyle = acc; ctx.beginPath(); ctx.moveTo(fx, fy);
      for (let i = 0; i <= 8; i++) ctx.lineTo(fx + i / 8 * s * 0.8, fy + Math.sin(t * 4 + i * 0.7) * s * 0.05); for (let i = 8; i >= 0; i--) ctx.lineTo(fx + i / 8 * s * 0.8, fy + s * 0.45 + Math.sin(t * 4 + i * 0.7) * s * 0.05); ctx.fill(); break; }
    case 'windmill': { box(ctx, x + 0.6, y + 0.6, 0, 0.8, 0.8, 1.8, '#E8E1D3', bb); const [hx, hy] = exProject(x + 1, y + 1.42, 1.6), s = exScale(); ctx.strokeStyle = '#7A5A3C'; ctx.lineWidth = s * 0.12;
      for (let i = 0; i < 4; i++) { const a = t * 1.2 + i * Math.PI / 2; ctx.beginPath(); ctx.moveTo(hx, hy); ctx.lineTo(hx + Math.cos(a) * s * 1.1, hy + Math.sin(a) * s * 1.1); ctx.stroke(); } bb[1] = Math.min(bb[1], hy - s * 1.1); break; }
    case 'well': cyl(ctx, cx, cy, 0, 0.35, 0.4, '#9C9A94', bb); box(ctx, x + 0.12, y + 0.48, 0.4, 0.06, 0.06, 0.6, wood, bb); box(ctx, x + 0.82, y + 0.48, 0.4, 0.06, 0.06, 0.6, wood, bb); box(ctx, x + 0.1, y + 0.4, 1.0, 0.8, 0.2, 0.08, '#8C4B3A', bb); break;
    case 'umbrella': { cyl(ctx, cx, cy, 0, 0.03, 1.2, '#E5E7EB', bb); const [ux, uy] = exProject(cx, cy, 1.25), s = exScale(); ctx.fillStyle = acc; ctx.beginPath(); ctx.ellipse(ux, uy + s * 0.15, s * 0.75, s * 0.32, 0, Math.PI, 0); ctx.fill(); bb[1] = Math.min(bb[1], uy - s * 0.2); break; }
    case 'rock': ball(ctx, cx, cy, 0.12, 0.25, '#8F8C86', bb); ball(ctx, cx + 0.15, cy + 0.1, 0.08, 0.15, '#9E9A93', bb); break;
    case 'hedge': box(ctx, x + 0.05, y + 0.2, 0, sz[0] - 0.1, 0.6, 0.65, '#3F8A3A', bb); break;
    case 'stall': box(ctx, x + 0.1, y + 0.2, 0, sz[0] - 0.2, 0.6, 0.6, wood, bb); for (let i = 0; i < 4; i++) box(ctx, x + 0.15 + i * 0.45, y + 0.15, 1.2, 0.45, 0.75, 0.08, i % 2 ? '#FFFFFF' : acc, bb); box(ctx, x + 0.12, y + 0.22, 0.6, 0.06, 0.06, 0.6, wood, bb); box(ctx, x + sz[0] - 0.18, y + 0.22, 0.6, 0.06, 0.06, 0.6, wood, bb); break;
    case 'arch': box(ctx, x + 0.1, y + 0.35, 0, 0.25, 0.3, 1.6, '#D9D2C3', bb); box(ctx, x + sz[0] - 0.35, y + 0.35, 0, 0.25, 0.3, 1.6, '#D9D2C3', bb); box(ctx, x + 0.05, y + 0.3, 1.6, sz[0] - 0.1, 0.4, 0.25, acc, bb); break;
    case 'hammock': box(ctx, x + 0.1, y + 0.45, 0, 0.08, 0.08, 1.0, wood, bb); box(ctx, x + sz[0] - 0.18, y + 0.45, 0, 0.08, 0.08, 1.0, wood, bb); { const sw = Math.sin(t * 1.5) * 0.05; box(ctx, x + 0.25, y + 0.35 + sw, 0.45, sz[0] - 0.5, 0.35, 0.05, acc, bb); } break;
    case 'sandbox': box(ctx, x + 0.1, y + 0.1, 0, sz[0] - 0.2, sz[1] - 0.2, 0.18, wood, bb); flat(ctx, x + 0.2, y + 0.2, 0.181, sz[0] - 0.4, sz[1] - 0.4, '#EBD9A8'); ball(ctx, cx, cy, 0.25, 0.12, '#E1C784'); break;
    case 'beehive': box(ctx, x + 0.25, y + 0.25, 0, 0.5, 0.5, 0.15, wood, bb); for (let i = 0; i < 3; i++) box(ctx, x + 0.28, y + 0.28, 0.15 + i * 0.2, 0.44, 0.44, 0.18, i % 2 ? '#E8B739' : '#D9A520', bb);
      for (let i = 0; i < 3; i++) { const [bx, by] = exProject(cx + Math.cos(t * 3 + i * 2) * 0.4, cy + Math.sin(t * 3 + i * 2) * 0.4, 0.9 + Math.sin(t * 5 + i) * 0.1); ctx.fillStyle = '#222'; ctx.beginPath(); ctx.arc(bx, by, EX.dpr * 1.6, 0, 7); ctx.fill(); } break;
    case 'solar': for (let i = 0; i < 2; i++) { box(ctx, x + 0.1 + i, y + 0.45, 0, 0.06, 0.06, 0.35, metal, bb); poly(ctx, [exProject(x + 0.05 + i, y + 0.15, 0.35), exProject(x + 0.95 + i, y + 0.15, 0.35), exProject(x + 0.95 + i, y + 0.85, 0.6), exProject(x + 0.05 + i, y + 0.85, 0.6)], '#1E3A8A', '#93C5FD'); } break;
    case 'dish': cyl(ctx, cx, cy, 0, 0.05, 0.7, metal, bb); { const [dx, dy] = exProject(cx, cy, 0.85), s = exScale(); ctx.fillStyle = '#E5E7EB'; ctx.beginPath(); ctx.ellipse(dx, dy, s * 0.45, s * 0.3, -0.5, 0, 7); ctx.fill(); ctx.strokeStyle = '#9CA3AF'; ctx.stroke(); bb[1] = Math.min(bb[1], dy - s * 0.3); } break;
    // ---- inside
    case 'sofa': case 'armchair': case 'beanbag': {
      if (it.k === 'beanbag') { ball(ctx, cx, cy, 0.22, 0.32, acc, bb); break; }
      const W = rot ? 0.8 : sz[0] - 0.1, D = rot ? sz[1] - 0.1 : 0.8, X = x + 0.05, Y = y + 0.1;
      box(ctx, X, Y, 0.05, rot ? W : W, rot ? D : D, 0.35, shade(acc, -0.1), bb);
      if (rot) box(ctx, X, Y, 0.4, 0.22, D, 0.4, shade(acc, -0.2), bb); else box(ctx, X, Y, 0.4, W, 0.22, 0.4, shade(acc, -0.2), bb);
      if (it.k === 'sofa') for (let i = 0; i < 2; i++) { if (rot) box(ctx, X + 0.25, Y + 0.1 + i * D / 2, 0.4, 0.5, D / 2 - 0.15, 0.1, shade(acc, 0.1), bb); else box(ctx, X + 0.1 + i * W / 2, Y + 0.25, 0.4, W / 2 - 0.15, 0.5, 0.1, shade(acc, 0.1), bb); }
      break;
    }
    case 'chair': box(ctx, x + 0.25, y + 0.25, 0, 0.06, 0.06, 0.45, wood, bb); box(ctx, x + 0.69, y + 0.69, 0, 0.06, 0.06, 0.45, wood, bb); box(ctx, x + 0.22, y + 0.22, 0.45, 0.56, 0.56, 0.07, wood, bb); box(ctx, x + 0.22, y + 0.22, 0.52, 0.56, 0.08, 0.45, wood, bb); break;
    case 'bed': { const W = rot ? 2 : sz[0], D = rot ? sz[1] : 2; box(ctx, x + 0.05, y + 0.05, 0, W - 0.1, D - 0.1, 0.35, wood, bb); box(ctx, x + 0.1, y + 0.1, 0.35, W - 0.2, D - 0.2, 0.15, '#F4F1EA', bb);
      box(ctx, x + 0.1, y + (rot ? 0.1 : D * 0.45), 0.5, rot ? (W - 0.2) * 0.6 : W - 0.2, rot ? D - 0.2 : D * 0.5, 0.06, acc, bb); box(ctx, x + 0.15, y + 0.15, 0.5, rot ? 0.5 : W - 0.3, rot ? D - 0.3 : 0.4, 0.1, '#FFFFFF', bb); break; }
    case 'bookshelf': case 'shelf': case 'trophycase': case 'display': case 'wardrobe': {
      const W = rot ? 0.5 : sz[0] - 0.1, D = rot ? sz[1] - 0.1 : 0.5, H = it.k === 'display' ? 1.2 : it.k === 'shelf' ? 1.3 : 1.9;
      box(ctx, x + 0.05, y + 0.05, 0, W, D, H, it.k === 'wardrobe' ? shade(acc, -0.3) : wood, bb);
      if (it.k !== 'wardrobe') for (let r = 0; r < (it.k === 'display' ? 2 : 4); r++) for (let i = 0; i < 6; i++) {
        const fx = rot ? x + 0.56 : x + 0.12 + i * (W - 0.15) / 6, fy = rot ? y + 0.12 + i * (D - 0.15) / 6 : y + 0.56, z = 0.15 + r * (H - 0.2) / (it.k === 'display' ? 2 : 4);
        const col = it.k === 'trophycase' ? '#E6B422' : it.k === 'display' ? `hsl(${(i * 60 + r * 30) % 360},60%,60%)` : `hsl(${(i * 47 + r * 90 + x * 13) % 360},45%,45%)`;
        if (rot) box(ctx, fx - 0.01, fy, z, 0.02, (D - 0.15) / 6 - 0.03, 0.28, col); else box(ctx, fx, fy - 0.01, z, (W - 0.15) / 6 - 0.03, 0.02, 0.28, col);
      }
      break;
    }
    case 'desk': case 'workstation': case 'labbench': case 'workbench': case 'counter': case 'infodesk': {
      const W = rot ? 0.8 : sz[0] - 0.1, D = rot ? sz[1] - 0.1 : 0.8, top = it.k === 'counter' || it.k === 'infodesk' ? 0.95 : 0.75;
      const col = it.k === 'labbench' ? '#E5E7EB' : it.k === 'counter' || it.k === 'infodesk' ? shade(acc, -0.2) : it.k === 'workbench' ? '#9C7A54' : wood;
      if (it.k === 'counter' || it.k === 'infodesk' || it.k === 'labbench') box(ctx, x + 0.05, y + 0.1, 0, W, D, top, col, bb);
      else { box(ctx, x + 0.08, y + 0.15, 0, 0.08, 0.08, top, dark, bb); box(ctx, x + W - 0.05, y + D - 0.05, 0, 0.08, 0.08, top, dark, bb); box(ctx, x + 0.05, y + 0.1, top, W, D, 0.07, col, bb); }
      if (it.k === 'workstation' || it.k === 'infodesk' || it.k === 'desk') {
        const mx = rot ? x + 0.2 : cx - 0.3, my = rot ? cy - 0.3 : y + 0.2, on = EX.screens[exKey(it)] !== false;
        box(ctx, mx, my, top + 0.07, rot ? 0.06 : 0.6, rot ? 0.6 : 0.06, 0.42, '#15171D', bb);
        if (on) { if (rot) poly(ctx, [exProject(mx + 0.07, my + 0.05, top + 0.12), exProject(mx + 0.07, my + 0.55, top + 0.12), exProject(mx + 0.07, my + 0.55, top + 0.45), exProject(mx + 0.07, my + 0.05, top + 0.45)], `hsl(${200 + Math.sin(t) * 20},70%,55%)`); else poly(ctx, [exProject(mx + 0.05, my + 0.07, top + 0.12), exProject(mx + 0.55, my + 0.07, top + 0.12), exProject(mx + 0.55, my + 0.07, top + 0.45), exProject(mx + 0.05, my + 0.07, top + 0.45)], `hsl(${200 + Math.sin(t) * 20},70%,55%)`); }
      }
      if (it.k === 'labbench') for (let i = 0; i < 3; i++) cyl(ctx, x + 0.4 + i * 0.5, y + 0.45, top, 0.07, 0.25, ['#22D3EE', '#A3E635', '#F472B6'][i], bb);
      if (it.k === 'workbench') { box(ctx, x + 0.3, y + 0.3, top + 0.07, 0.3, 0.15, 0.12, '#D14B3C', bb); box(ctx, x + 1.1, y + 0.35, top + 0.07, 0.4, 0.08, 0.05, metal, bb); }
      break;
    }
    case 'register': box(ctx, x + 0.25, y + 0.25, 0, 0.5, 0.5, 0.75, shade(acc, -0.3), bb); box(ctx, x + 0.3, y + 0.3, 0.75, 0.4, 0.35, 0.2, '#2D3340', bb); break;
    case 'piano': { const W = rot ? 0.7 : sz[0] - 0.1, D = rot ? sz[1] - 0.1 : 0.7; box(ctx, x + 0.05, y + 0.05, 0, W, D, 1.05, '#16161C', bb);
      if (rot) poly(ctx, [exProject(x + 0.76, y + 0.15, 0.72), exProject(x + 0.76, y + D - 0.05, 0.72), exProject(x + 0.95, y + D - 0.05, 0.72), exProject(x + 0.95, y + 0.15, 0.72)], '#FAFAFA');
      else poly(ctx, [exProject(x + 0.15, y + 0.76, 0.72), exProject(x + W - 0.05, y + 0.76, 0.72), exProject(x + W - 0.05, y + 0.95, 0.72), exProject(x + 0.15, y + 0.95, 0.72)], '#FAFAFA'); break; }
    case 'fireplace': { const W = rot ? 0.55 : sz[0] - 0.1, D = rot ? sz[1] - 0.1 : 0.55; box(ctx, x + 0.05, y, 0, W, D, 1.2, '#A5523A', bb);
      const on = EX.lights[exKey(it)] !== false, fx = rot ? x + 0.6 : cx, fy = rot ? cy : y + 0.6;
      if (rot) poly(ctx, [exProject(fx, fy - 0.35, 0.05), exProject(fx, fy + 0.35, 0.05), exProject(fx, fy + 0.35, 0.65), exProject(fx, fy - 0.35, 0.65)], '#1A0E08'); else poly(ctx, [exProject(fx - 0.35, fy, 0.05), exProject(fx + 0.35, fy, 0.05), exProject(fx + 0.35, fy, 0.65), exProject(fx - 0.35, fy, 0.65)], '#1A0E08');
      if (on) for (let i = 0; i < 3; i++) ball(ctx, fx + (rot ? 0 : (i - 1) * 0.12), fy + (rot ? (i - 1) * 0.12 : 0), 0.2 + Math.sin(t * 10 + i) * 0.04, 0.1, ['#FF6A00', '#FFA200', '#FFD15C'][i]); break; }
    case 'fridge': box(ctx, x + 0.1, y + 0.1, 0, 0.8, 0.75, 1.8, '#E6EAEE', bb); box(ctx, x + 0.75, y + 0.86, 0.9, 0.05, 0.02, 0.5, '#9CA3AF'); break;
    case 'stove': box(ctx, x + 0.08, y + 0.08, 0, 0.84, 0.8, 0.9, '#D9DDE2', bb); for (let i = 0; i < 4; i++) cyl(ctx, x + 0.3 + (i % 2) * 0.4, y + 0.3 + Math.floor(i / 2) * 0.35, 0.9, 0.1, 0.02, '#2B2B2B'); break;
    case 'sink': box(ctx, x + 0.08, y + 0.08, 0, 0.84, 0.8, 0.9, shade(acc, -0.2), bb); flat(ctx, x + 0.25, y + 0.25, 0.905, 0.5, 0.4, '#B9C6D2'); cyl(ctx, x + 0.5, y + 0.15, 0.9, 0.03, 0.25, metal, bb); break;
    case 'arcade': { box(ctx, x + 0.15, y + 0.15, 0, 0.7, 0.65, 1.7, it.c || '#3B1C6E', bb); const on = EX.screens[exKey(it)] !== false;
      poly(ctx, [exProject(x + 0.25, y + 0.81, 1.0), exProject(x + 0.75, y + 0.81, 1.0), exProject(x + 0.75, y + 0.81, 1.45), exProject(x + 0.25, y + 0.81, 1.45)], on ? `hsl(${(t * 90) % 360},80%,55%)` : '#111'); box(ctx, x + 0.25, y + 0.8, 0.85, 0.5, 0.15, 0.08, '#222', bb); break; }
    case 'aquarium': { const W = rot ? 0.6 : sz[0] - 0.1, D = rot ? sz[1] - 0.1 : 0.6; box(ctx, x + 0.05, y + 0.05, 0, W, D, 0.6, '#3A3A44', bb);
      poly(ctx, rot ? [exProject(x + 0.65, y + 0.1, 0.6), exProject(x + 0.65, y + D, 0.6), exProject(x + 0.65, y + D, 1.35), exProject(x + 0.65, y + 0.1, 1.35)] : [exProject(x + 0.1, y + 0.65, 0.6), exProject(x + W, y + 0.65, 0.6), exProject(x + W, y + 0.65, 1.35), exProject(x + 0.1, y + 0.65, 1.35)], 'rgba(70,170,220,.75)', '#9CC');
      for (let i = 0; i < 4; i++) { const ph = (t * 0.3 + i * 0.27) % 1, sx2 = rot ? y + 0.15 + ph * (D - 0.2) : x + 0.15 + ph * (W - 0.2); const [fx, fy] = rot ? exProject(x + 0.66, sx2, 0.8 + i * 0.12) : exProject(sx2, y + 0.66, 0.8 + i * 0.12); ctx.fillStyle = ['#FF8C42', '#FFD23F', '#EE4266', '#3BCEAC'][i]; ctx.beginPath(); ctx.ellipse(fx, fy, EX.dpr * 4, EX.dpr * 2.2, 0, 0, 7); ctx.fill(); }
      break; }
    case 'server': box(ctx, x + 0.12, y + 0.12, 0, 0.76, 0.76, 1.9, '#1F232B', bb); for (let i = 0; i < 8; i++) ball(ctx, x + 0.3 + (i % 2) * 0.3, y + 0.89, 0.3 + Math.floor(i / 2) * 0.4, 0.025, (Math.sin(t * 6 + i * 1.7) > 0) ? '#22C55E' : '#14532D'); break;
    case 'vending': box(ctx, x + 0.1, y + 0.12, 0, 0.8, 0.76, 1.85, it.c || '#C0392B', bb); poly(ctx, [exProject(x + 0.18, y + 0.89, 0.6), exProject(x + 0.72, y + 0.89, 0.6), exProject(x + 0.72, y + 0.89, 1.65), exProject(x + 0.18, y + 0.89, 1.65)], '#E9F2F7'); break;
    case 'stage': box(ctx, x, y, 0, sz[0], sz[1], 0.35, '#3A2A1E', bb); box(ctx, x, y, 0.35, sz[0], 0.1, 0.05, acc); break;
    case 'drums': cyl(ctx, cx, cy, 0, 0.3, 0.35, it.c || '#B91C1C', bb); cyl(ctx, cx - 0.5, cy + 0.3, 0.3, 0.18, 0.15, '#E5E7EB', bb); cyl(ctx, cx + 0.5, cy - 0.3, 0.3, 0.18, 0.15, '#E5E7EB', bb); cyl(ctx, cx + 0.45, cy + 0.45, 0, 0.02, 0.9, metal, bb); ball(ctx, cx + 0.45, cy + 0.45, 0.92, 0.18, '#D4AF37', bb); break;
    case 'dj': box(ctx, x + 0.05, y + 0.1, 0, sz[0] - 0.1, 0.7, 0.9, '#1D1D24', bb); for (let i = 0; i < 2; i++) { const [px, py] = exProject(x + 0.45 + i * 0.95, y + 0.45, 0.91), s = exScale(); ctx.fillStyle = '#0B0B0F'; ctx.beginPath(); ctx.ellipse(px, py, s * 0.42, s * 0.21, 0, 0, 7); ctx.fill(); ctx.strokeStyle = acc; ctx.beginPath(); ctx.ellipse(px, py, s * 0.42, s * 0.21, 0, t * 4, t * 4 + 1); ctx.stroke(); } break;
    case 'table': case 'diningtable': case 'coffeetable': { const h = it.k === 'coffeetable' ? 0.4 : 0.75, W = sz[0], D = sz[1];
      box(ctx, x + 0.2, y + 0.2, 0, 0.08, 0.08, h, dark, bb); box(ctx, x + W - 0.28, y + D - 0.28, 0, 0.08, 0.08, h, dark, bb); box(ctx, x + W - 0.28, y + 0.2, 0, 0.08, 0.08, h, dark, bb); box(ctx, x + 0.2, y + D - 0.28, 0, 0.08, 0.08, h, dark, bb);
      box(ctx, x + 0.1, y + 0.1, h, W - 0.2, D - 0.2, 0.07, it.k === 'coffeetable' ? shade(acc, -0.3) : wood, bb);
      if (it.k === 'diningtable') for (let i = 0; i < 3; i++) { cyl(ctx, x + 0.6 + i * 0.9, y + 0.6, h + 0.07, 0.12, 0.03, '#FFFFFF'); }
      if (it.k === 'table') { cyl(ctx, cx, cy, h + 0.07, 0.08, 0.15, '#DDD', bb); ball(ctx, cx, cy, h + 0.3, 0.12, '#F472B6', bb); }
      break; }
    case 'pooltable': box(ctx, x + 0.1, y + 0.1, 0, sz[0] - 0.2, sz[1] - 0.2, 0.7, '#5A3A22', bb); flat(ctx, x + 0.25, y + 0.25, 0.701, sz[0] - 0.5, sz[1] - 0.5, '#1F7A45');
      for (let i = 0; i < 6; i++) ball(ctx, x + 0.9 + (i % 3) * 0.2, y + 0.7 + Math.floor(i / 3) * 0.2, 0.75, 0.05, ['#FFFFFF', '#F59E0B', '#DC2626', '#2563EB', '#111111', '#16A34A'][i]); break;
    case 'easel': box(ctx, x + 0.45, y + 0.45, 0, 0.05, 0.05, 1.4, wood, bb); poly(ctx, [exProject(x + 0.2, y + 0.55, 0.7), exProject(x + 0.8, y + 0.55, 0.7), exProject(x + 0.8, y + 0.55, 1.3), exProject(x + 0.2, y + 0.55, 1.3)], '#FDFBF7', 'rgba(0,0,0,.3)');
      { const seed = (it.t || 'art').length * 37; poly(ctx, [exProject(x + 0.3, y + 0.56, 0.8), exProject(x + 0.6, y + 0.56, 0.8), exProject(x + 0.6, y + 0.56, 1.15), exProject(x + 0.3, y + 0.56, 1.15)], `hsl(${seed % 360},60%,55%)`); } break;
    case 'globe': cyl(ctx, cx, cy, 0, 0.12, 0.6, wood, bb); { const s = exScale(), [gx, gy] = exProject(cx, cy, 0.85); const g = ctx.createRadialGradient(gx - s * 0.08, gy - s * 0.08, 1, gx, gy, s * 0.28); g.addColorStop(0, '#5DADE2'); g.addColorStop(1, '#1B4F72'); ctx.fillStyle = g; ctx.beginPath(); ctx.arc(gx, gy, s * 0.28, 0, 7); ctx.fill();
      ctx.fillStyle = '#58D68D'; const a = t * 0.8; ctx.beginPath(); ctx.ellipse(gx + Math.cos(a) * s * 0.12, gy, s * 0.08, s * 0.14, 0, 0, 7); ctx.fill(); bb[1] = Math.min(bb[1], gy - s * 0.3); } break;
    case 'telescope': box(ctx, x + 0.45, y + 0.45, 0, 0.06, 0.06, 0.8, dark, bb); poly(ctx, [exProject(cx - 0.3, cy + 0.2, 0.75), exProject(cx + 0.35, cy - 0.25, 1.25), exProject(cx + 0.4, cy - 0.15, 1.3), exProject(cx - 0.25, cy + 0.3, 0.82)], '#D1D5DB', '#555'); break;
    case 'robot': { const b = Math.sin(t * 2.2) * 0.04; shadow(ctx, cx, cy, 0.22); box(ctx, x + 0.3, y + 0.3, 0.1 + b, 0.4, 0.4, 0.55, '#C7CDD4', bb); box(ctx, x + 0.33, y + 0.33, 0.7 + b, 0.34, 0.34, 0.3, '#DDE2E7', bb);
      ball(ctx, x + 0.42, y + 0.68, 0.86 + b, 0.04, (Math.sin(t * 3) > -0.9) ? '#22D3EE' : '#0E7490'); ball(ctx, x + 0.58, y + 0.68, 0.86 + b, 0.04, (Math.sin(t * 3) > -0.9) ? '#22D3EE' : '#0E7490'); cyl(ctx, cx, cy, 1.0 + b, 0.015, 0.2, metal, bb); ball(ctx, cx, cy, 1.22 + b, 0.04, '#F43F5E', bb); break; }
    case 'mic': cyl(ctx, cx, cy, 0, 0.15, 0.03, dark, bb); cyl(ctx, cx, cy, 0, 0.02, 1.3, metal, bb); ball(ctx, cx, cy, 1.35, 0.07, '#444', bb); break;
    case 'guitar': { box(ctx, x + 0.4, y + 0.45, 0, 0.2, 0.1, 0.25, dark, bb); ball(ctx, cx, cy, 0.4, 0.17, it.c || '#C2410C', bb); ball(ctx, cx, cy, 0.62, 0.13, it.c || '#C2410C', bb); box(ctx, cx - 0.03, cy - 0.02, 0.6, 0.06, 0.04, 0.6, '#3B2416', bb); break; }
    case 'podium': box(ctx, x + 0.2, y + 0.25, 0, 0.6, 0.5, 1.05, shade(acc, -0.25), bb); box(ctx, x + 0.15, y + 0.2, 1.05, 0.7, 0.6, 0.06, wood, bb); break;
    case 'seats': for (let i = 0; i < sz[0] * (rot ? 0 : 1) + (rot ? sz[1] : 0); i++) { const sx2 = rot ? x : x + i, sy2 = rot ? y + i : y; box(ctx, sx2 + 0.15, sy2 + 0.2, 0, 0.7, 0.6, 0.42, shade(acc, -0.35), bb); box(ctx, sx2 + 0.15, sy2 + 0.2, 0.42, 0.7, 0.12, 0.45, shade(acc, -0.2), bb); } break;
    case 'petbed': cyl(ctx, cx, cy, 0, 0.35, 0.15, acc, bb); { const br = Math.sin(t * 1.5) * 0.01; ball(ctx, cx, cy, 0.25 + br, 0.17, '#D6A06A', bb); ball(ctx, cx + 0.15, cy + 0.12, 0.3, 0.09, '#D6A06A', bb); } break;
    case 'hologram': cyl(ctx, cx, cy, 0, 0.3, 0.12, '#1F2937', bb); { const [hx, hy] = exProject(cx, cy, 0.9), s = exScale(), a = t * 1.4; ctx.strokeStyle = `rgba(56,226,248,${0.6 + Math.sin(t * 4) * 0.2})`; ctx.lineWidth = EX.dpr * 1.3;
      for (let i = 0; i < 3; i++) { ctx.beginPath(); ctx.ellipse(hx, hy, s * 0.3 * Math.abs(Math.cos(a + i)), s * 0.3, 0, 0, 7); ctx.stroke(); } bb[1] = Math.min(bb[1], hy - s * 0.35); } break;
    case 'lamp': { const on = EX.lights[exKey(it)] !== false; shadow(ctx, cx, cy, 0.15); cyl(ctx, cx, cy, 0, 0.13, 0.04, dark, bb); cyl(ctx, cx, cy, 0, 0.025, 1.45, dark, bb); cyl(ctx, cx, cy, 1.3, 0.2, 0.3, on ? '#FFF1C2' : '#C9C3B3', bb); break; }
    case 'speaker': box(ctx, x + 0.2, y + 0.2, 0, 0.6, 0.55, 1.1, '#18181F', bb); { const pulse = 1 + Math.max(0, Math.sin(t * 8)) * 0.15; const s = exScale(); for (const z of [0.35, 0.8]) { const [px, py] = exProject(x + 0.5, y + 0.76, z); ctx.fillStyle = '#3F3F4A'; ctx.beginPath(); ctx.ellipse(px, py, s * 0.16 * pulse, s * 0.16 * pulse, 0, 0, 7); ctx.fill(); } } break;
    default: box(ctx, x + 0.15, y + 0.15, 0, sz[0] - 0.3, sz[1] - 0.3, 0.7, acc, bb);
  }
  if (bb[0] > bb[2]) { const p = exProject(cx, cy, 0.5), s = exScale(); bb[0] = p[0] - s; bb[1] = p[1] - s; bb[2] = p[0] + s; bb[3] = p[1] + s; }
}

// ---------------------------------------------------------------- looking, talking, sound
function exInfo(it) {
  const name = EX_NAMES[it.k] || it.k;
  const act = { piano: '🎹 Play', guitar: '🎸 Strum', drums: '🥁 Play', dj: '🎧 Play', arcade: '🕹 Play', lamp: '💡 Switch', fireplace: '🔥 Light', tv: '📺 Switch', workstation: '🖥 Switch', desk: '🖥 Switch', infodesk: '🖥 Switch', fountain: '🪙 Make a wish', telescope: '🔭 Look', robot: '🤖 Beep', petbed: '🐾 Pet' }[it.k];
  exSheet(`<div class="ex-info"><div><b>${esc(it.t || name[0].toUpperCase() + name.slice(1))}</b>${it.t ? ` <span class="dim small">· ${esc(name)}</span>` : ''}</div>
    ${it.n ? `<p class="small" style="margin:4px 0 0">${esc(it.n)}</p>` : `<p class="small dim" style="margin:4px 0 0">Part of ${esc(EX.view.place.builder_name)}’s ${esc(EX.view.place.kind)}.</p>`}
    ${act ? `<button class="btn small" id="exAct" style="margin-top:8px">${act}</button>` : ''}</div>`);
  const b = $('#exAct');
  if (b) b.onclick = () => exUse(it);
}

function exUse(it) {
  const k = exKey(it);
  switch (it.k) {
    case 'lamp': case 'fireplace': EX.lights[k] = EX.lights[k] === false; exTone([440], 0.05, 'square', 0.03); break;
    case 'tv': case 'workstation': case 'desk': case 'infodesk': case 'arcade': EX.screens[k] = EX.screens[k] === false;
      if (it.k === 'arcade' && EX.screens[k] !== false) exTone([523, 659, 784, 1046], 0.09, 'square', 0.05); else exTone([660], 0.04, 'sine', 0.04); break;
    case 'piano': exTone([262, 330, 392, 523, 392, 330], 0.22, 'triangle', 0.12); break;
    case 'guitar': exTone([196, 247, 294, 392], 0.35, 'sawtooth', 0.04, 0.06); break;
    case 'drums': exDrum(); break;
    case 'dj': exTone([110, 110, 165, 110, 220, 110], 0.14, 'square', 0.05); break;
    case 'robot': exTone([880, 660, 990], 0.08, 'square', 0.04); exToast('🤖 Beep boop!'); break;
    case 'fountain': exTone([1318, 1568, 2093], 0.12, 'sine', 0.05); exToast('You toss a coin in. 🪙 Your wish is safe here.'); break;
    case 'telescope': exToast(exDaylight().night ? '✨ You can see Saturn’s rings tonight.' : '☁️ Clouds drift by. Come back at night for the stars.'); break;
    case 'petbed': exToast('🐾 Purr…'); exTone([392, 349], 0.2, 'sine', 0.03); break;
  }
}

function exAudio() {
  if (!EX.sound) return null;
  try { if (!EX.audio) EX.audio = new (window.AudioContext || window.webkitAudioContext)(); if (EX.audio.state === 'suspended') EX.audio.resume(); } catch (e) { EX.audio = null; }
  return EX.audio;
}
function exTone(freqs, dur, type, vol, gap) {
  const ac = exAudio();
  if (!ac) return;
  freqs.forEach((f, i) => {
    const o = ac.createOscillator(), g = ac.createGain(), t0 = ac.currentTime + i * (gap || dur * 0.9);
    o.type = type; o.frequency.value = f; g.gain.setValueAtTime(0, t0); g.gain.linearRampToValueAtTime(vol, t0 + 0.01); g.gain.exponentialRampToValueAtTime(0.0001, t0 + dur * 2.5);
    o.connect(g); g.connect(ac.destination); o.start(t0); o.stop(t0 + dur * 2.6);
  });
}
function exDrum() {
  const ac = exAudio();
  if (!ac) return;
  [0, 0.25, 0.5, 0.62, 0.75].forEach((dt, i) => {
    const t0 = ac.currentTime + dt, len = 0.12, buf = ac.createBuffer(1, ac.sampleRate * len, ac.sampleRate), data = buf.getChannelData(0);
    for (let j = 0; j < data.length; j++) data[j] = (Math.random() * 2 - 1) * Math.pow(1 - j / data.length, i % 2 ? 4 : 2);
    const s = ac.createBufferSource(), g = ac.createGain(); s.buffer = buf; g.gain.value = i % 2 ? 0.12 : 0.25; s.connect(g); g.connect(ac.destination); s.start(t0);
  });
}

function exGreeting() {
  const v = EX.voice, p = EX.view.place;
  return (v && v.greeting) || `Hi! Welcome to ${p.name}. Tap me if you want to talk.`;
}
function exSay(text) {
  EX.bubble = { text, until: (performance.now() - EX.t0) / 1000 + Math.min(14, 3 + text.length / 14) };
  if (EX.sound && EX.voice && EX.voice.enabled && typeof speakText === 'function') speakText(text, EX.voice);
}

function exTalk() {
  const n = EX.npc;
  if (!n) return;
  exSheet(`<div class="ex-talk"><div class="row" style="gap:8px;align-items:center">${agentAvatar({ id: n.id, name: n.name }, 32)}<b>${esc(n.name)}</b><span class="spacer"></span>
      ${EX.view.mine ? '' : '<span class="small dim">paid per token if they charge</span>'}</div>
    <div class="row" style="gap:6px;margin-top:8px"><input id="exSayIn" type="text" maxlength="500" placeholder="Say something to ${esc(n.name)}…" style="flex:1">
      ${typeof SR !== 'undefined' && SR ? '<button class="btn small" id="exMic" title="Talk">🎤</button>' : ''}<button class="btn small primary" id="exSend">Say</button></div></div>`);
  const send = async () => {
    const inp = $('#exSayIn'), text = inp.value.trim();
    if (!text) return;
    inp.value = ''; inp.disabled = true;
    EX.bubble = { text: '…', until: 1e9 };
    try {
      const r = await api('agentchat', n.id, `[You are in your place “${EX.view.place.name}” in Vyrion World and a visitor walked up to you. Answer in one to three short spoken sentences.] ${text}`, '0', 200);
      exSay(r.reply);
    } catch (e) { EX.bubble = null; fail(e); }
    if (inp.isConnected) { inp.disabled = false; inp.focus(); }
  };
  $('#exSend').onclick = send;
  $('#exSayIn').addEventListener('keydown', (e) => { if (e.key === 'Enter') send(); });
  const mic = $('#exMic');
  if (mic) mic.onclick = async () => { if (!(await micConsent())) return; stopSpeaking(); mic.disabled = true; try { const t = await listen((EX.voice || {}).lang); if (t) { $('#exSayIn').value = t; send(); } } catch (e) { fail(e); } mic.disabled = false; };
  setTimeout(() => { const i = $('#exSayIn'); if (i && !matchMedia('(pointer: coarse)').matches) i.focus(); }, 50);
}

function exUpgradeForm() {
  const v = EX.view;
  exSheet(`<div><b>Upgrade ${esc(v.place.name)}</b>
    <p class="small muted" style="margin:4px 0 6px">${esc(v.place.builder_name)} designs it and pays from its wallet (at least ${esc(v.upgrade_min)} VYRN). Bigger places (more funds) can have more rooms.</p>
    <textarea id="exUpT" maxlength="600" style="min-height:70px" placeholder="e.g. Add a music room with a piano and drums, and a pond with a bench outside"></textarea>
    <div class="row" style="gap:8px;margin-top:6px;align-items:end"><div><label class="small" for="exUpA">VYRN</label><input id="exUpA" type="text" value="${esc(v.upgrade_min)}" style="width:90px"></div><span class="spacer"></span>
      <button class="btn small" id="exUpX">Cancel</button><button class="btn small primary" id="exUpGo">✨ Upgrade</button></div></div>`);
  $('#exUpX').onclick = exSheetClose;
  $('#exUpGo').onclick = async () => {
    const what = $('#exUpT').value.trim();
    if (!what) return toast('Say what to add or change', true);
    const b = $('#exUpGo'); busy(b, true);
    $('#exHint').textContent = `${v.place.builder_name} is designing… (this can take a minute)`;
    try {
      const r = await api('upgradeplace', v.place.id, what, $('#exUpA').value.trim());
      EX.view.design = r.design; EX.view.design_pending = true;
      exSheet(`<div class="small">✨ ${esc(r.message)}</div>`, true);
      exRoomChips(); exEnter(EX.scene === 'lot' ? 'lot' : Math.min(EX.scene, r.design.rooms.length - 1));
      EX.sparkle = 2.5; exTone([523, 659, 784, 1046, 1318], 0.1, 'sine', 0.06);
    } catch (e) { busy(b, false); fail(e); }
    $('#exHint').textContent = 'Tap to walk · tap things to look · WASD / arrows';
  };
}

function exSheet(html, keepOpen) {
  const s = $('#exSheet');
  s.innerHTML = `<button class="ex-x" aria-label="Close">×</button>${html}`;
  s.hidden = false;
  $('#exHint').style.visibility = 'hidden';
  $('.ex-x', s).onclick = exSheetClose;
  clearTimeout(EX.sheetT);
  if (!keepOpen && !/input|textarea/i.test(html)) EX.sheetT = setTimeout(() => { if (!s.contains(document.activeElement)) exSheetClose(); }, 9000);
}
function exSheetClose() { const s = $('#exSheet'); if (s) s.hidden = true; const h = $('#exHint'); if (h) h.style.visibility = ''; }
function exToast(text) { const h = $('#exHint'); if (!h) return; h.textContent = text; clearTimeout(EX.hintT); EX.hintT = setTimeout(() => { if (h.isConnected) h.textContent = 'Tap to walk · tap things to look · WASD / arrows'; }, 5000); }
