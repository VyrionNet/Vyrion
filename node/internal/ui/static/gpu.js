/* Vyrion Wallet: built-in GPU miner panel and the live 3D matrix view.
   The matrix only shows real miner data from the node (nonces being scanned,
   best hashes per batch, kernel timings, tuning and block events). It draws
   on a plain 2D canvas, at most 30 frames a second, and stops whenever the
   page is hidden or you leave the Mining page, so it costs the GPU nothing
   that matters. Mining itself runs inside the node and continues when the
   wallet is closed. */
'use strict';

const GPU = { seq: 0, timer: null, devs: null, devErr: '', sel: null, view: null, last: null, busy: false };

const hex8 = (n) => (Number(n) >>> 0).toString(16).padStart(8, '0');
const GPUSTATE = { mining: ['ok', '● mining'], tuning: ['warn', 'tuning…'], selftest: ['warn', 'self-test…'], starting: ['warn', 'starting…'], waiting: ['warn', 'waiting'], error: ['bad', 'error'], stopped: ['', 'stopped'] };

function storeGet(k) { try { return localStorage.getItem(k); } catch (e) { return null; } }
function storeSet(k, v) { try { localStorage.setItem(k, v); } catch (e) { /* private mode */ } }

// ---------------------------------------------------------------- matrix view
class MatrixView {
  constructor() {
    this.canvas = document.createElement('canvas');
    this.canvas.className = 'gpu-canvas';
    this.canvas.setAttribute('role', 'img');
    this.canvas.setAttribute('aria-label', 'Live view of the GPU miner: nonces, hashes and events streaming in 3D');
    this.ctx = this.canvas.getContext('2d');
    this.queue = []; this.log = []; this.cols = [];
    this.enabled = storeGet('vyrion.gpuview') !== 'off';
    this.reduced = window.matchMedia && matchMedia('(prefers-reduced-motion: reduce)').matches;
    this.live = { mining: false, rate: 0, base: 0, threads: 1, devices: [], blocks: 0, best: 0, hw: 0 };
    this.flash = null; this.yaw = 0; this.t0 = performance.now(); this.lastDraw = 0; this.running = false;
    this.W = 0; this.H = 0;
    this.frame = this.frame.bind(this);
    document.addEventListener('visibilitychange', () => { if (!document.hidden && this.running) this.kick(); });
  }
  start() { this.running = true; this.kick(); }
  stop() { this.running = false; }
  kick() { if (!this.raf) this.raf = requestAnimationFrame(this.frame); }
  setEnabled(on) { this.enabled = on; storeSet('vyrion.gpuview', on ? 'on' : 'off'); if (on) this.kick(); else this.drawOff(); }

  resize() {
    const r = this.canvas.getBoundingClientRect();
    const dpr = Math.min(window.devicePixelRatio || 1, 1.5);
    const W = Math.max(1, Math.round(r.width * dpr)), H = Math.max(1, Math.round(r.height * dpr));
    if (W === this.W && H === this.H) return;
    this.W = W; this.H = H; this.dpr = dpr;
    this.canvas.width = W; this.canvas.height = H;
    const n = Math.round(Math.min(140, Math.max(36, r.width / 9)));
    this.cols = Array.from({ length: n }, () => this.newCol(true));
  }

  // ---- data in
  push(tok, kind) { this.queue.push({ s: String(tok), k: kind || 'data' }); if (this.queue.length > 500) this.queue.splice(0, this.queue.length - 400); }
  note(line, kind) { this.log.push({ s: line, k: kind || '', t: Date.now() }); if (this.log.length > 6) this.log.shift(); }
  feed(events) {
    for (const e of events) {
      const dev = e.dev >= 0 ? `GPU${e.dev}` : 'GPU';
      switch (e.kind) {
        case 'batch':
          this.push(hex8(e.nonce));
          if (e.hash) { this.push(e.hash.slice(0, 20), 'hash'); this.note(`${dev}  batch ${hex8(e.nonce)} +${e.count}  ${e.ms.toFixed(0)} ms  best ${e.hash.slice(0, 16)}…`); }
          this.push(`${e.count}@${Math.round(e.ms)}MS`, 'stat');
          break;
        case 'work': this.push(`WORK#${e.height}`, 'stat'); this.note(`${dev}  new work: block ${e.height}`); break;
        case 'block':
          this.push(`BLOCK#${e.height}`, 'block'); if (e.hash) this.push(e.hash.slice(0, 24), 'block');
          this.note(`${dev}  ★ BLOCK FOUND at height ${e.height}  ${e.hash ? e.hash.slice(0, 20) + '…' : ''}`, 'block');
          this.flash = { t: performance.now(), h: e.height };
          break;
        case 'tune': this.push('TUNE', 'tune'); this.note(`${dev}  ${e.msg}`, 'tune'); break;
        case 'selftest': this.push('SELFTEST:OK', 'tune'); this.note(`${dev}  ${e.msg}`, 'tune'); break;
        case 'hwerror': this.push('HWERR', 'bad'); this.note(`${dev}  ${e.msg}`, 'bad'); break;
        case 'reject': this.push('STALE', 'bad'); this.note(`${dev}  ${e.msg}`, 'bad'); break;
        case 'error': this.push('ERROR', 'bad'); this.note(`${dev}  ${e.msg}`, 'bad'); break;
        case 'wait': this.note(`${dev}  ${e.msg}`, 'tune'); break;
        case 'start': this.note(`${dev}  ${e.msg}`); break;
        case 'stop': this.note(e.msg); break;
      }
    }
  }
  setLive(info) {
    const ds = (info && info.devices) || [];
    const m = ds.filter((d) => d.state === 'mining');
    this.live = {
      mining: !!(info && info.running) && m.length > 0, rate: (info && info.hashrate) || 0, devices: ds,
      base: m.length ? m[0].nonce : 0, threads: m.length ? Math.max(1, m[0].threads) : 1,
      blocks: (info && info.blocks) || 0, best: Math.max(0, ...ds.map((d) => d.best_share_diff || 0)), hw: ds.reduce((a, d) => a + (d.hw_errors || 0), 0),
    };
  }

  // ---- columns
  nextToken() {
    if (this.queue.length) return this.queue.shift();
    if (this.live.mining) return { s: hex8(this.live.base + Math.floor(Math.random() * this.live.threads)), k: 'data' }; // a nonce in the batch being hashed
    return { s: Math.random() < 0.5 ? 'IDLE' : 'VYRN', k: 'idle' };
  }
  newCol(scatter) {
    const t = this.nextToken();
    return { x: (Math.random() * 2 - 1) * 1.6, z: 0.5 + Math.random() * 3.2, y: scatter ? Math.random() * 3 - 1.5 : -1.3 - Math.random() * 0.6, s: t.s, k: t.k, v: 0.6 + Math.random() * 0.8 };
  }

  frame(now) {
    this.raf = 0;
    if (!this.running || !this.canvas.isConnected) return;
    if (document.hidden) return; // resumes on visibilitychange
    if (!this.enabled) { this.drawOff(); return; }
    const minGap = this.reduced ? 1000 : 1000 / 30 - 4; // ~30 fps on 60 Hz screens
    if (now - this.lastDraw >= minGap) {
      const dt = Math.min(0.1, (now - (this.lastDraw || now)) / 1000);
      this.lastDraw = now;
      this.draw(this.reduced ? 0 : dt, now);
    }
    this.raf = requestAnimationFrame(this.frame);
  }

  drawOff() {
    this.resize();
    const c = this.ctx, W = this.W, H = this.H;
    c.fillStyle = '#05050B'; c.fillRect(0, 0, W, H);
    c.fillStyle = '#8E90AD'; c.font = `${Math.round(13 * this.dpr)}px ui-monospace, Consolas, monospace`;
    c.textAlign = 'center'; c.fillText('Live view is off', W / 2, H / 2); c.textAlign = 'left';
  }

  draw(dt, now) {
    this.resize();
    const c = this.ctx, W = this.W, H = this.H, dpr = this.dpr, L = this.live;
    // Speed follows the real hash rate (log scale).
    const pace = L.mining ? 0.35 + 0.25 * Math.min(3, Math.log10(1 + L.rate / 1000)) : 0.1;
    this.yaw = Math.sin((now - this.t0) / 9000) * 0.32;
    const cy = Math.cos(this.yaw), sy = Math.sin(this.yaw);
    c.fillStyle = 'rgba(5,5,11,0.86)'; c.fillRect(0, 0, W, H);
    const F = 1.9, camZ = 1.1, g = 0.085;
    this.floor(c, W, H, cy, sy, F, camZ);
    const proj = this.cols.map((col) => {
      col.y += col.v * pace * dt;
      if (col.y - col.s.length * g > 1.4) Object.assign(col, this.newCol(false));
      const dz = col.z - 1.9, x = col.x * cy + dz * sy, z = -col.x * sy + dz * cy + 1.9 + camZ;
      return { col, x, z, sc: F / z };
    }).filter((p) => p.z > 0.3).sort((a, b) => b.z - a.z);
    const COL = { data: [61, 224, 255], hash: [165, 124, 255], stat: [74, 222, 155], tune: [255, 194, 102], bad: [255, 122, 138], block: [255, 214, 102], idle: [90, 92, 130] };
    let font = '';
    for (const p of proj) {
      const { col, sc } = p;
      const size = Math.max(7, Math.round(13 * sc * dpr));
      const f = `${size}px ui-monospace, "Cascadia Mono", Consolas, monospace`;
      if (f !== font) { c.font = f; font = f; }
      const sx = W / 2 + p.x * sc * W * 0.3;
      const depth = Math.max(0.12, Math.min(1, 2.2 / p.z - 0.15));
      const rgb = COL[col.k] || COL.data;
      const n = col.s.length;
      for (let i = 0; i < n; i++) {
        const wy = col.y - i * g;
        const yy = H * 0.46 + wy * sc * H * 0.36;
        if (yy < -size || yy > H + size) continue;
        const ch = col.s[n - 1 - i];
        const fade = i === 0 ? 1 : Math.max(0.08, 1 - i / (n + 2));
        const a = fade * depth;
        if (i === 0) c.fillStyle = `rgba(${Math.min(255, rgb[0] + 120)},${Math.min(255, rgb[1] + 60)},${Math.min(255, rgb[2] + 40)},${a})`;
        else c.fillStyle = `rgba(${rgb[0]},${rgb[1]},${rgb[2]},${a * 0.85})`;
        c.fillText(ch, sx, yy);
      }
    }
    // Block found: a ring and a banner for a few seconds.
    if (this.flash) {
      const age = Math.max(0, (now - this.flash.t) / 1000);
      if (age > 3.5) this.flash = null;
      else {
        const r = age * Math.max(W, H) * 0.45;
        c.strokeStyle = `rgba(255,214,102,${Math.max(0, 1 - age / 3.5)})`; c.lineWidth = 3 * dpr;
        c.beginPath(); c.arc(W / 2, H / 2, r, 0, Math.PI * 2); c.stroke();
        c.font = `700 ${Math.round(26 * dpr)}px ui-monospace, Consolas, monospace`; c.textAlign = 'center';
        c.fillStyle = `rgba(255,224,140,${Math.max(0, 1 - age / 3.5)})`;
        c.fillText(`BLOCK FOUND · #${this.flash.h}`, W / 2, H / 2); c.textAlign = 'left'; font = '';
      }
    }
    this.hud(c, W, H, dpr);
  }

  // A faint perspective floor that turns with the camera (cheap: ~30 lines).
  floor(c, W, H, cy, sy, F, camZ) {
    const yFloor = 1.35, hz = H * 0.46;
    const P = (x, z) => { const dz = z - 1.9, X = x * cy + dz * sy, Z = -x * sy + dz * cy + 1.9 + camZ; return Z > 0.25 ? [W / 2 + X * (F / Z) * W * 0.3, hz + yFloor * (F / Z) * H * 0.36] : null; };
    c.lineWidth = Math.max(1, this.dpr);
    const line = (a, b, al) => { if (!a || !b) return; c.strokeStyle = `rgba(61,224,255,${al})`; c.beginPath(); c.moveTo(a[0], a[1]); c.lineTo(b[0], b[1]); c.stroke(); };
    for (let x = -2.4; x <= 2.41; x += 0.4) line(P(x, 0.4), P(x, 4.4), 0.07);
    for (let z = 0.4; z <= 4.41; z += 0.4) line(P(-2.4, z), P(2.4, z), Math.max(0.02, 0.1 - z * 0.018));
  }

  hud(c, W, H, dpr) {
    const L = this.live, pad = 10 * dpr, lh = Math.round(15 * dpr);
    c.font = `${Math.round(12 * dpr)}px ui-monospace, "Cascadia Mono", Consolas, monospace`;
    const lines = [];
    if (!L.devices.length) lines.push(['GPU miner stopped. Press Start to mine with your graphics card.', '#A7A9C4']);
    for (const d of L.devices) {
      const st = d.state === 'mining' ? `${fmtHash(d.hashrate)}  ${d.kernel_ms.toFixed(0)} ms  gap ${d.lookup_gap}  ${d.threads} thr`
        : `${d.state}${d.detail ? ': ' + d.detail : ''}`;
      lines.push([`GPU${d.index} ${short(d.name, 14)}  ${st}`, d.state === 'error' ? '#FF7A8A' : d.state === 'mining' ? '#3DE0FF' : '#FFC266']);
    }
    const right = `blocks ${L.blocks}   best share ${L.best ? L.best.toPrecision(3) : '—'}   hw errors ${L.hw}`;
    const boxH = lines.length * lh + pad;
    c.fillStyle = 'rgba(5,5,11,0.72)'; c.fillRect(0, 0, W, boxH + pad * 0.5);
    lines.forEach(([s, col], i) => { c.fillStyle = col; c.fillText(s.length > 110 ? s.slice(0, 110) + '…' : s, pad, pad + lh * (i + 0.7)); });
    c.textAlign = 'right'; c.fillStyle = L.hw ? '#FF7A8A' : '#A7A9C4';
    if (W > 700 * dpr) c.fillText(right, W - pad, pad + lh * 0.7);
    c.textAlign = 'left';
    // Event log (newest last).
    const log = this.log.slice(-4);
    if (log.length) {
      const top = H - log.length * lh - pad * 1.2 - 34 * dpr;
      c.fillStyle = 'rgba(5,5,11,0.65)'; c.fillRect(0, top - lh * 0.4, W, H - top + lh);
      log.forEach((l, i) => {
        c.fillStyle = l.k === 'block' ? '#FFD666' : l.k === 'bad' ? '#FF7A8A' : l.k === 'tune' ? '#FFC266' : '#8E90AD';
        const s = l.s.length > 120 ? l.s.slice(0, 120) + '…' : l.s;
        c.fillText(s, pad, top + lh * (i + 0.6));
      });
    }
  }
}

// ---------------------------------------------------------------- panel
function gpuDevRows(info) {
  const running = info && info.running;
  const live = new Map(((info && info.devices) || []).map((d) => [d.index, d]));
  if (!GPU.devs.length) return '';
  return `<table class="gpu-table"><thead><tr>${running ? '' : '<th></th>'}<th>Card</th><th>Status</th><th style="text-align:right">Hash rate</th><th style="text-align:right">Blocks</th></tr></thead><tbody>
    ${GPU.devs.map((d) => {
      const s = live.get(d.index);
      const [cls, label] = s ? (GPUSTATE[s.state] || ['', s.state]) : ['', running ? 'not used' : 'ready'];
      const checked = GPU.sel ? GPU.sel.has(d.index) : true;
      const detail = s ? (s.state === 'mining'
        ? `${s.kernel_ms.toFixed(0)} ms/batch · lookup gap ${s.lookup_gap} · ${s.threads.toLocaleString()} threads · ${s.memory_used_mb.toLocaleString()} MB${s.hw_errors ? ` · <span class="bad">${s.hw_errors} hardware errors</span>` : ''}`
        : esc(s.detail || '')) : `${d.memory_mb.toLocaleString()} MB · ${d.compute_units} compute units${d.type !== 'gpu' ? ' · ' + esc(d.type) : ''}`;
      return `<tr>${running ? '' : `<td><input type="checkbox" class="gpu-pick" data-i="${d.index}" ${checked ? 'checked' : ''} aria-label="Use ${esc(d.name)}"></td>`}
        <td><b>${esc(d.name)}</b><div class="small muted">${esc(d.platform)} · driver ${esc(d.driver)}</div></td>
        <td><span class="${cls}">${esc(label)}</span><div class="small muted">${detail}</div></td>
        <td class="mono" style="text-align:right">${s && s.state === 'mining' ? esc(fmtHash(s.hashrate)) : '—'}</td>
        <td style="text-align:right">${s ? s.blocks : '—'}</td></tr>`;
    }).join('')}</tbody></table>`;
}

function gpuHeader(info) {
  const r = info && info.running;
  const pill = $('#gpuPill');
  if (pill) pill.innerHTML = r ? (info.devices.some((d) => d.state === 'mining') ? '<span class="pill ok">● mining</span>' : '<span class="pill warn">starting</span>') : '<span class="pill">stopped</span>';
  const rate = $('#gpuRate');
  if (rate) rate.textContent = r ? fmtHash(info.hashrate) : '';
  const devs = $('#gpuDevs');
  if (devs && !(devs.contains(document.activeElement))) devs.innerHTML = gpuDevRows(info);
  const btns = $('#gpuBtns');
  if (btns && btns.dataset.running !== String(!!r)) {
    btns.dataset.running = String(!!r);
    btns.innerHTML = r ? '<button class="btn danger" data-act="gpustop">Stop GPU mining</button>' : `<button class="btn primary" data-act="gpustart" ${GPU.devs.length ? '' : 'disabled'}>Start GPU mining</button>`;
  }
  const err = $('#gpuErr');
  if (err) err.textContent = info && info.error && !r ? info.error : '';
}

const gpuPanel = {
  async mount(slot, mi, w) {
    if (!slot) return;
    if (!GPU.devs) {
      try { const r = await api('listgpus'); GPU.devs = r.devices || []; GPU.devErr = r.error || ''; } catch (e) { GPU.devs = []; GPU.devErr = e.message; }
    }
    let info = null;
    try { info = await api('getgpuminerinfo', String(GPU.seq)); } catch (e) { /* older node */ }
    if (!GPU.view) GPU.view = new MatrixView();
    if (info) { GPU.view.feed(info.events || []); GPU.seq = info.seq; GPU.view.setLive(info); }
    const intensity = (info && info.intensity) || storeGet('vyrion.gpuint') || 'balanced';
    const addr = (info && info.address) || mi.mining_address || w.default_address;
    slot.innerHTML = `<div class="card gpu-card" style="margin-top:16px">
      <div class="row"><h2>GPU miner</h2><span class="pill">built in</span><span class="spacer"></span><span id="gpuRate" class="mono"></span><span id="gpuPill"></span></div>
      <p class="muted small" style="margin-top:4px">Mines this node's own blocks on your graphics card with Vyrion's OpenCL scrypt kernel: nothing else to install, tuned automatically for each card, every GPU result double-checked by the CPU. External miners (cgminer, ASICs) keep working through Stratum below.</p>
      ${GPU.devs.length ? '' : `<div class="banner" style="margin:10px 0"><div><b>No OpenCL graphics card found.</b> ${esc(GPU.devErr || '')} Install or update your NVIDIA, AMD or Intel graphics driver (it includes OpenCL), then restart the node. Until then you can mine with the processor or an external miner.</div></div>`}
      <div class="gpu-grid">
        <div class="gpu-matrix" id="gpuMatrix"><button class="btn small gpu-toggle" data-act="gpuview" type="button">${GPU.view.enabled ? 'Live view: on' : 'Live view: off'}</button></div>
        <div>
          <div id="gpuDevs"></div>
          <div class="grid cols-2" style="margin-top:10px">
            <div><label for="gpuInt">Intensity</label><select id="gpuInt">
              <option value="low" ${intensity === 'low' ? 'selected' : ''}>Low: desktop stays smooth</option>
              <option value="balanced" ${intensity === 'balanced' ? 'selected' : ''}>Balanced</option>
              <option value="max" ${intensity === 'max' ? 'selected' : ''}>Max: dedicated mining</option></select></div>
            <div><label>Total</label><div class="mono" style="padding:9px 0" id="gpuTot">—</div></div>
          </div>
          <label for="gpuAddr">Pay rewards to</label><input id="gpuAddr" type="text" class="mono" value="${esc(addr)}">
          <div class="row" style="margin-top:14px"><span id="gpuBtns"></span><span class="spacer"></span><button class="btn small" data-act="gpuretune" type="button" title="Measure the best settings for your cards again">Re-tune</button></div>
          <p class="small bad" id="gpuErr" style="margin-top:8px"></p>
          <p class="small dim">Settings and tuning are remembered; GPU mining resumes after a restart or update. Changing intensity applies on the next start.</p>
        </div>
      </div></div>`;
    $('#gpuMatrix', slot).prepend(GPU.view.canvas);
    $('#gpuDevs', slot).addEventListener('change', (e) => {
      if (!e.target.classList.contains('gpu-pick')) return;
      GPU.sel = new Set([...document.querySelectorAll('.gpu-pick')].filter((x) => x.checked).map((x) => Number(x.dataset.i)));
    });
    GPU.last = info;
    gpuHeader(info);
    gpuTotals(info);
    GPU.view.start();
    if (!GPU.timer) GPU.timer = setInterval(gpuTick, 1000);
  },
};

function gpuTotals(info) {
  const t = $('#gpuTot');
  if (t) t.textContent = info && info.running ? `${fmtHash(info.hashrate)} · ${info.blocks} block${info.blocks === 1 ? '' : 's'}` : '—';
}

async function gpuTick() {
  if (current !== 'mining' || !$('#gpuMatrix')) {
    clearInterval(GPU.timer); GPU.timer = null;
    if (GPU.view) GPU.view.stop();
    return;
  }
  if (GPU.busy || document.hidden) return;
  GPU.busy = true;
  try {
    const info = await api('getgpuminerinfo', String(GPU.seq));
    GPU.view.feed(info.events || []);
    GPU.seq = info.seq;
    GPU.view.setLive(info);
    GPU.last = info;
    gpuHeader(info);
    gpuTotals(info);
  } catch (e) { /* node restarting */ } finally { GPU.busy = false; }
}

acts.gpustart = async (el) => {
  const picks = GPU.sel ? [...GPU.sel] : GPU.devs.map((d) => d.index);
  if (!picks.length) return toast('Choose at least one graphics card', true);
  const intensity = $('#gpuInt').value;
  storeSet('vyrion.gpuint', intensity);
  busy(el, true);
  try {
    const devs = picks.length === GPU.devs.length ? 'all' : picks.join(',');
    const info = await api('setgpumining', 'true', devs, intensity, $('#gpuAddr').value.trim());
    toast('GPU mining starting: the first start measures the best settings for each card (a few seconds).');
    GPU.view.setLive(info);
    gpuTick();
  } catch (e) { fail(e); busy(el, false); }
};
acts.gpustop = async (el) => {
  busy(el, true);
  try { await api('setgpumining', 'false'); toast('GPU mining stopped'); gpuTick(); } catch (e) { fail(e); busy(el, false); }
};
acts.gpuretune = async () => {
  if (!(await confirmBox('Re-tune GPUs?', '<p>Forget the saved settings and measure each card again. Do this after changing drivers, overclocks or cards. Mining pauses for a few seconds.</p>', 'Re-tune'))) return;
  try { await api('gpuretune'); toast('Tuning cleared'); gpuTick(); } catch (e) { fail(e); }
};
acts.gpuview = (el) => {
  GPU.view.setEnabled(!GPU.view.enabled);
  el.textContent = GPU.view.enabled ? 'Live view: on' : 'Live view: off';
};
