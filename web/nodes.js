'use strict';
// Nodes page. Plain script, no modules: shares globals with app.js and loads after it (see index.html).

// ---------- nodes ----------
// benchLine shows a node's measured speed, a running or failed benchmark, and the re-run link.
function benchLine(n, loaded, ready) {
  if (!loaded || !n.online) return '';
  const b = n.bench && n.bench.model === loaded ? n.bench : null;
  const f = n.bench_fail && n.bench_fail.model === loaded ? n.bench_fail : null;
  const label = b || f ? 'Re-run' : 'Run';
  const rerun = n.benching ? '' : ready ? ` <span class="nowrap">· <a href="#" data-act="benchmark" data-id="${n.id}" title="Measure this node's speed again">${label} benchmark</a></span>`
    : ` · <span class="muted" title="The benchmark can run once the model has finished loading">${label} benchmark (model loading…)</span>`;
  let txt;
  if (n.benching) txt = 'Benchmarking…';
  else if (b) txt = `Speed ${b.tok_per_s.toFixed(1)} tok/s${b.prompt_tps ? ' · reads ' + Math.round(b.prompt_tps) + ' tok/s' : ''}${b.samples ? ' · ' + b.samples + ' subtask' + (b.samples === 1 ? '' : 's') : b.light ? ' · short benchmark' : ' · benchmark'}`;
  else if (f) txt = `<span class="muted" title="${esc(f.error)}">Benchmark failed (${esc(cut(f.error, 60))}); retries in a few minutes with a shorter test. Real subtasks fill in the speed meanwhile.</span>`;
  else txt = '<span class="muted">Not benchmarked yet</span>';
  const p = n.load_prefs && n.load_prefs.name === loaded ? n.load_prefs : {};
  const serve = [p.cache_type ? ({ q8_0: '8-bit', f8_e4m3: '8-bit float' }[p.cache_type] || '4-bit') + ' cache' : '', p.parallel > 1 ? p.parallel + ' calls at once' : '', p.draft ? 'draft ' + esc(p.draft) : ''].filter(Boolean).join(' · ');
  return `<div class="sub wrap u15" title="Benchmark when the model loaded, then a rolling average of real subtasks">${txt}${rerun}${serve ? ` <span class="muted">· ${serve}</span>` : ''}</div>`;
}

// Nodes page views: List (grouped rows, details panel on the right) and the Settings table
// (every node's settings in one table). The old Grid and Detailed list views are gone.
const NODE_VIEWS = ['list', 'settings']; // settings: the Settings table (nodesettings.js)
let nodeView = 'list', nodeLabel = '';
let nodeQuery = '', nodeChip = 'all', nodeSort = 'status';
try { const v = localStorage.getItem('outpost.nodeSort'); if (['status', 'name', 'speed'].includes(v)) nodeSort = v; } catch (e) { /* storage blocked */ }
// Clusters of NODE_FILTER_MIN nodes or more get the filter bar and the compact cards and rows.
const nodesDense = (nodes) => nodes.length >= NODE_FILTER_MIN;
// A node that can update (or is updating) shows a small chip by its name; the update bar above the list
// holds the buttons. In the list the chip only says "update" (long names leave no room for the version, which is in its
// tooltip); the node's details (full) name the version. The chip and the thin progress bar read the same node.update state the Updates table used.
function nodeUpdChip(n, full) {
  const u = n.update, recent = u && (srvNow() - new Date(u.updated)) < 600000;
  const ro = state.rollout, ue = state.update_everything;
  const running = (ro && !ro.ended) || (ue && !ue.ended);
  let t = '', cls = '', pct = null;
  if (u && UPD_BUSY.includes(u.state) && recent) {
    t = 'updating…'; cls = ' run';
    pct = u.state === 'downloading' && u.bytes_total ? 100 * u.bytes_done / u.bytes_total : u.state === 'sent' ? 2 : u.state === 'downloading' ? 5 : u.state === 'installing' ? 85 : 95;
  } else if (u && u.state === 'failed' && recent) { t = 'update failed'; cls = ' bad'; }
  else if (u && u.state === 'done' && recent) { t = '✓ updated'; cls = ' run'; }
  else if (n.update_to) { t = running ? 'waits' : full ? '↑ v' + n.update_to : '↑ update'; }
  if (!t) return { chip: '', bar: '' };
  // In the details of a node that is ready for it, the chip is the button that updates it.
  if (full && !cls && !running && n.update_to && n.online && !n.running_jobs && me.role === 'admin') return { chip: `<button type="button" class="upd-chip" data-act="node-update" data-id="${n.id}" title="Update this node to v${esc(n.update_to)}">${esc(t)} · Update</button>`, bar: '' };
  return { chip: `<span class="upd-chip${cls}" title="${u && u.state === 'failed' ? esc(u.error || '') : n.update_to ? 'Update to v' + esc(n.update_to) + ' available' : ''}">${esc(t)}</span>`, bar: pct == null ? '' : `<div class="upd-cardprog">${bar(pct, 'good')}</div>` };
}
let nodeDrawer = null; // node whose details panel is open over the List view
// A saved view that no longer exists (the removed Grid and Detailed list) is dropped, so everyone lands on the List.
try { const v = localStorage.getItem('outpost.nodeView'); if (NODE_VIEWS.includes(v)) nodeView = v; else if (v) localStorage.removeItem('outpost.nodeView'); } catch (e) { /* storage blocked */ }
function setNodeView(v) {
  if (!NODE_VIEWS.includes(v)) return;
  nodeView = v;
  try { localStorage.setItem('outpost.nodeView', v); } catch (e) { /* storage blocked */ }
  renderNodes();
}

// spanWords: a length of time in its largest unit ("3 hours").
function spanWords(secs) {
  const s = Math.abs(secs), [n, u] = s >= 2 * 31536000 ? [s / 31536000, 'year'] : s >= 172800 ? [s / 86400, 'day'] : s >= 7200 ? [s / 3600, 'hour'] : [s / 60, 'minute'];
  return `${Math.round(n)} ${u}${Math.round(n) === 1 ? '' : 's'}`;
}

// nodeAddr is a node's address without the port. An IPv6 one has colons of its own: [fd00::12]:40312.
const nodeAddr = (n) => n.addr.replace(/:\d+$/, '').replace(/^\[|\]$/g, '');

// nodeFacts gathers what the list views show for one node.
function nodeFacts(n) {
  const h = n.hello || {}, hb = n.online ? n.heartbeat : null;
  const loaded = hb && hb.loaded_model, ready = hb && hb.inference_ready;
  const g = (h.gpus || [])[0];
  const vram = g && hb && hb.vram_used_bytes && g.vram_bytes ? 100 * hb.vram_used_bytes[0] / g.vram_bytes : null;
  const b = n.bench && loaded && n.bench.model === loaded ? n.bench : null;
  const issues = [];
  const o = state.ops && state.ops[n.id];
  if (n.health) issues.push({ lvl: n.health === 'red' ? 'bad' : 'warn', short: n.health === 'red' ? 'Unreliable' : 'Shaky', text: n.health_note, act: 'health-reset', fix: 'Reset health' });
  if (n.clock_off) issues.push({ lvl: 'warn', short: 'Clock off', text: `Its clock is ${spanWords(n.clock_off)} ${n.clock_off > 0 ? 'ahead of' : 'behind'} the controller's. It still works; turn on time sync on the machine that is wrong.` });
  if (!n.online && n.asleep_since) issues.push({ lvl: 'off', short: asleepWord(n), text: asleepText(n), ...(n.can_wake ? { act: 'wake', fix: 'Wake' } : {}) });
  else if (!n.online) issues.push({ lvl: 'off', short: 'Offline', text: n.last_seen ? `Last seen ${ago(n.last_seen)}.` : 'Never connected.', ...(n.can_wake ? { act: 'wake', fix: 'Wake' } : {}) });
  else {
    if (n.off_hours) issues.push({ lvl: 'info', short: 'Off hours', text: `Outside its working hours (${hoursText(n.hours)}): takes no new work.`, act: 'hours', fix: 'Hours…' });
    const lf = o && o.last_failure && (srvNow() - new Date(o.last_failure.at)) < 3600000 ? o.last_failure : null;
    if (lf) issues.push({ lvl: 'bad', short: 'Failed', text: lf.error || 'The last model operation failed.', act: 'load', fix: 'Load model…' });
    else if (hb && hb.engine && hb.llama_error && !ready) issues.push({ lvl: 'warn', short: 'Server not answering', text: hb.llama_error });
    else if (hb && hb.llama_error && !ready) issues.push({ lvl: 'bad', short: 'Model error', text: hb.llama_error, act: 'load', fix: 'Load model…' });
    const bat = hb && hb.battery;
    if (restWhy(n)) issues.push({ lvl: 'info', short: hb.paused_by === 'heat' ? 'Too hot' : 'On battery', text: pauseText(n), ...(canPause(n) ? { act: 'node-resume', fix: 'Work anyway' } : {}) });
    else if (bat && bat.bypass && !hb.paused) issues.push({ lvl: 'info', short: bat.on_battery ? `Battery${batteryPct(bat)}` : 'Hot', text: bypassText(bat) });
    else if (hb && hb.paused) issues.push({ lvl: 'warn', short: 'Paused', text: pauseText(n), ...(canPause(n) ? { act: 'node-resume', fix: 'Resume' } : {}) });
    if (h.os === 'linux' && ((h.gpus || []).some((x) => x.vendor !== 'apple') || (h.integrated_gpus || []).length) && !h.vulkan_available) issues.push({ lvl: 'warn', short: 'No Vulkan', text: 'GPU found, but no Vulkan driver, so models run on CPU.' });
    if (gpuLost(h)) issues.push({ lvl: 'warn', short: 'GPU not used', text: gpuLost(h) });
    if ((h.missing_drivers || []).length) issues.push({ lvl: 'warn', short: 'GPU driver', text: `${h.missing_drivers.map((g) => g.name || 'A GPU').join(', ')} found, but no Vulkan driver for it, so it is not used.` });
    const st = (hb && hb.storage) || {}, left = h.models_free_bytes || (st.disk_total ? st.disk_free : null); // 0 is a full disk as well as an unknown one
    if (left != null && left < 10 * 1024 ** 3) issues.push({ lvl: 'warn', short: 'Low disk', text: `${bytes(left)} free for models. The next model copy may need a cleanup.`, act: 'clean', fix: 'Clean up…' });
    const sf = storageFacts(n);
    if (sf && sf.full) issues.push({ lvl: 'warn', short: 'At limit', text: `Outpost uses ${bytes(sf.u.total)} of its ${bytes(sf.lim)} storage limit. New models are ${n.storage_full === 'refuse' ? 'refused' : 'only copied after old ones are removed'}.`, act: 'clean', fix: 'Clean up…' });
    const gap = n.version_gap, fixGap = h.container ? 'It runs in a container: start it from the newer image.' : n.update_to ? 'Update it.' : 'Check for updates.';
    if (gap && gap.ignored) issues.push({ lvl: 'warn', short: 'Old version', text: `v${h.agent_version} ignores ${gap.ignored.join('; ')}. ${fixGap}` });
    else if (gap && gap.newer) issues.push({ lvl: 'info', short: 'Newer version', text: `v${h.agent_version}, the controller runs v${state.version}. Update the controller.` });
    else if (gap && !n.update_to) issues.push({ lvl: 'info', short: 'Older version', text: `v${h.agent_version}, the controller runs v${state.version}. ${fixGap}` });
    if (n.exe_update) issues.push({ lvl: 'info', short: 'Old command', text: `Commands typed on this machine run v${n.exe_update.have}, not v${n.exe_update.want}. Open the node for the command that updates it.` });
    if (n.update_to) issues.push({ lvl: 'info', short: 'Update', text: `Runs v${h.agent_version || '?'}; v${n.update_to} is available.`, act: 'node-update', fix: 'Update' });
  }
  const worst = ['bad', 'warn', 'info', 'off'].find((l) => issues.some((i) => i.lvl === l)) || '';
  let model;
  if (n.lending_to) model = `<span class="muted">Lending memory to <b class="nv-ink">${esc(n.lending_to)}</b></span>`;
  else if (!n.online) model = '<span class="muted">—</span>';
  else if (!loaded) model = opActive(n) ? '<span class="muted">Setting up a model…</span>' : '<span class="muted">No model loaded</span>';
  else if (hb.engine && hb.engine_managed) model = `<b>${esc(loaded)}</b> <span class="muted" title="Served by vLLM, which Outpost installed and runs on this node.">· ${hb.idle_unloaded ? 'idle, unloaded' : ready ? (hb.inference_busy ? 'working' : 'ready') : 'starting'} · ${esc(hb.engine)}</span>`;
  else if (hb.engine) model = `<b>${esc(loaded)}</b> <span class="muted" title="Served by a model server this machine's owner attached, not by llama.cpp.">· ${ready ? (hb.inference_busy ? 'working' : 'ready') : 'not answering'} · ${esc(hb.engine)}, attached</span>`;
  else model = `<b>${esc(loaded)}</b> <span class="muted">· ${hb.idle_unloaded ? 'idle, unloaded' : ready ? (hb.inference_busy ? 'working' : 'ready') : 'starting'}${hb.no_pictures ? ' · no pictures' : ''}</span>`;
  const dot = !n.online ? '' : worst === 'bad' ? 'bad' : worst === 'warn' ? 'warn' : restWhy(n) ? 'idle' : ready ? 'on' : (loaded || n.lending_to) ? 'busy' : 'idle';
  return {
    h, hb, loaded, ready, issues, worst, model, dot,
    cpu: hb ? hb.cpu_pct : 0, ram: hb && hb.ram_total_bytes ? 100 * hb.ram_used_bytes / hb.ram_total_bytes : 0, vram,
    tps: b && n.online && !n.lending_to ? b.tok_per_s : null,
    disk: storageFacts(n),
  };
}
const nvTps = (f, big) => f.tps == null ? '<span class="muted">—</span>' : big ? `<span class="nv-tps">${f.tps.toFixed(1)}</span><span class="nv-tpsu">tok/s</span>` : `<span class="nv-spd">${f.tps.toFixed(1)} tok/s</span>`;
const nvChips = (f) => f.issues.map((i) => `<span class="nv-chip nv-${i.lvl}" title="${esc(i.text)}">${esc(i.short)}</span>`).join(' ');

function nodeRow(n, dense) {
  const f = nodeFacts(n), h = f.h;
  const issues = f.issues.filter((i) => i.act !== 'node-update');
  const uc = nodeUpdChip(n);
  const fixIssue = issues.find((i) => i.act);
  const first = issues.find((i) => i.lvl !== 'off');
  const open = nodeDrawer === n.id;
  if (dense) {
    const [st] = nodeStatus(n, f);
    const model = n.lending_to ? `<span class="muted">Lending to ${esc(n.lending_to)}</span>` : !n.online ? `<span class="muted">${n.asleep_since ? asleepWord(n) + ' · since ' + ago(n.asleep_since) : n.last_seen ? 'Offline · seen ' + ago(n.last_seen) : 'Never connected'}</span>`
      : f.loaded ? `<b>${esc(f.loaded)}</b> <span class="muted">· ${esc(st.toLowerCase())}${f.hb && f.hb.engine ? ' · ' + esc(f.hb.engine) + (f.hb.engine_managed ? '' : ', attached') : ''}</span>` : '<span class="muted">No model loaded</span>';
    // Notes of level info stay in the details, except "Old command": only the person at the machine can mend it.
    const told = first && first.lvl !== 'info' ? first : issues.find((i) => i.short === 'Old command');
    const chip = told ? ` ${nvChips({ issues: [told] })}` : '';
    const act = n.online ? (fixIssue && fixIssue.lvl !== 'info' ? `<button class="small primary" data-act="${fixIssue.act}" data-id="${n.id}">${esc(fixIssue.fix)}</button>` : `<button class="small nv-chev" data-act="node-detail" data-id="${n.id}" aria-expanded="${open}" aria-controls="node-drawer" aria-label="Details for ${esc(nodeName(n))}" title="Show or hide all details and controls for this node">›</button>`)
      : n.can_wake ? `<button class="small" data-act="wake" data-id="${n.id}">Wake</button>` : `<button class="small nv-chev" data-act="node-detail" data-id="${n.id}" aria-expanded="${open}" aria-controls="node-drawer" aria-label="Details for ${esc(nodeName(n))}" title="Show or hide all details and controls for this node">›</button>`;
    return `<div class="nv-row dn nv-s-${f.worst}${open ? ' open' : ''}" data-act="node-detail" data-id="${n.id}">
      <span class="dn-first">${nkBox(n)}<span class="dot ${f.dot}"></span></span><b class="nv-ell" title="${esc(nodeName(n))}"><span class="dn-name">${/data-act="node-detail"/.test(act) ? esc(nodeName(n)) : `<button type="button" class="row-btn" data-act="node-detail" data-id="${n.id}" aria-expanded="${open}" aria-controls="node-drawer">${esc(nodeName(n))}</button>`}</span>${uc.chip}</b>
      <span class="nv-ell muted dn-sys">${esc(h.os ? sysName(h.os, '', true) : '?')}${h.agent_version ? ' · v' + esc(h.agent_version) : ''}</span>
      <span class="nv-ell">${model}${chip}</span>
      ${n.online ? `<span class="dn-bars"><span>CPU${bar(f.cpu)}</span><span>RAM${bar(f.ram)}</span><span>${f.vram != null ? 'VRAM' + bar(f.vram) : ''}</span></span>` : '<span class="dn-bars"></span>'}
      <span class="r dn-tps">${f.tps != null ? Math.round(f.tps) + ' tok/s' : '<span class="muted">—</span>'}</span>
      <span class="nv-acts">${act}</span></div>`;
  }
  const sub = first ? `${nvChips({ issues })} ${esc(first.text)}` : opActive(n) ? opView(n).replace(/<button.*?<\/button>|<[^>]+>/g, ' ').trim() : n.online
    ? `${n.running_jobs}/${n.max_jobs} jobs${n.pool_names && n.pool_names.length ? ' · pooled with ' + n.pool_names.map(esc).join(', ') : ''} · commands ${n.exec_enabled ? (n.sandbox ? 'allowed, sandbox ' + n.sandbox : 'allowed') : 'off'}` : '';
  const action = fixIssue ? `<button class="small primary" data-act="${fixIssue.act}" data-id="${n.id}">${esc(fixIssue.fix)}</button>`
    : n.online && !n.lending_to && !(f.hb && f.hb.engine && !f.hb.engine_managed) ? `${bestBtn(n)}<button class="small" data-act="load" data-id="${n.id}">${f.loaded ? 'Change…' : 'Load model…'}</button>` : '';
  return `<div class="nv-row nv-s-${f.worst}${open ? ' open' : ''}" data-act="node-detail" data-id="${n.id}">
    <div class="nv-c1">${nkBox(n)}<span class="dot ${f.dot}"></span><div class="nv-min"><b>${esc(nodeName(n))}</b>${uc.chip}<div class="sub nv-sub">${esc(sysName(h.os, h.arch))}${h.agent_version ? ' · v' + esc(h.agent_version) : ''}${n.addr ? ' · ' + esc(nodeAddr(n)) : ''}</div>${labelChips(n)}</div></div>
    <div class="nv-min"><div class="nv-ell">${f.model}</div><div class="sub nv-sub nv-wrap">${sub}</div></div>
    <div>${n.online ? `<div class="nv-bars"><span>CPU</span>${bar(f.cpu)}<span>RAM</span>${bar(f.ram)}${f.vram != null ? `<span>VRAM</span>${bar(f.vram)}` : ''}${f.disk ? `<span title="${esc(f.disk.text)}">DISK</span><span title="${esc(f.disk.text)}">${bar(f.disk.pct, f.disk.full ? 'hot' : '')}</span>` : ''}</div>` : `<span class="sub">${n.asleep_since ? (n.waking || n.wake_failed ? asleepWord(n) : 'Asleep since ' + ago(n.asleep_since)) : n.last_seen ? 'Last seen ' + ago(n.last_seen) : 'Never connected'}</span>`}</div>
    <div class="r">${nvTps(f, true)}</div>
    <div class="nv-acts">${action}<button class="small" data-act="node-detail" data-id="${n.id}" aria-expanded="${open}" aria-controls="node-drawer" title="Show or hide all details and controls for this node">Details</button></div>
  </div>`;
}

// The list is drawn again every second or so, and with a thousand nodes that took a third of a second each time. So each
// group draws its first NODE_ROWS rows and a button adds more. Trouble has its own group at the top, the node whose
// details are open always has its row, and the filters, the counts and "select all" go by the whole list.
const NODE_ROWS = 100;
const nodeMore = {}; // extra rows asked for, by group
let nodeOrder = []; // ids of every node in the list, drawn or not, in its order
const nodeCut = (key, ns) => { const n = NODE_ROWS + (nodeMore[key] || 0); return ns.length <= n ? ns : ns.filter((x, i) => i < n || x.id === nodeDrawer); };
function nodeMoreHTML(key, ns, drawn) {
  const left = ns.length - drawn.length;
  return left > 0 ? `<p class="nv-more"><button type="button" class="link-btn" data-act="node-more" data-key="${esc(key)}">Show ${Math.min(NODE_ROWS, left)} more</button> · ${left.toLocaleString()} not shown</p>` : '';
}
function nodeMoreRows(key, keyboard) {
  const had = new Set([...document.querySelectorAll('#nodes [data-nk="one"]')].map((b) => b.dataset.id));
  nodeMore[key] = (nodeMore[key] || 0) + NODE_ROWS;
  renderNodes();
  const add = keyboard && [...document.querySelectorAll('#nodes [data-nk="one"]')].find((b) => !had.has(b.dataset.id));
  if (add) add.focus(); // pressed with the keyboard: go on from the first row that was added
}
function nodeListView(nodes, dense) {
  const groups = [
    ['Needs attention', nodes.filter((n) => { const w = nodeFacts(n).worst; return n.online && (w === 'bad' || w === 'warn'); })], // an offline node is listed once, under Offline
    ['Healthy', nodes.filter((n) => { const w = nodeFacts(n).worst; return n.online && w !== 'bad' && w !== 'warn'; })],
    ['Offline', nodes.filter((n) => !n.online)],
  ];
  const head = '<div class="nv-row dn nv-head" aria-hidden="true"><span class="dn-first"></span><span>Node</span><span>System</span><span>Model</span><span>Load</span><span class="r">Speed</span><span></span></div>';
  nodeOrder = groups.flatMap((g) => g[1].map((n) => n.id));
  return groups.filter((g) => g[1].length).map(([t, ns]) => {
    const drawn = nodeCut(t, ns);
    return `<div class="nv-grp">${t} · ${ns.length}${nkGroupBox(ns)}</div><div class="nv-box${dense ? ' dense' : ''}">${dense ? head : ''}${drawn.map((n) => nodeRow(n, dense)).join('')}</div>${nodeMoreHTML(t, ns, drawn)}`;
  }).join('');
}

// nodeJobs lists a node's latest jobs, under its full card in the details panel.
function nodeJobs(n) {
  if (me.role !== 'admin') return ''; // a plain user is sent no jobs, so the list would always claim there were none
  const jobs = (state.jobs || []).concat(state.node_jobs || []).filter((j) => j.node_id === n.id || (!j.node_id && j.node_name === nodeName(n))).slice(0, 6);
  return `<div class="section-head"><h2>Recent jobs on ${esc(nodeName(n))}</h2></div>
      ${jobs.length ? `<div class="table-wrap nd-jobs"><table><tbody>${jobs.map((j) => `<tr class="click" data-act="open-job" data-id="${j.id}"><td>${pill(j.status)}</td><td class="cmd"><button type="button" class="row-btn">${esc(j.command)}</button></td><td>${ago(j.created)}</td></tr>`).join('')}</tbody></table></div>` : '<div class="empty">No recent jobs on this node.</div>'}${nodeHistoryBox(n)}`;
}

// nodeStatus is the short status word and colour shown in the details panel and compact rows.
function nodeStatus(n, f) {
  if (!n.online) return [n.asleep_since ? asleepWord(n) : 'Offline', 'off'];
  if (f.issues.some((i) => i.lvl === 'bad' && i.short !== 'Unreliable')) return ['Failed', 'bad']; // Unreliable is about the last days: its chip says so, the node may work fine
  if (f.issues.some((i) => i.short === 'Paused')) return ['Paused', 'warn'];
  if (restWhy(n)) return [f.hb.paused_by === 'heat' ? 'Too hot' : 'On battery', 'idle'];
  if (n.off_hours) return ['Off hours', 'idle'];
  if (n.lending_to) return ['Lending memory', 'busy'];
  if (opActive(n)) return ['Setting up', 'busy'];
  if (!f.loaded) return ['No model', 'idle'];
  if (f.hb.gpu_yielding) return [f.hb.gpu_game ? 'Game running' : 'GPU in use', 'idle'];
  if (f.hb.idle_unloaded) return ['Idle, unloaded', 'idle'];
  if (!f.ready) return ['Starting', 'busy'];
  return f.hb.inference_busy ? ['Working', 'on'] : ['Ready', 'on'];
}
function clusterSummary(nodes) {
  const on = nodes.filter((n) => n.online);
  const facts = on.map((n) => [n, nodeFacts(n)]);
  const loaded = facts.filter(([n, f]) => f.loaded && !n.lending_to).length;
  const pooled = on.filter((n) => n.pool_names && n.pool_names.length).length;
  const setting = on.filter(opActive).length;
  const jobs = on.reduce((a, n) => a + (n.running_jobs || 0), 0), slots = on.reduce((a, n) => a + (n.max_jobs || 0), 0);
  const speed = facts.reduce((a, [, f]) => a + (f.tps || 0), 0);
  let vTot = 0, vUsed = 0, nG = 0;
  on.forEach((n) => (((n.hello || {}).gpus) || []).forEach((g, i) => { if (g.vendor === 'apple') return; nG++; vTot += g.vram_bytes || 0; vUsed += (n.heartbeat && n.heartbeat.vram_used_bytes && n.heartbeat.vram_used_bytes[i]) || 0; }));
  // Needs attention: a warning or error, or offline without being asleep on purpose (Sleep when idle).
  const att = nodes.map((n) => [n, nodeFacts(n)]).filter(([n, f]) => f.worst === 'bad' || f.worst === 'warn' || (!n.online && !n.asleep_since));
  const attWhy = (n, f) => { const i = f.issues.find((x) => x.lvl === 'bad' || x.lvl === 'warn'); return i ? i.short.toLowerCase() : 'offline'; };
  const off = nodes.filter((n) => !n.online);
  const cell = (v, k, tip, cls = '') => `<div class="${cls}" title="${esc(tip || '')}"><b>${v}</b><span>${esc(k)}</span></div>`;
  return `<div class="nsum">
    ${cell(`${on.length} / ${nodes.length}`, off.length ? `online · ${off.length} offline` : 'online', off.map(nodeName).join(', ') + (off.length ? ' offline' : ''))}
    ${cell(loaded, 'models loaded', [pooled && pooled + ' pooled', setting && setting + ' setting up'].filter(Boolean).join(' · '))}
    ${cell(`${jobs} / ${slots}`, 'jobs running')}
    ${cell(speed ? `${Math.round(speed).toLocaleString()} tok/s` : '—', 'cluster speed', 'sum of loaded models')}
    ${cell(nG ? bytes(vTot - vUsed) : '—', nG ? `free VRAM · ${nG} GPU${nG > 1 ? 's' : ''}` : 'no GPUs', nG ? `of ${bytes(vTot)}` : '')}
    ${cell(att.length, att.length === 1 ? 'needs attention' : 'need attention', att.map(([n, f]) => `${nodeName(n)}: ${attWhy(n, f)}`).join(' · '), att.length ? 'w' : '')}
  </div>`;
}
// The filter bar sits above #nodes (outside what renderNodes redraws), so typing in it keeps focus.
function renderNodeFilter(nodes, rows, labels, dense) {
  const bar = $('node-filter');
  bar.classList.toggle('hidden', !dense);
  if (!dense) return;
  const counts = nodeChipCounts(rows);
  const chip = (id, label) => `<button class="chip${nodeChip === id ? ' on' : ''}" data-act="node-chip" data-chip="${id}" aria-pressed="${nodeChip === id}">${label}<i>${counts[id]}</i></button>`;
  const lab = labels.length ? '<span class="nf-sep"></span>' + labels.map((l) => `<button class="chip${l === nodeLabel ? ' on' : ''}" data-act="label-filter" data-label="${l === nodeLabel ? '' : esc(l)}" aria-pressed="${l === nodeLabel}">${esc(l)}<i>${nodes.filter((n) => (n.labels || []).includes(l)).length}</i></button>`).join('') : '';
  // Quick filters with nothing to show (no GPU nodes, nothing to update) stay out of the way, except the active one.
  setHTML('nf-chips', NODE_CHIPS.filter(([id]) => id === 'all' || id === nodeChip || counts[id] > 0 && (id !== 'update' || counts[id] < nodes.length || nodeChip === id)).map(([id, label]) => chip(id, label)).join('') + lab);
  if ($('nf-q').value !== nodeQuery) $('nf-q').value = nodeQuery;
  if ($('nf-sort').value !== nodeSort) $('nf-sort').value = nodeSort;
}
function renderNodes() {
  const nodes = state.nodes;
  const online = nodes.filter((n) => n.online).length;
  setHTML('node-count', nodes.length ? `${online} of ${nodes.length} online` : '');
  document.querySelectorAll('[data-node-view]').forEach((b) => b.classList.toggle('on', b.dataset.nodeView === nodeView));
  if (!nodes.length) {
    nodeOrder = []; nodeDrawer = null; setHTML('node-summary', ''); $('node-filter').classList.add('hidden'); setHTML('nodes', `<div class="empty u16">No nodes yet. Click <b>Add node</b> to get the install command.</div>`);
    renderNodeDrawer([]); renderNodeBulk([]); renderNodeSettings(); // what was open for the last node closes with it
    return;
  }
  const labels = state.labels || [];
  if (nodeLabel && !labels.includes(nodeLabel)) nodeLabel = '';
  const dense = nodesDense(nodes);
  if (!dense) { nodeQuery = ''; nodeChip = 'all'; }
  const rows = nodes.map((n) => ({ n, f: nodeFacts(n) }));
  const shownRows = nodeSorted(rows.filter(({ n, f }) => nodeMatches(n, f, nodeQuery, nodeChip, nodeLabel)), nodeSort);
  const shown = shownRows.map((r) => r.n);
  const filtering = !!(nodeQuery || nodeChip !== 'all' || nodeLabel);
  // Below the filter bar's size, labels keep their old chip row.
  const chips = !dense && labels.length ? `<div class="label-filter" role="group" aria-label="Show nodes with label">${['', ...labels].map((l) => `<button class="small${l === nodeLabel ? ' on' : ''}" data-act="label-filter" data-label="${esc(l)}" aria-pressed="${l === nodeLabel}">${l ? esc(l) + ' · ' + nodes.filter((n) => (n.labels || []).includes(l)).length : 'All nodes'}</button>`).join('')}</div>` : '';
  if (nodeView !== 'list' || !nodeById(nodeDrawer)) nodeDrawer = null;
  loadNodeHistory();
  renderNodeFilter(nodes, rows, labels, dense);
  setHTML('node-summary', clusterSummary(nodes));
  if (!shown.length) nodeOrder = [];
  const body = !shown.length ? `<div class="empty u16">No nodes match. <button class="small" data-act="node-clear">Clear filters</button></div>`
    : nodeView === 'settings' ? nodeSettingsTable(shown) : nodeListView(shown, dense);
  setHTML('nodes', chips + toolRecBanners() + (filtering && shown.length ? `<div class="sub nf-count">Showing ${shown.length} of ${nodes.length} nodes · <a href="#" data-act="node-clear">Clear filters</a></div>` : '') + body);
  renderNodeDrawer(shown);
  renderNodeBulk(shown);
  nsetApply(); // an address like #/nodes/<id>/settings that arrived before the node list
  renderNodeSettings();
}

// List details panel: clicking a row opens its full node card in a panel on the right, so the list stays in view.
// Not modal: clicking another row switches the panel to that node.
function openNodeDrawer(id) {
  const was = nodeDrawer, step = stepLabel('node-drawer');
  nodeDrawer = nodeDrawer === id ? null : id;
  renderNodes();
  if (nodeDrawer && nodeDrawer !== was) { const d = $('node-drawer'); d.scrollTop = 0; const x = stepButton(d, step) || d.querySelector('.nd-x'); if (x) x.focus({ preventScroll: true }); }
}
// ‹ and › keep the keyboard focus when they show another node, so they can be pressed again.
function stepLabel(box) { const a = document.activeElement, b = a && a.closest('[data-act=node-drawer-go], [data-act=nset-go]'); return b && $(box).contains(b) ? b.getAttribute('aria-label') : ''; }
function stepButton(box, label) { return label ? box.querySelector(`[aria-label="${label}"]:not(:disabled)`) : null; }
function closeNodeDrawer() {
  const id = nodeDrawer;
  if (!id) return;
  nodeDrawer = null; renderNodes();
  const card = document.querySelector(`#nodes [data-id="${CSS.escape(id)}"] button[data-act="node-detail"]`);
  if (card) card.focus({ preventScroll: true });
}
function renderNodeDrawer(shown) {
  const d = $('node-drawer');
  const n = nodeDrawer && nodeById(nodeDrawer);
  d.classList.toggle('hidden', !n);
  document.body.classList.toggle('nd-open', !!n);
  if (!n) { setHTML(d, ''); return; }
  const f = nodeFacts(n), h = f.h, [st, cls] = nodeStatus(n, f), uc = nodeUpdChip(n, true);
  // Previous and next follow the order of the rows in the list.
  const order = nodeOrder;
  const at = order.indexOf(n.id), prev = order[at - 1], next = order[at + 1];
  const nav = (id, label, txt) => `<button class="small" data-act="node-drawer-go" data-id="${id || ''}" ${id ? '' : 'disabled'} title="${label}" aria-label="${label}">${txt}</button>`;
  setHTML(d, `<div class="nd-head"><span class="dot ${f.dot}"></span><div class="nv-min nv-grow"><div class="nd-title"><span class="node-name" title="${esc(n.id)}">${esc(nodeName(n))}</span>${n.local ? '<span class="tag">this controller</span>' : ''}${uc.chip}<span class="nv-pill nv-p-${cls}"><i></i>${st}</span></div>
      <div class="sub nv-ell">${h.agent_version ? 'v' + esc(h.agent_version) + ' · ' : ''}${esc(sysName(h.os, h.arch))}${shown.length > 1 && at >= 0 ? ` · ${at + 1} of ${order.length}` : ''}</div></div>
      ${order.length > 1 ? nav(prev, 'Previous node', '‹') + nav(next, 'Next node', '›') : ''}
      <button class="small nd-x" data-act="node-drawer-close" title="Close (Esc)" aria-label="Close node details">✕</button></div>
    <div class="nd-body">${nodePanel(n)}${nodeJobs(n)}</div>`);
}
window.addEventListener('keydown', (e) => {
  // Dialogs opened from the panel (Load model, Logs…) close first; they handle their own Escape.
  if (e.key !== 'Escape' || e.defaultPrevented || !nodeDrawer || loginFor !== null || document.querySelector('.overlay:not(.hidden)')) return;
  closeNodeDrawer();
});
// A click on empty page space (not the panel, a row, a control or a dialog) closes the panel.
document.addEventListener('click', (e) => {
  if (!nodeDrawer || !e.target.closest || !e.target.isConnected) return;
  if (e.target.closest('#node-drawer, .nv-row, .overlay, button, a, input, select, textarea, label, summary, [data-act]')) return;
  if (!e.target.closest('section[data-page="nodes"]')) return;
  closeNodeDrawer();
});

const toolName = (k) => ({ go: 'Go', chromium: 'Chromium', openscad: 'OpenSCAD', uv: 'uv', node: 'Node.js', gcc: 'C compiler' }[k] || k);
const recHidden = {}, recPick = {}; // recPick: tool -> node picked in its banner, which is drawn again as the nodes' load changes
document.addEventListener('change', (e) => { const s = e.target.closest && e.target.closest('[data-rec-node]'); if (s) recPick[s.dataset.recNode] = s.value; });
// "No node has X" notices with a recommended node and one Install button (controller_toolinstall.go).
function toolRecBanners() {
  return (state.tool_recs || []).filter((r) => {
    if (recHidden[r.tool] === undefined) { try { recHidden[r.tool] = !!localStorage.getItem('outpost-rec-' + r.tool); } catch (e) { recHidden[r.tool] = false; } }
    if (r.tool === 'openscad') { try { if (!localStorage.getItem('outpost.cadSeen')) return false; } catch (e) { /* show it */ } } // offered once someone opened New 3D model
    return !recHidden[r.tool];
  }).map((r) => {
    const busy = Object.values(state.ops || {}).some((o) => o && o.op === 'toolchain' && o.target === r.tool && !['done', 'ready', 'failed'].includes(o.state));
    if (!r.nodes || !r.nodes.length) return `<div class="upd-banner"><span class="nv-grow"><b>No node has ${esc(r.label)}.</b> ${esc(r.why)} ${esc(r.reason || '')}</span><button class="small" data-act="rec-dismiss" data-tool="${esc(r.tool)}">Not now</button></div>`;
    const opts = r.nodes.map((c, i) => `<option value="${esc(c.id)}"${recPick[r.tool] === c.id ? ' selected' : ''}>${esc(c.name)}${i ? '' : ' (recommended)'}</option>`).join('');
    return `<div class="upd-banner"><span class="nv-grow"><b>No node has ${esc(r.label)}.</b> ${esc(r.why)} <span class="muted">Download ${esc(r.size)}.</span></span>
      <select data-rec-node="${esc(r.tool)}" aria-label="Node to install ${esc(r.label)} on" class="rec-sel">${opts}</select>
      <button class="small primary" data-act="rec-install" data-tool="${esc(r.tool)}"${busy ? ' disabled' : ''}>${busy ? 'Installing…' : 'Install ' + esc(r.label)}</button>
      <button class="small" data-act="rec-dismiss" data-tool="${esc(r.tool)}">Not now</button></div>`;
  }).join('');
}

// opRate: smoothed transfer speed (megabits per second) from successive progress updates, shown on the node's details only.
// Samples are kept for the last 8 seconds; nothing is shown until at least 2 seconds of progress have been seen.
const opRates = {};
function opRate(nodeId, o) {
  const key = `${o.op}|${o.target || ''}`;
  let r = opRates[nodeId];
  if (!r || r.key !== key || o.bytes_done < r.pts[r.pts.length - 1].b) r = opRates[nodeId] = { key, pts: [] };
  const now = srvNow(), last = r.pts[r.pts.length - 1];
  if (!last || o.bytes_done !== last.b) r.pts.push({ t: now, b: o.bytes_done });
  const keepFrom = r.pts[r.pts.length - 1].t - 8000;
  while (r.pts.length > 2 && r.pts[0].t < keepFrom) r.pts.shift();
  const a = r.pts[0], z = r.pts[r.pts.length - 1];
  if (now - z.t > 6000 || z.t - a.t < 2000) return '';
  const mbps = ((z.b - a.b) * 8) / 1e6 / ((z.t - a.t) / 1000);
  return mbps > 0 ? ` · ${mbps >= 100 ? Math.round(mbps) : mbps.toFixed(1)} Mbps` : '';
}

// opWhat is a node operation in words; the names come from the controller and the node (OpStatus).
const opWhat = (op, target) => ({
  runtime: 'llama.cpp', 'runtime.sd': 'Image program', engine: 'vLLM', 'engine.attach': 'Model server', toolchain: 'Installing ' + toolName(target), rpc: 'Lending memory',
  'model.push': 'Copying the model to this node', 'model.fetch': 'Downloading from Hugging Face', 'model.load': 'Loading model', 'model.unload': 'Unloading', 'model.remove': 'Removing model',
  'model.cleanup': 'Cleaning up models', 'model.tune': 'Tuning', 'model.adopt': 'Taking over a model found here', 'model.verify': 'Checking the model files',
}[op] || op);
function opView(n, details) {
  const o = state.ops && state.ops[n.id];
  if (!o || !o.op) return '';
  const age = (srvNow() - new Date(o.updated)) / 1000;
  const what = opWhat(o.op, o.target);
  if (o.op === 'model.cleanup' && o.state === 'done') return age < 600 && o.detail ? `<div class="sub u17">Cleanup: ${esc(o.detail)}</div>` : '';
  const lf = o.last_failure && (srvNow() - new Date(o.last_failure.at)) < 3600000 ? o.last_failure : null;
  if (lf) {
    // One steady message: it names the failed step, counts the tries and does not change while retries run.
    const tries = lf.count > 1 ? ` (${lf.count} tries, last ${new Date(lf.at).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })})` : '';
    return `<div class="note bad u17">${esc(opWhat(lf.op, o.target))} failed${tries}: ${esc(lf.error)}</div>`;
  }
  if (o.state === 'failed') return age < 3600 ? `<div class="note bad u17">${esc(what)} failed: ${esc(o.error)}${o.hint === 'libs' && n.online ? ` <button class="small" data-act="install-tool" data-tool="${esc(o.target)}" data-libs="1" data-id="${n.id}">Install libraries with apt</button>` : ''}</div>` : '';
  if (o.op === 'model.load' && o.state === 'ready' && o.detail) return `<div class="sub wrap u17">${esc(o.target)}: ${esc(o.detail)}</div>`;
  if (['done', 'ready'].includes(o.state)) return '';
  const pct = o.bytes_total ? 100 * o.bytes_done / o.bytes_total : (o.state === 'loading' ? 100 : 0);
  const speed = details && o.bytes_total && ['model.push', 'model.fetch'].includes(o.op) && o.state === 'downloading' ? opRate(n.id, o) : '';
  const fetchBtn = o.op !== 'model.fetch' || !n.online ? ''
    : o.state === 'downloading' ? ` <button class="small" data-act="node-fetch-pause" data-id="${n.id}" title="Stop downloading and keep what has arrived">Pause</button>`
    : o.state === 'paused' && ((models && models.models) || []).some((m) => m.name === o.target) ? ` <button class="small primary" data-act="node-fetch-resume" data-id="${n.id}" data-name="${esc(o.target)}">Resume</button>` : '';
  return `<div class="prog u6"><span>${esc(what)}${o.target ? ' · ' + esc(o.target) : ''}: ${esc(o.state)}${o.bytes_total ? ` ${bytes(o.bytes_done)} of ${bytes(o.bytes_total)}` : '…'}${speed}${fetchBtn}</span>${bar(pct, 'good')}</div>`;
}

// "Recommended for this node" row: the best coding model that fits, one click to load.
function opActive(n) {
  const o = state.ops && state.ops[n.id];
  return !!(o && o.op && !['done', 'ready', 'failed'].includes(o.state) && (srvNow() - new Date(o.updated)) < 600000);
}
function recRow(n, loaded) {
  const rec = n.online && models && models.recommended && models.recommended[n.id];
  if (!rec || (loaded && rec.name === loaded) || n.lending_to || opActive(n)) return '';
  const where = rec.in_library ? '' : ' · adds to library';
  return `<div class="rec-row"><span class="pill st-ready">Recommended</span> <b>${esc(rec.label)}</b>
    <button class="small primary" data-act="load-rec" data-id="${n.id}" data-name="${esc(rec.name)}" data-lib="${rec.in_library ? 1 : 0}">${loaded ? 'Switch to this' : 'Load'}</button>
    ${rec.est_tok_s ? `<span class="pill ${rec.speed_low ? 'st-warn' : 'st-ready'}">~${rec.est_tok_s < 10 ? rec.est_tok_s.toFixed(1) : Math.round(rec.est_tok_s)} tok/s</span>` : ''}
    <div class="sub wrap u18">${esc(rec.reason)} · ${bytes(rec.bytes)}${where}</div>
    ${rec.speed_note ? `<div class="sub wrap u18${rec.speed_low ? ' speed-low' : ''}">${esc(rec.speed_note)}</div>` : ''}</div>`;
}
function hoursText(w) {
  if (!w) return 'any time';
  const d = !w.days || !w.days.length ? 'every day' : w.days.length === 5 && [1, 2, 3, 4, 5].every((x) => w.days.includes(x)) ? 'weekdays' : w.days.length === 2 && w.days.includes(0) && w.days.includes(6) ? 'weekends' : [...w.days].sort((a, b) => ((a + 6) % 7) - ((b + 6) % 7)).map((x) => DAYS[x]).join(', ');
  return `${w.from}–${w.to}, ${d}`;
}
const labelChips = (n) => (n.labels || []).length ? `<div class="label-row">${n.labels.map((l) => `<span class="label-chip">${esc(l)}</span>`).join('')}</div>` : '';
async function editLabels(id) {
  const n = nodeById(id);
  const v = await askText(`Labels for ${nodeName(n)}`, (n.labels || []).join(', '), { body: 'Separated by commas, for example gpu, fast, office. A task or project can ask for one label.' });
  if (v === null) return;
  try { await post(`/api/nodes/${id}/settings`, { labels: v.split(',').map((x) => x.trim()).filter(Boolean) }); toast('Labels saved'); } catch (e) { toast(e.message); }
  refresh();
}
// The Load, Hours and Clean up dialogs can be closed and opened for another node while an answer is on its way. That answer
// belongs to an earlier opening (nodeDlg counts them): it must not close the dialog or put its error there.
let nodeDlg = 0;
function nodeDlgErr(seq, name, id, e) {
  if (seq !== nodeDlg || $(id).closest('.overlay').classList.contains('hidden')) { toast(`${name}: ${e.message}`, 6000); return; }
  $(id).textContent = e.message; $(id).classList.remove('hidden');
}
let hoursNode = null;
function openHours(id) {
  const n = nodeById(id); hoursNode = id;
  const w = n.hours || { from: '22:00', to: '07:00', days: [] };
  $('hours-node').textContent = nodeName(n);
  $('hours-days')._h = null; setHTML('hours-days', [1, 2, 3, 4, 5, 6, 0].map((d) => `<label class="toggle"><input type="checkbox" value="${d}" ${!w.days || !w.days.length || w.days.includes(d) ? 'checked' : ''}> ${DAYS[d]}</label>`).join(''));
  $('hours-from').value = w.from; $('hours-to').value = w.to;
  $('hours-err').classList.add('hidden');
  nodeDlg++; openModal('modal-hours');
}
async function saveHours(clear) {
  const days = [...document.querySelectorAll('#hours-days input:checked')].map((i) => +i.value), seq = nodeDlg, name = $('hours-node').textContent;
  try {
    if (!clear && !days.length) throw new Error('Pick at least one day, or choose Work any time.');
    await post(`/api/nodes/${hoursNode}/settings`, clear ? { clear_hours: true } : { hours: { days, from: $('hours-from').value, to: $('hours-to').value } });
    if (seq === nodeDlg) closeModal('modal-hours');
    toast(clear ? 'Works any time' : 'Working hours saved'); refresh();
  } catch (e) { nodeDlgErr(seq, name, 'hours-err', e); }
}
$('hours-go').onclick = () => saveHours(false);
$('hours-clear').onclick = () => saveHours(true);
// ---------- optional engines ----------
// vLLM (node_vllm.go): Outpost installs it on a node that can run it and serves Hugging Face folder
// models with it. An attached server (node_engine.go): a model server the admin runs on the node's
// own machine. Both are admin only; a cluster that uses neither sees one short line, or nothing.
const nodeVLLM = (n) => ((n.hello || {}).engines || []).find((e) => e.name === 'vllm');
const canAttach = (n) => n.online && ((n.hello || {}).features || []).includes('engine.attach');
function verCmp(a, b) {
  const x = String(a || '').split('.').map(Number), y = String(b || '').split('.').map(Number);
  for (let i = 0; i < 3; i++) if ((x[i] || 0) !== (y[i] || 0)) return (x[i] || 0) - (y[i] || 0);
  return 0;
}
// vllmNewer is the vLLM version this node could update to, or ''.
function vllmNewer(e) {
  const v = state.vllm || {};
  const best = verCmp(v.latest, v.tested) > 0 ? v.latest : v.tested;
  return e && e.version && best && verCmp(best, e.version) > 0 ? best : '';
}
function attachBtns(n) {
  const at = (n.hello || {}).attach;
  if (!canAttach(n) || !at || at.remote) return '';
  return `<button class="small" data-act="attach" data-id="${n.id}">Change…</button><button class="small" data-act="detach" data-id="${n.id}">Detach</button>`;
}
// engineLine is the "Engine" line of the model box. serving: a vLLM model is this node's model now.
function engineLine(n, serving) {
  if (!n.online) return '';
  const e = nodeVLLM(n), parts = [];
  let note = '';
  if (e && e.installing) parts.push(serving ? 'updating vLLM…' : 'installing vLLM…');
  else if (e && e.version) {
    const nv = vllmNewer(e);
    parts.push(`vLLM ${esc(e.version)}${serving ? '' : ' installed'}${e.bytes ? ' · ' + bytes(e.bytes) : ''}`);
    if (nv) parts.push(`<a href="#" data-act="vllm-install" data-id="${n.id}" data-version="${esc(nv)}" title="Installed beside ${esc(e.version)}. If the new version does not start a model on this node, Outpost goes back to ${esc(e.version)} by itself.">Update to ${esc(nv)}…</a>`);
    else parts.push(`<a href="#" data-act="vllm-check" data-id="${n.id}" title="Ask PyPI whether a newer vLLM exists${(state.vllm || {}).checked ? '. Last checked ' + ago(state.vllm.checked) : ''}">check for a newer one</a>`);
    parts.push(`<a href="#" data-act="vllm-remove" data-id="${n.id}">Remove vLLM</a>`);
    if (e.note) note = e.note;
  } else if (e && e.eligible) parts.push(`vLLM can run here · <a href="#" data-act="vllm-install" data-id="${n.id}" data-version="">Install vLLM…</a>`);
  if (!serving && canAttach(n)) parts.push(`<a href="#" data-act="attach" data-id="${n.id}" title="Use a model server that already runs on this machine, such as vLLM or Strata, instead of llama.cpp">attach a model server…</a>`);
  if (!parts.length) return '';
  return `<div class="sub wrap u15">Engine: ${serving ? '' : 'llama.cpp · '}${parts.join(' · ')}</div>${note ? `<div class="note warn u15">${esc(note)}</div>` : ''}`;
}
async function vllmInstall(id, version) {
  const n = nodeById(id), e = nodeVLLM(n) || {};
  const msg = e.version
    ? `Update vLLM on ${nodeName(n)} to ${version}? It is installed beside ${e.version} (about 9 GB more while both are kept). If ${version} does not start a model on this node, Outpost goes back to ${e.version} by itself. Outpost was checked against vLLM ${(state.vllm || {}).tested || e.version}; newer versions are untried.`
    : `Install vLLM on ${nodeName(n)}? About 9 GB is downloaded from PyPI into this node's Outpost folder; nothing else on the machine changes, and Remove vLLM deletes all of it. vLLM runs Hugging Face folder models on NVIDIA cards and serves many requests at once. Not on vLLM: memory pooling with other nodes and chat caches kept on the node. Outpost switches off vLLM's usage reporting, which would otherwise send hardware and model details to its makers: nothing about your cluster leaves your machines.`;
  if (!await askConfirm(msg, { ok: e.version ? 'Update' : 'Install' })) return;
  await post(`/api/nodes/${id}/engine`, { engine: 'vllm', version: version || '' });
  toast(e.version ? 'Updating vLLM; progress shows on the node' : 'Installing vLLM; progress shows on the node');
}
async function vllmCheck() {
  const r = await post('/api/engines/vllm/check');
  toast(r.error ? `Could not check: ${r.error}` : verCmp(r.latest, r.tested) > 0 ? `vLLM ${r.latest} is out. Outpost was checked against ${r.tested}.` : `No newer vLLM than ${r.tested || r.latest}.`, 6000);
}
async function vllmRemove(id) {
  const n = nodeById(id);
  if (!await askConfirm(`Remove vLLM from ${nodeName(n)}? Its folder on the node is deleted. Folder models already downloaded stay until you clean them up.`, { ok: 'Remove', danger: true })) return;
  await api(`/api/nodes/${id}/engine/vllm`, { method: 'DELETE' });
  toast('Removing vLLM');
}
let attachNodeId = '', attachSeq = 0; // attachSeq: which opening of the dialog an answer belongs to (the check takes up to 40 s)
function openAttach(id) {
  const n = nodeById(id), at = (n.hello || {}).attach || {};
  attachNodeId = id; attachSeq++;
  $('attach-go').disabled = false; $('attach-go').textContent = 'Attach';
  $('attach-node').textContent = nodeName(n);
  $('attach-url').value = at.url || '';
  $('attach-label').value = at.label || '';
  $('attach-model').value = at.model || '';
  $('attach-key').value = '';
  $('attach-key').placeholder = at.has_key ? 'A key is set. Leave empty to keep it.' : 'Leave empty if the server needs none';
  $('attach-err').classList.add('hidden');
  openModal('modal-attach');
}
$('attach-go').onclick = async () => {
  const btn = $('attach-go'), seq = attachSeq, name = $('attach-node').textContent;
  $('attach-err').classList.add('hidden');
  btn.disabled = true; btn.textContent = 'Checking the server…';
  try {
    await post(`/api/nodes/${attachNodeId}/attach`, { url: $('attach-url').value.trim(), key: $('attach-key').value, label: $('attach-label').value.trim(), model: $('attach-model').value.trim() });
    toast(`Attached. ${name} now uses that server.`); refresh();
    if (seq !== attachSeq) return; // the dialog was opened again, for this node or another
    $('attach-key').value = ''; closeModal('modal-attach');
  } catch (e) {
    if (seq !== attachSeq) { toast(`Could not attach on ${name}: ${e.message}`, 6000); return; }
    $('attach-err').textContent = e.message; $('attach-err').classList.remove('hidden');
  }
  btn.disabled = false; btn.textContent = 'Attach';
};
async function detachEngine(id) {
  const n = nodeById(id);
  if (!await askConfirm(`Detach the model server from ${nodeName(n)}? The node goes back to llama.cpp, and the server's key is deleted from the node. The server itself keeps running.`, { ok: 'Detach' })) return;
  await api(`/api/nodes/${id}/attach`, { method: 'DELETE' });
  toast('Detached'); refresh();
}

// gpuLost says what is wrong with a graphics card that the node cannot find or use now, or ''.
function gpuLost(h) {
  const names = (h.missing_gpus || []).map((g) => g.name || 'A graphics card').join(', ');
  if (h.gpu_trouble) return `${names ? names + ': ' : ''}${h.gpu_trouble}`;
  return names ? `${names}: not found on this node, which keeps looking. A model loaded meanwhile runs on the processor. If you took it out on purpose, you can ignore this.` : '';
}

// simple: the details panel's short version (nodesettings.js): live numbers and the model box
// without the settings lines, which live in the All settings window.
function nodeCard(n, simple) {
  const h = n.hello || {}, hb = n.online ? n.heartbeat : null, cpu = h.cpu || {};
  const os = sysName(h.os, h.arch);
  const ramPct = hb && hb.ram_total_bytes ? (100 * hb.ram_used_bytes / hb.ram_total_bytes) : 0;
  const gpus = (h.gpus || []).map((g, i) => {
    const used = hb && hb.vram_used_bytes ? hb.vram_used_bytes[i] : 0;
    const util = hb && hb.gpu_util_pct ? hb.gpu_util_pct[i] : 0;
    const temp = hb && hb.gpu_temp_c && hb.gpu_temp_c[i] > 0 ? hb.gpu_temp_c[i] : 0;
    return `<div class="metric"><span class="k">GPU</span>${bar(util)}<span class="v">${util || 0}% · ${bytes(used)}/${bytes(g.vram_bytes)}${temp ? ` · <span class="${temp >= 85 ? 'temp-hot' : ''}">${temp} °C</span>` : ''}</span></div>
      <div class="sub u19">${esc(g.name)}${!g.backend ? ' · not used by this llama.cpp build' : h.gpu_check && h.gpu_check.slower ? ' · not used: slower than the CPU' : ''}</div>`;
  }).join('');
  const status = n.online ? `online · ${n.running_jobs}/${n.max_jobs} jobs` : (n.asleep_since ? `${asleepWord(n).toLowerCase()} · since ${ago(n.asleep_since)}` : n.last_seen ? `offline · seen ${ago(n.last_seen)}` : 'never connected');
  const paused = n.online && hb && hb.paused;
  const loaded = hb && hb.loaded_model, ready = hb && hb.inference_ready;
  const stored = (h.models || []);
  const inUse = new Set([loaded, n.load_prefs && n.load_prefs.name].filter(Boolean));
  const needsVulkan = h.os === 'linux' && ((h.gpus || []).some((g) => g.vendor !== 'apple') || (h.integrated_gpus || []).length) && !h.vulkan_available;
  // A failed load is told once, by opView, which also names the step and counts the tries.
  const lastFail = ((state.ops || {})[n.id] || {}).last_failure;
  const toldTwice = !!(lastFail && lastFail.error && hb && hb.llama_error && (srvNow() - new Date(lastFail.at)) < 3600000 && (lastFail.error.includes(hb.llama_error) || hb.llama_error.includes(lastFail.error)));
  // The settings lines below showed in the old full card only; the details panel (simple) moves them to All settings.
  const vllmSet = simple ? '' : `      <div class="sub u15" title="vLLM takes minutes to start again, so a vLLM model stays loaded unless you turn this on. The wait is the same as for llama.cpp models on this node.">Unloads when idle: ${n.engine_idle ? `${esc(n.idle_unload_effective || '1h')} · <a href="#" data-act="idle" data-id="${n.id}">change</a> · ` : 'off for vLLM · '}<a href="#" data-act="engine-idle" data-id="${n.id}" data-on="${n.engine_idle ? '' : '1'}">${n.engine_idle ? 'turn off' : 'turn on'}</a></div>
      ${keepFreeLine(n, h)}`;
  const llamaSet = simple ? '' : `      ${n.online ? `<div class="sub u15">Unloads when idle: ${esc(n.idle_unload_effective || '1h')}${n.idle_unload ? '' : ' (default)'} · <a href="#" data-act="idle" data-id="${n.id}">change</a></div>` : ''}
      ${sleepLine(n, h)}
      ${keepFreeLine(n, h)}
      ${n.online ? `<div class="sub u15" title="Automatic: Outpost may load, download and remove models here when a chat, a task or the API needs one (see Ready models on the Models page). Manual: Outpost never changes this node's model.">Model control: ${(n.chat_switch === false && n.task_models === false) ? 'Manual' : 'Automatic'} · <a href="#" data-act="model-control" data-id="${n.id}">${(n.chat_switch === false && n.task_models === false) ? 'make automatic' : 'make manual'}</a></div>` : ''}
      ${gpuCheckLine(n, h)}
      ${specCheckLines(h)}
      ${moeCheckLines(h)}
      ${n.online ? `<div class="sub u15" title="Unloads the model while a game runs or another program keeps the GPU busy, and loads it again when that is over.">Yield GPU to other programs: ${(n.yield_gpu !== false) ? 'on' : 'off'} · <a href="#" data-act="yield" data-id="${n.id}">${(n.yield_gpu !== false) ? 'turn off' : 'turn on'}</a></div>` : ''}`;
  const engineSet = simple ? '' : `      <div class="sub u15">${h.runtime ? `llama.cpp ${esc(h.runtime.build)} · ${esc(h.runtime.variant)}` : 'llama.cpp installs on first load'}${stored.length ? ' · stored: ' + stored.map((m) => `${esc(m.name)}${inUse.has(m.name) ? '' : ` <a href="#" data-act="rm-node-model" data-id="${n.id}" data-name="${esc(m.name)}" title="Delete from this node">×</a>`}`).join(', ') + (n.online ? ` · <a href="#" data-act="clean" data-id="${n.id}">clean up…</a>` : '') : ''}</div>
      ${engineLine(n, false)}`;
  const modelBox = n.lending_to ? `<div class="model-box">
      <div class="row"><span class="dot ${hb && hb.rpc_endpoint ? 'on' : 'busy'}"></span><span class="grow">Lending memory to <b>${esc(n.lending_to)}</b>${hb && hb.rpc_endpoint ? '' : ' · starting'}</span></div>
      ${opView(n, true)}
      <div class="sub wrap u15">Its RAM${(h.gpus || []).length ? ' and VRAM' : ''} hold part of ${esc(n.lending_to)}'s model. Unload that model to get this node back.</div>
    </div>` : hb && hb.engine && hb.engine_managed ? `<div class="model-box">
      <div class="row"><span class="dot ${ready ? 'on' : 'busy'}"></span><span class="grow"><b>${esc(loaded)}</b> · ${hb.idle_unloaded ? '<span title="Stopped after sitting idle to free the GPU. It starts again on the next request, which takes a few minutes with vLLM.">idle, unloaded</span>' : ready ? (hb.inference_busy ? 'working' : 'ready') : 'starting'}</span>
        <button class="small" data-act="load" data-id="${n.id}">Change…</button><button class="small" data-act="unload" data-id="${n.id}">Unload</button></div>
      ${opView(n, true)}
      ${engineLine(n, true)}
      ${vllmSet}
      <div class="sub wrap u15">While a vLLM model is loaded it holds this node's GPU memory, so llama.cpp models cannot load here. Not on vLLM: memory pooling with other nodes and chat caches kept on the node.</div>
      ${hb.llama_error && !ready ? `<div class="note bad u15">${esc(hb.llama_error)}</div>` : ''}
    </div>` : hb && hb.engine ? `<div class="model-box">
      <div class="row"><span class="dot ${ready ? 'on' : 'busy'}"></span><span class="grow">${loaded ? `<b>${esc(loaded)}</b> · ${ready ? (hb.inference_busy ? 'working' : 'ready') : 'not answering'}` : '<span class="muted">Waiting for the attached server</span>'}</span>
        ${attachBtns(n)}</div>
      ${opView(n, true)}
      <div class="muted small">Served by ${esc(hb.engine)}, a model server attached to this node${h.attach ? ` at <span class="mono">${esc(h.attach.url)}</span>${h.attach.has_key ? ' (key set)' : ''}` : ''}. Outpost cannot load, change or unload models here. ${h.attach && h.attach.remote ? 'It was set up on the node for a server on another machine: to go back to llama.cpp, run <code>outpost engine detach</code> on the node.' : canAttach(n) ? 'Detach to go back to llama.cpp.' : 'To go back to llama.cpp, run <code>outpost engine detach</code> on the node.'}</div>
    </div>` : `<div class="model-box">
      <div class="row"><span class="dot ${ready ? 'on' : loaded ? 'busy' : ''}"></span><span class="grow">${loaded ? `<b>${esc(loaded)}</b> · ${hb.gpu_yielding ? (hb.gpu_game ? '<span title="Unloaded because a game is running on this machine. It loads again a minute after the game ends.">game running</span>' : '<span title="Unloaded because another program is using the GPU. It loads again after five quiet minutes.">GPU in use by another program</span>') : hb.idle_unloaded ? '<span title="Stopped after sitting idle to free memory. It loads again on the next request.">idle, unloaded</span>' : ready ? (hb.inference_busy ? 'working' : 'ready') : 'starting'}${hb.no_pictures ? ' · <span title="Its picture part did not load on this llama.cpp, so it runs without pictures.">no pictures</span>' : ''}` : '<span class="muted">No model loaded</span>'}</span>
        ${n.online ? `${bestBtn(n)}<button class="small" data-act="load" data-id="${n.id}">${loaded ? 'Change' : 'Load model'}…</button>${loaded ? `<button class="small" data-act="unload" data-id="${n.id}">Unload</button>` : ''}` : ''}</div>
      ${opView(n, true)}
      ${hb && hb.llama_error && !ready && !toldTwice ? `<div class="note bad u15">${esc(hb.llama_error)}</div>` : ''}
      ${recRow(n, loaded)}
      ${h.freed_note && srvNow() / 1000 - h.freed_at < 86400 ? `<div class="sub wrap u15" title="Removed automatically to make room for a model; it can be copied or downloaded again.">${esc(h.freed_note)} · ${ago(new Date(h.freed_at * 1000).toISOString())}</div>` : ''}
      ${llamaSet}
      ${benchLine(n, loaded, ready)}
      ${n.pool_names && n.pool_names.length ? `<div class="sub wrap u15">Pooled with <b>${n.pool_names.map(esc).join(', ')}</b></div>` : ''}
      ${engineSet}
      ${(h.missing_drivers || []).length ? `<div class="note warn u15">${h.missing_drivers.map((g) => esc(g.name || 'A GPU')).join(', ')}: found, but no Vulkan driver for ${h.missing_drivers.length > 1 ? 'them' : 'it'}, so ${h.missing_drivers.length > 1 ? 'they are' : 'it is'} not used. On the node: <code>${h.missing_drivers.some((g) => g.vendor === 'nvidia') ? 'install the NVIDIA driver from your distribution' : 'sudo apt install mesa-vulkan-drivers'}</code>${h.missing_drivers.some((g) => g.vendor === 'nvidia') && h.missing_drivers.some((g) => g.vendor !== 'nvidia') ? ' and <code>sudo apt install mesa-vulkan-drivers</code>' : ''}, then load the model again. Other distributions: the package that provides Vulkan drivers (for example <code>mesa-vulkan-drivers</code> or <code>vulkan-radeon</code>).</div>` : ''}
      ${gpuLost(h) ? `<div class="note warn u15">${esc(gpuLost(h))}</div>` : ''}
      ${needsVulkan ? `<div class="note warn u15">GPU found, but no Vulkan driver, so models run on CPU. On the node: <code>sudo apt install libvulkan1 mesa-vulkan-drivers</code>, then load the model again.</div>` : ''}
    </div>`;
  const paneTop = `${typedExeNote(n.exe_update, "this node's")}
    <div class="sub">${esc(cpu.model || 'CPU')} · ${(cpu.sockets || 1) > 1 ? cpu.sockets + ' sockets · ' : ''}${cpu.cores || '?'}C/${cpu.threads || '?'}T</div>
    <div class="metric"><span class="k">CPU</span>${bar(hb ? hb.cpu_pct : 0)}<span class="v">${hb ? hb.cpu_pct.toFixed(1) + '%' : '—'}</span></div>
    <div class="metric"><span class="k">RAM</span>${bar(ramPct)}<span class="v">${hb ? bytes(hb.ram_used_bytes) + '/' + bytes(hb.ram_total_bytes) : '—'}</span></div>
    ${gpus}
    ${igpuLines(h)}
    ${simple ? histFold(n) : histBox(n)}
    ${paused ? `<div class="note ${restWhy(n) ? '' : 'warn '}u17 nv-note"><span class="nv-grow">${esc(pauseText(n))}</span>${canPause(n) ? `<button class="small" data-act="node-resume" data-id="${n.id}">${restWhy(n) ? 'Work anyway' : 'Resume'}</button>` : ''}</div>` : ''}${n.online && hb && hb.battery && hb.battery.bypass && !paused ? `<div class="note u17 nv-note">${esc(bypassText(hb.battery))}</div>` : ''}
    <div class="sub u17">${status}${hb && hb.swap_used_bytes ? ` · swap ${bytes(hb.swap_used_bytes)}` : ''}${n.addr ? ` · ${esc(nodeAddr(n))}` : ''}${!n.online && n.can_wake ? ` · <a href="#" data-act="wake" data-id="${n.id}">Wake</a>` : ''}</div>`;
  // The model comes first: what runs here, why it failed and the buttons for it are what the details are opened for.
  if (simple) return `<div class="card">${modelBox}${paneTop}</div>`;
  return `<div class="card">
    <div class="node-top"><span class="dot ${n.online ? 'on' : ''}"></span><span class="node-name" title="${esc(n.id)}">${esc(nodeName(n))}</span><span class="tag">${n.local ? 'this controller · ' : ''}${h.agent_version ? 'v' + esc(h.agent_version) + ' · ' : ''}${esc(os)}</span></div>
${paneTop}
    <div class="sub u17 wrap">Labels: ${(n.labels || []).length ? (n.labels || []).map((l) => `<span class="label-chip">${esc(l)}</span>`).join(' ') : '<span class="muted">none</span>'} · <a href="#" data-act="labels" data-id="${n.id}">edit</a>
      · Works: ${n.hours ? esc(hoursText(n.hours)) + (n.off_hours ? ' <span class="nv-chip nv-info">off hours now</span>' : '') : 'any time'} · <a href="#" data-act="hours" data-id="${n.id}">set hours</a></div>
    ${modelBox}
    ${storageBox(n)}
    ${toolsBox(n)}
    <div class="node-foot">
      <label class="toggle" title="Allow this node to run shell commands (needed for tests)"><input type="checkbox" data-exec="${n.id}" ${n.exec_enabled ? 'checked' : ''}> Allow commands</label>
      ${sandboxPicker(n)}
      ${openExecBox(n)}
      <span class="u20"></span>
      ${n.online && !paused && canPause(n) ? pausePicker(n) : ''}
      <button class="small" data-act="restart" data-id="${n.id}" ${n.online && !n.restarting ? '' : 'disabled'} title="Restart the Outpost service on this node">${n.restarting ? 'Restarting…' : 'Restart'}</button>
      <button class="small" data-act="logs" data-id="${n.id}" ${n.online ? '' : 'disabled'} title="Show this node's recent log">Logs</button>
      <button class="small" data-act="rename" data-id="${n.id}">Rename</button>
      <button class="small danger" data-act="remove" data-id="${n.id}">Remove</button>
      <button class="small" data-act="run" data-id="${n.id}" ${n.online && n.exec_enabled ? '' : 'disabled'} title="${n.exec_enabled ? '' : 'Turn on Allow commands first'}">Run…</button>
    </div>
  </div>`;
}

// ---------- last hour (nodehist.go) ----------
// The controller keeps 30 s averages of each node's CPU, RAM, GPU, VRAM, GPU
// temperature and measured speed for an hour, in memory. The Nodes page fetches
// them every 30 s and draws sparklines in the full card.
// The details can also show 24 hours or 7 days (5-minute averages the controller saves to disk) or 90 days (one point a
// day, UTC days); the choice lasts until the page is reloaded.
let nodeHist = {}, nodeHistErr = '', nodeHistAt = 0, nodeHistBusy = false, histRange = '1h', histStep = 30;
function loadNodeHistory(force) {
  if (nodeHistBusy || (!force && Date.now() - nodeHistAt < (histRange === '1h' ? 30000 : 120000))) return;
  nodeHistBusy = true; nodeHistAt = Date.now();
  const asked = histRange;
  api('/api/node-history?range=' + asked).then((r) => {
    if (asked !== histRange) return; // the switch moved on while this loaded
    nodeHist = r.nodes || {}; nodeHistErr = ''; histStep = r.step || 30;
    if (page === 'nodes') renderNodes();
  }).catch((e) => {
    if (asked !== histRange) return;
    nodeHistErr = e.message; nodeHistAt = Date.now() - (histRange === '1h' ? 20000 : 110000); // again in 10 seconds
    if (page === 'nodes') renderNodes();
  }).finally(() => { nodeHistBusy = false; });
}
function setHistRange(r) {
  if (r === histRange) return;
  histRange = r; nodeHist = {}; nodeHistErr = ''; histStep = r === '1h' ? 30 : r === '90d' ? 86400 : 300;
  nodeHistBusy = false; loadNodeHistory(true);
  if (page === 'nodes') renderNodes();
}
const HIST_SERIES = {
  cpu: { label: 'CPU', unit: '%', max: () => 100 },
  ram: { label: 'RAM', unit: '%', max: () => 100 },
  gpu: { label: 'GPU', unit: '%', max: () => 100 },
  vram: { label: 'VRAM', unit: '%', max: () => 100 },
  temp: { label: 'GPU temp', unit: ' °C', max: () => 100, min: 20, hot: 85 },
  tps: { label: 'Speed', unit: ' tok/s', max: (pts) => Math.max(1, ...pts.map((p) => p.tps)) * 1.15 },
  // From real model calls (newer nodes only): the wait before the first token, and how fast the prompt was read.
  ft: { label: 'First token', unit: ' s', max: (pts) => Math.max(1, ...pts.map((p) => p.ft)) * 1.15 },
  pp: { label: 'Prompt', unit: ' tok/s', max: (pts) => Math.max(1, ...pts.map((p) => p.pp)) * 1.15 },
};
function histHas(pts, key) { return pts.some((p) => p[key] >= 0); }
// spark draws one series as an SVG line with a light fill, gaps where it was not
// reported. The time axis covers the data shown (at least 10 minutes, at most the
// hour), so the first minutes after a restart are not squeezed into one corner.
function spark(pts, key, h) {
  const s = HIST_SERIES[key], W = 120, lo = s.min || 0, hi = s.max(pts);
  const half = histStep / 2, end = pts.length ? pts[pts.length - 1].t + histStep : 0, start = Math.min(pts.length ? pts[0].t : end, end - Math.max(600, histStep * 10));
  const xs = (t) => Math.max(0, Math.min(W, (t + half - start) / (end - start) * W));
  const ys = (v) => h - 1 - Math.max(0, Math.min(1, (v - lo) / (hi - lo))) * (h - 2);
  let line = '', fill = '', run = [];
  const flush = () => {
    if (!run.length) return;
    if (run.length === 1) { const [x, y] = run[0]; run = [[Math.max(0, x - 1.5).toFixed(1), y], [Math.min(W, +x + 1.5).toFixed(1), y]]; } // a lone point (a call between idle stretches) still shows
    line += run.map(([x, y], i) => `${i ? 'L' : 'M'}${x} ${y}`).join('');
    fill += `M${run[0][0]} ${h}` + run.map(([x, y]) => `L${x} ${y}`).join('') + `L${run[run.length - 1][0]} ${h}Z`;
    run = [];
  };
  for (const p of pts) {
    if (p[key] < 0) { flush(); continue; }
    run.push([xs(p.t).toFixed(1), ys(p[key]).toFixed(1)]);
  }
  flush();
  const hot = s.hot && pts.some((p) => p[key] >= s.hot) ? ' hot' : '';
  return `<span class="spark-wrap" data-hk="${key}" data-hs="${start}" data-he="${end}"><svg class="spark" viewBox="0 0 ${W} ${h}" preserveAspectRatio="none" aria-hidden="true"><path class="spark-f${hot}" d="${fill}"></path><path class="spark-l${hot}" d="${line}"></path></svg></span>`;
}
// Hover on a sparkline: a thin marker and a small tooltip with the value and local time of the nearest 30 s step.
// The wrap carries the series key and the time axis it was drawn with (start/end, unix seconds); the node comes from the open card.
(() => {
  let tip = null, mark = null;
  const hide = () => { if (tip) tip.hidden = true; if (mark) mark.hidden = true; };
  document.addEventListener('mousemove', (e) => {
    const w = e.target.closest && e.target.closest('.spark-wrap');
    if (!w) return hide();
    const card = w.closest('[data-hist-node]');
    const pts = card && nodeHist[card.dataset.histNode];
    if (!pts || !pts.length) return hide();
    const r = w.getBoundingClientRect(), key = w.dataset.hk, start = +w.dataset.hs, end = +w.dataset.he;
    const half = histStep / 2, frac = Math.max(0, Math.min(1, (e.clientX - r.left) / r.width)), t = start + frac * (end - start) - half;
    let best = null;
    for (const p of pts) if (p[key] >= 0 && (!best || Math.abs(p.t - t) < Math.abs(best.t - t))) best = p;
    if (!best || Math.abs(best.t - t) > histStep * 1.5) return hide();
    if (!tip) {
      tip = document.createElement('div'); tip.className = 'spark-tip'; mark = document.createElement('div'); mark.className = 'spark-mark';
      document.body.append(mark, tip);
    }
    const x = r.left + (Math.max(0, Math.min(1, (best.t + half - start) / (end - start)))) * r.width;
    mark.style.left = x + 'px'; mark.style.top = r.top + 'px'; mark.style.height = r.height + 'px'; mark.hidden = false;
    const when = new Date(best.t * 1000 + half * 1000);
    tip.textContent = `${histFmt(key, best[key])} · ${histRange === '1h' ? when.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' }) : histRange === '90d' ? new Date(best.t * 1000).toLocaleDateString([], { month: 'short', day: 'numeric', timeZone: 'UTC' }) : when.toLocaleString([], { weekday: 'short', hour: 'numeric', minute: '2-digit' })}`;
    tip.hidden = false;
    const tw = tip.offsetWidth;
    tip.style.left = Math.max(4, Math.min(innerWidth - tw - 4, x - tw / 2)) + 'px';
    tip.style.top = Math.max(4, r.top - tip.offsetHeight - 6) + 'px';
  });
  document.addEventListener('mouseleave', hide);
  if (typeof window !== 'undefined') window.addEventListener('scroll', hide, true);
})();
function histLast(pts, key) { for (let i = pts.length - 1; i >= 0; i--) if (pts[i][key] >= 0) return pts[i][key]; return -1; }
const histFmt = (key, v) => v < 0 ? '—' : key === 'tps' || key === 'ft' ? v.toFixed(1) + HIST_SERIES[key].unit : Math.round(v) + HIST_SERIES[key].unit;
// The charts are one line in the details until they are opened; the choice is kept in the browser.
let histOpen = false;
try { histOpen = localStorage.getItem('outpost.nodeCharts') === '1'; } catch (e) { /* storage blocked */ }
function histFold(n) {
  const box = histBox(n);
  return box && `<details class="hist-fold" data-keep="charts" ${histOpen ? 'open' : ''}><summary>Charts <span class="muted">· last hour, 24 hours, 7 or 90 days</span></summary>${box}</details>`;
}
document.addEventListener('click', (e) => {
  const s = e.target.closest && e.target.closest('.hist-fold > summary');
  if (!s) return;
  histOpen = !s.parentElement.open; // the click has not opened or closed it yet
  try { localStorage.setItem('outpost.nodeCharts', histOpen ? '1' : ''); } catch (x) { /* storage blocked */ }
});
// Full node card: every series the node reports, with its range over the hour.
function histBox(n) {
  const pts = nodeHist[n.id] || [];
  if (!n.online) return '';
  const sw = `<span class="hist-range" role="group" aria-label="Chart range">${[['1h', '1h'], ['24h', '24h'], ['7d', '7d'], ['90d', '90d']].map(([v, l]) => `<button type="button" class="pill${v === histRange ? ' on' : ''}" data-hist-range="${v}" aria-pressed="${v === histRange}">${l}</button>`).join('')}</span>`;
  if (pts.length < (histRange === '90d' ? 1 : 2)) return `<div class="hist-box" data-hist-node="${esc(n.id)}"><div class="sub">${sw} ${nodeHistErr ? `The charts could not be read: ${esc(nodeHistErr)}` : 'The charts start after a minute of heartbeats (the last hour is kept in memory; longer ranges build up over time).'}</div></div>`;
  const span = Math.round((pts[pts.length - 1].t - pts[0].t) / 60);
  const lead = histRange === '1h' ? `Last ${span < 59 ? span + ' min' : 'hour'} · 30-second averages` : histRange === '24h' ? 'Last 24 hours · 5-minute averages' : histRange === '7d' ? 'Last 7 days · 5-minute averages' : `Last ${pts.length} days · daily averages`;
  const rows = Object.keys(HIST_SERIES).filter((k) => histHas(pts, k)).map((k) => {
    const vs = pts.map((p) => p[k]).filter((v) => v >= 0);
    return `<div class="hist-row"><span class="k">${HIST_SERIES[k].label}</span>${spark(pts, k, 30)}<span class="v">${histFmt(k, histLast(pts, k))}${histFmt(k, Math.min(...vs)) === histFmt(k, Math.max(...vs)) ? '' : `<span class="sub"> · ${histFmt(k, Math.min(...vs))}–${histFmt(k, Math.max(...vs))}</span>`}</span></div>`;
  }).join('');
  return `<div class="hist-box" data-hist-node="${esc(n.id)}"><div class="sub" title="Each row shows the value now, then the lowest and highest of the range">${sw} ${lead}</div>${rows}</div>`;
}

// Pause from the web UI (node_control.go applyPause). Older nodes only pause from their tray icon.
function canPause(n) { return n.online && ((n.hello || {}).features || []).includes('node.pause'); }
// A laptop rests by itself on battery and when very hot (node_rest.go); Resume lets it work until that ends.
function restWhy(n) { const hb = n.online && n.heartbeat; return hb && hb.paused && (hb.paused_by === 'battery' || hb.paused_by === 'heat') ? hb.paused_by : ''; }
const batteryPct = (b) => b && b.percent >= 0 ? ` ${b.percent}%` : '';
function bypassText(b) { return b.on_battery ? `Working on battery${batteryPct(b)} because you allowed it. After it is plugged in, the next time on battery pauses it again.` : 'Working although it is very hot, because you allowed it, until it has cooled.'; }
function pauseText(n) {
  const hb = n.heartbeat || {};
  if (restWhy(n)) {
    const jobs = n.running_jobs ? `finishes its ${n.running_jobs} running job${n.running_jobs === 1 ? '' : 's'} and takes no new work` : 'takes no new work';
    return hb.paused_by === 'heat' ? `Very hot: it ${jobs} until it has cooled.` : `On battery${batteryPct(hb.battery)}: it ${jobs} until it is plugged in.`;
  }
  const by = hb.paused_by === 'web' ? 'from the web UI' : 'from its tray icon';
  const until = hb.paused_until ? ` until ${new Date(hb.paused_until).toLocaleString([], { weekday: 'short', hour: '2-digit', minute: '2-digit' })}` : '';
  const how = canPause(n) ? 'Resume here or with Accept new work in its tray icon.' : 'Choose Accept new work in its tray icon to resume.';
  return `Paused ${by}${until}: it takes no new work. ${how}`;
}
function pausePicker(n) {
  return `<select class="small" data-pause="${n.id}" aria-label="Pause this node" title="Stop sending new work to this node">
    <option value="">Pause…</option>
    <option value="drain">Finish current work, then pause</option>
    <option value="now">Pause now (running work moves to other nodes)</option>
    <option value="drain:60">Pause for 1 hour</option>
    <option value="drain:480">Pause for 8 hours</option></select>`;
}
async function pauseNode(id, v) {
  const [mode, mins] = v.split(':');
  const n = nodeById(id);
  if (mode === 'now' && n.running_jobs && !await askConfirm(`Pause ${nodeName(n)} now? Its ${n.running_jobs} running job${n.running_jobs === 1 ? '' : 's'} will stop and go to other nodes.`)) { renderNodes(); return; }
  try { await post(`/api/nodes/${id}/pause`, { mode, minutes: parseInt(mins || '0', 10) }); toast(mode === 'resume' ? (restWhy(n) === 'battery' ? 'Working until it is plugged in' : restWhy(n) ? 'Working until it has cooled' : 'Resumed') : 'Paused'); refresh(); }
  catch (e) { toast(e.message); renderNodes(); }
}
function sandboxPicker(n) {
  if (!n.exec_enabled) return '';
  const h = n.hello || {};
  const eff = h.sandbox || '';
  const layers = (h.sandbox_layers || []).join(', ');
  const badge = !n.online ? '' : !eff ? 'Off (node is older than the sandbox)' : eff === 'off' ? 'Off' : (layers.includes('landlock') ? 'Sandboxed' : 'Partly') + ' · ' + eff;
  const sel = (v, t) => `<option value="${v}" ${(n.sandbox || '') === v ? 'selected' : ''}>${t}</option>`;
  return `<label class="toggle" title="${esc(layers ? 'Enforced here: ' + layers : 'How commands run on this node. Default follows Settings.')}">sandbox
    <select data-sandbox="${n.id}">${sel('', 'default')}${sel('off', 'off')}${sel('basic', 'basic')}${sel('strict', 'strict')}</select>
    ${badge ? `<span class="muted">${esc(badge)}</span>` : ''}</label>`;
}
// Nodes with no file sandbox (Windows, macOS) only run admins' commands unless this is ticked.
function openExecBox(n) {
  if (!n.exec_enabled || !n.online) return '';
  const h = n.hello || {};
  if ((h.sandbox_layers || []).some((l) => l.startsWith('landlock'))) return '';
  return `<label class="toggle" title="This node cannot confine commands to their own files. Select to let every account's tasks run commands here anyway; otherwise only admins' tasks do."><input type="checkbox" data-openexec="${n.id}" ${n.open_exec ? 'checked' : ''}> everyone's commands</label>`;
}
// A refused setting: the control goes back to what is saved. The drawn HTML has not changed, so it is drawn afresh.
function nodeRefused(e) { toast(e.message); ['nodes', 'node-drawer', 'nset-body'].forEach((i) => { if ($(i)) $(i)._h = null; }); renderNodes(); }
async function setOpenExec(id, on) {
  try { await post(`/api/nodes/${id}/settings`, { open_exec: on }); toast(on ? "Everyone's tasks may run commands here" : 'Only admins\' tasks run commands here'); refresh(); } catch (e) { nodeRefused(e); }
}
async function setSandbox(id, v) {
  try { await post(`/api/nodes/${id}/settings`, { sandbox: v }); toast('Sandbox ' + (v || 'default')); refresh(); } catch (e) { nodeRefused(e); }
}

function toolsBox(n) {
  const h = n.hello || {};
  if (!n.exec_enabled || !h.shell) return n.exec_enabled ? '<div class="sub u17">Tools: unknown until the node updates</div>' : '';
  const tools = h.tools || [];
  const chips = tools.map((t) => `<span class="tag" title="${esc(t.path || '')}${t.managed ? ' (installed by Outpost)' : ''}">${esc(t.name)}${t.version ? ' ' + esc(t.version) : ''}</span>`).join(' ');
  const links = n.online ? ['go', 'chromium', 'openscad', ...(h.os === 'linux' ? ['node', 'gcc'] : [])].map((k) => {
    const t = tools.find((x) => x.name === k);
    if (t && !t.managed) return '';  // found on the system: detected, never touched
    return t ? `<a href="#" data-act="install-tool" data-tool="${k}" data-id="${n.id}">Reinstall ${toolName(k)}</a> <a href="#" data-act="remove-tool" data-tool="${k}" data-id="${n.id}">Remove</a>`
      : `<a href="#" data-act="install-tool" data-tool="${k}" data-id="${n.id}">Install ${toolName(k)}</a>`;
  }).filter(Boolean).join(' · ') : '';
  return `<div class="sub wrap u17">Runs commands in ${esc(h.shell)} · ${chips || 'no tools found'}
    ${links}</div>
${storageBox(n) ? '' : pkgStoreLine(n)}`;
}

// Storage Outpost uses on a node and its optional limit (node_storage.go). The
// bar is measured against the limit when one is set, else against the disk.
function storageFacts(n) {
  const u = n.online && n.heartbeat && n.heartbeat.storage;
  if (!u) return null;
  const lim = n.storage_limit_gb ? n.storage_limit_gb * 1024 ** 3 : 0;
  const cap = lim ? Math.max(lim, u.total) : u.total + (u.disk_free || 0);
  const pct = cap ? 100 * u.total / cap : 0;
  const text = lim ? `Outpost uses ${bytes(u.total)} of its ${bytes(lim)} limit here` : `Outpost uses ${bytes(u.total)} here; no limit, ${bytes(u.disk_free)} free on the disk`;
  return { u, lim, cap, pct, text, full: !!lim && u.total >= lim * 0.98 };
}

function storageBox(n) {
  const h = n.hello || {};
  if (!n.online) return '';
  if (!(h.features || []).includes('storage.limit')) return '<div class="sub u17">Storage: usage and a limit show once this node runs the latest version.</div>';
  const sf = storageFacts(n);
  if (!sf) return '<div class="stor"><span class="muted">Storage: measuring…</span></div>';
  const { u, lim, cap, pct } = sf;
  const w = (b) => cap ? Math.min(100, Math.round(100 * b / cap)) : 0;
  const seg = [['models', u.models, 'Models', n.online ? `<a href="#" data-act="clean" data-id="${n.id}">clean up</a>` : ''],
    ['pkgs', u.packages, 'Package cache', u.packages ? `<a href="#" data-act="clear-pkg" data-id="${n.id}" title="Verified Go modules and npm packages that later tasks reuse. Each task's own build cache is deleted when the task ends.">clear</a>` : ''],
    ['rt', u.runtimes, 'Toolchains, llama.cpp', ''],
    ...(u.chat_caches ? [['kv', u.chat_caches, 'Chat caches', '<span class="muted" title="What the model has already read of chats, saved so a returning chat answers sooner. Each is encrypted with its chat\'s own key, which only the controller keeps. When room is needed, stored models that are not in use go first, then the oldest caches.">encrypted</span>']] : []),
    ...(u.pool_cache ? [['pool', u.pool_cache, 'Pooling cache', '<span class="muted" title="Parts of pooled models this node keeps while it lends memory, so the next load of the same model starts sooner. Removed when the pool ends and when llama.cpp changes to another build.">kept while lending</span>']] : []),
    ['other', u.other, 'Agent, other', '']];
  const of = lim ? `of ${bytes(lim)} limit · ${Math.round(pct)}%${u.disk_free ? ' · disk has ' + bytes(u.disk_free) + ' free' : ''}` : `no limit · ${bytes(u.disk_free)} free on the disk`;
  const recent = h.limit_note && srvNow() / 1000 - h.limit_at < 86400;
  const gb = n.storage_limit_gb ? String(+n.storage_limit_gb.toFixed(1)) : '';
  return `<div class="stor"><div class="stor-g">
    <div class="stor-main">
      <div class="stor-h"><span class="stor-t">Storage</span><span class="stor-n">${bytes(u.total)}</span><span class="muted">${of}</span>${sf.full ? '<span class="nv-chip nv-warn">At limit</span>' : ''}</div>
      <div class="stor-bar${lim ? ' lim' : ''}" title="${esc(sf.text)}">${seg.map(([k, b]) => b ? `<i class="sg-${k}${sf.full && k === 'models' ? ' hot' : ''} w${w(b)}"></i>` : '').join('')}</div>
      <div class="stor-leg">${seg.map(([k, b, t, a]) => `<div><b class="sg-${k}"></b><span>${t}</span><em>${bytes(b)}</em>${a}</div>`).join('')}</div>
    </div>
    <div class="stor-c">
      <label class="stor-r" title="The most disk Outpost may use on this node: models, caches, toolchains, llama.cpp and the agent. Job folders are not counted; they are deleted after each job. Empty means no limit."><span>Limit</span><span class="stor-in"><input data-storage-limit="${n.id}" inputmode="decimal" value="${gb}" placeholder="none" aria-label="Storage limit in GB"> GB</span></label>
      <label class="stor-r" title="What happens when a model copy or download would go over the limit. Lowering the limit never deletes anything by itself."><span>When full</span><select data-storage-full="${n.id}" ${lim ? '' : 'disabled'} aria-label="When the storage limit is reached">
        <option value="" ${n.storage_full ? '' : 'selected'}>Remove old models</option><option value="refuse" ${n.storage_full === 'refuse' ? 'selected' : ''}>Refuse download</option></select></label>
    </div>
    ${recent ? `<div class="note warn stor-note"><span>${esc(h.limit_note)} · ${ago(new Date(h.limit_at * 1000).toISOString())}</span><button class="small" data-act="clean" data-id="${n.id}">Clean up…</button><button class="small" data-act="storage-raise" data-id="${n.id}">Raise limit</button></div>` : ''}
  </div></div>`;
}
async function setStorage(id, body, msg) {
  try { await post(`/api/nodes/${id}/settings`, body); toast(msg); refresh(); } catch (e) { nodeRefused(e); }
}

// The node's clean package store (verified Go modules and npm packages that
// tasks reuse; node_pkgcache.go). Each task's own build cache is deleted when it ends.
function pkgStoreLine(n) {
  if (!(n.hello && n.hello.features || []).includes('cache.scope')) return '';
  const b = (n.heartbeat || {}).package_store_bytes || 0;
  return `<div class="sub u17" title="Verified Go modules and npm packages that later tasks reuse. Each task's own build cache is deleted when the task ends.">Package cache: ${b ? bytes(b) : 'empty'}${b && n.online ? ` · <a href="#" data-act="clear-pkg" data-id="${n.id}">clear</a>` : ''}</div>`;
}

async function setExec(id, on) {
  try { await post(`/api/nodes/${id}/settings`, { exec_enabled: on }); toast(on ? 'Commands may run on this node' : 'No commands run on this node any more'); refresh(); }
  catch (e) { nodeRefused(e); }
}
async function renameNode(id) {
  const n = nodeById(id);
  const name = await askText('Node name', nodeName(n));
  if (name === null) return;
  await post(`/api/nodes/${id}/settings`, { name }).catch((e) => toast(e.message));
  refresh();
}
async function setNodeIdle(id) {
  const n = nodeById(id);
  const v = await askText('Unload this node\'s model after it has been idle for', n.idle_unload || '', { body: 'For example 30s, 5m, 1hr or 2d. 0 means never; leave it empty for the default in Settings.' });
  if (v === null) return;
  try { await post(`/api/nodes/${id}/settings`, { idle_unload: v }); toast(v.trim() ? 'Saved' : 'Using the default'); } catch (e) { toast(e.message); }
  refresh();
}
// Sleep when idle (off unless set): the words for a sleeping node, the line in a node's details, and its setting.
function asleepWord(n) { return n.wake_failed ? 'Did not wake' : n.waking ? 'Waking' : 'Asleep'; }
function asleepText(n) {
  if (n.wake_failed) return 'It was asleep and did not answer Wake-on-LAN within 3 minutes. Check that Wake-on-LAN is on in its firmware, or wake it by hand.';
  if (n.waking) return 'A Wake-on-LAN packet was sent; waiting for it to connect.';
  return `Asleep since ${ago(n.asleep_since)} because it was idle. It is woken when a chat, a task or the API needs it.`;
}
function sleepLine(n, h) {
  if (n.local || !(n.online || n.sleep_after)) return '';
  if (!h.can_sleep && n.sleep_after) return `<div class="sub wrap u15">Sleeps when idle: set to ${esc(n.sleep_after)}, but not available on this node${h.sleep_note ? ' · ' + esc(h.sleep_note) : ''} · <a href="#" data-act="sleep-after" data-id="${n.id}">change</a></div>`;
  if (!h.can_sleep) return h.sleep_note && h.os === 'linux' ? `<div class="sub wrap u15">Sleeps when idle: not available · ${esc(h.sleep_note)}</div>` : '';
  const note = h.sleep_note ? ` · ${esc(h.sleep_note)}` : '';
  return `<div class="sub wrap u15" title="Suspends the machine after it has been idle this long, to save power. Outpost wakes it with Wake-on-LAN when a chat, a task or the API needs it.">Sleeps when idle: ${n.sleep_after ? 'after ' + esc(n.sleep_after) : 'never'} · <a href="#" data-act="sleep-after" data-id="${n.id}">change</a>${note}</div>`;
}
// Memory kept free for other programs (a game on the same PC); 0 = none.
const hasNodeGPU = (h) => (h.gpus || []).some((g) => g.vendor !== 'apple' && g.vram_bytes > 0);
function keepFreeLine(n, h) {
  if (!n.online && !n.keep_free_vram_gb && !n.keep_free_ram_gb) return '';
  const v = n.keep_free_vram_gb || 0, r = n.keep_free_ram_gb || 0;
  const bits = [];
  if (v) bits.push(`${+v.toFixed(1)} GB of GPU memory`);
  if (r) bits.push(`${+r.toFixed(1)} GB of RAM`);
  return `<div class="sub wrap u15" title="Models are sized and loaded as if the machine had this much less, so a game or another program keeps its share. It applies when a model loads; a loaded model is not touched.">Kept free for other programs: ${bits.length ? bits.join(' and ') : 'nothing'} · <a href="#" data-act="keep-free" data-id="${n.id}">change</a></div>`;
}
async function setKeepFree(id) {
  const n = nodeById(id), h = n.hello || {}, gpu = hasNodeGPU(h);
  const cur = gpu ? [n.keep_free_vram_gb || 0, n.keep_free_ram_gb || 0].join(', ') : String(n.keep_free_ram_gb || 0);
  const v = await askText(gpu ? 'Memory to keep free, in GB: GPU, RAM' : 'RAM to keep free, in GB', cur, { body: gpu ? 'For example 4 keeps 4 GB of GPU memory free; 4, 8 also keeps 8 GB of RAM. 0 keeps nothing. Models are sized and loaded as if the machine had that much less. It applies the next time a model loads, and a loaded model is not touched.' : 'For example 8 keeps 8 GB of RAM free for other programs; 0 keeps nothing. It applies the next time a model loads.' });
  if (v === null) return;
  const parts = v.split(/[,\s]+/).filter(Boolean).map(Number);
  if (parts.length > (gpu ? 2 : 1) || parts.some((x) => !(x >= 0))) { toast('Use numbers of GB, like 4 or 4, 8'); return; }
  const body = gpu ? { keep_free_vram_gb: parts[0] || 0, keep_free_ram_gb: parts[1] || 0 } : { keep_free_ram_gb: parts[0] || 0 };
  try { await post(`/api/nodes/${id}/settings`, body); toast('Saved'); } catch (e) { toast(e.message); }
  refresh();
}
async function setNodeSleep(id) {
  const n = nodeById(id);
  const v = await askText('Put this machine to sleep after it has been idle for', n.sleep_after || '', { body: 'For example 30m or 2hr; the least is 5m. Leave it empty for never. Outpost wakes the machine with Wake-on-LAN when it is needed, which takes about half a minute plus the time to load the model. Use this only on machines that are for Outpost: anything else running on it is suspended too.' });
  if (v === null) return;
  try { await post(`/api/nodes/${id}/settings`, { sleep_after: v }); toast(v.trim() && v.trim() !== '0' ? 'Saved' : 'Sleep when idle is off'); } catch (e) { toast(e.message); }
  refresh();
}
async function toggleYield(id) {
  const n = nodeById(id);
  try { await post(`/api/nodes/${id}/settings`, { yield_gpu: n.yield_gpu === false }); toast((n.yield_gpu !== false) ? 'Off' : 'On: the model unloads while another program keeps the GPU busy'); } catch (e) { toast(e.message); }
  refresh();
}
async function toggleBattery(id) {
  const n = nodeById(id), on = !n.work_on_battery; // on: it works on battery too
  try { await post(`/api/nodes/${id}/settings`, { work_on_battery: on }); toast(on ? 'Off: this laptop also works on battery and when very hot' : 'On: this laptop takes no new work on battery or when very hot'); } catch (e) { toast(e.message); }
  refresh();
}
// igpuLines names the node's integrated GPUs and whether they run models: never next to a discrete
// GPU (llama.cpp's Vulkan backend skips them then), otherwise when the speed check says they win.
function igpuLines(h) {
  const dgpu = (h.gpus || []).length > 0;
  return (h.integrated_gpus || []).map((g) => `<div class="sub u19">Integrated GPU: ${esc(g.name || 'GPU')} · ${dgpu ? 'not used: the discrete GPU runs models' : h.gpu_check && h.gpu_check.slower ? 'not used: slower than the CPU' : h.gpu_check && !h.gpu_check.skipped ? 'used' : 'used if faster than the CPU'}</div>`).join('');
}
// gpuCheckLine shows the node's GPU vs CPU speed check (node_gpucheck.go) for nodes with a discrete or integrated GPU.
function gpuCheckLine(n, h) {
  const c = h.gpu_check;
  if (h.metal_failed) return `<div class="sub u15"><span class="hint warn-text">${esc(h.metal_failed)}; using the CPU build</span></div>`;
  if (!c || !((h.gpus || []).some((g) => g.vendor !== 'apple') || (h.integrated_gpus || []).length)) return '';
  const tps = (v) => (v >= 10 ? v.toFixed(0) : v.toFixed(1));
  const gl = (h.gpus || []).length ? 'GPU' : 'iGPU';
  const re = n.online ? ` · <a href="#" data-act="gpu-recheck" data-id="${n.id}" title="Measure again on the next model load, for example after a driver update">Re-check</a>` : '';
  const tip = 'Measured with llama-bench on a small model, all on the GPU and all on the CPU, once per llama.cpp build and GPU.';
  if (c.skipped) return `<div class="sub u15" title="${esc(tip)}"><span title="${esc(c.skipped)}">${gl} speed not checked</span>${re}</div>`;
  if (c.slower) return `<div class="sub u15" title="${esc(tip)}"><span class="hint warn-text">${gl} slower than CPU${c.gpu_tps ? ` (${tps(c.gpu_tps)} vs ${tps(c.cpu_tps)} tok/s)` : ''}: models use the CPU</span>${c.note ? ` · ${esc(c.note)}` : ''}${re}</div>`;
  return `<div class="sub u15" title="${esc(tip)}">${gl} ${tps(c.gpu_tps)} tok/s, CPU ${tps(c.cpu_tps)} tok/s (speed check)${re}</div>`;
}
// specCheckLines shows what the node found out about drafting without a draft model (node_speccheck.go).
function specCheckLines(h) {
  const list = h.spec_checks || [];
  if (!list.length) return '';
  const kind = (t) => (t === 'draft-mtp' ? 'MTP' : 'n-gram');
  const tip = 'Timed once per model with and without drafting; kept only where replies are at least 10% faster. Re-check clears it.';
  const rows = list.slice(0, 3).map((c) => {
    const gain = c.plain_tps > 0 ? Math.round((c.spec_tps / c.plain_tps - 1) * 100) : 0;
    const txt = c.keep ? `${kind(c.type)} drafting on for ${esc(c.model)} (${gain >= 0 ? '+' : ''}${gain}%)`
      : c.note === 'too slow to check' ? `Too slow here to check ${kind(c.type)} drafting for ${esc(c.model)}`
      : c.note ? `${kind(c.type)} drafting did not start for ${esc(c.model)}` : `${kind(c.type)} drafting not faster for ${esc(c.model)}`;
    return `<div class="sub u15" title="${esc(tip)}">${txt}</div>`;
  });
  if (list.length > 3) rows.push(`<div class="sub u15">and ${list.length - 3} more models checked</div>`);
  return rows.join('');
}
// moeCheckLines shows where the node found the experts of big models go fastest (node_moecheck.go).
function moeCheckLines(h) {
  const list = h.moe_checks || [];
  if (!list.length) return '';
  const tip = 'Timed once per model: Outpost\'s split of the experts between GPU and RAM against llama.cpp\'s own placement (and an expert cache where the build has one). Re-check clears it.';
  const how = { split: 'its split of experts between GPU and RAM', fit: 'llama.cpp\'s own placement', cache: 'an expert cache on the GPU', cachefit: 'an expert cache llama.cpp sizes itself' };
  const rows = list.slice(0, 3).map((c) => {
    const gain = c.base_tps > 0 && c.winner !== 'split' ? ` (+${Math.round((c.tps / c.base_tps - 1) * 100)}%)` : '';
    return `<div class="sub u15" title="${esc(tip)}">${esc(c.model)}: ${how[c.winner] || esc(c.winner)}${gain}</div>`;
  });
  if (list.length > 3) rows.push(`<div class="sub u15">and ${list.length - 3} more models checked</div>`);
  return rows.join('');
}
async function gpuRecheck(id) {
  try { await post(`/api/nodes/${id}/gpu-recheck`, {}); toast('The GPU speed is measured again on the next model load'); } catch (e) { toast(e.message); }
  refresh();
}
async function toggleModelControl(id) {
  const n = nodeById(id); if (!n) return;
  const manual = n.chat_switch === false && n.task_models === false;
  try { await post(`/api/nodes/${id}/settings`, { model_control: manual ? 'auto' : 'manual' }); toast(manual ? 'Automatic: Outpost may change this node\'s model when something needs one' : 'Manual: Outpost leaves this node\'s model alone'); } catch (e) { toast(e.message); }
  refresh();
}
async function toggleChatSwitch(id) {
  const n = nodeById(id); if (!n) return;
  try { await post(`/api/nodes/${id}/settings`, { chat_switch: n.chat_switch === false }); toast((n.chat_switch !== false) ? 'Off: chat only uses models already loaded here' : 'On: chat may load a model here for Auto (it asks before downloading or removing anything)'); } catch (e) { toast(e.message); }
  refresh();
}
async function toggleTaskModels(id) {
  const n = nodeById(id);
  try { await post(`/api/nodes/${id}/settings`, { task_models: n.task_models === false }); toast((n.task_models !== false) ? 'Off: tasks leave this node\'s model alone' : 'On: a task may load its best-fit model here and puts the old one back after'); } catch (e) { toast(e.message); }
  refresh();
}
async function removeNode(id) {
  const n = nodeById(id);
  if (!await askConfirm(`Remove ${nodeName(n)}? Its key is revoked; if it is online it wipes its work directory and config and stops. Downloaded models stay on its disk.`)) return;
  await api(`/api/nodes/${id}`, { method: 'DELETE' }).catch((e) => toast(e.message));
  refresh();
}

// Clean-up dialog: pick stored models to delete from a node's disk
let cleanNodeId = null;
function openClean(id) {
  cleanNodeId = id;
  const n = nodeById(id);
  const keep = new Set([n.heartbeat && n.heartbeat.loaded_model, n.load_prefs && n.load_prefs.name].filter(Boolean));
  $('clean-node').textContent = nodeName(n);
  $('clean-err').classList.add('hidden');
  $('clean-partial').checked = false;
  $('clean-list').innerHTML = ((n.hello && n.hello.models) || []).map((m) => `<label class="toggle u21"><input type="checkbox" class="clean-cb" value="${esc(m.name)}" data-bytes="${m.bytes}" ${keep.has(m.name) ? 'disabled' : 'checked'}>
    ${esc(m.name)} <span class="muted">· ${bytes(m.bytes)}${keep.has(m.name) ? ' · in use, kept' : ''}</span></label>`).join('') || '<span class="muted">No models stored.</span>';
  $('clean-list').querySelectorAll('.clean-cb').forEach((cb) => cb.addEventListener('change', updateClean));
  $('clean-partial').onchange = updateClean;
  updateClean();
  nodeDlg++; openModal('modal-clean');
}
function updateClean() {
  const sel = [...document.querySelectorAll('.clean-cb:checked')];
  const total = sel.reduce((a, cb) => a + parseInt(cb.dataset.bytes, 10), 0);
  $('clean-go').textContent = sel.length ? `Delete ${sel.length} (${bytes(total)})` : 'Delete';
  $('clean-go').disabled = !sel.length && !$('clean-partial').checked;
}
$('clean-go').onclick = async () => {
  const names = [...document.querySelectorAll('.clean-cb:checked')].map((cb) => cb.value), seq = nodeDlg, name = $('clean-node').textContent;
  try { await post(`/api/nodes/${cleanNodeId}/models/cleanup`, { names, incomplete: $('clean-partial').checked }); if (seq === nodeDlg) closeModal('modal-clean'); toast('Cleaning up'); refresh(); }
  catch (e) { nodeDlgErr(seq, name, 'clean-err', e); }
};

// Load-model dialog
function openLoad(id, prefOverride) {
  if (loadNodeId !== id) { tuneStop(); $('load-tune-panel').classList.add('hidden'); }
  const ticked = prefOverride && loadNodeId === id ? [...document.querySelectorAll('.pool-cb:checked')].map((cb) => cb.value) : null; // saved settings name no helpers: the ones ticked stay
  loadNodeId = id;
  if (!tuneTimer) tunePoll(); // a run started before a reload or in another tab shows here too
  const n = nodeById(id);
  $('load-node').textContent = nodeName(n);
  $('load-err').classList.add('hidden');
  // Folder models (format "hf") run on vLLM, so they are offered only where vLLM is installed; the
  // file type decides the engine, there is no engine picker.
  const hasVLLM = !!(nodeVLLM(n) || {}).version;
  const ready = (models && models.models || []).filter((m) => m.status === 'ready' && (hasVLLM || !m.format));
  // Settings of a model that cannot be chosen here (removed from the library) must not land on the model shown instead.
  const want = prefOverride || n.load_prefs || {}, gone = !!want.name && !ready.some((m) => m.name === want.name), pref = gone ? {} : want;
  if (gone && prefOverride) { $('load-err').textContent = `These settings are for ${want.name}, which is not ready in the library. Add it again on the Models page to use them.`; $('load-err').classList.remove('hidden'); }
  fillProfiles(n);
  const opt = (m) => `<option value="${esc(m.name)}" ${pref.name === m.name ? 'selected' : ''}>${esc(m.label || m.name)} · ${bytes(m.bytes_total)} · ${isDirect(m) ? 'node downloads' : 'from controller'}</option>`;
  const gg = ready.filter((m) => !m.format), hf = ready.filter((m) => m.format);
  $('load-model').innerHTML = !ready.length ? '<option value="">No models in the library yet; add one on the Models tab</option>'
    : !hf.length ? gg.map(opt).join('')
      : `<optgroup label="vLLM (Hugging Face folder models)">${hf.map(opt).join('')}</optgroup>${gg.length ? `<optgroup label="llama.cpp (GGUF files)">${gg.map(opt).join('')}</optgroup>` : ''}`;
  $('load-ngl').value = pref.gpu_layers || '';
  $('load-threads').value = pref.threads || 0;
  $('load-extra').value = (pref.extra_args || []).join(' ');
  $('load-cache').value = pref.cache_type || '';
  $('load-slots').value = String(pref.parallel > 1 ? Math.min(pref.parallel, 4) : 0);
  $('load-fa').value = pref.flash_attn || '';
  const gpus2 = ((n.hello && n.hello.gpus) || []).filter((g) => g.vendor !== 'apple' && g.backend && !g.integrated).length >= 2;
  $('load-split-wrap').classList.toggle('hidden', !gpus2);
  $('load-split').value = gpus2 ? (pref.split_mode || '') : '';
  const pm = pref.cpu_moe || '';
  $('load-moe').value = pm === '' || pm === 'all' || pm === 'off' ? pm : 'n';
  $('load-moe-n').value = pm && pm !== 'all' && pm !== 'off' ? pm : 20;
  loadDraftPref = pref.draft || '';
  $('load-draft').innerHTML = ''; $('load-draft')._h = null;
  const helpers = state.nodes.filter((x) => x.id !== id && !(x.pool_names && x.pool_names.length));
  const inPool = new Set(ticked || n.pool || []);
  $('load-pool').innerHTML = helpers.length ? helpers.map((x) => {
    const hx = x.hello || {}, vram = (hx.gpus || []).filter((g) => g.vendor !== 'apple').reduce((a, g) => a + g.vram_bytes, 0);
    const busy = x.lending_to && x.lending_to !== nodeName(n);
    const own = x.heartbeat && x.heartbeat.loaded_model;
    return `<label class="toggle u21"><input type="checkbox" class="pool-cb" value="${x.id}" ${inPool.has(x.id) ? 'checked' : ''} ${x.online && !busy ? '' : 'disabled'}>
      ${esc(nodeName(x))} <span class="muted">· ${bytes(hx.ram_bytes)} RAM${vram ? ' + ' + bytes(vram) + ' VRAM' : ''}${!x.online ? ' · offline' : busy ? ' · lending to ' + esc(x.lending_to) : own ? ' · stops its own model (' + esc(own) + ')' : ''}</span></label>`;
  }).join('') : '<span class="muted">No other nodes.</span>';
  $('load-pool-wrap').classList.toggle('hidden', !state.pooling_enabled);
  $('load-pool-wrap').open = inPool.size > 0;
  $('load-pool').querySelectorAll('.pool-cb').forEach((cb) => cb.addEventListener('change', () => { onLoadModelChange(parseInt($('load-ctx').value, 10)); renderPoolPreview(); }));
  poolLinks = []; renderPoolPreview(); if (state.pooling_enabled && helpers.length) fetchPoolLinks(); // for the helpers ticked later, too
  onLoadModelChange(pref.ctx);
  const tgt = n.target_tps || 8;
  tpsSet('load-tps', tgt);
  setHTML('load-tps-hint', '');
  const seq = ++tpsSeq;
  api(`/api/nodes/${id}/load-options`).then((r) => { if (id === loadNodeId && seq === tpsSeq) setHTML('load-tps-hint', tpsHint(r.options, r.target_tps || tgt)); }).catch(() => {});
  nodeDlg++; openModal('modal-load');
}
// Pool preview (controller_links.go): who holds what share of the model, what loading copies over each
// link, and a plain warning when a link is slow. Link numbers are measured by "Test links", never automatically.
let poolLinks = [];
async function fetchPoolLinks() {
  const id = loadNodeId;
  try { const r = await api('/api/links'); if (id === loadNodeId) { poolLinks = r.links || []; renderPoolPreview(); } } catch (e) { /* no numbers yet */ }
}
// The controller keeps one record per direction: the newest one counts.
function poolLink(a, b) { return poolLinks.filter((l) => (l.from === a && l.to === b) || (l.from === b && l.to === a)).sort((x, y) => new Date(y.at || 0) - new Date(x.at || 0))[0]; }
// poolShares splits a model over the load node and its helpers in proportion to the memory each lends
// (VRAM when it has a GPU, else RAM), which is how llama.cpp divides layers over RPC servers.
function poolShares(members) {
  const mem = members.map((x) => {
    const hx = x.hello || {}, vram = (hx.gpus || []).filter((g) => g.vendor !== 'apple').reduce((a, g) => a + g.vram_bytes, 0);
    return vram || hx.ram_bytes || 0;
  });
  const total = mem.reduce((a, b) => a + b, 0) || 1;
  return mem.map((m) => m / total);
}
function renderPoolPreview() {
  const el = $('load-pool-preview'), n = nodeById(loadNodeId);
  const helpers = [...document.querySelectorAll('.pool-cb:checked')].map((cb) => nodeById(cb.value)).filter(Boolean);
  const m = (models && models.models || []).find((x) => x.name === $('load-model').value);
  if (!n || !helpers.length || !m) { el.innerHTML = ''; return; }
  const size = m.bytes_total || 0, members = [n, ...helpers], shares = poolShares(members);
  let slow = null, missing = false;
  const rows = members.map((x, i) => {
    let link = '-';
    if (i > 0) {
      const l = poolLink(n.id, x.id);
      if (!l) { link = '<span class="muted">not tested</span>'; missing = true; }
      else if (l.error) link = `<span class="muted">${esc(l.error)}</span>`;
      else {
        const secs = (size * shares[i] * 8) / 1e6 / Math.max(l.mbps, 1);
        link = `${linkSpeed(l.mbps)}, ${l.rtt_ms.toFixed(1)} ms · copy about ${secs < 90 ? Math.round(secs) + ' s' : Math.round(secs / 60) + ' min'}`;
        if (linkSlow(l) && (!slow || l.mbps < slow.l.mbps)) slow = { l, x };
      }
    }
    return `<tr><td>${esc(nodeName(x))}${i === 0 ? ' (runs the model)' : ''}</td><td>${Math.round(shares[i] * 100)}% · ${bytes(size * shares[i])}</td><td>${link}</td></tr>`;
  }).join('');
  el.innerHTML = `<table class="mini"><thead><tr><th>Node</th><th>Holds</th><th>Link to ${esc(nodeName(n))}</th></tr></thead><tbody>${rows}</tbody></table>
    ${slow ? `<div class="note warn u6">Pooling adds memory, not speed. The link to ${esc(nodeName(slow.x))} is ${linkSpeed(slow.l.mbps)} with ${slow.l.rtt_ms.toFixed(1)} ms delay, so loading will be slow and every word waits on the network. Leave it out, or use a faster connection.</div>` : ''}
    <div class="u6"><button type="button" class="small" id="pool-test-links"${linkTesting ? ' disabled' : ''}>${missing ? 'Test links' : 'Test again'}</button> <span class="sub">Measured over the file-sharing port, 32 MB per link.</span></div>`;
  $('pool-test-links').onclick = () => testLinks(helpers.map((x) => ({ from: n.id, to: x.id })));
}
// One test and one poller at a time, for as long as the dialog is open. The preview is drawn again by each answer, so
// the button reads linkTesting.
let linkTesting = false;
async function testLinks(pairs) {
  if (linkTesting) return;
  linkTesting = true; renderPoolPreview();
  try {
    await post('/api/links/test', { pairs });
    toast('Testing links…');
    do {
      await new Promise((r) => setTimeout(r, 1500));
      if ($('modal-load').classList.contains('hidden')) break;
      await fetchPoolLinks();
    } while ((await api('/api/links')).running);
  } catch (e) { toast(e.message); } finally { linkTesting = false; renderPoolPreview(); }
}
// Memory available to a load on node n, including ticked pool helpers.
function loadMem(n) {
  let vram = (n.hello.gpus || []).filter((g) => g.vendor !== 'apple').reduce((a, g) => a + g.vram_bytes, 0);
  let ram = n.hello.ram_bytes || 0;
  const pool = [...document.querySelectorAll('.pool-cb:checked')].map((cb) => nodeById(cb.value)).filter(Boolean);
  for (const p of pool) {
    const hp = p.hello || {};
    ram += hp.ram_bytes || 0;
    vram += (hp.gpus || []).filter((g) => g.vendor !== 'apple').reduce((a, g) => a + g.vram_bytes, 0);
  }
  return { vram, ram, pool };
}
// KV cache estimate. With the model's GGUF header (m.shape, read by the controller) it uses the real layer and
// head counts; otherwise the rule of thumb from estimateModelBytes in model_fit.go.
// The cache type and parallel slots scale it: each slot keeps its own full context.
const KV_FACTOR = { '': 1, q8_0: 34 / 64, f8_e4m3: 32 / 64, q4_0: 18 / 64 };
function kvEstimate(m, ctx) {
  const s = m.shape;
  const f = (KV_FACTOR[$('load-cache').value] || 1) * Math.max(1, parseInt($('load-slots').value, 10) || 1);
  if (s) return { kv: f * (s.full_bytes_per_token * ctx + s.swa_bytes_per_token * Math.min(ctx, s.swa_window || ctx)), exact: true };
  return { kv: f * m.bytes_total / (1 << 30) * (12 << 10) * ctx, exact: false };
}
// Experts in system RAM (--cpu-moe / --n-cpu-moe): the setting as sent to the node, and the bytes it moves.
function moeMode() {
  const v = $('load-moe').value;
  if (!v) return '';
  if (v === 'all' || v === 'off') return v;
  const n = parseInt($('load-moe-n').value, 10);
  return n >= 1 ? String(Math.min(n, 999)) : '';
}
function moeBytes(m) {
  const s = m && m.shape, mode = moeMode();
  if (!s || !s.expert_bytes || !mode || mode === 'off') return 0;
  if (mode === 'all' || !s.layers || parseInt(mode, 10) >= s.layers) return s.expert_bytes;
  return Math.floor(s.expert_bytes * parseInt(mode, 10) / s.layers);
}
function showMoe(m) {
  const on = !!(m && m.shape && m.shape.expert_bytes);
  $('load-moe-wrap').classList.toggle('hidden', !on);
  if (!on) $('load-moe').value = '';
  $('load-moe-n-wrap').classList.toggle('hidden', !on || $('load-moe').value !== 'n');
}
// A lookup table over 4 GB is read from disk as it is needed, and what is left of it stays in system RAM with the
// token embedding even when the model runs on a GPU (OnDiskBytes and RAMOnlyBytes in internal/gguf).
function onDiskBytes(m) {
  const s = m.shape || {}, l = s.lookup_bytes || 0, h = (nodeById(loadNodeId) || {}).hello || {};
  if (l <= 4 * 1024 ** 3 || l >= m.bytes_total || !['gemma4', 'qwen4exp', 'deepseek41'].includes(s.arch)) return 0;
  // With only integrated graphics llama.cpp cannot map the file, so the table is read into RAM.
  return (h.integrated_gpus || []).length && !(h.gpus || []).some((g) => g.vendor !== 'apple') ? 0 : l;
}
function residentBytes(m) { return (m.bytes_total || 0) - onDiskBytes(m); }
function ramOnlyBytes(m) {
  const s = m.shape || {};
  return (s.embed_bytes || 0) + (s.lookup_bytes || 0) - onDiskBytes(m);
}
// Weights plus the draft model plus a fixed allowance for buffers.
function loadWeights(m) {
  const d = (models && models.models || []).find((x) => x.name === $('load-draft').value);
  return residentBytes(m) + (d ? d.bytes_total : 0) + (600 << 20);
}
// Draft models: ready library models under half the main model's size.
let loadDraftPref = ''; // the draft model of the last load, then what is chosen in the list (None too)
$('load-draft').addEventListener('change', () => { loadDraftPref = $('load-draft').value; });
function fillDrafts(m) {
  const cur = loadDraftPref;
  const opts = (models && models.models || []).filter((x) => x.status === 'ready' && m && x.name !== m.name && x.bytes_total < m.bytes_total / 2)
    .sort((a, b) => a.bytes_total - b.bytes_total);
  setHTML('load-draft', `<option value="">None (default)</option>${opts.map((x) => `<option value="${esc(x.name)}" ${x.name === cur ? 'selected' : ''}>${esc(x.label || x.name)} · ${bytes(x.bytes_total)}</option>`).join('')}`);
}
// "Largest that fits": the biggest context whose estimate stays within the memory the node would use,
// with 10% spare because the estimate is not exact.
function largestFit() {
  const m = (models && models.models || []).find((x) => x.name === $('load-model').value);
  const n = nodeById(loadNodeId);
  if (!m || !n || !n.hello || !m.bytes_total) return 0;
  const { vram, ram } = loadMem(n), moe = vram ? moeBytes(m) : 0, inRAM = vram ? ramOnlyBytes(m) : 0, w = loadWeights(m) - moe - inRAM;
  let room;
  if (moe) room = moe + inRAM <= ram * 0.75 ? vram * 0.9 : 0; // experts live in RAM; the rest and the cache must fit the GPU
  else if (vram && w < vram * 0.9) room = vram * 0.9;
  else if (vram) room = (vram + ram) * 0.8 - inRAM;
  else room = ram * 0.75;
  const max = CTX_STOPS[CTX_STOPS.length - 1] || 131072;
  if (w + kvEstimate(m, 2048).kv > room) return 0;
  let lo = 2048, hi = max;
  while (hi - lo > 256) { const mid = Math.floor((lo + hi) / 2); if (w + kvEstimate(m, mid).kv <= room) lo = mid; else hi = mid; }
  return lo >= max - 256 ? max : Math.floor(lo / 1024) * 1024;
}
$('load-ctx-fit').onclick = () => {
  const v = largestFit();
  if (!v) { toast('Even the smallest context does not fit with these settings'); return; }
  $('load-ctx').value = v; syncCtxRange(); updateCtxHint();
};
['load-cache', 'load-slots', 'load-draft'].forEach((id) => $(id).addEventListener('change', updateCtxHint));
['load-moe', 'load-moe-n'].forEach((id) => $(id).addEventListener('input', () => onLoadModelChange(parseInt($('load-ctx').value, 10))));
function updateCtxHint() {
  const el = $('load-ctx-hint');
  if (loadIsVLLM()) { el.classList.add('hidden'); return; }
  const m = (models && models.models || []).find((x) => x.name === $('load-model').value);
  const n = nodeById(loadNodeId), ctx = parseInt($('load-ctx').value, 10) || 0;
  if (!m || !n || !n.hello || !m.bytes_total || !ctx) { el.classList.add('hidden'); return; }
  const { kv, exact } = kvEstimate(m, ctx), need = loadWeights(m) + kv;
  const { vram, ram } = loadMem(n), moe = vram ? moeBytes(m) : 0, onGPU = need - moe - ramOnlyBytes(m);
  let txt = `Context cache at ${ctx.toLocaleString()} tokens: about ${bytes(kv)}. Weights plus cache need roughly ${bytes(need)}.`, cls = 'hint';
  if (moe) {
    txt += ` With experts in system RAM: about ${bytes(onGPU)} on the GPU and ${bytes(need - onGPU)} in RAM.`;
    if (onGPU > vram * 0.92) { txt += ' The GPU part still does not fit: lower the context size.'; cls = 'hint warn-text'; }
    else if (moe > ram * 0.75) { txt += ' The experts do not fit in this node\'s RAM.'; cls = 'hint warn-text'; }
  } else if (vram && onGPU > vram * 0.92) { txt += need > (vram + ram) * 0.9 ? ' More than this node can hold: lower the context size.' : ' More than the GPU memory, so part will run from system RAM (slower).'; cls = 'hint warn-text'; }
  else if (!vram && need > ram * 0.9) { txt += ' More than this node can hold: lower the context size.'; cls = 'hint warn-text'; }
  else if (!vram && need > ram * 0.75) { txt += ' Close to the RAM limit: lower the context size.'; cls = 'hint warn-text'; }
  const train = m.shape && m.shape.train_ctx;
  if (train && ctx > train) { txt += ` The model was trained for ${train.toLocaleString()} tokens; more may give poor answers.`; cls = 'hint warn-text'; }
  const cacheName = { '': '16-bit', q8_0: '8-bit', f8_e4m3: '8-bit float', q4_0: '4-bit' }[$('load-cache').value] || '16-bit';
  const slots = parseInt($('load-slots').value, 10) || 1;
  txt += exact ? ` Worked out from the model file (${cacheName} cache${slots > 1 ? `, ${slots} calls at once, each with the full context` : ''}).` : ' Rough estimate: the model file has not been read yet.';
  el.className = cls; el.textContent = txt;
}
// A folder model runs on vLLM: the dialog keeps the model, context and calls at once, and hides
// everything that is a llama.cpp setting (.llama-only).
function loadIsVLLM() {
  const m = (models && models.models || []).find((x) => x.name === $('load-model').value);
  return !!(m && m.format);
}
function vllmLoadNote(m, n) {
  const fit = $('load-fit'), f = ((models.fits || {})[m.name] || []).find((x) => x.node_id === n.id);
  const onNode = ((n.hello || {}).models || []).some((x) => x.name === m.name), free = (n.hello || {}).models_free_bytes || 0;
  const cur = n.online && n.heartbeat && n.heartbeat.loaded_model;
  let msg = !f ? 'Runs on vLLM.' : f.fit === 'no' ? `Needs about ${bytes(f.need_bytes)} of GPU memory, more than this node has. vLLM cannot put part of a model in system RAM, so it will not load.` : `Runs on vLLM and fits this node's GPU memory (needs about ${bytes(f.need_bytes)}).`;
  let cls = f && f.fit === 'no' ? 'note bad' : 'note';
  msg += onNode ? ' Already on this node.' : ` The node downloads ${bytes(m.bytes_total || 0)} from Hugging Face first (it needs internet access).`;
  if (!onNode && free && m.bytes_total > free) { msg += ` The node has only ${bytes(free)} free, so this will fail.`; cls = 'note bad'; }
  msg += ` Starting takes a few minutes${cur ? `, and ${cur} is unloaded first` : ''}.`;
  fit.className = cls; fit.textContent = msg;
  $('load-go').disabled = !!(f && f.fit === 'no');
}
function onLoadModelChange(ctx) {
  const m = (models && models.models || []).find((x) => x.name === $('load-model').value);
  const n = nodeById(loadNodeId);
  const vl = !!(m && m.format);
  $('modal-load').classList.toggle('vllm', vl);
  $('load-go').disabled = false;
  // Said here too, not only by the refusal: this node's llama.cpp may be too old for the model, or for its pictures.
  const why = m && (((models.fits || {})[m.name] || []).find((f) => f.node_id === loadNodeId) || {}).build_note || '';
  $('load-build-note').classList.toggle('hidden', !why);
  $('load-build-note').textContent = !why ? '' : why.startsWith('needs ') ? `This model ${why}. Choose another model or node.` : `This model runs with ${why}.`;
  if (vl && n) {
    // The context of this node's last load is kept only when it was this model: a GGUF model's 128K would stop vLLM from starting.
    const mine = (n.load_prefs || {}).name === m.name, top = m.max_ctx || 131072;
    $('load-ctx').value = Math.min((mine && ctx) || m.ctx || 8192, top);
    CTX_STOPS = [2048, 4096, 8192, 16384, 32768, 65536, 131072, 262144].filter((v) => v < top).concat([top]);
    $('load-ctx-range').max = CTX_STOPS.length - 1; $('load-ctx-max').textContent = Math.round(top / 1024) + 'K' + (m.max_ctx ? ' (model max)' : '');
    syncCtxRange(); $('load-ctx-hint').classList.add('hidden');
    vllmLoadNote(m, n);
    return;
  }
  $('load-ctx').value = ctx || (m && m.ctx) || 8192;
  fillDrafts(m);
  setCtxStops(m); syncCtxRange(); updateCtxHint();
  const fit = $('load-fit');
  if (!m || !n || !n.hello) { fit.classList.add('hidden'); return; }
  const { vram, ram, pool } = loadMem(n);
  const file = m.bytes_total || 0, size = residentBytes(m);
  showMoe(m);
  const moe = vram ? moeBytes(m) : 0, onGPU = size - moe - ramOnlyBytes(m);
  let msg = '', cls = 'note';
  if (moe) {
    if (moe > ram * 0.75 || onGPU > vram * 0.9) { msg = `Even with experts in system RAM (${bytes(moe)}), the rest (${bytes(onGPU)}) or the experts do not fit in ${onGPU > vram * 0.9 ? 'VRAM' : 'RAM'}.`; cls = 'note bad'; }
    else msg = `Attention and shared weights (${bytes(onGPU)}) stay in ${bytes(vram)} of VRAM; ${bytes(moe)} of experts go to system RAM. Slower than all-VRAM, usually much faster than a plain spill.`;
  } else if (size > ram + vram) { msg = `This model (${bytes(size)}) is larger than this node's RAM${vram ? ' plus VRAM' : ''} (${bytes(ram + vram)}). It will not load.`; cls = 'note bad'; }
  else if (vram && onGPU <= vram * 0.9) msg = `Fits in this node's ${bytes(vram)} of VRAM: fast.`;
  else if (vram) msg = `Larger than this node's ${bytes(vram)} of VRAM; llama.cpp keeps the rest in system RAM. Slower, but works.`;
  else if (size > ram * 0.8) { msg = `Uses most of this node's ${bytes(ram)} of RAM; expect swapping.`; cls = 'note warn'; }
  else msg = `Runs on CPU with ${bytes(ram)} of RAM.`;
  if (pool.length) msg = `Pooled with ${pool.map(nodeName).join(', ')}: ${bytes(ram)} RAM${vram ? ' + ' + bytes(vram) + ' VRAM' : ''} in total. ` + msg.replace(/this node's/g, 'the pool\'s');
  const onNode = (n.hello.models || []).some((x) => x.name === m.name);
  const free = n.hello.models_free_bytes || 0;
  if (!onNode) {
    msg += isDirect(m) ? ` The node downloads ${bytes(file)} from Hugging Face first (it needs internet access).` : ` The controller copies ${bytes(file)} to the node first.`;
    if (free && file > free) { msg += ` The node has only ${bytes(free)} free, so this will fail.`; cls = 'note bad'; }
  } else msg += ' Already on this node.';
  fit.className = cls; fit.textContent = msg;
}
// Context size slider: stops are powers of two from 2048 up to the model's trained context (from its GGUF
// header) or 131072 when that is not known; the number box beside it keeps exact values.
let CTX_STOPS = [];
function setCtxStops(m) {
  const max = (m && m.shape && m.shape.train_ctx) || 131072;
  CTX_STOPS = [];
  for (let v = 2048; v < max; v *= 2) CTX_STOPS.push(v);
  CTX_STOPS.push(Math.max(max, 2048));
  const r = $('load-ctx-range');
  r.max = CTX_STOPS.length - 1;
  const k = (v) => v >= 1024 ? Math.round(v / 1024) + 'K' : String(v);
  $('load-ctx-max').textContent = k(CTX_STOPS[CTX_STOPS.length - 1]) + (m && m.shape && m.shape.train_ctx ? ' (model max)' : '');
}
function syncCtxRange() {
  const v = parseInt($('load-ctx').value, 10) || 0;
  let best = 0;
  CTX_STOPS.forEach((s, i) => { if (Math.abs(s - v) < Math.abs(CTX_STOPS[best] - v)) best = i; });
  $('load-ctx-range').value = best;
}
$('load-ctx-range').addEventListener('input', () => { $('load-ctx').value = CTX_STOPS[parseInt($('load-ctx-range').value, 10)]; updateCtxHint(); });
$('load-ctx').addEventListener('input', () => { syncCtxRange(); updateCtxHint(); });

// Target speed slider (Load dialog and Pick best dialog): the tok/s the owner wants from a node. It steers which
// model is recommended (best_fit.go) and is saved per node. Stops mirror the mockup; the number box keeps exact values.
const TPS_STOPS = [2, 4, 6, 8, 12, 16, 24, 32];
let tpsSeq = 0; // the newest question about a target speed in the Load dialog: an older answer that arrives later is dropped
const tpsFmt = (v) => v < 10 ? v.toFixed(1) : String(Math.round(v));
function tpsWire(id, onChange) {
  const r = $(id + '-r'), num = $(id + '-n');
  // A browser that restores a page fills its fields again and says so with input events: with the dialog shut there is
  // no node to save for, and the requests went to /api/nodes/null.
  const shut = () => r.closest('.overlay').classList.contains('hidden');
  let t = null;
  const fire = () => { clearTimeout(t); t = setTimeout(() => onChange(parseFloat(num.value) || 8), 250); };
  r.oninput = () => { if (shut()) return; num.value = TPS_STOPS[+r.value]; fire(); };
  num.oninput = () => { if (shut()) return; if (!(parseFloat(num.value) > 0)) { clearTimeout(t); return; } tpsSet(id, parseFloat(num.value), true); fire(); }; // emptied to type another number: nothing to save yet
  $(id + '-reset').onclick = () => { tpsSet(id, 8); onChange(8); };
}
function tpsSet(id, v, keepBox) {
  let b = 0;
  TPS_STOPS.forEach((s, i) => { if (Math.abs(s - v) < Math.abs(TPS_STOPS[b] - v)) b = i; });
  $(id + '-r').value = b;
  if (!keepBox) $(id + '-n').value = v;
}
// The sentence under a slider: what the target picks, or why nothing meets it.
function tpsHint(opts, target) {
  const top = (opts || []).find((o) => o.rank === 1);
  if (!top) return 'No coding model in the library or catalog fits this node.';
  if (!top.est_tok_s) return `Picks the biggest coding model that fits: <b>${esc(top.label)}</b>. It runs entirely in VRAM, so the target does not limit it.`;
  const tps = tpsFmt(top.est_tok_s);
  if (top.est_tok_s >= target) return `Picks the biggest coding model estimated at <b>${target}</b> tok/s or more: <b>${esc(top.label)}</b>, ~${tps} tok/s (an estimate, not yet measured). Saved for this node.`;
  const lead = top.est_tok_s >= target / 2 ? `No model is estimated at ${target} tok/s here; the biggest at half that or better is <b>${esc(top.label)}</b>, ~${tps} tok/s.` : `No model is estimated at ${target} tok/s here; the fastest is <b>${esc(top.label)}</b>, ~${tps} tok/s.`;
  return `<span class="speed-low">${lead}</span> A node with a GPU would do better.`;
}
async function tpsSave(id, v) {
  try { await post(`/api/nodes/${id}/settings`, { target_tps: v }); } catch (e) { toast(e.message); }
}
function loadTpsRefresh(target, save = true) {
  const nid = loadNodeId, seq = ++tpsSeq;
  api(`/api/nodes/${nid}/load-options?target_tps=${target}`).then((r) => {
    if (nid !== loadNodeId || seq !== tpsSeq) return;
    const sel = (r.options || []).find((o) => o.name === $('load-model').value);
    const own = sel && sel.est_tok_s ? ` The selected model is estimated at ~${tpsFmt(sel.est_tok_s)} tok/s.` : '';
    setHTML('load-tps-hint', tpsHint(r.options, target) + own);
  }).catch(() => {});
  if (save) tpsSave(nid, target);
}
tpsWire('load-tps', loadTpsRefresh);
$('load-model').addEventListener('change', () => { onLoadModelChange(); renderPoolPreview(); loadTpsRefresh(parseFloat($('load-tps-n').value) || 8, false); });
// A number box answers '' for text it cannot read ("32k"), which would load the model with another number than the one on screen.
function loadUnread() {
  const bad = [['load-ctx', 'Context size'], ['load-moe-n', 'Layers whose experts move to RAM'], ['load-threads', 'CPU threads']].find(([id]) => $(id).validity.badInput && !$(id).closest('.row2.hidden') && !(loadIsVLLM() && id !== 'load-ctx'));
  $('load-err').classList.toggle('hidden', !bad);
  if (bad) $('load-err').textContent = `${bad[1]}: write a whole number, like ${bad[0] === 'load-ctx' ? '32768' : '8'}.`;
  return !!bad;
}
$('load-go').onclick = async () => {
  if (loadUnread()) return;
  const seq = nodeDlg, node = $('load-node').textContent;
  const body = { name: $('load-model').value, ctx: parseInt($('load-ctx').value, 10) || 0, gpu_layers: $('load-ngl').value,
    threads: parseInt($('load-threads').value, 10) || 0, extra_args: $('load-extra').value, cpu_moe: moeMode(),
    cache_type: $('load-cache').value, flash_attn: $('load-fa').value, draft: $('load-draft').value, parallel: parseInt($('load-slots').value, 10) || 0, split_mode: $('load-split').value,
    pool: [...document.querySelectorAll('.pool-cb:checked')].map((cb) => cb.value) };
  if (!body.name) return;
  if (loadIsVLLM()) for (const k of Object.keys(body)) if (!['name', 'ctx'].includes(k)) delete body[k]; // llama.cpp settings mean nothing to vLLM
  try { await post(`/api/nodes/${loadNodeId}/load`, body); if (seq === nodeDlg) closeModal('modal-load'); toast('Setting up the model; progress shows in the node\'s details'); refresh(); }
  catch (e) { nodeDlgErr(seq, node, 'load-err', e); }
};

async function resetHealth(id) {
  if (!await askConfirm('Reset this node\'s health to green? Its recent disconnects and failed calls are forgotten.')) return;
  try { await post(`/api/nodes/${id}/health/reset`, {}); toast('Health reset'); } catch (e) { toast(e.message); }
  refresh();
}

// Tune this model (node_tune.go, controller_tune.go): the node times a few settings and the
// controller saves the best as "Tuned: <model>". The panel under the model list polls the run.
let tuneTimer = null;
function tuneStop() { if (tuneTimer) { clearInterval(tuneTimer); tuneTimer = null; } }
function tuneRows(res) {
  return `<table class="mini"><tr><th>Settings</th><th>Reply tok/s</th><th>Prompt tok/s</th></tr>${(res.rows || []).filter((r) => !r.failed).slice(0, 5).map((r, i) =>
    `<tr${i === 0 && res.improved ? ' class="good"' : ''}><td>${esc(r.label)}</td><td>${r.tg.toFixed(1)}</td><td>${r.pp ? Math.round(r.pp) : '-'}</td></tr>`).join('')}</table>`;
}
async function tunePoll() {
  const id = loadNodeId, panel = $('load-tune-panel');
  let run = null;
  try { run = (await api(`/api/nodes/${id}/tune`)).run; } catch (e) { return; }
  if (loadNodeId !== id) return;
  if (!run && tuneTimer) { // it was running a moment ago
    tuneStop(); panel.classList.remove('hidden', 'warn', 'good'); panel.classList.add('bad');
    panel.textContent = 'Tuning did not finish: the controller was restarted.';
  }
  if (!run) return;
  if (run.state === 'running') { if (!tuneTimer) tuneTimer = setInterval(tunePoll, 3000); } else if (!tuneTimer && srvNow() - new Date(run.ended) > 3600000) return; // an old result is no news
  panel.classList.remove('hidden', 'warn', 'bad', 'good');
  if (run.state === 'running') {
    const o = state.ops && state.ops[id];
    const step = o && o.op === 'model.tune' && !['done', 'failed'].includes(o.state) ? o.state : 'Starting…';
    panel.innerHTML = `<div>Tuning ${esc(run.model)}: ${esc(step)}</div><div class="sub">The node's model is unloaded meanwhile and loaded again after.</div><button type="button" class="small" id="tune-stop">Stop</button>`;
    $('tune-stop').onclick = async () => { try { await post(`/api/nodes/${id}/tune/cancel`, {}); toast('Stopping…'); } catch (e) { toast(e.message); } };
    return;
  }
  tuneStop();
  if (run.state === 'failed') { panel.classList.add('bad'); panel.textContent = `Tuning did not finish: ${run.error}`; return; }
  const res = run.result;
  panel.classList.add('good');
  const slots = res.slots > 1 ? `Calls at once: <b>${res.slots}</b> <span class="sub">(${esc(res.slots_note || '')})</span>` : `Calls at once: <b>1</b> <span class="sub">${esc(res.slots_note || '')}</span>`;
  panel.innerHTML = `${tuneRows(res)}<div class="u6">${slots}</div>
    <div class="sub u6">${run.saved ? `Saved as "${esc(run.saved)}".` : esc(run.note || '')} Measured on this node with this llama.cpp build.${res.note ? ' ' + esc(res.note) : ''}</div>
    ${run.saved ? '<button type="button" class="small primary u6" id="tune-use">Use these settings</button>' : ''}`;
  if (run.saved) $('tune-use').onclick = async () => { await refresh(); const p = (nodeById(id).load_profiles || []).find((x) => x.name === run.saved); if (p) { openLoad(id, p.load); $('load-prof').value = p.name; } };
}
$('load-tune').onclick = async () => {
  const model = $('load-model').value;
  if (!model || loadUnread()) return;
  if (!await askConfirm('Tune this model on this node? It tests a few settings for about 10 minutes. The node\'s loaded model is unloaded meanwhile and loaded again after, and nothing else can use the node.')) return;
  try {
    await post(`/api/nodes/${loadNodeId}/tune`, { model, ctx: parseInt($('load-ctx').value, 10) || 0 });
    tuneStop(); tuneTimer = setInterval(tunePoll, 3000); tunePoll();
  } catch (e) { $('load-err').textContent = e.message; $('load-err').classList.remove('hidden'); }
};

// Saved load settings per node (load_profiles.go)
function fillProfiles(n) {
  const list = n.load_profiles || [];
  $('load-prof-wrap').classList.toggle('hidden', !list.length);
  $('load-prof').innerHTML = '<option value="">Choose…</option>' + list.map((p) => `<option value="${esc(p.name)}">${esc(p.name)}</option>`).join('');
}
$('load-prof').onchange = () => {
  const p = (nodeById(loadNodeId).load_profiles || []).find((x) => x.name === $('load-prof').value);
  if (p) { openLoad(loadNodeId, p.load); $('load-prof').value = p.name; }
};
$('load-prof-del').onclick = async () => {
  const name = $('load-prof').value;
  if (!name) return;
  try { await api(`/api/nodes/${loadNodeId}/profiles/${encodeURIComponent(name)}`, { method: 'DELETE' }); await refresh(); fillProfiles(nodeById(loadNodeId)); toast('Deleted'); } catch (e) { toast(e.message); }
};
$('load-prof-save').onclick = async () => {
  if (loadUnread()) return;
  const name = await askText('Name for these settings', '', { body: 'For example "32K, experts in RAM".' });
  if (!name || !name.trim()) return;
  const body = { name: name.trim(), model: $('load-model').value, ctx: parseInt($('load-ctx').value, 10) || 0, gpu_layers: $('load-ngl').value,
    threads: parseInt($('load-threads').value, 10) || 0, extra_args: $('load-extra').value, cpu_moe: moeMode(),
    cache_type: $('load-cache').value, flash_attn: $('load-fa').value, draft: $('load-draft').value, parallel: parseInt($('load-slots').value, 10) || 0, split_mode: $('load-split').value };
  try { await post(`/api/nodes/${loadNodeId}/profiles`, body); await refresh(); fillProfiles(nodeById(loadNodeId)); $('load-prof').value = body.name; toast('Saved'); } catch (e) { toast(e.message); }
};

// "Pick best" button and dialog: the top-ranked coding models for one node, best first, one click to load.
function bestBtn(n) {
  if (!n.online || n.lending_to) return '';
  return `<button class="small best-btn" data-act="best" data-id="${n.id}" title="Pick the best coding model for this node's memory, disk and speed"><span aria-hidden="true">★</span> Pick best</button>`;
}
let bestNode = null, bestOpts = [];
async function openBest(id) {
  const n = nodeById(id); bestNode = id;
  $('best-node').textContent = nodeName(n);
  $('best-err').classList.add('hidden');
  setHTML('best-list', '<div class="sub">Checking what fits…</div>');
  $('best-go').disabled = true;
  tpsSet('best-tps', n.target_tps || 8);
  openModal('modal-best');
  await bestLoad(id, 0);
}
tpsWire('best-tps', (t) => { bestLoad(bestNode, t); tpsSave(bestNode, t); });
// Fetch and draw the picks for a target speed (0 = the node's saved one).
let bestSeq = 0; // the newest question; an older answer that arrives later is dropped
async function bestLoad(id, target) {
  const seq = ++bestSeq;
  const n = nodeById(id);
  const loaded = !n.lending_to && n.heartbeat && n.heartbeat.loaded_model;
  $('best-err').classList.add('hidden');
  $('best-go').disabled = true;
  let r;
  try { r = await api(`/api/nodes/${id}/load-options${target ? '?target_tps=' + target : ''}`); } catch (e) { if (seq === bestSeq) { setHTML('best-list', ''); $('best-err').textContent = e.message; $('best-err').classList.remove('hidden'); } return; }
  if (id !== bestNode || seq !== bestSeq) return;
  setHTML('best-tps-hint', tpsHint(r.options, target || r.target_tps || 8));
  bestOpts = (r.options || []).filter((o) => o.rank > 0).sort((a, b) => a.rank - b.rank);
  const h = n.hello || {}, g = (h.gpus || [])[0], sf = storageFacts(n);
  const ram = n.heartbeat && n.heartbeat.ram_total_bytes;
  const apple = g && g.vendor === 'apple';
  const mem = apple ? `Apple Silicon, ${bytes(ram || g.vram_bytes)} unified memory` : `${g ? bytes(g.vram_bytes) + ' VRAM, ' : 'no GPU, '}${ram ? bytes(ram) + ' RAM' : ''}`;
  const how = apple ? 'The biggest model that should reach your target speed on its GPU comes first.' : g ? 'The biggest model that reaches your target speed comes first, even when part of it sits in system RAM.' : 'On a CPU-only node the biggest model that reaches your target speed comes first.';
  $('best-hint').textContent = `Ranked for this node: ${mem}${sf ? (sf.lim ? `, ${bytes(Math.max(0, sf.lim - sf.u.total))} left under its storage limit` : `, ${bytes(sf.u.disk_free)} free disk`) : ''}. ${how} Memory other programs hold right now is left alone.`;
  if (!bestOpts.length) {
    setHTML('best-list', `<div class="note warn">${r.build_ok ? 'No coding model in the library or catalog fits this node\'s memory and disk, or is expected to reach about 3.5 tok/s on it. Lower the target speed, or choose a model yourself with Load model.' : 'This node has no llama.cpp build yet, so nothing can be loaded.'}</div>`);
    return;
  }
  const FITP = { vram: ['st-done', 'all in VRAM'], split: ['st-loading', 'VRAM + RAM'], ram: ['st-loading', 'CPU'] };
  setHTML('best-list', bestOpts.map((o, i) => {
    const cur = loaded && o.name === loaded;
    const where = o.on_node ? 'Already on this node, loads right away' : o.in_library ? `In the library; ${o.direct ? 'downloads' : 'copies'} ${bytes(o.bytes)} to this node` : `Not downloaded yet; downloads ${bytes(o.bytes)} to this node`;
    return `<label class="best-row${i === 0 ? ' top' : ''}"><input type="radio" name="best-pick" value="${i}" ${i === 0 ? 'checked' : ''}>
      <div class="grow"><div class="best-head"><b>${esc(o.label)}</b>${i === 0 ? '<span class="pill st-ready">Best pick</span>' : ''}${cur ? '<span class="pill">Loaded now</span>' : ''}
        <span class="pill ${o.unified ? 'st-done' : FITP[o.fit][0]}">${o.unified ? 'GPU, unified memory' : FITP[o.fit][1]}</span>${o.est_tok_s ? `<span class="pill ${o.speed_low ? 'st-warn' : 'st-ready'}">~${o.est_tok_s < 10 ? o.est_tok_s.toFixed(1) : Math.round(o.est_tok_s)} tok/s</span>` : ''}</div>
        <div class="sub wrap">${esc(o.reason)}</div>
        <div class="sub wrap">${where}${o.speed_note ? ' · ' + esc(o.speed_note) : ''}${o.build_note ? ' · ' + esc(o.build_note) : ''}</div></div></label>`;
  }).join('') + (loaded ? `<div class="sub best-foot">Loading a model here unloads <b>${esc(loaded)}</b> first.</div>` : ''));
  const sync = () => { const o = bestOpts[+document.querySelector('input[name=best-pick]:checked').value]; $('best-go').disabled = !!(loaded && o.name === loaded); $('best-go').textContent = loaded && o.name === loaded ? 'Already loaded' : loaded ? 'Switch to this model' : 'Load this model'; };
  document.querySelectorAll('input[name=best-pick]').forEach((x) => { x.onchange = sync; });
  sync();
  $('best-go').onclick = async () => { const o = bestOpts[+document.querySelector('input[name=best-pick]:checked').value]; closeModal('modal-best'); await loadOnNode(bestNode, o.name, !o.in_library).catch(() => {}); }; // loadOnNode already showed the error
}
$('best-all').onclick = () => { closeModal('modal-best'); openLoad(bestNode); }; // also when nothing is suggested

// "Pick best for all": preview one coding model per node (GET /api/placement/best-all), one confirm loads them.
let ballRows = [];
$('btn-best-all').onclick = async () => {
  $('ball-err').classList.add('hidden');
  $('ball-go').disabled = true;
  setHTML('ball-list', '<div class="sub">Checking every node…</div>');
  $('ball-sum').textContent = '';
  openModal('modal-best-all');
  let r;
  try { r = await api('/api/placement/best-all'); } catch (e) { $('ball-err').textContent = e.message; $('ball-err').classList.remove('hidden'); setHTML('ball-list', ''); return; }
  ballRows = r.rows || [];
  const chg = ballRows.filter((x) => x.state === 'change'), same = ballRows.filter((x) => x.state === 'same'), skip = ballRows.filter((x) => x.state === 'skip');
  const tps = (o) => o.est_tok_s ? ` · ~${tpsFmt(o.est_tok_s)} tok/s` : '';
  const row = (o, note) => `<div class="ball-row"><span class="ball-name" title="${esc(o.name)}">${esc(o.name)}</span><div class="ball-what"><b>${esc(o.label)}</b>${tps(o)}<div class="sub wrap">${note}</div></div></div>`;
  setHTML('ball-list',
    chg.map((o) => row(o, `${o.prev ? `Replaces ${esc(o.prev)}. ` : ''}${o.download ? `Downloads ${bytes(o.bytes)}.` : 'Already on its disk.'}`)).join('') +
    same.map((o) => row(o, 'Already loaded; stays as it is.')).join('') +
    (skip.length ? `<details class="ball-skips"><summary class="sub">${skip.length} node${skip.length > 1 ? 's' : ''} left alone</summary>${skip.map((o) => `<div class="ball-row"><span class="ball-name">${esc(o.name)}</span><div class="ball-what sub">${esc(o.why)}</div></div>`).join('')}</details>` : '') ||
    '<div class="note warn">No online node can load a model right now.</div>');
  $('ball-sum').textContent = chg.length ? `${chg.length} to load, ${same.length} already right` : '';
  $('ball-go').disabled = !chg.length;
  if (!chg.length && (same.length || skip.length)) setHTML('ball-list', '<div class="note">Nothing to change: every node that can be changed already has its best model.</div>' + $('ball-list').innerHTML);
};
$('ball-go').onclick = async () => {
  const picks = ballRows.filter((x) => x.state === 'change').map((x) => ({ node: x.node, model: x.model }));
  $('ball-go').disabled = true;
  try {
    const r = await post('/api/placement/best-all', { picks });
    closeModal('modal-best-all');
    const sk = (r.skipped || []).length;
    toast(`Setting up ${r.started} node${r.started === 1 ? '' : 's'}; progress shows in each node's details${sk ? `. ${sk} left alone because things changed` : ''}`, 6000);
    refresh();
  } catch (e) { $('ball-err').textContent = e.message; $('ball-err').classList.remove('hidden'); $('ball-go').disabled = false; }
};

// Filter bar controls (static markup in index.html).
$('nf-q').addEventListener('input', () => { nodeQuery = $('nf-q').value; renderNodes(); });
$('nf-q').addEventListener('keydown', (e) => { if (e.key === 'Escape' && nodeQuery) { e.preventDefault(); nodeQuery = ''; $('nf-q').value = ''; renderNodes(); } });
$('nf-sort').addEventListener('change', () => {
  nodeSort = $('nf-sort').value;
  try { localStorage.setItem('outpost.nodeSort', nodeSort); } catch (e) { /* storage blocked */ }
  renderNodes();
});

document.addEventListener('click', (e) => {
  const b = e.target.closest && e.target.closest('[data-hist-range]');
  if (b) setHistRange(b.dataset.histRange);
});
