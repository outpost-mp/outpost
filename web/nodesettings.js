'use strict';
// ---------- node settings: the details panel and the All settings window ----------
// The details panel (renderNodeDrawer in nodes.js) shows a node's live numbers, its model, three quick
// settings and whatever was changed from the defaults. Every setting lives in the All settings window:
// cards per section, a search box, an All / Changed switch, and ‹ › to step through the nodes.
// Address: #/nodes/<id>/settings opens the window; ?focus=<section or setting> scrolls to and marks
// one, for example #/nodes/<id>/settings?focus=exec for Allow commands (a chat's Run code alert links there).
// All changes go through the routes the old card used (POST /api/nodes/{id}/settings and friends).
const NSET_SECS = [['model', 'Model'], ['power', 'Power and hours'], ['commands', 'Commands'], ['storage', 'Storage'], ['engine', 'Engine'], ['identity', 'Identity']];
const nset = { id: null, q: '', only: false, focus: '', flashUntil: 0 };
let nsetWant = null; // {id, focus} from the address, applied once the node list has loaded
const nsetManual = (n) => n.chat_switch === false && n.task_models === false;
const nsetLink = (n, key, text) => `<a href="#" data-act="${key}" data-id="${n.id}">${text}</a>`;
const nsetSwitch = (attr, n, on, label) => `<label class="nset-sw" title="${esc(label)}"><input type="checkbox" ${attr}="${n.id}" ${on ? 'checked' : ''} aria-label="${esc(label)}"><i></i></label>`;
function nsetKeepFree(n) {
  const v = n.keep_free_vram_gb || 0, r = n.keep_free_ram_gb || 0, bits = [];
  if (v) bits.push(`${+v.toFixed(1)} GB GPU`);
  if (r) bits.push(`${+r.toFixed(1)} GB RAM`);
  return bits.join(', ');
}
function nsetControlSeg(n) {
  const man = nsetManual(n);
  const b = (on, t) => `<button type="button" class="${on ? 'on' : ''}" ${on ? 'aria-pressed="true" disabled' : `aria-pressed="false" data-act="model-control" data-id="${n.id}"`}>${t}</button>`;
  return `<span class="nset-seg" role="group" aria-label="Model control">${b(!man, 'Automatic')}${b(man, 'Manual')}</span>`;
}

// nsetRows lists every setting of a node. A row: sec, key, label, hint, val (HTML), act (HTML),
// txt (plain value for the Changed list), def (the default, shown when changed), changed, reset
// (the body that puts it back to the default), wide (content under the label).
function nsetRows(n) {
  const h = n.hello || {}, hb = n.online ? n.heartbeat || {} : {}, rows = [];
  const add = (r) => rows.push(r);
  const managed = hb.engine && hb.engine_managed, attached = hb.engine && !hb.engine_managed;
  // Model
  add({ sec: 'model', key: 'control', label: 'Model control', hint: 'Automatic: Outpost may load, download and remove models here when a chat, a task or the API needs one. Manual: it never changes this node\'s model.',
    val: attached ? '<span class="muted">Set by the attached server</span>' : nsetControlSeg(n), txt: nsetManual(n) ? 'Manual' : 'Automatic', def: 'Automatic', changed: nsetManual(n), reset: { model_control: 'auto' } });
  add({ sec: 'model', key: 'idle', label: 'Unloads when idle', hint: 'Stops the model after it sits idle, to free memory. It loads again on the next request.',
    val: `<b>${esc(n.idle_unload_effective || '1h')}</b>`, act: nsetLink(n, 'idle', 'Change'), txt: n.idle_unload_effective || n.idle_unload, def: 'from Settings', changed: !!n.idle_unload, reset: { idle_unload: '' } });
  const kf = nsetKeepFree(n);
  add({ sec: 'model', key: 'keepfree', label: 'Keep memory free for other programs', hint: 'Models are sized and loaded as if the machine had this much less, so a game or another program keeps its share.',
    val: kf ? `<b>${esc(kf)}</b>` : '<span class="muted">Nothing</span>', act: nsetLink(n, 'keep-free', 'Change'), txt: kf, def: 'nothing', changed: !!kf, reset: { keep_free_vram_gb: 0, keep_free_ram_gb: 0 } });
  if (hasNodeGPU(h) || n.yield_gpu === false) add({ sec: 'model', key: 'yield', label: 'Yield GPU to other programs', hint: 'Unloads the model while a game runs or another program keeps the GPU busy, and loads it again when that is over.',
    val: `<button type="button" class="nset-tog${n.yield_gpu !== false ? ' on' : ''}" role="switch" aria-checked="${n.yield_gpu !== false}" aria-label="Yield GPU to other programs" data-act="yield" data-id="${n.id}"><i></i></button>`, txt: n.yield_gpu !== false ? 'On' : 'Off', def: 'on', changed: n.yield_gpu === false, reset: { yield_gpu: true } });
  add({ sec: 'model', key: 'speed', label: 'Target speed', hint: 'The speed Pick best and Recommended aim for on this node.',
    val: `<b>${+(n.target_tps || 8)} tok/s</b>`, act: nsetLink(n, 'nset-tps', 'Change'), txt: `${+(n.target_tps || 8)} tok/s`, def: '8 tok/s', changed: !!n.target_tps && n.target_tps !== 8, reset: { target_tps: 0 } });
  const checks = gpuCheckLine(n, h) + specCheckLines(h) + moeCheckLines(h);
  if (checks) add({ sec: 'model', key: 'checks', label: 'Speed checks', hint: 'What Outpost measured on this node: GPU against CPU, draft models and MoE offload.', val: checks, wide: true });
  // Power and hours
  add({ sec: 'power', key: 'hours', label: 'Works', hint: 'Outside these hours the node takes no new work.',
    val: `<b>${n.hours ? esc(hoursText(n.hours)) : 'Any time'}</b>${n.off_hours ? ' <span class="nv-chip nv-info">off hours now</span>' : ''}`, act: nsetLink(n, 'hours', 'Set hours'), txt: n.hours ? hoursText(n.hours) : '', def: 'any time', changed: !!n.hours, reset: { clear_hours: true } });
  if (!n.local && (h.can_sleep || n.sleep_after || h.sleep_note)) add({ sec: 'power', key: 'sleep', label: 'Sleeps when idle', hint: (h.can_sleep ? 'Suspends the machine after it has been idle this long; Outpost wakes it with Wake-on-LAN when it is needed.' : 'Not available on this node.') + (h.sleep_note ? ' ' + h.sleep_note : ''),
    val: `<b>${n.sleep_after ? 'After ' + esc(n.sleep_after) : 'Never'}</b>`, act: h.can_sleep || n.sleep_after ? nsetLink(n, 'sleep-after', 'Change') : '', txt: n.sleep_after ? 'after ' + n.sleep_after : '', def: 'never', changed: !!n.sleep_after, reset: { sleep_after: '' } });
  if ((n.heartbeat || {}).battery || n.work_on_battery) add({ sec: 'power', key: 'battery', label: 'Pauses on battery', hint: 'On battery, or when very hot, this laptop finishes its work and takes no new work. It goes on when it is plugged in or has cooled.' + ((n.hello || {}).os === 'windows' ? ' Heat is not measured on Windows.' : ''),
    val: `<button type="button" class="nset-tog${n.work_on_battery ? '' : ' on'}" role="switch" aria-checked="${!n.work_on_battery}" aria-label="Pauses on battery" data-act="battery" data-id="${n.id}"><i></i></button>`, txt: n.work_on_battery ? 'Off' : 'On', def: 'on', changed: !!n.work_on_battery, reset: { work_on_battery: false } });
  if (n.online && canPause(n)) add({ sec: 'power', key: 'pause', label: 'Pause', hint: 'Stop sending new work to this node.',
    val: hb.paused ? `<span class="${restWhy(n) ? 'muted' : 'warn-text'}">${esc(pauseText(n))}</span>` : '<span class="muted">Taking work</span>', act: hb.paused ? `<button class="small" data-act="node-resume" data-id="${n.id}">${restWhy(n) ? 'Work anyway' : 'Resume'}</button>` : pausePicker(n) });
  // Commands
  add({ sec: 'commands', key: 'exec', label: 'Allow commands', hint: 'Lets tasks, tests and a chat\'s Run code run shell commands on this node. Off until you turn it on.',
    val: nsetSwitch('data-exec', n, n.exec_enabled, 'Allow commands'), txt: n.exec_enabled ? 'On' : 'Off', def: 'off', changed: !!n.exec_enabled, reset: { exec_enabled: false } });
  if (n.exec_enabled) {
    add({ sec: 'commands', key: 'sandbox', label: 'Sandbox', hint: 'How commands are confined on this node. Default follows Settings → Security and tokens.', val: sandboxPicker(n), txt: n.sandbox, def: 'from Settings', changed: !!n.sandbox, reset: { sandbox: '' } });
    const oe = openExecBox(n);
    if (oe || n.open_exec) add({ sec: 'commands', key: 'openexec', label: "Everyone's commands", hint: 'This node cannot confine commands to their own files. Turn on to let every account\'s tasks run commands here; otherwise only admins\' tasks do.', val: oe || '<span class="muted">On (shows when the node is online)</span>', txt: 'On', def: 'off', changed: !!n.open_exec, reset: { open_exec: false } });
    add({ sec: 'commands', key: 'tools', label: 'Tools', hint: 'Programs commands can use here. Outpost can install Go, Chromium, OpenSCAD and, on Linux, Node.js and a C compiler itself.', val: toolsBox(n) || '<span class="muted">Shows when the node is online</span>', wide: true });
  }
  // Storage
  const st = storageBox(n);
  add({ sec: 'storage', key: 'usage', label: 'Storage use and limit', hint: 'The most disk Outpost may use here, and what happens when a model would go over it.',
    val: st || '<span class="muted">Shows when the node is online</span>', wide: true, txt: n.storage_limit_gb ? `${+n.storage_limit_gb.toFixed(1)} GB${n.storage_full === 'refuse' ? ', refuse when full' : ''}` : 'refuse when full', def: 'no limit', changed: !!n.storage_limit_gb || n.storage_full === 'refuse', reset: { storage_limit_gb: 0, storage_full: '' } });
  const stored = h.models || [], loaded = hb.loaded_model, inUse = new Set([loaded, n.load_prefs && n.load_prefs.name].filter(Boolean));
  if (stored.length) add({ sec: 'storage', key: 'models', label: 'Models stored here', hint: 'Unused models are removed first when room is needed.',
    val: stored.map((m) => `${esc(m.name)}${inUse.has(m.name) ? ' <span class="muted">(in use)</span>' : ` <a href="#" data-act="rm-node-model" data-id="${n.id}" data-name="${esc(m.name)}" title="Delete from this node" aria-label="Delete ${esc(m.name)} from this node">×</a>`}`).join(', '), act: n.online ? nsetLink(n, 'clean', 'Clean up…') : '', wide: true });
  const cc = n.online && hb.storage && hb.storage.chat_caches;
  if (cc) add({ sec: 'storage', key: 'chatcache', label: 'Chat caches', hint: 'What models have already read of chats, saved so a returning chat answers sooner. Each is encrypted with its chat\'s own key, which only the controller keeps. Keep or session-only is set for the whole cluster in Settings → Models.',
    val: `<b>${bytes(cc)}</b> <span class="muted">encrypted</span>` });
  // Engine
  const e = nodeVLLM(n);
  add({ sec: 'engine', key: 'llama', label: 'llama.cpp', hint: 'The default engine: runs GGUF models.', val: h.runtime ? `<b>${esc(h.runtime.build)}</b> · ${esc(h.runtime.variant)}` : '<span class="muted">Installs on the first load</span>' });
  if (e && (e.version || e.installing || e.eligible)) {
    let val, act = '';
    if (e.installing) val = '<span class="muted">Installing…</span>';
    else if (e.version) {
      const nv = vllmNewer(e);
      val = `<b>${esc(e.version)}</b>${e.bytes ? ' · ' + bytes(e.bytes) : ''}${nv ? ` · <span class="muted">${esc(nv)} available</span>` : ''}`;
      act = (nv ? `<button class="small primary" data-act="vllm-install" data-id="${n.id}" data-version="${esc(nv)}" title="Installed beside ${esc(e.version)}. If the new version does not start a model here, Outpost goes back to ${esc(e.version)} by itself.">Update</button>` : `<a href="#" data-act="vllm-check" data-id="${n.id}">Check for updates</a>`) + ` <a href="#" data-act="vllm-remove" data-id="${n.id}">Remove</a>`;
    } else { val = '<span class="muted">Can run here</span>'; act = `<button class="small" data-act="vllm-install" data-id="${n.id}" data-version="">Install vLLM…</button>`; }
    add({ sec: 'engine', key: 'vllm', label: 'vLLM', hint: 'Runs Hugging Face folder models on NVIDIA cards and serves many requests at once. Not on vLLM: memory pooling and chat caches kept on the node.' + (e.note ? ' ' + e.note : ''), val, act, txt: e.version ? e.version + ' installed' : '', def: 'not installed', changed: !!e.version });
    if (e.version) add({ sec: 'engine', key: 'vllmidle', label: 'vLLM unloads when idle', hint: 'vLLM takes minutes to start again, so its models stay loaded unless you turn this on. The wait is the same as for llama.cpp models here.',
      val: `<button type="button" class="nset-tog${n.engine_idle ? ' on' : ''}" role="switch" aria-checked="${!!n.engine_idle}" aria-label="vLLM unloads when idle" data-act="engine-idle" data-id="${n.id}" data-on="${n.engine_idle ? '' : '1'}"><i></i></button>`, txt: n.engine_idle ? 'On' : 'Off', def: 'off', changed: !!n.engine_idle, reset: { engine_idle: false } });
  }
  if (canAttach(n) || h.attach || attached) {
    const at = h.attach;
    add({ sec: 'engine', key: 'attach', label: 'Attached model server', hint: 'A server that already runs on this machine, such as vLLM or Strata, used instead of llama.cpp. Admins only.',
      val: at ? `<b>${esc(hb.engine || at.label || 'Server')}</b> at <span class="mono">${esc(at.url)}</span>${at.has_key ? ' · key set' : ''}` : '<span class="muted">None</span>',
      act: at ? (at.remote ? '<span class="muted small">Set on the node: <code>outpost engine detach</code></span>' : attachBtns(n)) : canAttach(n) && !managed ? `<button class="small" data-act="attach" data-id="${n.id}">Attach…</button>` : '' });
  }
  // Identity
  const cpu = h.cpu || {};
  add({ sec: 'identity', key: 'name', label: 'Name', val: `<b>${esc(nodeName(n))}</b>`, act: nsetLink(n, 'rename', 'Rename') });
  add({ sec: 'identity', key: 'labels', label: 'Labels', hint: 'Used to pick nodes for work and to filter the list.', val: (n.labels || []).length ? n.labels.map((l) => `<span class="label-chip">${esc(l)}</span>`).join(' ') : '<span class="muted">None</span>', act: nsetLink(n, 'labels', 'Edit') });
  add({ sec: 'identity', key: 'machine', label: 'Machine', val: `${esc(cpu.model || 'CPU')} · ${cpu.cores || '?'}C/${cpu.threads || '?'}T · ${esc(sysName(h.os, h.arch))}${h.agent_version ? ' · v' + esc(h.agent_version) : ''}${n.addr ? ' · ' + esc(nodeAddr(n)) : ''}` });
  add({ sec: 'identity', key: 'remove', label: 'Remove this node', hint: 'Forgets the node. To add it again, run the install command on it.', val: '', act: `<button class="small danger" data-act="remove" data-id="${n.id}">Remove…</button>` });
  return rows;
}
const nsetChanged = (n) => nsetRows(n).filter((r) => r.changed);

// ---------- the details panel ----------
function nodePanel(n) {
  const hb = n.online ? n.heartbeat || {} : {};
  const attached = hb.engine && !hb.engine_managed;
  const quick = [];
  if (n.online && !n.lending_to && !attached) quick.push(`<div class="nset-row"><div class="nset-l"><span>Model control</span><small>Automatic: Outpost may load and remove models here. Manual: only you do</small></div><div class="nset-v">${nsetControlSeg(n)}</div></div>`);
  quick.push(`<div class="nset-row"><div class="nset-l"><span>Allow commands</span><small>Needed for tests and Run code</small></div><div class="nset-v">${nsetSwitch('data-exec', n, n.exec_enabled, 'Allow commands')}</div></div>`);
  if (n.online && canPause(n)) quick.push(`<div class="nset-row"><div class="nset-l"><span>Pause</span></div><div class="nset-v">${hb.paused ? `<button class="small" data-act="node-resume" data-id="${n.id}">${restWhy(n) ? 'Work anyway' : 'Resume'}</button>` : pausePicker(n)}</div></div>`);
  const ch = nsetChanged(n).filter((r) => r.key !== 'exec' && r.key !== 'control');
  const changed = ch.length ? `<div class="nset-h">Changed from the defaults · ${ch.length}</div><div class="nset-card">${ch.map((r) => `<div class="nset-row"><div class="nset-l"><span><i class="nset-dot"></i>${esc(r.label)}${r.txt ? `: <b>${esc(r.txt)}</b>` : ''}</span><small>default: ${esc(r.def)}</small></div>
      <div class="nset-v"><button class="small" data-act="nset-open" data-id="${n.id}" data-focus="${r.key}">Edit</button>${r.reset ? `<button class="small" data-act="nset-reset" data-id="${n.id}" data-key="${r.key}" title="Put back the default (${esc(r.def)})" aria-label="Reset ${esc(r.label)} to the default">Reset</button>` : ''}</div></div>`).join('')}</div>`
    : '<div class="sub nset-none">All other settings use the defaults.</div>';
  const sf = storageFacts(n);
  const stor = sf ? `<div class="nset-h">Storage</div><div class="sub nset-stor" title="${esc(sf.text)}">${esc(sf.text)}${sf.full ? ' <span class="nv-chip nv-warn">At limit</span>' : ''}</div>${bar(sf.pct, sf.full ? 'hot' : '')}` : '';
  return `${nodeCard(n, true)}
    <div class="nset-h">Quick settings</div><div class="nset-card">${quick.join('')}</div>
    ${changed}${stor}
    <div class="node-foot nset-foot">
      <button class="small nset-all" data-act="nset-open" data-id="${n.id}" title="Every setting of this node in one window">All settings…</button>
      <button class="small" data-act="restart" data-id="${n.id}" ${n.online && !n.restarting ? '' : 'disabled'} title="Restart the Outpost service on this node">${n.restarting ? 'Restarting…' : 'Restart'}</button>
      <button class="small" data-act="logs" data-id="${n.id}" ${n.online ? '' : 'disabled'} title="Show this node's recent log">Logs</button>
      <button class="small" data-act="run" data-id="${n.id}" ${n.online && n.exec_enabled ? '' : 'disabled'} title="${n.exec_enabled ? 'Run a command on this node' : 'Turn on Allow commands first'}">Run…</button>
      <span class="u20"></span>
      <button class="small danger" data-act="remove" data-id="${n.id}">Remove</button>
    </div>`;
}

// ---------- the All settings window ----------
function nsetOrder() {
  return nodeOrder.length ? nodeOrder : state.nodes.map((n) => n.id);
}
function nsetMatch(r, q) {
  if (!q) return true;
  const sec = (NSET_SECS.find((s) => s[0] === r.sec) || [])[1] || '';
  return (r.label + ' ' + (r.hint || '') + ' ' + sec + ' ' + r.key).toLowerCase().includes(q);
}
function nsetMark(text, q) {
  const t = esc(text);
  if (!q) return t;
  const i = text.toLowerCase().indexOf(q);
  return i < 0 ? t : esc(text.slice(0, i)) + '<mark>' + esc(text.slice(i, i + q.length)) + '</mark>' + esc(text.slice(i + q.length));
}
function nsetRowHTML(r, q) {
  const cls = `nset-row${r.wide ? ' wide' : ''}${r.changed ? ' chg' : ''}${nset.flashKey === r.key && Date.now() < nset.flashUntil ? ' focus' : ''}`;
  const def = r.changed && r.def ? `<span class="nset-def">default: ${esc(r.def)}</span>` : '';
  const reset = r.changed && r.reset ? `<a href="#" data-act="nset-reset" data-id="${nset.id}" data-key="${r.key}">Reset</a>` : '';
  const label = `<div class="nset-l"><span>${r.changed ? '<i class="nset-dot" title="Changed from the default"></i>' : ''}${nsetMark(r.label, q)}</span>${r.hint ? `<small title="${esc(r.hint)}">${esc(r.hint)}</small>` : ''}</div>`;
  if (r.wide) return `<div class="${cls}" data-key="${r.key}">${label}<div class="nset-a">${r.act || ''}${reset}</div><div class="nset-w">${r.val}${def ? `<div>${def}</div>` : ''}</div></div>`;
  return `<div class="${cls}" data-key="${r.key}">${label}<div class="nset-v">${r.val}${def}</div><div class="nset-a">${r.act || ''}${reset}</div></div>`;
}
function renderNodeSettings() {
  const ov = $('modal-nset');
  if (!nset.id || ov.classList.contains('hidden')) return;
  const n = nodeById(nset.id);
  if (!n) { closeModal('modal-nset'); return; }
  const f = nodeFacts(n), [st, cls] = nodeStatus(n, f);
  const order = nsetOrder(), at = order.indexOf(n.id);
  const go = (id, label, t) => `<button class="small" data-act="nset-go" data-id="${id || ''}" ${id ? '' : 'disabled'} title="${label}" aria-label="${label}">${t}</button>`;
  const all = nsetRows(n), q = nset.q.trim().toLowerCase();
  const nCh = all.filter((r) => r.changed).length;
  setHTML('nset-head', `<span class="dot ${f.dot}"></span><b class="nset-name" id="modal-nset-title">${esc(nodeName(n))}</b><span class="nv-pill nv-p-${cls}"><i></i>${st}</span>
    <span class="muted small nset-of">settings${at >= 0 ? ` · ${at + 1} of ${order.length}` : ''}</span>${order.length > 1 ? go(order[at - 1], 'Previous node', '‹') + go(order[at + 1], 'Next node', '›') : ''}`);
  setHTML('nset-only', `<button type="button" class="${nset.only ? '' : 'on'}" data-act="nset-only" data-on="" aria-pressed="${!nset.only}">All</button><button type="button" class="${nset.only ? 'on' : ''}" data-act="nset-only" data-on="1" aria-pressed="${nset.only}">Changed (${nCh})</button>`);
  const shown = all.filter((r) => nsetMatch(r, q) && (!nset.only || r.changed));
  const secs = NSET_SECS.map(([k, t]) => [k, t, shown.filter((r) => r.sec === k)]);
  setHTML('nset-nav', secs.map(([k, t, rs]) => `<button type="button" class="nset-nav-i${rs.length ? '' : ' none'}" data-act="nset-sec" data-sec="${k}">${t}${(q || nset.only) && rs.length ? `<span class="nset-n">${rs.length}</span>` : ''}</button>`).join(''));
  const card = ([k, t, rs]) => rs.length ? `<section class="nset-sec" id="nset-sec-${k}"><h3>${t}</h3>${rs.map((r) => nsetRowHTML(r, q)).join('')}</section>` : '';
  const filtered = !!(q || nset.only);
  const left = secs.filter(([k]) => ['model', 'commands', 'engine'].includes(k)), right = secs.filter(([k]) => ['power', 'storage', 'identity'].includes(k));
  const empty = !shown.length ? `<div class="empty">${q ? `No settings match “${esc(nset.q.trim())}”.` : 'Nothing is changed from the defaults on this node.'}</div>` : '';
  setHTML('nset-body', (filtered && shown.length ? `<div class="sub nset-count">${shown.length} setting${shown.length === 1 ? '' : 's'}${q ? ` ${shown.length === 1 ? 'matches' : 'match'} “${esc(nset.q.trim())}”` : ' changed from the defaults'}</div>` : '') + empty
    + (filtered ? `<div class="nset-one">${secs.map(card).join('')}</div>` : `<div class="nset-cols"><div>${left.map(card).join('')}</div><div>${right.map(card).join('')}</div></div>`));
  if (nset.focus) {
    const key = nset.focus; nset.focus = '';
    const row = document.querySelector(`#nset-body .nset-row[data-key="${CSS.escape(key)}"]`) || document.querySelector(`#nset-sec-${CSS.escape(key)} .nset-row`);
    const sec = $('nset-sec-' + key) || (row && row.closest('.nset-sec'));
    if (row) { nset.flashKey = row.dataset.key; nset.flashUntil = Date.now() + 4000; row.classList.add('focus'); setTimeout(() => { const r = document.querySelector(`#nset-body .nset-row[data-key="${CSS.escape(row.dataset.key)}"]`); if (r) r.classList.remove('focus'); }, 4000); }
    (row || sec || {}).scrollIntoView && (row || sec).scrollIntoView({ block: 'center' });
  }
}
// The address decides whether the window is open: #/nodes/<id>/settings[?focus=<key>].
function nodeSettingsRoute() {
  if (/^#\/nodes\?/.test(location.hash)) nsetTableRoute();
  const m = location.hash.match(/^#\/nodes\/([\w.-]+)\/settings(?:\?focus=([\w-]+))?$/);
  if (!m) { nsetWant = null; if (!$('modal-nset').classList.contains('hidden')) { nset.closing = true; closeModal('modal-nset'); nset.closing = false; } nset.id = null; return; }
  nsetWant = { id: m[1], focus: m[2] || '' };
  nsetApply();
}
function nsetApply() {
  if (!nsetWant || !state) return;
  const { id, focus } = nsetWant; nsetWant = null;
  if (!nodeById(id)) { toast('That node is not in this cluster.'); history.replaceState(null, '', '#/nodes'); return; }
  const changing = nset.id !== id;
  nset.id = id; nset.focus = focus;
  if (changing) { nset.q = ''; nset.only = false; $('nset-q').value = ''; }
  if (nodeView === 'list' && nodeDrawer !== id) { nodeDrawer = id; renderNodes(); }
  if ($('modal-nset').classList.contains('hidden')) openModal('modal-nset');
  if (changing) $('nset-body').scrollTop = 0;
  renderNodeSettings();
}
function openNodeSettings(id, focus) {
  const h = `#/nodes/${id}/settings${focus ? '?focus=' + focus : ''}`;
  if (location.hash === h) { nsetWant = { id, focus: focus || '' }; nsetApply(); } else location.hash = h;
}
// Called by closeModal (dialogs.js) when the window closes by Esc, the ✕ or a click outside.
function nsetClosed() {
  nset.id = null;
  if (!nset.closing && /^#\/nodes\/[\w.-]+\/settings/.test(location.hash)) history.replaceState(null, '', '#/nodes');
}
$('nset-q').addEventListener('input', () => { nset.q = $('nset-q').value; renderNodeSettings(); });
// nsetNum reads a typed number whole: parseFloat took "1 TB" for 1 and "8,5" for 8. The comma in "1,000" is no decimal one.
const nsetNum = (v) => { const t = v.trim(); return t ? Number(/^[1-9]\d{0,2}(,\d{3})+(\.\d+)?$/.test(t) ? t.replaceAll(',', '') : t.replace(',', '.')) : NaN; };
async function nsetSetTps(id) {
  const n = nodeById(id);
  const v = await askText('Target speed for this node, in tok/s', String(+(n.target_tps || 8)), { body: 'Pick best and Recommended choose models that reach about this speed here. 8 is the default.' });
  if (v === null) return;
  const x = nsetNum(v);
  if (!(x > 0)) { toast('Use a number of tokens per second, like 8 or 20'); return; }
  try { await post(`/api/nodes/${id}/settings`, { target_tps: x === 8 ? 0 : x }); toast('Saved'); } catch (e) { toast(e.message); }
}
async function nsetReset(id, key) {
  const n = nodeById(id), r = n && nsetRows(n).find((x) => x.key === key);
  if (!r || !r.reset) return;
  if (key === 'exec' && n.running_jobs && !await askConfirm(`Turn off Allow commands on ${nodeName(n)}? Its running commands finish; no new ones start.`)) return;
  try { await post(`/api/nodes/${id}/settings`, r.reset); toast(`${r.label}: back to the default (${r.def})`); } catch (e) { toast(e.message); }
}
document.addEventListener('click', (e) => {
  const el = e.target.closest('[data-act^="nset-"]');
  if (!el) return;
  e.preventDefault();
  const id = el.dataset.id;
  switch (el.dataset.act) {
    case 'nset-open': openNodeSettings(id, el.dataset.focus || ''); break;
    case 'nset-go': if (id) { const step = stepLabel('nset-head'); history.replaceState(null, '', `#/nodes/${id}/settings`); nsetWant = { id, focus: '' }; nsetApply(); const b = stepButton($('nset-head'), step); if (b) b.focus({ preventScroll: true }); } break;
    case 'nset-close': closeModal('modal-nset'); break;
    case 'nset-only': nset.only = el.dataset.on === '1'; renderNodeSettings(); break;
    case 'nset-sec': { const s = $('nset-sec-' + el.dataset.sec); if (s) s.scrollIntoView({ block: 'start', behavior: 'smooth' }); break; }
    case 'nset-tps': nsetSetTps(id).then(refresh); break;
    case 'nset-reset': nsetReset(id, el.dataset.key).then(refresh); break;
  }
});

// ---------- the Settings table: every node's settings in one table (Nodes page, List / Settings) ----------
// Bold = changed from the default. A click on a cell opens that node's window at that setting. Tick boxes
// feed the bulk bar (node-actions.js), whose Set… changes one setting on every ticked node.
// Address: #/nodes?view=settings&focus=<column> opens this view with that column marked (a chat's Run code
// alert uses focus=exec when no node allows commands).
const NSET_COLS = [['control', 'Model control'], ['idle', 'Unloads idle'], ['keepfree', 'Keep free'], ['yield', 'Yield GPU'], ['exec', 'Commands'], ['sandbox', 'Sandbox'],
  ['sleep', 'Sleeps'], ['hours', 'Works'], ['usage', 'Storage limit'], ['speed', 'Target speed'], ['vllm', 'vLLM'], ['attach', 'Model server']];
let nstFocus = '', nstFocusUntil = 0;
function nsetCell(n, key, r) {
  const h = n.hello || {};
  switch (key) {
    case 'control': return nsetManual(n) ? 'Manual' : 'Automatic';
    case 'idle': return n.idle_unload_effective || '1h';
    case 'keepfree': return nsetKeepFree(n) || 'None';
    case 'yield': return r ? (n.yield_gpu !== false ? 'On' : 'Off') : '';
    case 'exec': return n.exec_enabled ? 'Allowed' : 'Off';
    case 'sandbox': return n.exec_enabled ? (n.sandbox || 'Default') : '';
    case 'sleep': return r ? (n.sleep_after ? 'After ' + n.sleep_after : 'Never') : '';
    case 'hours': return n.hours ? hoursText(n.hours) : 'Any time';
    case 'usage': return n.storage_limit_gb ? `${+n.storage_limit_gb.toFixed(1)} GB` : 'None';
    case 'speed': return `${+(n.target_tps || 8)} tok/s`;
    case 'vllm': { const e = nodeVLLM(n); return e ? (e.installing ? 'Installing' : e.version ? e.version : e.eligible ? 'Can install' : '') : ''; }
    case 'attach': return h.attach ? ((n.heartbeat || {}).engine || h.attach.label || 'Attached') : '';
  }
  return '';
}
function nodeSettingsTable(ns) {
  const live = Date.now() < nstFocusUntil ? nstFocus : '';
  const th = NSET_COLS.map(([k, t]) => `<th class="${k === live ? 'nst-focus' : ''}" data-col="${k}">${t}</th>`).join('');
  nodeOrder = ns.map((n) => n.id);
  const drawn = nodeCut('settings', ns);
  const rows = drawn.map((n) => {
    const rs = {}; nsetRows(n).forEach((r) => { rs[r.key] = r; });
    const f = nodeFacts(n);
    const td = NSET_COLS.map(([k, t]) => {
      const r = rs[k], v = nsetCell(n, k, r);
      return `<td class="${k === live ? 'nst-focus' : ''}${v ? '' : ' muted'}" data-act="nset-open" data-id="${esc(n.id)}" data-focus="${k}" title="${esc(t)} on ${esc(nodeName(n))}${r && r.changed ? ' (changed; default: ' + esc(r.def) + ')' : ''}">${v ? (r && r.changed ? `<b>${esc(v)}</b>` : `<span class="muted">${esc(v)}</span>`) : '—'}</td>`;
    }).join('');
    return `<tr data-id="${esc(n.id)}"><td class="nst-box">${nkBox(n)}</td><td class="nst-name" data-act="nset-open" data-id="${esc(n.id)}"><span class="dot ${f.dot}"></span> <b><button type="button" class="row-btn" aria-label="Settings of ${esc(nodeName(n))}">${esc(nodeName(n))}</button></b></td>${td}</tr>`;
  }).join('');
  return `<div class="nst-note sub">Bold: changed from the default. Click a value to change it, or select nodes and use <b>Set…</b> to change one setting on all of them.</div>
    <div class="nv-box nst-wrap"><table class="nst"><thead><tr><th class="nst-box">${nkGroupBox(ns).replace(' select all', '')}</th><th>Node</th>${th}</tr></thead><tbody>${rows}</tbody></table></div>${nodeMoreHTML('settings', ns, drawn)}`;
}
// #/nodes?view=settings&focus=<column>
function nsetTableRoute() {
  const m = location.hash.match(/^#\/nodes\?(.+)$/);
  if (!m) return;
  const q = new URLSearchParams(m[1]);
  if (q.get('view') === 'settings') { nodeView = 'settings'; nodeDrawer = null; }
  const f = q.get('focus') || '';
  if (f && NSET_COLS.some(([k]) => k === f)) { nstFocus = f; nstFocusUntil = Date.now() + 6000; setTimeout(() => { if (page === 'nodes') renderNodes(); }, 6100); }
  history.replaceState(null, '', '#/nodes');
  if (state) renderNodes();
  setTimeout(() => { const c = document.querySelector('#nodes th.nst-focus'); if (c) c.scrollIntoView({ block: 'nearest', inline: 'center' }); }, 50);
}

// Set… in the bulk bar: one setting on every ticked node.
const NKSET = {
  control: { label: 'Model control', opts: [['auto', 'Automatic'], ['manual', 'Manual']], body: (v) => ({ model_control: v }), reset: { model_control: 'auto' } },
  idle: { label: 'Unloads when idle', ph: 'For example 30m or 2h; 0 means never', body: (v) => ({ idle_unload: v.trim() }), reset: { idle_unload: '' } },
  keepfree: { label: 'Keep memory free for other programs', ph: 'GB of GPU memory, GB of RAM: for example 4, 8', body: (v) => { const p = v.split(/[,\s]+/).filter(Boolean).map(Number); if (!p.length || p.length > 2 || p.some((x) => !(x >= 0))) throw new Error('Use numbers of GB, like 4 or 4, 8'); return { keep_free_vram_gb: p[0], keep_free_ram_gb: p[1] || 0 }; }, reset: { keep_free_vram_gb: 0, keep_free_ram_gb: 0 } },
  yield: { label: 'Yield GPU to other programs', opts: [['1', 'On'], ['0', 'Off']], body: (v) => ({ yield_gpu: v === '1' }), reset: { yield_gpu: true } },
  exec: { label: 'Allow commands', opts: [['1', 'Allowed'], ['0', 'Off']], body: (v) => ({ exec_enabled: v === '1' }), reset: { exec_enabled: false } },
  sandbox: { label: 'Sandbox', opts: [['', 'Default (Settings)'], ['strict', 'strict'], ['basic', 'basic'], ['off', 'off']], body: (v) => ({ sandbox: v }), reset: { sandbox: '' } },
  sleep: { label: 'Sleeps when idle', ph: 'For example 30m or 2h; empty means never', body: (v) => ({ sleep_after: v.trim() }), reset: { sleep_after: '' } },
  usage: { label: 'Storage limit', ph: 'GB; 0 means no limit', body: (v) => { const x = nsetNum(v); if (!(x >= 0)) throw new Error('Use a number of GB, like 200'); return { storage_limit_gb: x }; }, reset: { storage_limit_gb: 0 } },
  speed: { label: 'Target speed', ph: 'tok/s; 8 is the default', body: (v) => { const x = nsetNum(v); if (!(x > 0)) throw new Error('Use a number of tokens per second, like 8 or 20'); return { target_tps: x === 8 ? 0 : x }; }, reset: { target_tps: 0 } },
};
function nksetFill() {
  const k = $('nkset-key').value, d = NKSET[k], ns = nkPickedNodes();
  const sel = $('nkset-sel'), txt = $('nkset-val');
  sel.classList.toggle('hidden', !d.opts); txt.classList.toggle('hidden', !!d.opts);
  if (d.opts) sel.innerHTML = d.opts.map(([v, t]) => `<option value="${esc(v)}">${esc(t)}</option>`).join('');
  else { txt.placeholder = d.ph || ''; txt.value = ''; }
  const now = ns.map((n) => { const r = nsetRows(n).find((x) => x.key === k); const v = nsetCell(n, k, r); return `${esc(nodeName(n))}: ${v ? esc(v) : 'n/a'}${r && !r.changed ? ' (default)' : ''}`; });
  setHTML('nkset-now', `Now: ${now.join(' · ')}`);
  $('nkset-err').classList.add('hidden');
}
function openBulkSet() {
  const ns = nkPickedNodes();
  if (!ns.length) return;
  $('nkset-count').textContent = `${ns.length} node${ns.length === 1 ? '' : 's'}`;
  if (!$('nkset-key').options.length) $('nkset-key').innerHTML = Object.entries(NKSET).map(([k, d]) => `<option value="${k}">${esc(d.label)}</option>`).join('');
  nksetFill();
  openModal('modal-nkset');
}
async function nksetGo(reset) {
  const k = $('nkset-key').value, d = NKSET[k], ns = nkPickedNodes();
  let body;
  try { body = reset ? d.reset : d.body(d.opts ? $('nkset-sel').value : $('nkset-val').value); } catch (e) { $('nkset-err').textContent = e.message; $('nkset-err').classList.remove('hidden'); return; }
  if (k === 'exec' && body.exec_enabled && !await askConfirm(`Allow commands on ${ns.length} node${ns.length === 1 ? '' : 's'}? Tasks, tests and chats with Run code may then run shell commands there, inside each node's sandbox.`, { ok: 'Allow' })) return;
  closeModal('modal-nkset');
  nkRun(`${d.label}${reset ? ': default' : ''}`, ns, (n) => post(`/api/nodes/${n.id}/settings`, body));
}
$('nkset-key').addEventListener('change', nksetFill);
$('nkset-go').onclick = () => nksetGo(false);
$('nkset-reset').onclick = () => nksetGo(true);
