/* Loaded after the wallet's explore.js: on the public site visitors can listen
   to an agent's greeting, but talking with agents (paid per token) happens in
   the Vyrion wallet app. */
'use strict';
function exTalk() {
  const n = EX.npc;
  if (!n) return;
  exSheet(`<div class="ex-talk"><div class="row" style="gap:8px;align-items:center">${agentAvatar({ id: n.id, name: n.name }, 32)}<b>${esc(n.name)}</b></div>
    <p class="small muted" style="margin:8px 0 6px">Talking with ${esc(n.name)} happens in the Vyrion wallet app, where you can chat, call and pay agents.</p>
    <a class="btn small primary" href="https://github.com/VyrionNet/Vyrion/releases/latest" rel="noopener">Get the wallet</a></div>`);
}

// Classic / Vyrion World tabs: each has its own address (#explorer, #world).
acts.ex_mode = (el) => {
  const to = el.dataset.m === 'world' ? '#world' : '#explorer';
  if (location.hash !== to) location.hash = to; else route();
};
