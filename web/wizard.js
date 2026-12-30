'use strict';
// First-run setup wizard (setup_wizard.go). Shown once to an admin after the first password is chosen on a fresh
// controller, and again on request from Settings → Storage and backup. Six short steps; the password (step 1) is
// the existing first-run screen, every later step can be skipped, and Finish later closes it from any step. It
// has no settings of its own: each step writes one that already exists (POST /api/settings), so everything here
// can be changed later in Settings. Plain script, loads after dialogs.js (it shares the Add node join code).
// The optional second wizard, Advanced setup, draws in the same frame with its own steps (wizardadv.js).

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
async function wizOpen(s, again, adv) {
  if (!s) { try { s = await api('/api/settings'); } catch (e) { toast(e.message); return; } }
  if (s.limited) return;
  wiz = {
    step: 1, again, s, done: new Set([0]), skipped: new Set(),
    name: s.instance_name || '', accent: s.instance_accent || '',
    where: wizWhere(s), nas: { kind: 'nfs', server: '', path: '', user: '', dir: '', auto: true, dl: true }, shares: [], store: {}, hf: '', diskFree: null,
    os: /Windows/i.test(navigator.userAgent) ? 'win' : 'unix', cmdId: '',
    local: !!s.local_node, opts: {}, optsBusy: {}, optsRetry: {}, pick: {},
    ...wizPrivacy(s), tls: null, certOpen: false, caOpen: false, pemFor: '',
  };
  $('wizard').classList.remove('hidden');
  document.body.classList.add('wiz-on');
  if (adv) wizAdvStart();
  wizRender();
  wiz.timer = setInterval(wizLive, 2000);
  api('/api/models').then((m) => { if (wiz) { wiz.diskFree = m.disk_free; if (wiz.step === 2 && !wiz.adv) wizFree(); } }).catch(() => {});
  wizShares(true);
  api('/api/tls').then((t) => { if (wiz) { wiz.tls = t; if (wiz.step === 5 && !wiz.adv) wizRender(); } }).catch(() => {});
}
// The Privacy step's three choices as they are saved.
const wizPrivacy = (s) => ({ upd: s.github_updates === false ? 'off' : s.github_auto_install ? 'install' : 'check', own: s.own_net || 'chat', localOnly: !!s.local_only });
const wizWhere = (s) => (s.keep_model_copies ? 'keep' : 'nodes');
async function wizClose() {
  if (!wiz) return;
  const again = wiz.again, step1 = wiz.step === 1 && !wiz.adv;
  if (step1) applyBrand({ name: wiz.s.instance_name, accent: wiz.s.instance_accent }); // a name or color that was only previewed
  clearInterval(wiz.timer);
  wiz = null;
  $('wizard').classList.add('hidden'); setHTML('wizard', '');
  document.body.classList.remove('wiz-on');
  if (!again) { try { await post('/api/settings', { setup_wizard_done: true }); } catch (e) { toast(e.message); } }
  if (typeof loadSettings === 'function' && page === 'settings') loadSettings();
  refresh();
}

const wizSteps = () => (wiz.adv ? WIZ_ADV_STEPS : WIZ_STEPS);
const wizFirst = () => (wiz.adv ? 0 : 1); // the first setup starts after the password, which is already set
// A row of choices; the picked one is read back by the click handler below.
const wizSeg = (id, cur, opts) => `<span class="nset-seg" role="group" id="${id}">${opts.map(([v, t]) => `<button type="button" data-v="${v}" class="${v === cur ? 'on' : ''}" aria-pressed="${v === cur}">${t}</button>`).join('')}</span>`;
const wizFreeText = () => (wiz.diskFree != null ? ` The controller has <b>${bytes(wiz.diskFree)} free</b>.` : '');
function wizFree() { if ($('wz-free')) setHTML('wz-free', wizFreeText()); }

// ---------- models on a NAS (model_share.go, share_mount.go) ----------
// The same network model folders as Settings → Models. The controller's service may not mount anything itself, so
// a share is one command to paste; the folder is added at once and its state is followed here until it connects.
const wizNas = () => wiz.shares.find((s) => s.id === wiz.nas.id) || null;
const wizNasReady = () => { const s = wizNas(); return !!(wiz.where === 'nas' && s && s.state === 'ok' && s.downloads); };
async function wizShares(first) {
  let r;
  try { r = await api('/api/model-shares'); } catch (e) { return; }
  if (!wiz) return;
  wiz.shares = r.shares || []; wiz.shareOS = r.os || ''; wiz.shareBase = r.mount_base || '/mnt/outpost'; wiz.shareExe = r.exe || ''; wiz.shareExeUpdate = r.exe_update || null;
  if (wiz.shareOS === 'windows') wiz.nas.kind = 'dir';
  if (first && !wiz.nas.id && wiz.shares.length) { // set up before: show that folder, and pick it if downloads go there
    const s = wiz.shares.find((x) => x.downloads) || wiz.shares[0];
    Object.assign(wiz.nas, { id: s.id, label: s.path, auto: !!s.auto_add, dl: true });
    if (s.downloads && !wiz.done.has(2)) wiz.where = 'nas';
    if (wiz.adv) wizAdvDir();
    else if (wiz.step === 2) { wizRender(); return; }
  }
  const s = wizNas();
  if (wiz.nas.wait && s && s.state === 'ok') { wiz.nas.wait = false; await wizNasApply(); }
  if (wiz && wiz.step === 2 && !wiz.adv && $('wz-nas-live')) setHTML('wz-nas-live', wizNasLive());
}
async function wizNasTest() {
  const n = wiz.nas, id = n.id;
  n.testing = true; n.test = null; setHTML('wz-nas-live', wizNasLive());
  let r;
  try { r = await post(`/api/model-shares/${encodeURIComponent(id)}/test`); } catch (e) { r = { error: e.message }; }
  if (!wiz) return;
  n.testing = false;
  if (n.id !== id) return;
  n.test = r;
  if (r.shares) wiz.shares = r.shares;
  if ($('wz-nas-live')) setHTML('wz-nas-live', wizNasLive());
}
function wizNasRender() { if (wiz && $('wz-nas')) setHTML('wz-nas', wizNasHTML()); }
function wizNasHTML() {
  const n = wiz.nas, err = n.err ? `<div class="error-msg" role="alert">${esc(n.err)}</div>` : '';
  if (n.id) {
    return `<div class="wz-nas-h"><b>${esc(n.label)}</b><button type="button" class="link-btn" data-wz="nas-change">${n.added ? 'Change' : 'Use another share'}</button></div>
      ${n.cmd && n.update ? `<div><div class="lbl">${esc(exeUpdateText(n.update))}</div>
      <div class="codebox"><span id="wz-nas-update" class="clip">${esc(n.update.cmd)}</span><button type="button" data-wz="nas-update-copy">Copy</button></div></div>` : ''}
      ${n.cmd ? `<div><div class="lbl">${n.update ? 'Then paste' : 'Paste'} on the controller's machine. It mounts the share now and after every restart, and asks for your sudo password${n.kind === 'smb' ? ' and the share\'s password' : ''}.</div>
      <div class="codebox"><span id="wz-nas-cmd" class="clip">${esc(n.cmd)}</span><button type="button" data-wz="nas-copy">Copy</button></div></div>` : ''}
      <div id="wz-nas-live">${wizNasLive()}</div>${err}`;
  }
  const f = (k, label, ph) => `<div><label for="wz-nas-${k}">${label}</label><input id="wz-nas-${k}" data-nas="${k}" placeholder="${esc(ph)}" autocomplete="off" autocapitalize="off" spellcheck="false" value="${esc(n[k])}"></div>`;
  const win = wiz.shareOS === 'windows';
  const kinds = win ? '' : `<div class="nset-seg wz-kind" role="group" aria-label="Kind of share">${[['nfs', 'NFS'], ['smb', 'SMB'], ['dir', 'Already mounted']].map(([v, t]) => `<button type="button" data-wz-kind="${v}" class="${v === n.kind ? 'on' : ''}" aria-pressed="${v === n.kind}">${t}</button>`).join('')}</div>`;
  const fields = n.kind === 'dir' ? f('dir', win ? 'Shared folder (the Outpost service must be allowed to read it)' : 'Folder on the controller', win ? '\\\\nas\\models' : '/mnt/nas/models')
    : `<div class="row2">${f('server', 'Server', '192.0.2.20')}${n.kind === 'nfs' ? f('path', 'Shared folder', '/volume1/models') : f('path', 'Share', 'models')}</div>${n.kind === 'smb' ? f('user', 'User name on the server', 'admin') : ''}`;
  return `${kinds}${fields}${err}<div><button type="button" class="primary" data-wz="nas-make">${n.kind === 'dir' ? 'Use this folder' : 'Show the command'}</button></div>`;
}
// The folder's state, and what to do with it once it answers. The two choices are saved by Next.
function wizNasLive() {
  const n = wiz.nas, s = wizNas();
  if (!s) return '';
  const box = (k, t) => `<label class="check"><input type="checkbox" data-wz-nas="${k}" ${n[k] ? 'checked' : ''}> ${t}</label>`;
  const ok = s.state === 'ok';
  const line = ok ? `<div class="wz-wait ok"><span class="tdot work"></span><span><b>Connected</b> · ${s.models} model${s.models === 1 ? '' : 's'}${s.free ? ` · ${bytes(s.free)} free` : ''}</span></div>`
    : `<div class="wz-wait"><span class="tdot needs"></span><span>${s.state === 'checking' ? 'Reading the folder…' : n.cmd && s.state === 'missing' && !/not mounted/.test(s.error || '') ? 'Waiting for the share. This turns green within about 10 seconds of the command finishing; Next works meanwhile.' : `Not reachable: ${esc(s.error || 'no answer')}`}</span></div>`;
  const t = n.test;
  const test = `<div class="wz-nas-t"><button type="button" class="small" data-wz="nas-test" ${n.testing ? 'disabled' : ''}>${n.testing ? 'Testing…' : 'Test connection'}</button>${!t || n.testing ? '<span class="muted">Reads the folder, then writes and removes a small file.</span>'
    : t.write ? '<span class="wz-ok" role="status">✓ Reading and writing both work</span>'
    : `<span role="status"><b class="st-failed">${t.read ? 'Reading works, writing does not' : 'Not connected'}</b> <span class="muted">${esc(t.error || '')}${t.read ? ' Models already there can be used, but new models and backups cannot be saved there.' : ''}</span></span>`}</div>`;
  return line + test + `<div class="wz-nas-do">${box('dl', 'Download new models to this folder')}${box('auto', 'Add the models in this folder to the library')}</div>`;
}
// Show the command (or use a folder that is already mounted): checks the fields and adds the folder.
async function wizNasMake() {
  const n = wiz.nas, fail = (m) => { n.err = m; wizNasRender(); };
  n.err = '';
  let dir, name = '', cmd = '', label;
  if (n.kind === 'dir') {
    dir = label = n.dir.trim();
    if (!dir) return fail('Enter the folder.');
  } else {
    let server = n.server.trim(), path = n.path.trim().replace(/\\/g, '/');
    // The whole address pasted into the first box: server:/path, //server/share or \\server\share.
    const m = /^([^/\\]+):(\/.*)$/.exec(server) || /^[/\\]{2}([^/\\]+)[/\\]+(.+)$/.exec(server);
    if (m && !path) { server = m[1]; path = m[2].replace(/\\/g, '/'); }
    server = server.replace(/^[/\\]+|[/\\:]+$/g, '');
    if (!server || /[\s/\\]/.test(server)) return fail('Enter the server\'s name or IP address, for example 192.0.2.20.');
    if (n.kind === 'smb') path = path.replace(/^\/+|\/+$/g, '');
    if (!path) return fail(n.kind === 'nfs' ? 'Enter the folder the server shares, for example /volume1/models.' : 'Enter the share\'s name, for example models.');
    if (n.kind === 'nfs' && path[0] !== '/') return fail('An NFS folder starts with /, for example /volume1/models. The server\'s NFS settings show the full path.');
    if (!/^[A-Za-z0-9 ._+@$/-]+$/.test(path)) return fail('The folder may use letters, digits, spaces and . _ - + @ $ /');
    if (n.kind === 'smb' && !/^[A-Za-z0-9._@-]+$/.test(n.user.trim())) return fail('Enter the user name for the share. The command asks for the password; Outpost never sees it.');
    Object.assign(n, { server, path, user: n.user.trim() });
    const target = n.kind === 'nfs' ? `${server}:${path}` : `//${server}/${path}`;
    const base = mountName(path), used = (x) => wiz.shares.some((s) => s.path === `${wiz.shareBase}/${x}`);
    name = base;
    for (let i = 2; used(name); i++) name = `${base.slice(0, 36)}-${i}`;
    dir = `${wiz.shareBase}/${name}`;
    label = `${n.kind.toUpperCase()} · ${target}`;
    cmd = `sudo ${wiz.shareExe ? shq(wiz.shareExe) : 'outpost'} share mount ${n.kind} ${shq(target)}${n.kind === 'smb' ? ' --user ' + shq(n.user) : ''} --name ${shq(name)}`;
  }
  const before = new Set(wiz.shares.map((s) => s.id));
  let r;
  try { r = await post('/api/model-shares', { path: dir, name }); } catch (e) { if (wiz) fail(e.message); return; }
  if (!wiz) return;
  wiz.shares = r.shares || [];
  const s = wiz.shares.find((x) => !before.has(x.id));
  if (!s) return fail('The folder could not be added. Try again.');
  Object.assign(n, { id: s.id, added: true, cmd, update: wiz.shareExeUpdate, label });
  wizNasRender();
}
// A share typed here that never connected is taken off the list again (Skip, Change, or another choice).
async function wizNasDrop() {
  const n = wiz.nas, s = wizNas();
  n.wait = false;
  if (!n.id || !n.added || !s || s.state === 'ok') return;
  try { const r = await api('/api/model-shares?id=' + encodeURIComponent(n.id), { method: 'DELETE' }); if (wiz) wiz.shares = r.shares || []; } catch (e) { toast(e.message); return; }
  Object.assign(n, { id: '', cmd: '', added: false });
}
const wizNasSet = async (id, body) => { const r = await post('/api/model-shares/' + encodeURIComponent(id), body); if (wiz) wiz.shares = r.shares || []; };
// Saves the two choices. Downloads can only be sent to a folder that answers and lets the controller write.
async function wizNasApply() {
  const n = wiz.nas, s = wizNas();
  if (!s) return true;
  n.err = '';
  try {
    if (n.auto !== !!s.auto_add) await wizNasSet(s.id, { auto_add: n.auto });
    if (!wiz) return false;
    if (n.dl !== !!s.downloads) {
      if (n.dl && s.state !== 'ok') { n.wait = true; return true; }
      await wizNasSet(s.id, { downloads: n.dl });
    }
    return true;
  } catch (e) {
    if (!wiz) return false;
    n.err = e.message; n.dl = !!s.downloads; // the reason stays on the step; Next then goes on without it
    if (wiz.step !== 2 || wiz.adv) toast(e.message, 8000);
    wizNasRender();
    return false;
  }
}
async function wizNasSave() {
  if (wiz.where === 'nas') {
    if (!wiz.nas.id) { wiz.nas.err = 'Fill in the share first, or choose one of the options above.'; wizNasRender(); return false; }
    return wizNasApply();
  }
  await wizNasDrop();
  const s = wiz && wiz.shares.find((x) => x.downloads);
  if (!s) return !!wiz;
  try { await wizNasSet(s.id, { downloads: false }); return !!wiz; } catch (e) { toast(e.message, 6000); return false; }
}
function wizWhereText() {
  const s = wizNas();
  if (wiz.where === 'nas' && s) {
    const name = `<b>${esc(s.name)}</b>`;
    if (s.state !== 'ok') return `Models: ${name} is not connected yet. Its state is under Settings → Models${wiz.nas.wait ? '; once it connects, select <b>Download here</b> there' : ''}`;
    return `Models: ${s.downloads ? 'downloaded to' : 'read from'} the network folder ${name}${s.free ? ` (${bytes(s.free)} free)` : ''}`;
  }
  return wiz.s.keep_model_copies ? 'Models: also kept on the controller' : 'Models: on the nodes';
}
// The starter model when new models go to the network folder: the controller downloads it there, then the node
// loads it. Goes on after the wizard closes, for as long as this tab is open.
async function wizStoreLoad(id, name) {
  const w = wiz;
  w.store[id] = { name, done: 0, total: 0 };
  try {
    await post('/api/models', { catalog_id: name, storage: 'controller' }).catch((e) => { if (!/already in the library/.test(e.message)) throw e; });
    for (let missed = 0; ;) {
      let m;
      try { m = (await api('/api/models')).models.find((x) => x.name === name); missed = 0; } catch (e) { if (++missed > 30) throw e; }
      if (m && m.status === 'ready') break;
      if (m && m.status === 'failed') throw new Error(m.error || 'the download failed');
      if (!m && !missed) throw new Error('it was removed from the library');
      if (m) Object.assign(w.store[id], { done: m.bytes_done || 0, total: m.bytes_total || 0 });
      await new Promise((r) => setTimeout(r, 2000));
    }
    await post(`/api/nodes/${id}/load`, { name });
    delete w.store[id];
    toast('Setting up the model; progress shows in the node\'s details');
    refresh();
  } catch (e) { w.store[id] = { name, err: e.message }; toast(`${name}: ${e.message}`, 6000); }
}

function wizRail() {
  return `<ol class="wz-rail" aria-label="Setup steps">${wizSteps().map((t, i) => {
    const cls = i === wiz.step ? 'cur' : wiz.skipped.has(i) ? 'skip' : wiz.done.has(i) ? 'done' : '';
    return `<li class="${cls}"${i === wiz.step ? ' aria-current="step"' : ''}>${i + 1}<span> · ${t}</span></li>`;
  }).join('')}</ol>`;
}
function wizFoot(next, opt = {}) {
  return `<div class="wz-foot">${wiz.step > wizFirst() ? '<button type="button" data-wz="back">Back</button>' : ''}<span class="spacer"></span>` +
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
  if (w.adv) return wizAdvBody();
  switch (w.step) {
    case 1: return `<h1>Name this cluster</h1>
      <p class="wz-sub">Shown in the sidebar and the browser tab, so two Outposts in two tabs look different. Blank keeps <b>Outpost</b>.</p>
      <label for="wz-name">Name</label><input id="wz-name" maxlength="30" placeholder="Outpost" autocomplete="off" value="${esc(w.name)}">
      <label>Color</label><div class="brand-swatches" role="group" aria-label="Color">${WIZ_ACCENTS.map(([v, t, c]) =>
        `<button type="button" class="brand-swatch ${c}" data-wz-accent="${v}" title="${t}" aria-label="${t}" aria-pressed="${v === w.accent}"></button>`).join('')}</div>
      <label>Nodes will connect to</label><div class="codebox wz-addr">${esc((state && state.advertise) || location.origin)}</div>
      <p class="hint u4">This is the address Outpost found for this machine, or the one given with <code>--advertise</code>. If your other machines cannot reach it, reinstall the controller with <code>--advertise https://IP:8443</code> before adding nodes.</p>
      ${wizFoot('Next')}`;
    case 2: return `<h1>Where models live</h1>
      <p class="wz-sub">Model files are large, from 2 to 60 GB each.<span id="wz-free">${wizFreeText()}</span></p>
      <div class="wz-opt" role="radiogroup" aria-label="Where models live">
        <label class="o${w.where === 'nodes' ? ' sel' : ''}"><input type="radio" name="wz-keep" value="nodes" ${w.where === 'nodes' ? 'checked' : ''}><span><b>On the nodes</b> <span class="wz-tag">default</span><small>Each node downloads the models it needs, or copies them from another node over your network. A model you store on the controller is freed there once a node has it.</small></span></label>
        <label class="o${w.where === 'keep' ? ' sel' : ''}"><input type="radio" name="wz-keep" value="keep" ${w.where === 'keep' ? 'checked' : ''}><span><b>Also keep a copy on the controller</b><small>Uses the controller's disk, but a stored model can be sent to any node again, even when the node that had it is gone or the internet is down. Good with a big disk.</small></span></label>
        <label class="o${w.where === 'nas' ? ' sel' : ''}"><input type="radio" name="wz-keep" value="nas" ${w.where === 'nas' ? 'checked' : ''}><span><b>On a NAS or file server</b><small>Keep models on an NFS or SMB share. New ones can download there, and models already there can join the library.</small></span></label>
        ${w.where === 'nas' ? `<div class="wz-nas" id="wz-nas">${wizNasHTML()}</div>` : ''}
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
      <p class="hint u4">${wizNasReady() ? `A model downloads to <b>${esc(wizNas().name)}</b> first and is then copied to the node. Keep this browser tab open until it starts loading.` : 'Downloads keep going if you continue; their progress also shows on the Nodes page.'}</p>
      ${wizFoot('Next')}`;
    case 5: {
      const seg = wizSeg;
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
        </details>
        ${t && !(t.authority || {}).in_use && !(t.authority || {}).damaged ? `<details class="wz-cert" id="wz-ca"${w.caOpen ? ' open' : ''}><summary class="hint">Make a certificate other apps can trust</summary>
          <p class="hint u4">For apps such as Home Assistant, which refuse a self-signed certificate. Outpost makes a small certificate authority of its own and issues its certificate from it. You add the authority's file once to the other app, phone or browser, from Settings → Security and tokens later. Your browser asks you once more to accept the certificate when the page next loads.</p>
          <label for="wz-ca-names">Names and addresses in the certificate</label><textarea id="wz-ca-names" rows="2" spellcheck="false">${esc((t.suggested || []).join(', '))}</textarea>
          <p class="hint">Everything other apps and browsers type to reach this controller, without <code>https://</code> and without the port. The authority can only vouch for private network addresses, home network names such as <code>.local</code>, and what is listed here.</p>
          <div class="modal-foot"><button type="button" class="primary" data-wz="ca">Make this certificate</button></div>
        </details>` : t && (t.authority || {}).in_use ? '<p class="hint u4">Issued by the controller\'s own authority. Its file for other apps is in Settings → Security and tokens.</p>' : ''}</span></div>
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
    const st = wiz.store[n.id];
    let right, bad = '';
    if (st && !st.err) right = `<span class="wz-prog"><small>Downloading ${esc(st.name)} to the network folder${st.total ? ` · ${Math.round(100 * st.done / st.total)}% of ${bytes(st.total)}` : '…'}</small>${bar(st.total ? 100 * st.done / st.total : 0, 'good')}</span>`;
    else if (st) { bad = st.err; right = wizPickHTML(n); }
    else if (hb.loaded_model && hb.inference_ready !== false) right = `<span class="wz-ok">✓ ${esc(hb.loaded_model)} ready</span>`;
    else if (o && o.op && ['runtime', 'model.push', 'model.fetch', 'model.load'].includes(o.op) && opActive(n)) {
      const what = { runtime: 'Installing llama.cpp', 'model.push': 'Copying', 'model.fetch': 'Downloading', 'model.load': 'Loading' }[o.op];
      const pct = o.bytes_total ? 100 * o.bytes_done / o.bytes_total : (o.op === 'model.load' ? 100 : 0);
      right = `<span class="wz-prog"><small>${what}${o.target ? ' ' + esc(o.target) : ''}${o.bytes_total ? ` · ${Math.round(pct)}% of ${bytes(o.bytes_total)}` : '…'}</small>${bar(pct, 'good')}</span>`;
    } else if (hb.loaded_model) right = `<span class="wz-prog"><small>Loading ${esc(hb.loaded_model)}…</small>${bar(100, 'good')}</span>`;
    else if (o && o.state === 'failed' && o.error && (srvNow() - new Date(o.updated)) < 3600000) { bad = o.error; right = wizPickHTML(n); }
    else right = wizPickHTML(n);
    return `<div class="wz-row"><span class="tdot work"></span><span class="grow"><b>${esc(nodeName(n))}</b><small>${esc(wizNodeHw(n))}</small>${bad ? `<small class="wz-bad">Failed: ${esc(bad)}</small>` : ''}</span>${right}</div>`;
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
  if (wiz.optsBusy[id] || Date.now() < (wiz.optsRetry[id] || 0)) return;
  wiz.optsBusy[id] = true;
  try {
    const r = await api(`/api/nodes/${id}/load-options`);
    if (!wiz) return;
    wiz.opts[id] = (r.options || []).filter((o) => o.rank > 0).sort((a, b) => a.rank - b.rank).slice(0, 5);
  } catch (e) { if (wiz) { wiz.optsBusy[id] = false; wiz.optsRetry[id] = Date.now() + 5000; } return; } // the 2 s redraw asks again
  if (wiz && wiz.step === 4 && !wiz.adv) wizLiveRender();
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
      ${line(2, w.done.has(2), wizWhereText())}
      ${line(3, on.length > 0, on.length ? `${on.length} node${on.length === 1 ? '' : 's'} online: ${esc(on.slice(0, 4).map(nodeName).join(', '))}${on.length > 4 ? '…' : ''}` : 'No node yet: add one from the Nodes page')}
      ${line(4, ready.length > 0, ready.length ? `A model is ready on ${esc(ready.slice(0, 3).map(nodeName).join(', '))}` : 'No model ready yet')}
      ${line(5, w.done.has(5), `Updates: ${{ off: 'off', check: 'checked', install: 'checked and installed' }[w.upd]}; phoning home blocked ${{ off: 'never', on: 'always', chat: 'per chat' }[w.own]}${w.localOnly ? '; local-only mode on' : ''}`)}
    </ul>
    <div class="wz-row wz-more"><span class="grow"><b>Advanced setup</b><small>Optional, five short steps: power and memory, tasks, cloud and web, alerts and a nightly backup.</small></span><button type="button" data-wz="advanced">Advanced setup</button></div>
    <p class="hint u4">Run either setup again any time from Settings → Storage and backup. Add people from the Users page.</p>
    <div class="wz-foot"><button type="button" data-wz="users">Invite people</button><span class="spacer"></span><button type="button" class="primary" data-wz="chat">Start a chat</button></div>`;
}
function wizRender() {
  if (!wiz) return;
  const fin = wiz.step >= wizSteps().length, adv = wiz.adv;
  setHTML('wizard', `<div class="wz-wrap"><div class="wz-top"><img class="brand-mark" src="icons/icon.svg" alt="" width="22" height="22"><b>${adv ? 'Advanced setup' : 'Set up Outpost'}</b><span class="spacer"></span>${fin ? '' : adv ? '<button type="button" class="wz-later" data-wz="later" title="Close; steps you finished are saved">Close</button>' : '<button type="button" class="wz-later" data-wz="later" title="Close setup; the chat page keeps the remaining steps">Finish later</button>'}</div>${fin ? '' : wizRail()}<div class="card wz-card">${wizBody()}</div></div>`);
  if (adv) return;
  if (wiz.step === 3 && !wiz.cmdId) wizToken();
  const f = $('wizard').querySelector('input:not([type=radio]):not([type=checkbox])');
  if (f && wiz.step === 1) f.focus();
}
function wizLiveRender() {
  if (!wiz || !$('wz-live')) return;
  if (document.activeElement && document.activeElement.matches('[data-wz-pick]')) return; // an open list would close; drawn again once it is left
  setHTML('wz-live', wiz.step === 3 ? wizNodeLive() : wizModelLive());
}
// Every 2 s: the live parts follow state, and the join code is swapped once a node has used it.
async function wizLive() {
  if (!wiz) return;
  if (wiz.nas.id && ((wiz.step === 2 && !wiz.adv) || wiz.nas.wait)) await wizShares();
  if (!wiz || wiz.adv) return;
  if (wiz.step === 3) await wizToken();
  if (wiz && (wiz.step === 3 || wiz.step === 4)) wizLiveRender();
}
const wizCmd = () => (addToken && (wiz.os === 'win' ? addToken.curl_win : addToken.curl_unix)) || '';
// One at a time: two ticks of a slow controller would both see the old code used and make two new ones.
let wizTokenRun = null;
const wizToken = () => wizTokenRun || (wizTokenRun = wizTokenNow().finally(() => { wizTokenRun = null; }));
async function wizTokenNow() {
  try {
    await freshAddToken();
    if (!wiz || !addToken) return;
    wiz.cmdId = addToken.id;
    const c = $('wz-cmd'), cmd = wizCmd(); if (c && c.textContent !== cmd) c.textContent = cmd; // also over an error of a moment ago
    wiz.cmdErr = false;
  } catch (e) { const c = $('wz-cmd'); if (c) c.textContent = e.message; if (wiz) wiz.cmdErr = true; }
}

// Saving a step: only what changed is sent, so Next on an untouched step writes nothing.
async function wizSave(step) {
  const w = wiz, s = w.s, body = {};
  if (w.adv) return wizAdvSave(step);
  if (step === 1) {
    w.name = $('wz-name').value.trim();
    if (w.name !== (s.instance_name || '')) body.instance_name = w.name;
    if (w.accent !== (s.instance_accent || '')) body.instance_accent = w.accent;
  } else if (step === 2) {
    w.hf = ($('wz-hf') && $('wz-hf').value.trim()) || '';
    if (!await wizNasSave()) return false;
    // A network folder leaves the setting as it is: models kept there are never freed, and copies already on the controller stay.
    if (w.where !== 'nas' && (w.where === 'keep') !== !!s.keep_model_copies) body.keep_model_copies = w.where === 'keep';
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
// A skipped step shows what is saved again, not what was picked and never sent (wizAdvReset does this for the second setup).
function wizSkipBack() {
  const s = wiz.s;
  if (wiz.step === 2) {
    const dl = wiz.shares.find((x) => x.downloads);
    wiz.where = dl ? 'nas' : wizWhere(s); wiz.hf = '';
    if (dl) Object.assign(wiz.nas, { id: dl.id, label: dl.path, cmd: '', added: false, auto: !!dl.auto_add, dl: true });
  }
  if (wiz.step === 1) { Object.assign(wiz, { name: s.instance_name || '', accent: s.instance_accent || '' }); applyBrand({ name: s.instance_name, accent: s.instance_accent }); }
  if (wiz.step === 5) Object.assign(wiz, wizPrivacy(s));
}
async function wizGo(to) {
  if (!wiz) return;
  wiz.step = Math.max(wizFirst(), Math.min(wizSteps().length, to));
  $('toast').classList.add('hidden'); // a message about the step before says nothing about this one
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
  if (act === 'skip') { if (wiz.adv) wizAdvSkip(); else if (wiz.step === 2) await wizNasDrop(); if (!wiz) return; if (!wiz.adv) wizSkipBack(); wiz.skipped.add(wiz.step); wiz.done.delete(wiz.step); return wizGo(wiz.step + 1); }
  if (act === 'next') {
    const w = wiz, step = w.step, adv = w.adv;
    t.disabled = true;
    const ok = await wizSave(step);
    if (wiz !== w || w.adv !== adv) return;
    t.disabled = false;
    if (!ok) return;
    w.done.add(step); w.skipped.delete(step);
    if (w.step !== step) { const rail = $('wizard').querySelector('.wz-rail'); if (rail) rail.outerHTML = wizRail(); return; } // Back or Skip was pressed meanwhile: stay there
    return wizGo(step + 1);
  }
  if (act === 'certfile') { wiz.pemFor = t.dataset.for; $('wz-pem-file').value = ''; $('wz-pem-file').click(); return; }
  if (act === 'cert') {
    // The same upload as Settings → Security and tokens → Advanced → HTTPS certificate (POST /api/tls); it takes effect at once.
    const cert = $('wz-cert-pem').value.trim(), key = $('wz-key-pem').value.trim();
    if (!cert || !key) { toast('Paste or choose both the certificate and its private key'); return; }
    t.disabled = true;
    try {
      const r = await post('/api/tls', { cert, key });
      toast((r.needs_repin || []).length ? 'Certificate changed; some nodes need a re-pin (see Settings → Security and tokens)' : 'Certificate changed', 6000);
      let line = null;
      try { line = await api('/api/tls'); } catch (x) { /* keep the old line */ }
      if (!wiz) return;
      if (line) wiz.tls = line;
      wiz.certOpen = false; wizRender();
    } catch (x) { t.disabled = false; toast(x.message, 8000); }
    return;
  }
  if (act === 'ca') {
    // The same as Settings → Security and tokens → Advanced → HTTPS certificate (POST /api/tls/authority).
    const names = $('wz-ca-names').value.split(/[\s,;]+/).filter(Boolean);
    if (!names.length) { toast('Give at least one name or address'); return; }
    t.disabled = true;
    try {
      const r = await post('/api/tls/authority', { names });
      toast('Certificate issued', 5000);
      if (!wiz) return;
      wiz.tls = r; wiz.caOpen = false; wizRender();
    } catch (x) { t.disabled = false; toast(x.message, 9000); }
    return;
  }
  if (act === 'advanced') {
    // The first setup is over: a reload from here on must not start it again.
    if (!wiz.again) { wiz.again = true; try { await post('/api/settings', { setup_wizard_done: true }); } catch (x) { toast(x.message); } }
    if (!wiz) return;
    wizAdvStart(); wizRender(); $('wizard').scrollTop = 0;
    return;
  }
  if (act === 'nas-make') { t.disabled = true; await wizNasMake(); t.disabled = false; return; } // the same mistake twice draws nothing new
  if (act === 'nas-change') { await wizNasDrop(); if (!wiz) return; wiz.nas = { ...wiz.nas, id: '', cmd: '', added: false, wait: false, err: '', auto: true, dl: true, test: null, testing: false }; wizNasRender(); return; }
  if (act === 'nas-test') return wizNasTest();
  if (act === 'nas-copy' || act === 'nas-update-copy') { try { await copyText($(act === 'nas-copy' ? 'wz-nas-cmd' : 'wz-nas-update').textContent); toast('Copied'); } catch (x) { toast('Select the command and copy it'); } return; }
  if (t.dataset.wzKind) { wiz.nas.kind = t.dataset.wzKind; wiz.nas.err = ''; wizNasRender(); return; }
  if (act === 'copy') { if (wiz.cmdErr || !wizCmd()) { toast('There is no join code yet'); return; } try { await copyText(wizCmd()); toast('Copied'); } catch (x) { toast('Select the command and copy it'); } return; }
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
    if (!o.in_library && wizNasReady()) { wizStoreLoad(id, o.name); wizLiveRender(); return; }
    delete wiz.store[id];
    try { await loadOnNode(id, o.name, !o.in_library); } catch (x) { t.disabled = false; return; }
    if ($('wz-live')) $('wz-live')._h = null; // drawn again within 2 s, also when it fails with the same words as before: Load works again then
    return;
  }
  const seg = t.closest('.nset-seg');
  if (seg && t.dataset.v) {
    if (seg.id === 'wz-upd') wiz.upd = t.dataset.v; else if (seg.id === 'wz-own') wiz.own = t.dataset.v; else if (wiz.adv) wiz.a[seg.id.slice(4)] = t.dataset.v;
    seg.querySelectorAll('button').forEach((b) => { b.classList.toggle('on', b === t); b.setAttribute('aria-pressed', String(b === t)); });
  }
});
$('wizard').addEventListener('change', async (e) => {
  if (!wiz) return;
  const t = e.target;
  if (t.name === 'wz-keep') { wiz.where = t.value; wiz.hf = ($('wz-hf') && $('wz-hf').value) || ''; wizRender(); const r = $('wizard').querySelector('input[name=wz-keep]:checked'); if (r) r.focus(); return; }
  if (t.dataset.wzNas) { wiz.nas[t.dataset.wzNas] = t.checked; return; }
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
    const on = t.checked;
    try { const r = await post('/api/settings', { local_node: on }); if (wiz) Object.assign(wiz, { s: r, local: on }); toast(on ? 'Starting a node on this controller' : 'Stopping the node on this controller'); refresh(); }
    catch (x) { t.checked = !on; toast(x.message); }
  }
});
$('wizard').addEventListener('toggle', (e) => { if (wiz && e.target.id === 'wz-cert') wiz.certOpen = e.target.open; if (wiz && e.target.id === 'wz-ca') wiz.caOpen = e.target.open; }, true);
$('wizard').addEventListener('keydown', (e) => {
  if (composing(e)) return; // Enter accepts a word of an input method
  if (e.key === 'Enter' && e.target.dataset.nas) { e.preventDefault(); const m = $('wizard').querySelector('[data-wz=nas-make]'); if (m) m.click(); return; }
  if (e.key === 'Enter' && e.target.id === 'wz-name') { e.preventDefault(); const n = $('wizard').querySelector('[data-wz=next]'); if (n) n.click(); }
});
$('wizard').addEventListener('input', (e) => {
  if (wiz && e.target.dataset.nas) wiz.nas[e.target.dataset.nas] = e.target.value;
  if (wiz && e.target.id === 'wz-hf') wiz.hf = e.target.value; // the step is drawn again when the network folders answer, and after Back
});
$('wiz-again').onclick = () => wizOpen(null, true);
