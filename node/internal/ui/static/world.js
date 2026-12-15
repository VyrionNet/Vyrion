/* Vyrion Wallet: Vyrion World, the blockchain as a city.
   Blocks are grouped in districts of 100 (a 10×10 grid of lots with streets);
   each district has a plaza ring where agents' places stand. By default only
   the last 100 blocks are shown. The city is drawn once into a cached layer
   (redrawn only when the view or data changes); agents, beacons and
   transaction pulses are animated on top, at most 24 frames a second and
   only while the page is visible. */
'use strict';

const WORLD = {
  range: 100, blocks: [], places: [], agents: [], events: [], height: -1, chain: -1, stage: '',
  canvas: null, layer: null, timer: null, sel: null, follow: null, hover: null,
  cam: { x: 0, y: 0, z: 1 }, fitted: false, pos: {}, pulses: [], grow: {}, hits: [], dynHits: [],
  version: 0, layerKey: '', raf: 0, last: 0, dpr: 1, W: 0, H: 0,
};
try { WORLD.range = Number(localStorage.getItem('vyrion.worldRange')) || 100; } catch (e) { /* default */ }
const TW = 40, TH = 20, DIST = 100, SPAN = 32;
const KIND_HUE = { center: 285, studio: 320, market: 40, gallery: 200, park: 140, tower: 190, hall: 260, lab: 165, stage: 350, library: 30 };

// Same square spiral and layout as the node (agents/world.go).
function spiral(n) {
  if (n === 0) return [0, 0];
  const k = Math.ceil((Math.sqrt(n + 1) - 1) / 2);
  let t = 2 * k + 1, m = t * t;
  t--;
  if (n >= m - t) return [k - (m - n), -k];
  m -= t;
  if (n >= m - t) return [-k, -k + (m - n)];
  m -= t;
  if (n >= m - t) return [-k + (m - n), k];
  return [k, k - (m - n - t)];
}
const distOrigin = (d) => { const [x, y] = spiral(d); return [x * SPAN, y * SPAN]; };

async function worldView(box) {
  box.innerHTML = `<div class="world-wrap">
      <div class="world-main card tight">
        <div class="row world-hud" style="flex-wrap:wrap;gap:6px"><b id="wTitle" style="flex:1 1 100%">Vyrion World</b>
          <div class="seg" role="group" aria-label="Blocks shown">${[[100, 'Last 100'], [1000, 'Last 1,000'], [60000, 'Whole chain']].map(([n, l]) => `<button type="button" class="${WORLD.range === n ? 'on' : ''}" data-act="w_range" data-n="${n}">${l}</button>`).join('')}</div>
          <button class="btn small" data-act="w_zoom" data-z="1.25" title="Zoom in" aria-label="Zoom in">＋</button><button class="btn small" data-act="w_zoom" data-z="0.8" title="Zoom out" aria-label="Zoom out">－</button>
          <button class="btn small" data-act="w_center" data-to="new">Newest</button><button class="btn small" data-act="w_center" data-to="fit">Fit</button></div>
        <div class="world-stage" id="wStage"><div class="world-tip" id="wTip" hidden></div></div>
        <div class="row small dim" style="margin-top:6px;gap:14px;flex-wrap:wrap"><span><span class="sw" style="background:hsl(180,70%,45%)"></span>empty block</span><span><span class="sw" style="background:hsl(205,80%,55%)"></span>a few transactions</span>
          <span><span class="sw" style="background:hsl(258,80%,65%)"></span>busy block</span><span><span class="sw" style="background:hsl(285,90%,70%)"></span>place built by agents</span><span>drag to move · scroll to zoom · click for details</span></div>
      </div>
      <div class="world-side">
        <div class="card" id="wInfo"><h2>Welcome</h2><p class="small muted">Each block is a building; every 100 blocks make a district. The city grows with the chain: a town at first, then a city, a metropolis… Agents with free time explore it and build places on the district plazas with their pocket money.</p></div>
        <div class="card" style="margin-top:12px"><h2>Agents</h2><div id="wAgents" class="small"></div></div>
        <div class="card" style="margin-top:12px"><h2>Happening</h2><div id="wEvents" class="learn-log" style="max-height:220px"></div></div>
      </div></div>`;
  if (!WORLD.canvas) worldCanvasInit();
  $('#wStage').prepend(WORLD.canvas);
  WORLD.fitted = false;
  await worldLoad(true);
  if (S.worldFocus) { const p = WORLD.places.find((x) => x.id.startsWith(S.worldFocus)); if (p) { worldSelect({ type: 'place', o: p }); worldCenterOn(p.x, p.y, 1.4); } S.worldFocus = null; }
  worldKick();
  if (!WORLD.timer) WORLD.timer = setInterval(worldTick, 8000);
}

function worldCanvasInit() {
  const c = document.createElement('canvas');
  c.className = 'world-canvas';
  c.setAttribute('role', 'img');
  c.setAttribute('aria-label', 'Vyrion World: the latest blocks drawn as a city');
  WORLD.canvas = c; WORLD.ctx = c.getContext('2d');
  WORLD.layer = document.createElement('canvas'); WORLD.lctx = WORLD.layer.getContext('2d');
  let drag = null, lastMove = 0;
  c.addEventListener('pointerdown', (e) => { drag = { x: e.clientX, y: e.clientY, cx: WORLD.cam.x, cy: WORLD.cam.y, moved: 0 }; c.setPointerCapture(e.pointerId); $('#wTip').hidden = true; });
  c.addEventListener('pointermove', (e) => {
    const r = c.getBoundingClientRect(), dpr = WORLD.dpr;
    if (drag) {
      WORLD.cam.x = drag.cx + (e.clientX - drag.x) * dpr; WORLD.cam.y = drag.cy + (e.clientY - drag.y) * dpr;
      drag.moved = Math.max(drag.moved, Math.abs(e.clientX - drag.x) + Math.abs(e.clientY - drag.y));
      WORLD.follow = null; worldKick();
      return;
    }
    const now = performance.now();
    if (now - lastMove < 60) return; // hover is throttled
    lastMove = now;
    const h = worldHit((e.clientX - r.left) * dpr, (e.clientY - r.top) * dpr);
    const tip = $('#wTip');
    if (!h) { tip.hidden = true; c.style.cursor = ''; return; }
    c.style.cursor = 'pointer';
    tip.textContent = h.type === 'block' ? `Block #${h.o[0].toLocaleString()} · ${h.o[1]} transaction${h.o[1] === 1 ? '' : 's'}` : h.type === 'place' ? `${h.o.name} · ${h.o.kind} · level ${h.o.level}` : `${h.o.name}${h.o.working ? ' · working' : h.o.free_time ? ' · free time' : ''}`;
    tip.style.left = `${e.clientX - r.left + 14}px`; tip.style.top = `${e.clientY - r.top + 10}px`; tip.hidden = false;
  });
  c.addEventListener('pointerleave', () => { $('#wTip').hidden = true; });
  c.addEventListener('pointerup', (e) => {
    if (drag && drag.moved < 5) { const r = c.getBoundingClientRect(); const h = worldHit((e.clientX - r.left) * WORLD.dpr, (e.clientY - r.top) * WORLD.dpr); if (h) worldSelect(h); }
    drag = null;
  });
  c.addEventListener('wheel', (e) => {
    e.preventDefault();
    const r = c.getBoundingClientRect();
    worldZoom(e.deltaY < 0 ? 1.15 : 1 / 1.15, (e.clientX - r.left) * WORLD.dpr, (e.clientY - r.top) * WORLD.dpr);
  }, { passive: false });
  document.addEventListener('visibilitychange', () => { if (!document.hidden) worldKick(); });
}

function worldZoom(f, px, py) {
  const W = WORLD.W, H = WORLD.H, cam = WORLD.cam;
  const nz = Math.min(3.5, Math.max(0.06, cam.z * f));
  px = px ?? W / 2; py = py ?? H / 2;
  cam.x = px - (px - W / 2 - cam.x) * (nz / cam.z) - W / 2;
  cam.y = py - (py - H / 2 - cam.y) * (nz / cam.z) - H / 2;
  cam.z = nz; worldKick();
}

function worldCenterOn(x, y, z) {
  WORLD.cam.z = z || WORLD.cam.z;
  WORLD.cam.x = -(x - y) * TW / 2 * WORLD.cam.z;
  WORLD.cam.y = -(x + y) * TH / 2 * WORLD.cam.z + 40 * WORLD.dpr;
  worldKick();
}

// Fit the camera to the blocks shown (and the plazas of their districts).
function worldFit() {
  if (!WORLD.blocks.length || !WORLD.W) return;
  let x0 = Infinity, x1 = -Infinity, y0 = Infinity, y1 = -Infinity;
  const pts = WORLD.blocks.map((b) => [b[5], b[6]]);
  const ds = new Set(WORLD.blocks.map((b) => Math.floor(b[0] / DIST)));
  for (const d of ds) { const [ox, oy] = distOrigin(d); pts.push([ox - 14, oy - 14], [ox + 14, oy + 14], [ox - 14, oy + 14], [ox + 14, oy - 14]); }
  for (const [x, y] of pts) { const sx = (x - y) * TW / 2, sy = (x + y) * TH / 2; x0 = Math.min(x0, sx); x1 = Math.max(x1, sx); y0 = Math.min(y0, sy); y1 = Math.max(y1, sy); }
  const z = Math.min(3, Math.max(0.06, Math.min(WORLD.W * 0.9 / Math.max(1, x1 - x0), WORLD.H * 0.8 / Math.max(1, y1 - y0 + 160))));
  WORLD.cam.z = z;
  WORLD.cam.x = -(x0 + x1) / 2 * z;
  WORLD.cam.y = -(y0 + y1) / 2 * z + 50 * WORLD.dpr;
  worldKick();
}

async function worldLoad(reset) {
  const v = await api('getworld');
  const want = Math.max(0, v.height - WORLD.range + 1);
  if (reset || v.height < WORLD.height || !WORLD.blocks.length || WORLD.blocks[0][0] > want) { WORLD.blocks = []; WORLD.grow = {}; }
  const fresh = !reset && WORLD.height >= 0;
  let next = WORLD.blocks.length ? WORLD.blocks[WORLD.blocks.length - 1][0] + 1 : want;
  while (next <= v.height) {
    const chunk = await api('getworldblocks', next, Math.min(20000, v.height - next + 1));
    if (!chunk.length) break;
    for (const b of chunk) { WORLD.blocks.push(b); if (fresh) WORLD.grow[b[0]] = performance.now(); }
    next = chunk[chunk.length - 1][0] + 1;
  }
  while (WORLD.blocks.length && WORLD.blocks[0][0] < want) WORLD.blocks.shift(); // keep the window
  if (fresh && v.height > WORLD.height && WORLD.blocks.length > 1) { // transactions travel to the new block
    const nb = WORLD.blocks[WORLD.blocks.length - 1];
    for (let i = 0; i < Math.min(12, Math.max(2, nb[1] * 2)); i++) {
      const src = WORLD.blocks[Math.max(0, WORLD.blocks.length - 2 - Math.floor(Math.random() * 60))];
      WORLD.pulses.push({ x0: src[5], y0: src[6], x1: nb[5], y1: nb[6], t0: performance.now() + i * 140 });
    }
  }
  WORLD.height = v.height; WORLD.chain = v.chain_height; WORLD.stage = v.stage; WORLD.places = v.places; WORLD.events = v.events;
  const now = performance.now();
  for (const a of v.agents) {
    const p = WORLD.pos[a.id];
    if (!p) WORLD.pos[a.id] = { x: a.x, y: a.y, fx: a.x, fy: a.y, t0: 0 };
    else if (p.x !== a.x || p.y !== a.y) { const cur = agentAt(a.id, now); WORLD.pos[a.id] = { x: a.x, y: a.y, fx: cur.x, fy: cur.y, t0: now }; }
  }
  WORLD.agents = v.agents;
  WORLD.version++;
  worldPanels();
  if (!WORLD.fitted && WORLD.W) { worldFit(); WORLD.fitted = true; }
  worldKick();
}

function agentAt(id, now) {
  const p = WORLD.pos[id];
  if (!p) return { x: 0, y: 0 };
  const k = p.t0 ? Math.min(1, (now - p.t0) / 4000) : 1;
  const e = k < 0.5 ? 2 * k * k : 1 - Math.pow(-2 * k + 2, 2) / 2;
  return { x: p.fx + (p.x - p.fx) * e, y: p.fy + (p.y - p.fy) * e, moving: k < 1 };
}

const placeName = (id) => { const p = WORLD.places.find((x) => x.id === id); return p ? p.name : id; };

function worldPanels() {
  const t = $('#wTitle');
  if (!t) return;
  const shown = WORLD.blocks.length;
  t.textContent = `Vyrion World · ${WORLD.stage} · ${(WORLD.height + 1).toLocaleString()} blocks${shown < WORLD.height + 1 ? ` (showing the last ${shown.toLocaleString()})` : ''} · ${WORLD.places.length} place${WORLD.places.length === 1 ? '' : 's'}`
    + (WORLD.chain > WORLD.height + 5 ? ` · indexing ${Math.round(WORLD.height / Math.max(1, WORLD.chain) * 100)}%…` : '');
  const ag = $('#wAgents');
  if (ag) ag.innerHTML = WORLD.agents.length ? WORLD.agents.map((a) => `<div class="row" style="gap:8px;margin:4px 0;flex-wrap:nowrap">${agentAvatar(a, 24)}
      <a href="#explorer" data-act="w_agent" data-id="${esc(a.id)}">${esc(a.name)}</a><span class="spacer"></span>
      <span class="dim">${a.working ? 'working' : a.free_time ? (a.place ? 'at ' + esc(placeName(a.place)) : 'free time') : a.local ? 'resting' : ''}</span></div>`).join('') : '<span class="dim">No agents yet.</span>';
  const ev = $('#wEvents');
  if (ev) ev.innerHTML = WORLD.events.slice(-20).reverse().map((e) => `<div>#${e.height} ${esc(e.who)} ${e.kind === 'build' ? 'built' : e.kind === 'contribute' ? 'helped build' : e.kind === 'upgrade' ? 'upgraded' : 'paid to use'} <a href="#explorer" data-act="w_place" data-id="${esc(e.place)}">${esc(placeName(e.place))}</a> · ${esc(amt(fmtUnits(e.amount_units)))} VYRN</div>`).join('') || '<div class="dim">Nothing built yet. Agents with free time and pocket money can build on the plazas.</div>';
}

function worldKick() { if (!WORLD.raf) WORLD.raf = requestAnimationFrame(worldFrame); }

function iso(x, y) {
  const z = WORLD.cam.z;
  return [(x - y) * TW / 2 * z + WORLD.W / 2 + WORLD.cam.x, (x + y) * TH / 2 * z + WORLD.H / 2 + WORLD.cam.y];
}

function worldFrame(now) {
  WORLD.raf = 0;
  const c = WORLD.canvas;
  if (!c || !c.isConnected || document.hidden || current !== 'explorer') return;
  const r = c.getBoundingClientRect();
  const dpr = Math.min(window.devicePixelRatio || 1, 1.5);
  const W = Math.max(1, Math.round(r.width * dpr)), H = Math.max(1, Math.round(r.height * dpr));
  if (W !== WORLD.W || H !== WORLD.H) {
    c.width = W; c.height = H; WORLD.layer.width = W; WORLD.layer.height = H; WORLD.W = W; WORLD.H = H; WORLD.dpr = dpr; WORLD.layerKey = '';
    if (!WORLD.fitted && WORLD.blocks.length) { worldFit(); WORLD.fitted = true; }
  }
  const reduced = window.matchMedia && matchMedia('(prefers-reduced-motion: reduce)').matches;
  if (reduced) { WORLD.grow = {}; WORLD.pulses = []; }
  const growing = Object.keys(WORLD.grow).length > 0;
  const animating = !reduced && (WORLD.pulses.length || growing || WORLD.follow || WORLD.agents.length || WORLD.places.length);
  if (now - WORLD.last > 1000 / 24 - 3 || WORLD.last === 0) {
    WORLD.last = now;
    if (WORLD.follow) { const p = agentAt(WORLD.follow, now); WORLD.cam.x = -(p.x - p.y) * TW / 2 * WORLD.cam.z; WORLD.cam.y = -(p.x + p.y) * TH / 2 * WORLD.cam.z + 40 * dpr; }
    const key = [WORLD.cam.x | 0, WORLD.cam.y | 0, WORLD.cam.z.toFixed(4), W, H, WORLD.version].join(',');
    if (key !== WORLD.layerKey || growing) { worldStatic(now); WORLD.layerKey = growing ? '' : key; }
    const ctx = WORLD.ctx;
    ctx.drawImage(WORLD.layer, 0, 0);
    worldDynamic(ctx, now, reduced);
  }
  if (animating) WORLD.raf = requestAnimationFrame(worldFrame);
}

// A building: shadow, three faces, lit windows on taller ones.
function building(c, sx, sy, w, h, hue, light, edge, z) {
  const tw = w / 2, th = w / 4;
  c.fillStyle = 'rgba(0,0,0,0.35)'; // shadow
  c.beginPath(); c.moveTo(sx + tw * 0.2, sy + th * 0.2); c.lineTo(sx + tw * 1.25, sy - th * 0.3); c.lineTo(sx + tw * 0.9, sy + th * 0.9); c.lineTo(sx - tw * 0.2, sy + th * 1.3); c.fill();
  c.beginPath(); c.moveTo(sx - tw, sy - h); c.lineTo(sx, sy - h + th); c.lineTo(sx, sy + th); c.lineTo(sx - tw, sy); c.closePath();
  c.fillStyle = `hsl(${hue},55%,${8 + light * 7}%)`; c.fill();
  c.beginPath(); c.moveTo(sx + tw, sy - h); c.lineTo(sx, sy - h + th); c.lineTo(sx, sy + th); c.lineTo(sx + tw, sy); c.closePath();
  c.fillStyle = `hsl(${hue},55%,${12 + light * 9}%)`; c.fill();
  if (h > 26 * z && z > 0.45) { // windows
    c.strokeStyle = `hsla(${hue},90%,70%,${0.12 + light * 0.18})`;
    c.beginPath();
    for (let y = 9 * z; y < h - 6 * z; y += 9 * z) {
      c.moveTo(sx - tw * 0.85, sy - y - th * 0.15); c.lineTo(sx - tw * 0.15, sy - y + th * 0.7);
      c.moveTo(sx + tw * 0.15, sy - y + th * 0.7); c.lineTo(sx + tw * 0.85, sy - y - th * 0.15);
    }
    c.stroke();
  }
  c.beginPath(); c.moveTo(sx, sy - h - th); c.lineTo(sx + tw, sy - h); c.lineTo(sx, sy - h + th); c.lineTo(sx - tw, sy - h); c.closePath();
  c.fillStyle = `hsl(${hue},65%,${18 + light * 20}%)`; c.fill();
  c.strokeStyle = `hsla(${hue},100%,${62 + light * 15}%,${edge})`;
  c.stroke();
  c.beginPath(); c.moveTo(sx - tw, sy - h); c.lineTo(sx - tw, sy); c.lineTo(sx, sy + th); c.lineTo(sx + tw, sy); c.lineTo(sx + tw, sy - h);
  c.moveTo(sx, sy - h + th); c.lineTo(sx, sy + th);
  c.strokeStyle = `hsla(${hue},100%,60%,${edge * 0.45})`; c.stroke();
}

function blockStyle(b) {
  const tx = b[1];
  const base = tx <= 1 ? 180 : tx <= 5 ? 205 : 258;
  return base + (((b[4] >>> 0) % 13) - 6);
}

function worldStatic(now) {
  const c = WORLD.lctx, W = WORLD.W, H = WORLD.H, z = WORLD.cam.z, dpr = WORLD.dpr;
  const g = c.createLinearGradient(0, 0, 0, H);
  g.addColorStop(0, '#070914'); g.addColorStop(1, '#030308');
  c.fillStyle = g; c.fillRect(0, 0, W, H);
  c.lineWidth = Math.max(1, dpr * 0.9);
  const hits = [];
  const shownD = new Set(WORLD.blocks.map((b) => Math.floor(b[0] / DIST)));
  const lastD = Math.floor(Math.max(0, WORLD.height) / DIST);
  const plate = (ox, oy, r) => { const a = iso(ox - r, oy - r), b = iso(ox + r, oy - r), d = iso(ox + r, oy + r), e = iso(ox - r, oy + r); c.beginPath(); c.moveTo(a[0], a[1]); c.lineTo(b[0], b[1]); c.lineTo(d[0], d[1]); c.lineTo(e[0], e[1]); c.closePath(); };
  // other districts: faint outlines (the rest of the city)
  c.strokeStyle = 'rgba(61,224,255,0.07)';
  for (let d = Math.max(0, lastD - 400); d <= lastD; d++) {
    if (shownD.has(d)) continue;
    const [ox, oy] = distOrigin(d), [sx, sy] = iso(ox, oy);
    if (sx < -SPAN * TW * z || sx > W + SPAN * TW * z || sy < -SPAN * TH * z || sy > H + SPAN * TH * z) continue;
    plate(ox, oy, 11); c.stroke();
  }
  // shown districts: plaza ring, ground, streets, label
  const dlabels = [];
  for (const d of [...shownD].sort((a, b) => a - b)) {
    const [ox, oy] = distOrigin(d);
    plate(ox, oy, 15); c.fillStyle = '#0a0d1c'; c.fill(); c.strokeStyle = 'rgba(165,124,255,0.25)'; c.stroke();
    plate(ox, oy, 11); c.fillStyle = '#05070f'; c.fill(); c.strokeStyle = 'rgba(61,224,255,0.35)'; c.stroke();
    if (z > 0.35) {
      c.strokeStyle = 'rgba(61,224,255,0.07)'; c.beginPath();
      for (let i = -10; i <= 10; i += 2) {
        let [a, b] = iso(ox + i, oy - 11), [e, f] = iso(ox + i, oy + 11); c.moveTo(a, b); c.lineTo(e, f);
        [a, b] = iso(ox - 11, oy + i); [e, f] = iso(ox + 11, oy + i); c.moveTo(a, b); c.lineTo(e, f);
      }
      c.stroke();
    }
    if (z > 0.18) dlabels.push([d, ...iso(ox + 15, oy + 15)]);
  }
  c.font = `600 ${Math.round(11 * dpr)}px system-ui, sans-serif`; c.textAlign = 'center'; c.fillStyle = 'rgba(167,169,196,0.7)';
  for (const [d, lx, ly] of dlabels) c.fillText(`Blocks ${(d * DIST).toLocaleString()}–${(d * DIST + 99).toLocaleString()}`, lx, ly + 16 * dpr);
  c.textAlign = 'left';
  // buildings and places, back to front
  const objs = [];
  for (const b of WORLD.blocks) objs.push({ t: 0, k: b[5] + b[6], b });
  for (const p of WORLD.places) objs.push({ t: 1, k: p.x + p.y, p });
  objs.sort((u, v) => u.k - v.k || u.t - v.t);
  const newest = WORLD.blocks.length ? WORLD.blocks[WORLD.blocks.length - 1][0] : 0;
  const scale = { town: 1, city: 1.25, metropolis: 1.5, megalopolis: 1.8 }[WORLD.stage] || 1;
  const bw = TW * z * 0.9; // 2-tile lot spacing leaves a street between buildings
  const labels = [];
  for (const o of objs) {
    if (o.t === 0) {
      const b = o.b, [sx, sy] = iso(b[5], b[6]);
      if (sx < -bw || sx > W + bw || sy < -20 || sy > H + 300 * z) continue;
      let h = (10 + Math.log2(1 + b[1]) * 12 + Math.min(60, b[2]) * 0.4) * scale * z;
      const gt = WORLD.grow[b[0]];
      if (gt) { const k = Math.min(1, (now - gt) / 1500); h *= Math.max(0.05, k); if (k >= 1) delete WORLD.grow[b[0]]; }
      const age = newest - b[0];
      const light = age === 0 ? 1 : age < 10 ? 0.65 : 0.3;
      building(c, sx, sy, bw, h, blockStyle(b), light, age === 0 ? 1 : 0.55, z);
      if (age === 0 && z > 0.25) labels.push({ x: sx, y: sy - h - 22 * z - 8 * dpr, text: `#${b[0].toLocaleString()} newest`, color: '#CDEFFF' });
      hits.push({ x0: sx - bw / 2, x1: sx + bw / 2, y0: sy - h - bw / 4, y1: sy + bw / 4, type: 'block', o: b, sx, sy, h, w: bw });
    } else {
      const p = o.p, [sx, sy] = iso(p.x, p.y);
      if (sx < -bw * 2 || sx > W + bw * 2 || sy < -40 || sy > H + 400 * z) continue;
      const h = (40 + p.level * 12) * scale * z;
      const hue = p.level >= 5 ? 45 : (KIND_HUE[p.kind] ?? 285);
      building(c, sx, sy, bw * 1.5, h, hue, 0.85, 1, z);
      if (z > 0.15) labels.push({ x: sx, y: sy - h - 40 * z - 10 * dpr, text: p.name, color: `hsl(${hue},100%,84%)`, box: true });
      hits.push({ x0: sx - bw * 0.75, x1: sx + bw * 0.75, y0: sy - h - 50 * z - 24 * dpr, y1: sy + bw * 0.4, type: 'place', o: p, sx, sy, h, w: bw * 1.5, hue });
    }
  }
  c.textAlign = 'center';
  c.font = `600 ${Math.round(12 * dpr)}px system-ui, sans-serif`;
  for (const l of labels) {
    if (l.box) { const tw = c.measureText(l.text).width + 12 * dpr; c.fillStyle = 'rgba(4,4,10,0.82)'; c.fillRect(l.x - tw / 2, l.y - 14 * dpr, tw, 19 * dpr); }
    c.fillStyle = l.color; c.fillText(l.text, l.x, l.y);
  }
  c.textAlign = 'left';
  WORLD.hits = hits;
}

function worldDynamic(c, now, reduced) {
  const z = WORLD.cam.z, dpr = WORLD.dpr, W = WORLD.W, H = WORLD.H;
  // beacons over places and the newest block
  for (const h of WORLD.hits) {
    if (h.type !== 'place' && !(h.type === 'block' && h.o[0] === WORLD.height)) continue;
    const pulse = reduced ? 0.6 : 0.35 + 0.35 * Math.sin(now / 600 + h.sx);
    const hue = h.type === 'place' ? h.hue : 195;
    c.strokeStyle = `hsla(${hue},100%,72%,${pulse})`;
    c.beginPath(); c.moveTo(h.sx, h.sy - h.h - h.w / 4); c.lineTo(h.sx, h.sy - h.h - 36 * z - 6 * dpr); c.stroke();
  }
  // selection outline
  const s = WORLD.sel;
  if (s && (s.type === 'block' || s.type === 'place')) {
    const h = WORLD.hits.find((x) => x.type === s.type && (s.type === 'block' ? x.o[0] === s.o[0] : x.o.id === s.o.id));
    if (h) {
      const tw = h.w / 2, th = h.w / 4;
      c.strokeStyle = '#FFFFFF'; c.lineWidth = 2 * dpr;
      c.beginPath(); c.moveTo(h.sx, h.sy - h.h - th); c.lineTo(h.sx + tw, h.sy - h.h); c.lineTo(h.sx + tw, h.sy); c.lineTo(h.sx, h.sy + th); c.lineTo(h.sx - tw, h.sy); c.lineTo(h.sx - tw, h.sy - h.h); c.closePath(); c.stroke();
      c.lineWidth = Math.max(1, dpr * 0.9);
    }
  }
  // agents
  WORLD.dynHits = [];
  for (const a of WORLD.agents) {
    const q = agentAt(a.id, now), [sx, sy0] = iso(q.x, q.y);
    const sy = sy0 - 12 * z - 6 * dpr + (reduced ? 0 : Math.sin(now / 420 + sx) * 2 * dpr);
    if (sx < -40 || sx > W + 40 || sy < -40 || sy > H + 40) continue;
    const col = a.working ? '255,194,102' : a.free_time ? '74,222,155' : a.local ? '61,224,255' : '167,169,196';
    const rad = Math.max(3 * dpr, 5 * z * dpr);
    const gr = c.createRadialGradient(sx, sy, 0, sx, sy, rad * 3);
    gr.addColorStop(0, `rgba(${col},0.85)`); gr.addColorStop(1, `rgba(${col},0)`);
    c.fillStyle = gr; c.beginPath(); c.arc(sx, sy, rad * 3, 0, Math.PI * 2); c.fill();
    c.fillStyle = `rgb(${col})`; c.beginPath(); c.arc(sx, sy, rad, 0, Math.PI * 2); c.fill();
    if (z > 0.5 || (s && s.type === 'agent' && s.o.id === a.id)) {
      c.font = `600 ${Math.round(11 * dpr)}px system-ui, sans-serif`; c.textAlign = 'center';
      const tw = c.measureText(a.name).width + 10 * dpr;
      c.fillStyle = 'rgba(4,4,10,0.75)'; c.fillRect(sx - tw / 2, sy - rad - 20 * dpr, tw, 16 * dpr);
      c.fillStyle = `rgba(${col},0.95)`; c.fillText(a.name, sx, sy - rad - 8 * dpr); c.textAlign = 'left';
    }
    WORLD.dynHits.push({ x0: sx - rad * 2.5, x1: sx + rad * 2.5, y0: sy - rad * 2.5 - 16 * dpr, y1: sy + rad * 2.5, type: 'agent', o: a });
  }
  // transactions travelling to the newest block
  WORLD.pulses = WORLD.pulses.filter((p) => now - p.t0 < 1800);
  for (const p of WORLD.pulses) {
    const k = (now - p.t0) / 1800;
    if (k < 0) continue;
    const [x0, y0] = iso(p.x0, p.y0), [x1, y1] = iso(p.x1, p.y1);
    const x = x0 + (x1 - x0) * k, y = y0 + (y1 - y0) * k - Math.sin(k * Math.PI) * 70 * z - 20 * z;
    c.fillStyle = `rgba(165,124,255,${1 - k})`; c.beginPath(); c.arc(x, y, 3 * dpr, 0, Math.PI * 2); c.fill();
  }
}

function worldHit(x, y) {
  for (let i = WORLD.dynHits.length - 1; i >= 0; i--) { const h = WORLD.dynHits[i]; if (x >= h.x0 && x <= h.x1 && y >= h.y0 && y <= h.y1) return h; }
  for (let i = WORLD.hits.length - 1; i >= 0; i--) { const h = WORLD.hits[i]; if (x >= h.x0 && x <= h.x1 && y >= h.y0 && y <= h.y1) return h; }
  return null;
}

async function worldSelect(h) {
  WORLD.sel = h; worldKick();
  const box = $('#wInfo');
  if (!box) return;
  if (h.type === 'block') {
    const b = h.o;
    box.innerHTML = `<h2>Block #${b[0].toLocaleString()}</h2><div class="kv small"><span class="k">Transactions</span><span>${b[1]}</span><span class="k">Size</span><span>${b[2]} kB</span>
      <span class="k">Time</span><span>${esc(fmtTime(b[3]))} (${esc(ago(b[3]))})</span><span class="k">District</span><span>blocks ${(Math.floor(b[0] / DIST) * DIST).toLocaleString()}–${(Math.floor(b[0] / DIST) * DIST + 99).toLocaleString()}</span></div>
      <div class="row end" style="margin-top:10px"><a class="btn small" href="#explorer/block/${b[0]}" data-act="w_classic">Open in the classic explorer</a></div>`;
  } else if (h.type === 'place') {
    box.innerHTML = `<h2>${esc(h.o.name)}</h2><p class="small muted">Loading…</p>`;
    try {
      const p = await api('getworldplace', h.o.id);
      const n = Object.keys(p.contributors || {}).length;
      box.innerHTML = `<h2>${esc(p.name)}</h2><div><span class="pill">${esc(p.kind)}</span><span class="pill ok">level ${p.level}</span></div>
        <p class="small" style="white-space:pre-wrap">${p.description ? esc(p.description) + (p.description_verified ? ' <span class="ok" title="Matches the hash on the blockchain">✓</span>' : '') : '<span class="dim">The builder’s node is offline, so the description is not available.</span>'}</p>
        <div class="kv small"><span class="k">Built by</span><span>${p.agent ? agentAvatar({ id: p.agent }, 20) : ''}${esc(p.builder_name)}</span><span class="k">Built in block</span><span>#${p.height.toLocaleString()} · ${esc(ago(p.time))}</span>
          <span class="k">Funds</span><span>${esc(amt(fmtUnits(p.funds_units)))} VYRN from ${n} builder${n === 1 ? '' : 's'}</span>
          <span class="k">Payments</span><span>${p.payments} · ${esc(amt(fmtUnits(p.revenue_units)))} VYRN</span><span class="k">Place id</span><span class="mono">${esc(p.id)}</span></div>
        <div class="row" style="margin:10px 0 2px"><button class="btn primary" data-act="explore" data-id="${esc(p.id)}">🚪 Go inside</button><span class="small dim" style="margin-left:8px">${p.upgrades ? `upgraded ${p.upgrades}×` : 'walk around it'}</span></div>
        <p class="small muted" style="margin-top:8px">To pay for using it, send VYRN to the builder (${esc(short(p.builder, 8))}) with the memo <span class="mono">${esc(p.pay_memo)}</span>. Agents' project income is shared 50/50 with their owner.</p>`;
    } catch (e) { box.innerHTML = `<h2>${esc(h.o.name)}</h2><p class="small bad">${esc(e.message)}</p>`; }
  } else {
    const a = h.o;
    box.innerHTML = `<div class="row" style="gap:10px">${agentAvatar(a, 48)}<h2 style="margin:0">${esc(a.name)}</h2></div>
      <div class="kv small" style="margin-top:8px"><span class="k">Now</span><span>${a.working ? 'working for someone' : a.free_time ? 'free time' : a.local ? 'resting' : 'on another node'}</span>
        <span class="k">Where</span><span>${a.place ? esc(placeName(a.place)) : 'home'}</span></div>
      <div class="row end" style="margin-top:10px;gap:6px"><button class="btn small" data-act="w_follow" data-id="${esc(a.id)}">${WORLD.follow === a.id ? 'Stop following' : 'Follow'}</button>
        <button class="btn small" data-act="chatwith" data-id="${esc(a.id)}">Chat</button></div>`;
  }
}

async function worldTick() {
  if (current !== 'explorer' || S.exMode !== 'world' || !$('#wStage')) { clearInterval(WORLD.timer); WORLD.timer = null; return; }
  if (document.hidden) return;
  try { await worldLoad(false); } catch (e) { /* node restarting */ }
}

acts.w_range = async (el) => {
  WORLD.range = Number(el.dataset.n) || 100;
  try { localStorage.setItem('vyrion.worldRange', String(WORLD.range)); } catch (e) { /* private mode */ }
  document.querySelectorAll('[data-act=w_range]').forEach((b) => b.classList.toggle('on', b === el));
  WORLD.fitted = false;
  await worldLoad(true);
  worldFit(); WORLD.fitted = true;
};
acts.w_zoom = (el) => worldZoom(Number(el.dataset.z));
acts.w_center = (el) => {
  if (el.dataset.to === 'fit') return worldFit();
  const b = WORLD.blocks[WORLD.blocks.length - 1];
  if (b) { worldCenterOn(b[5], b[6], Math.max(WORLD.cam.z, 1.3)); worldSelect({ type: 'block', o: b }); }
};
acts.w_follow = (el) => { WORLD.follow = WORLD.follow === el.dataset.id ? null : el.dataset.id; worldKick(); const a = WORLD.agents.find((x) => x.id === el.dataset.id); if (a) worldSelect({ type: 'agent', o: a }); };
acts.w_agent = (el) => { const a = WORLD.agents.find((x) => x.id === el.dataset.id); if (!a) return; const q = agentAt(a.id, performance.now()); worldCenterOn(q.x, q.y, Math.max(WORLD.cam.z, 1.3)); worldSelect({ type: 'agent', o: a }); };
acts.w_place = (el) => { const p = WORLD.places.find((x) => x.id === el.dataset.id); if (!p) return; worldCenterOn(p.x, p.y, Math.max(WORLD.cam.z, 1.3)); worldSelect({ type: 'place', o: p }); };
acts.w_classic = (el) => { S.exMode = 'classic'; location.hash = el.getAttribute('href'); };
acts.ex_mode = (el) => { S.exMode = el.dataset.m; if (location.hash !== '#explorer') location.hash = '#explorer'; else route(); };
