'use strict';
// First-run setup wizard (setup_wizard.go). Shown once to an admin after the first password is chosen on a fresh
// controller, and again on request from Settings → Storage and backup. Six short steps; the password (step 1) is
// the existing first-run screen, every later step can be skipped, and Finish later closes it from any step. It
// has no settings of its own: each step writes one that already exists (POST /api/settings), so everything here
// can be changed later in Settings. Plain script, loads after dialogs.js (it shares the Add node join code).

const WIZ_STEPS = ['Password', 'Name', 'Models', 'First node', 'Starter model', 'Privacy'];
const WIZ_ACCENTS = [['', 'Blue (default)', 's-default'], ['teal', 'Teal', 's-teal'], ['green', 'Green', 's-green'], ['purple', 'Purple', 's-purple'], ['orange', 'Orange', 's-orange'], ['rose', 'Rose', 's-rose']];
let wiz = null;

// Called after sign-in: opens the wizard when the controller says it is still due (admins only; others get "limited").
async function wizMaybe() {
  if (wiz || EMBED) return;
  let s;
  try { s = await api('/api/settings'); } catch (e) { return; }
  if (s && s.setup_wizard_due) wizOpen(s, false);
}
// again: opened by hand from Settings; closing it then changes nothing on the controller.
async function wizOpen(s, again) {
  if (!s) { try { s = await api('/api/settings'); } catch (e) { toast(e.message); return; } }
  if (s.limited) return;
  wiz = {
    step: 1, again, s, done: new Set([0]), skipped: new Set(),
    name: s.instance_name || '', accent: s.instance_accent || '',
    keep: !!s.keep_model_copies, hf: '', diskFree: null,
    os: /Windows/i.test(navigator.userAgent) ? 'win' : 'unix', cmdId: '',
    local: !!s.local_node, opts: {}, optsBusy: {}, pick: {},
    upd: s.github_updates === false ? 'off' : s.github_auto_install ? 'install' : 'check',
    own: s.own_net || 'chat', localOnly: !!s.local_only, tls: null, certOpen: false, pemFor: '',
  };
  $('wizard').classList.remove('hidden');
  document.body.classList.add('wiz-on');
  wizRender();
  wiz.timer = setInterval(wizLive, 2000);
  api('/api/models').then((m) => { if (wiz) { wiz.diskFree = m.disk_free; if (wiz.step === 2) wizRender(); } }).catch(() => {});
  api('/api/tls').then((t) => { if (wiz) { wiz.tls = t; if (wiz.step === 5) wizRender(); } }).catch(() => {});
}
async function wizClose() {
  if (!wiz) return;
  const again = wiz.again;
  clearInterval(wiz.timer);
  wiz = null;
  $('wizard').classList.add('hidden'); setHTML('wizard', '');
  document.body.classList.remove('wiz-on');
  if (!again) { try { await post('/api/settings', { setup_wizard_done: true }); } catch (e) { toast(e.message); } }
  if (typeof loadSettings === 'function' && page === 'settings') loadSettings();
  refresh();
}

// The network model folders (model_share.go, share_mount.go): not a choice here, a pointer to where it is set up,
// since mounting a share needs a command on the controller's machine.
function wizShareSlot() {
  return `<div class="o"><span><b>On a NAS or file server</b> <span class="wz-tag">later</span><small>Keep models on an NFS or SMB share. After setup, Settings → Models → Model folders on the network mounts it from a server and a path, adds the models in it to the library, and can download new models there.</small></span></div>`;
}

function wizRail() {
  return `<ol class="wz-rail" aria-label="Setup steps">${WIZ_STEPS.map((t, i) => {
    const cls = i === wiz.step ? 'cur' : wiz.skipped.has(i) ? 'skip' : wiz.done.has(i) ? 'done' : '';
    return `<li class="${cls}"${i === wiz.step ? ' aria-current="step"' : ''}>${i + 1}<span> · ${t}</span></li>`;
  }).join('')}</ol>`;
}
function wizFoot(next, opt = {}) {
  return `<div class="wz-foot">${wiz.step > 1 ? '<button type="button" data-wz="back">Back</button>' : ''}<span class="spacer"></span>` +
    `${opt.noSkip ? '' : `<button type="button" class="wz-skip" data-wz="skip">${opt.skip || 'Skip'}</button>`}<button type="button" class="primary" data-wz="next">${next}</button></div>`;
}
function wizNodeHw(n) {
  const h = n.hello || {}, g = (h.gpus || [])[0], ram = n.heartbeat && n.heartbeat.ram_total_bytes;
  const os = { linux: 'Linux', windows: 'Windows', darwin: 'macOS' }[h.os] || h.os || '';
  const gpu = g ? (g.vendor === 'apple' ? 'Apple GPU' : `${g.name || 'GPU'} ${bytes(g.vram_bytes)}`) : 'CPU only';
  return [os, gpu, ram ? bytes(ram) + ' RAM' : ''].filter(Boolean).join(' · ');
}
const wizOnline = () => (state ? state.nodes.filter((n) => n.online) : []);

function wizBody() {
  const w = wiz;
  switch (w.step) {
    case 1: return `<h1>Name this cluster</h1>
      <p class="wz-sub">Shown in the sidebar and the browser tab, so two Outposts in two tabs look different. Blank keeps <b>Outpost</b>.</p>
      <label for="wz-name">Name</label><input id="wz-name" maxlength="30" placeholder="Outpost" autocomplete="off" value="${esc(w.name)}">
      <label>Color</label><div class="brand-swatches" role="group" aria-label="Color">${WIZ_ACCENTS.map(([v, t, c]) =>
        `<button type="button" class="brand-swatch ${c}" data-wz-accent="${v}" title="${t}" aria-label="${t}" aria-pressed="${v === w.accent}"></button>`).join('')}</div>
      <label>Nodes will connect to</label><div class="codebox wz-addr">${esc((state && state.advertise) || location.origin)}</div>
      <p class="hint u4">Set when the controller was installed (<code>--advertise</code>). If your other machines cannot reach this address, reinstall the controller with <code>--advertise https://IP:8443</code> before adding nodes.</p>
      ${wizFoot('Next')}`;
    case 2: return `<h1>Where models live</h1>
      <p class="wz-sub">Model files are large, from 2 to 60 GB each.${w.diskFree != null ? ` The controller has <b>${bytes(w.diskFree)} free</b>.` : ''}</p>
      <div class="wz-opt" role="radiogroup" aria-label="Where models live">
        <label class="o${w.keep ? '' : ' sel'}"><input type="radio" name="wz-keep" value="0" ${w.keep ? '' : 'checked'}><span><b>On the nodes</b> <span class="wz-tag">default</span><small>A node downloads the model it needs. A model you store on the controller goes to the first node that needs it, then the controller frees its copy; other nodes copy it from that node over your network.</small></span></label>
        <label class="o${w.keep ? ' sel' : ''}"><input type="radio" name="wz-keep" value="1" ${w.keep ? 'checked' : ''}><span><b>Also keep a copy on the controller</b><small>Uses the controller's disk, but a stored model can be sent to any node again, even when the node that had it is gone or the internet is down. Good with a big disk.</small></span></label>
        ${wizShareSlot()}
      </div>
      <details class="u4"${w.hf ? ' open' : ''}><summary class="hint">Hugging Face token (optional, for gated models such as Llama)${w.s.has_hf_token ? ' · one is saved' : ''}</summary>
        <input id="wz-hf" type="password" placeholder="hf_…" autocomplete="off" value="${esc(w.hf)}"></details>
      ${wizFoot('Next')}`;
    case 3: return `<h1>Add your first node</h1>
      <p class="wz-sub">A node is any machine that runs models: a desktop with a GPU, a spare server, a Mac. Paste this on it.</p>
      <div class="nv-toggle" role="group" aria-label="Operating system of the new machine"><button type="button" data-wz-os="unix" class="${w.os === 'unix' ? 'on' : ''}">Linux / macOS</button><button type="button" data-wz-os="win" class="${w.os === 'win' ? 'on' : ''}">Windows</button></div>
      <label>${w.os === 'win' ? 'Paste in an <b>Administrator</b> PowerShell' : 'Paste on the new machine (it downloads Outpost from this controller and installs it)'}</label>
      <div class="codebox"><span id="wz-cmd" class="clip">${addToken ? esc((w.os === 'win' ? addToken.curl_win : addToken.curl_unix) || '') : 'Making a join code…'}</span><button type="button" data-wz="copy">Copy</button></div>
      <p class="hint u4">The code works once and expires in 1 hour; a new one appears here as soon as a node uses it. More nodes can be added any time from the Nodes page.</p>
      <div id="wz-live">${wizNodeLive()}</div>
      <label class="wz-check"><input type="checkbox" id="wz-local" ${w.local ? 'checked' : ''}><span>Or run models on this controller too<small>For a one-machine setup. Leaves 2 GB of RAM for the controller.</small></span></label>
      ${wizFoot('Next', { skip: 'Skip for now' })}`;
    case 4: return `<h1>Pick a starter model</h1>
      <p class="wz-sub">The best fit for each node, from the same ranking as <b>Pick best</b> on the Nodes page. You can load other models later.</p>
      <div id="wz-live" class="wz-models">${wizModelLive()}</div>
      <p class="hint u4">Downloads keep going if you continue; their progress also shows on the Nodes page.</p>
      ${wizFoot('Next')}`;
    case 5: {
      const seg = (id, cur, opts) => `<span class="nset-seg" role="group" id="${id}">${opts.map(([v, t]) => `<button type="button" data-v="${v}" class="${v === cur ? 'on' : ''}" aria-pressed="${v === cur}">${t}</button>`).join('')}</span>`;
      const t = w.tls;
      return `<h1>Privacy and updates</h1>
      <p class="wz-sub">The defaults suit most home clusters. Each one is in Settings later.</p>
      <div class="wz-row"><span class="grow"><b>Check for Outpost updates</b><small>Every 6 hours, from the release page set in Settings → Updates. Nothing about your cluster is sent. <i>Check and install</i> updates idle nodes, then the controller, by itself.</small></span>${seg('wz-upd', w.upd, [['off', 'Off'], ['check', 'Check'], ['install', 'Check and install']])}</div>
      <div class="wz-row"><span class="grow"><b>Block phoning home</b><small>Stop model programs, and programs a model runs in a chat, from connecting to the internet on their own.</small></span>${seg('wz-own', w.own, [['off', 'Off'], ['on', 'On'], ['chat', 'Per chat']])}</div>
      <div class="wz-row"><span class="grow"><b>Local-only mode</b><small>Block every connection outside your network, including model downloads and update checks. Turn it on once your models are in.</small></span><label class="toggle"><input type="checkbox" id="wz-localonly" ${w.localOnly ? 'checked' : ''}> ${w.localOnly ? 'on' : 'off'}</label></div>
      <div class="wz-row"><span class="grow"><b>HTTPS certificate</b><small>${t ? `${t.self_signed ? 'Self-signed' : esc(t.issuer || 'Your own')}${t.fingerprint ? ` (fingerprint <code>${esc(String(t.fingerprint).slice(0, 11))}…</code>)` : ''}. ` : ''}Nodes pin the controller's certificate, so a self-signed one is safe on your own network.</small>
        <details class="wz-cert" id="wz-cert"${w.certOpen ? ' open' : ''}><summary class="hint">Use my own certificate</summary>
          <p class="hint u4">A certificate chain and key in PEM, for example from your own CA or a Let's Encrypt DNS-01 certificate. Connected nodes are told the new fingerprint first, so they keep working. Your browser may ask you to accept the new certificate.</p>
          <label for="wz-cert-pem">Certificate (PEM, leaf first) <button type="button" class="link-btn" data-wz="certfile" data-for="wz-cert-pem">Choose file…</button></label><textarea id="wz-cert-pem" rows="3" spellcheck="false"></textarea>
          <label for="wz-key-pem">Private key (PEM) <button type="button" class="link-btn" data-wz="certfile" data-for="wz-key-pem">Choose file…</button></label><textarea id="wz-key-pem" rows="3" spellcheck="false"></textarea>
          <input type="file" id="wz-pem-file" accept=".pem,.crt,.cer,.key,text/plain" class="hidden">
          <div class="modal-foot"><button type="button" class="primary" data-wz="cert">Use this certificate</button></div>
        </details></span></div>
      ${wizFoot('Finish')}`;
    }
    default: return wizSummary();
  }
}
// The node step's live line: waiting, or the nodes that are online now (new ones first).
function wizNodeLive() {
  const on = wizOnline();
  if (!on.length) return `<div class="wz-wait"><span class="tdot needs"></span>Waiting for a node to join…</div>`;
  const shown = on.slice(0, 4).map((n) => `<div class="wz-wait ok"><span class="tdot work"></span><span><b>${esc(nodeName(n))}</b>${n.local ? ' <span class="wz-tag">this controller</span>' : ''} online · ${esc(wizNodeHw(n))}</span></div>`).join('');
  return shown + (on.length > 4 ? `<p class="hint u4">and ${on.length - 4} more online.</p>` : '') + '<p class="hint u4">Paste the command on another machine to add it, or continue.</p>';
}
// One row per online node: what it has loaded, what it is doing, or the best picks with a Load button.
function wizModelLive() {
  const on = wizOnline();
  if (!on.length) return `<div class="note">No node is online yet. Go back to add one, or skip; the chat page shows the same steps until a model is ready.</div>`;
  return on.map((n) => {
    const hb = n.heartbeat || {}, o = state.ops && state.ops[n.id];
    let right;
    if (hb.loaded_model && hb.inference_ready !== false) right = `<span class="wz-ok">✓ ${esc(hb.loaded_model)} ready</span>`;
    else if (o && o.op && ['runtime', 'model.push', 'model.fetch', 'model.load'].includes(o.op) && opActive(n)) {
      const what = { runtime: 'Installing llama.cpp', 'model.push': 'Copying', 'model.fetch': 'Downloading', 'model.load': 'Loading' }[o.op];
      const pct = o.bytes_total ? 100 * o.bytes_done / o.bytes_total : (o.op === 'model.load' ? 100 : 0);
      right = `<span class="wz-prog"><small>${what}${o.target ? ' ' + esc(o.target) : ''}${o.bytes_total ? ` · ${Math.round(pct)}% of ${bytes(o.bytes_total)}` : '…'}</small>${bar(pct, 'good')}</span>`;
    } else if (hb.loaded_model) right = `<span class="wz-prog"><small>Loading ${esc(hb.loaded_model)}…</small>${bar(100, 'good')}</span>`;
    else if (o && o.state === 'failed' && o.error && (Date.now() - new Date(o.updated)) < 3600000) right = `<span class="wz-bad">Failed: ${esc(o.error)}</span>${wizPickHTML(n)}`;
    else right = wizPickHTML(n);
    return `<div class="wz-row"><span class="tdot work"></span><span class="grow"><b>${esc(nodeName(n))}</b><small>${esc(wizNodeHw(n))}</small></span>${right}</div>`;
  }).join('');
}
function wizPickHTML(n) {
  const opts = wiz.opts[n.id];
  if (!opts) { wizFetchOpts(n.id); return '<span class="hint">Checking what fits…</span>'; }
  if (!opts.length) return '<span class="hint">Nothing in the catalog fits this node; choose one on the Nodes page.</span>';
  const sel = wiz.pick[n.id] || opts[0].name;
  const tps = (o) => o.est_tok_s ? ` · ~${o.est_tok_s < 10 ? o.est_tok_s.toFixed(1) : Math.round(o.est_tok_s)} tok/s` : '';
  return `<span class="wz-pick"><select data-wz-pick="${esc(n.id)}" aria-label="Model for ${esc(nodeName(n))}">${opts.map((o) =>
    `<option value="${esc(o.name)}" ${o.name === sel ? 'selected' : ''}>${esc(o.label)} · ${bytes(o.bytes)}${tps(o)}</option>`).join('')}</select>` +
    `<button type="button" class="small primary" data-wz-load="${esc(n.id)}">Load</button></span>`;
}
async function wizFetchOpts(id) {
  if (wiz.optsBusy[id]) return;
  wiz.optsBusy[id] = true;
  try {
    const r = await api(`/api/nodes/${id}/load-options`);
    if (!wiz) return;
    wiz.opts[id] = (r.options || []).filter((o) => o.rank > 0).sort((a, b) => a.rank - b.rank).slice(0, 5);
  } catch (e) { if (wiz) wiz.opts[id] = []; }
  if (wiz && wiz.step === 4) wizLiveRender();
}
function wizSummary() {
  const w = wiz, on = wizOnline();
  const line = (i, ok, text) => `<li><span class="t${ok ? '' : ' s'}">${ok ? '✓' : '–'}</span>${text}${!ok && w.skipped.has(i) ? ' <span class="muted">(skipped)</span>' : ''}</li>`;
  const ready = on.filter((n) => n.heartbeat && n.heartbeat.loaded_model && n.heartbeat.inference_ready !== false);
  const accent = (WIZ_ACCENTS.find((a) => a[0] === w.accent) || WIZ_ACCENTS[0])[1].replace(' (default)', '').toLowerCase();
  return `<h1>${esc(w.name || 'Outpost')} is ready</h1>
    <ul class="wz-sum">
      ${line(0, true, 'Admin password set')}
      ${line(1, w.done.has(1), w.name ? `Named <b>${esc(w.name)}</b>, ${accent}` : `Name and color: Outpost, ${accent}`)}
      ${line(2, w.done.has(2), w.keep ? 'Models: also kept on the controller' : 'Models: on the nodes')}
      ${line(3, on.length > 0, on.length ? `${on.length} node${on.length === 1 ? '' : 's'} online: ${esc(on.slice(0, 4).map(nodeName).join(', '))}${on.length > 4 ? '…' : ''}` : 'No node yet: add one from the Nodes page')}
      ${line(4, ready.length > 0, ready.length ? `A model is ready on ${esc(ready.slice(0, 3).map(nodeName).join(', '))}` : 'No model ready yet')}
      ${line(5, w.done.has(5), `Updates: ${{ off: 'off', check: 'checked', install: 'checked and installed' }[w.upd]}; phoning home blocked ${{ off: 'never', on: 'always', chat: 'per chat' }[w.own]}${w.localOnly ? '; local-only mode on' : ''}`)}
    </ul>
    <p class="hint u4">Run setup again any time from Settings → Storage and backup. Add people from the Users page.</p>
    <div class="wz-foot"><button type="button" data-wz="users">Invite people</button><span class="spacer"></span><button type="button" class="primary" data-wz="chat">Start a chat</button></div>`;
}
function wizRender() {
  if (!wiz) return;
  const fin = wiz.step > 5;
  setHTML('wizard', `<div class="wz-wrap"><div class="wz-top"><img class="brand-mark" src="icons/icon.svg" alt="" width="22" height="22"><b>Set up Outpost</b><span class="spacer"></span>${fin ? '' : '<button type="button" class="wz-later" data-wz="later" title="Close setup; the chat page keeps the remaining steps">Finish later</button>'}</div>${fin ? '' : wizRail()}<div class="card wz-card">${wizBody()}</div></div>`);
  if (wiz.step === 3 && !wiz.cmdId) wizToken();
  const f = $('wizard').querySelector('input:not([type=radio]):not([type=checkbox])');
  if (f && wiz.step === 1) f.focus();
}
function wizLiveRender() {
  if (!wiz || !$('wz-live')) return;
  setHTML('wz-live', wiz.step === 3 ? wizNodeLive() : wizModelLive());
}
// Every 2 s: the live parts follow state, and the join code is swapped once a node has used it.
async function wizLive() {
  if (!wiz) return;
  if (wiz.step === 3) await wizToken();
  if (wiz.step === 3 || wiz.step === 4) wizLiveRender();
}
async function wizToken() {
  try {
    await freshAddToken();
    if (!wiz || !addToken) return;
    if (addToken.id !== wiz.cmdId) { wiz.cmdId = addToken.id; const c = $('wz-cmd'); if (c) c.textContent = (wiz.os === 'win' ? addToken.curl_win : addToken.curl_unix) || ''; }
  } catch (e) { const c = $('wz-cmd'); if (c) c.textContent = e.message; }
}

// Saving a step: only what changed is sent, so Next on an untouched step writes nothing.
async function wizSave(step) {
  const w = wiz, s = w.s, body = {};
  if (step === 1) {
    w.name = $('wz-name').value.trim();
    if (w.name !== (s.instance_name || '')) body.instance_name = w.name;
    if (w.accent !== (s.instance_accent || '')) body.instance_accent = w.accent;
  } else if (step === 2) {
    if (w.keep !== !!s.keep_model_copies) body.keep_model_copies = w.keep;
    w.hf = ($('wz-hf') && $('wz-hf').value.trim()) || '';
    if (w.hf) body.hf_token = w.hf;
  } else if (step === 5) {
    const on = w.upd !== 'off', auto = w.upd === 'install';
    if (on !== (s.github_updates !== false)) body.github_updates = on;
    if (auto !== !!s.github_auto_install) body.github_auto_install = auto;
    if (w.own !== (s.own_net || 'chat')) body.own_net = w.own;
    if (w.localOnly !== !!s.local_only) body.local_only = w.localOnly;
  }
  if (!Object.keys(body).length) return true;
  try {
    w.s = await post('/api/settings', body);
    if (step === 1) applyBrand({ name: w.s.instance_name, accent: w.s.instance_accent });
    if (body.hf_token) w.hf = '';
    return true;
  } catch (e) { toast(e.message, 6000); return false; }
}
async function wizGo(to) {
  if (!wiz) return;
  wiz.step = Math.max(1, Math.min(6, to));
  wizRender();
  $('wizard').scrollTop = 0;
}

$('wizard').addEventListener('click', async (e) => {
  if (!wiz) return;
  const t = e.target.closest('button, input');
  if (!t) return;
  const act = t.dataset.wz;
  if (act === 'later') return wizClose();
  if (act === 'back') return wizGo(wiz.step - 1);
  if (act === 'skip') { if (wiz.step === 1) applyBrand({ name: wiz.s.instance_name, accent: wiz.s.instance_accent }); wiz.skipped.add(wiz.step); wiz.done.delete(wiz.step); return wizGo(wiz.step + 1); }
  if (act === 'next') {
    t.disabled = true;
    const ok = await wizSave(wiz.step);
    if (!wiz) return;
    t.disabled = false;
    if (!ok) return;
    wiz.done.add(wiz.step); wiz.skipped.delete(wiz.step);
    return wizGo(wiz.step + 1);
  }
  if (act === 'certfile') { wiz.pemFor = t.dataset.for; $('wz-pem-file').value = ''; $('wz-pem-file').click(); return; }
  if (act === 'cert') {
    // The same upload as Settings → Security → Advanced → HTTPS certificate (POST /api/tls); it takes effect at once.
    const cert = $('wz-cert-pem').value.trim(), key = $('wz-key-pem').value.trim();
    if (!cert || !key) { toast('Paste or choose both the certificate and its private key'); return; }
    t.disabled = true;
    try {
      const r = await post('/api/tls', { cert, key });
      toast((r.needs_repin || []).length ? 'Certificate changed; some nodes need a re-pin (see Settings → Security)' : 'Certificate changed', 6000);
      try { wiz.tls = await api('/api/tls'); } catch (x) { /* keep the old line */ }
      wiz.certOpen = false; wizRender();
    } catch (x) { t.disabled = false; toast(x.message, 8000); }
    return;
  }
  if (act === 'copy') { try { await copyText($('wz-cmd').textContent); toast('Copied'); } catch (x) { toast('Select the command and copy it'); } return; }
  if (act === 'users' || act === 'chat') { await wizClose(); location.hash = act === 'users' ? '#/users' : '#/chat'; return; }
  if (t.dataset.wzAccent !== undefined) {
    wiz.name = $('wz-name').value;
    wiz.accent = t.dataset.wzAccent;
    applyBrand({ name: wiz.name.trim(), accent: wiz.accent }); // preview; Skip puts the saved one back
    wizRender();
    return;
  }
  if (t.dataset.wzOs) { wiz.os = t.dataset.wzOs; wizRender(); return; }
  if (t.dataset.wzLoad) {
    const id = t.dataset.wzLoad, name = wiz.pick[id] || (wiz.opts[id] && wiz.opts[id][0] && wiz.opts[id][0].name);
    const o = (wiz.opts[id] || []).find((x) => x.name === name);
    if (!o) return;
    t.disabled = true;
    try { await loadOnNode(id, o.name, !o.in_library); } catch (x) { t.disabled = false; return; }
    wizLiveRender();
    return;
  }
  const seg = t.closest('.nset-seg');
  if (seg && t.dataset.v) {
    if (seg.id === 'wz-upd') wiz.upd = t.dataset.v; else if (seg.id === 'wz-own') wiz.own = t.dataset.v;
    seg.querySelectorAll('button').forEach((b) => { b.classList.toggle('on', b === t); b.setAttribute('aria-pressed', String(b === t)); });
  }
});
$('wizard').addEventListener('change', async (e) => {
  if (!wiz) return;
  const t = e.target;
  if (t.name === 'wz-keep') { wiz.keep = t.value === '1'; wiz.hf = ($('wz-hf') && $('wz-hf').value) || ''; wizRender(); return; }
  if (t.dataset.wzPick) { wiz.pick[t.dataset.wzPick] = t.value; return; }
  if (t.id === 'wz-pem-file') {
    const f = t.files && t.files[0];
    if (!f || !wiz.pemFor) return;
    if (f.size > 256 * 1024) { toast('That file is too big for a certificate or key'); return; }
    $(wiz.pemFor).value = await f.text();
    return;
  }
  if (t.id === 'wz-localonly') { wiz.localOnly = t.checked; t.nextSibling.textContent = t.checked ? ' on' : ' off'; return; }
  if (t.id === 'wz-local') {
    // Starts (or stops) the controller's own node right away, like the switch in Settings → Nodes.
    try { wiz.s = await post('/api/settings', { local_node: t.checked }); wiz.local = t.checked; toast(t.checked ? 'Starting a node on this controller' : 'Stopping the node on this controller'); refresh(); }
    catch (x) { t.checked = !t.checked; toast(x.message); }
  }
});
$('wizard').addEventListener('toggle', (e) => { if (wiz && e.target.id === 'wz-cert') wiz.certOpen = e.target.open; }, true);
$('wizard').addEventListener('keydown', (e) => {
  if (e.key === 'Enter' && e.target.id === 'wz-name') { e.preventDefault(); const n = $('wizard').querySelector('[data-wz=next]'); if (n) n.click(); }
});
$('wiz-again').onclick = () => wizOpen(null, true);
