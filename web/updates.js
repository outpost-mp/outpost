'use strict';
// Update bar and Details panel on the Nodes page. Plain script, no modules: shares globals with app.js and loads after it (see index.html).

// ---------- updates ----------
const UPD_BUSY = ['sent', 'downloading', 'installing', 'restarting'];
// updBusy: an update cut off half-way (power, network) keeps its last state, so it counts for ten minutes only, as on the controller (updatingLocked).
const updBusy = (n) => !!n.update && UPD_BUSY.includes(n.update.state) && srvNow() - new Date(n.update.updated) < 600000;
let ctlUpdating = false;
let updPanel = null; // Details panel: null opens it by itself while an update runs or fails, true/false is the user's choice
let updIndiv = false; // per-machine Update buttons are hidden until "Choose individually…"
let ctlWaiting = false;
let holdWatched = ''; // the restart (its start time) this page already waits for, so it is waited for once
const updRunning = () => [state.rollout, state.update_everything].some((x) => x && !x.ended);
// updNone is what stands in place of a newer version when the controller has none for a node.
const updNone = (n) => n.image_to ? `v${esc(n.image_to)}, with its new image` : !n.version_gap ? 'up to date' : n.version_gap.newer ? (updRunning() ? 'updated; the controller follows' : 'newer than the controller') : 'older than the controller, nothing newer stored';
// A machine in a container gets its version from the image, so it has no Update or Roll back button (container.go).
const UPD_IMAGE = 'Runs in a container: pull the newer image and start the container again from it';
function nodeUpdRow(n) {
    const h = n.hello || {}, u = n.update;
    let prog = '';
    if (updBusy(n)) {
      const pct = u.state === 'downloading' && u.bytes_total ? 100 * u.bytes_done / u.bytes_total : u.state === 'sent' ? 2 : u.state === 'downloading' ? 5 : u.state === 'installing' ? 85 : 95;
      const what = { sent: 'requested', downloading: u.bytes_total ? `downloading ${bytes(u.bytes_done)} of ${bytes(u.bytes_total)}` : 'downloading', installing: 'verifying and installing', restarting: 'restarting' }[u.state];
      prog = `<div class="prog"><span>${esc(what)}</span>${bar(pct, 'good')}</div>`;
    } else if (u && u.state === 'failed') prog = `<span class="error-msg u2">${esc(u.error)}</span>`;
    else if (u && u.state === 'done' && (srvNow() - new Date(u.updated)) < 600000) prog = `<span class="st-done">✓ updated</span>`;
    const ro0 = state.rollout;
    if (ro0 && !ro0.ended && (ro0.wave || []).includes(n.id) && u && u.state === 'done') prog = `<span class="st-done">updated, checking…</span>`;
    const busy = updBusy(n);
    const canUpdate = updIndiv && n.update_to && n.online && !busy;
    const noUpd = updIndiv && !canUpdate && !busy; // shown disabled so the button is always there
    return `<tr><td><span class="dot ${n.online ? 'on' : ''}" title="${n.online ? 'service online' : 'offline'}"></span></td><td><b>${esc(nodeName(n))}</b><div class="sub u2">${n.online ? 'online' : n.last_seen ? 'offline · seen ' + ago(n.last_seen) : 'never connected'}</div></td>
      <td class="hide-ph">${esc(h.os ? sysName(h.os, h.arch) : '?')}</td><td>${h.agent_version ? 'v' + esc(h.agent_version) : '?'}</td>
      <td>${n.update_to ? 'v' + esc(n.update_to) : '<span class="muted">' + (!h.os ? 'waiting for first connection' : state.releases.some((r) => r.platform === (h.os + '-' + h.arch)) || !n.version_gap ? updNone(n) : n.version_gap.newer ? updNone(n) : 'no release stored for ' + esc(sysName(h.os, h.arch))) + '</span>'}</td>
      <td>${prog}</td>
      <td class="r">${canUpdate ? `<button class="small primary" data-act="node-update" data-id="${n.id}" ${n.running_jobs ? 'disabled title="Waits until running jobs finish"' : ''}>Update</button>` : noUpd ? `<button class="small" disabled title="${h.container ? UPD_IMAGE : n.online ? 'Nothing newer than what this machine runs' : 'Offline: it updates when back online'}">${h.container ? 'By image' : !n.online ? 'Offline' : n.version_gap ? 'No update' : 'Up to date'}</button>` : ''}
        ${h.rollback_to && n.online && !busy ? `<button class="small" data-act="node-rollback" data-id="${n.id}" title="Restart this node on the previous version">Roll back to v${esc(h.rollback_to)}</button>` : ''}</td></tr>`;
}

// Grouped table for big clusters. A group is the nodes of one platform that are online; offline nodes form their own group.
const updOpen = new Set(), updAll = new Set(); // expanded groups; groups showing every row (not just the first 8)
let updSeeded = false;
const UPD_ROWS = 8;
function updGroups(nodes) {
  const g = new Map();
  for (const n of nodes) {
    const h = n.hello || {};
    const key = !n.online ? 'offline' : (h.os ? h.os + '-' + h.arch : 'unknown');
    if (!g.has(key)) g.set(key, []);
    g.get(key).push(n);
  }
  // offline last, platforms by size
  return [...g.entries()].sort((a, b) => (a[0] === 'offline') - (b[0] === 'offline') || b[1].length - a[1].length || a[0].localeCompare(b[0]));
}
const updFailShown = new Set();
function updGroupRows(nodes) {
  const groups = updGroups(nodes);
  // Opened once by itself: the first group with something to update. With nothing to update every group stays closed.
  const seed = updSeeded ? null : groups.find((g) => g[1].some((n) => n.update_to));
  if (seed) { updOpen.add(seed[0]); updSeeded = true; }
  const out = [];
  for (const [key, list] of groups) {
    const busy = list.some(updBusy);
    const failed = list.some((n) => n.update && n.update.state === 'failed');
    if (failed && !updFailShown.has(key)) updOpen.add(key); // opened once for a failure; a click still closes it
    if (failed) updFailShown.add(key); else updFailShown.delete(key);
    const open = updOpen.has(key) || busy;
    const vers = [...new Set(list.map((n) => (n.hello || {}).agent_version).filter(Boolean))];
    const avail = [...new Set(list.map((n) => n.update_to).filter(Boolean))];
    const can = list.filter((n) => n.update_to && n.online && !updBusy(n));
    const label = key === 'offline' ? `${list.length} offline` : `${list.length} node${list.length === 1 ? '' : 's'}`;
    const odd = list.filter((n) => n.version_gap).length;
    const nodeIds = can.map((n) => n.id).join(',');
    out.push(`<tr class="upd-g click" data-act="upd-group" data-key="${esc(key)}"><td><span class="chev" aria-hidden="true">${open ? '▾' : '▸'}</span></td><td><b><button type="button" class="row-btn" aria-expanded="${open}">${label}</button></b></td>
      <td class="hide-ph">${key === 'offline' ? '<span class="muted">mixed</span>' : esc(sysName(key))}</td><td>${vers.length ? vers.map((v) => 'v' + esc(v)).join(', ') : '?'}</td>
      <td>${avail.length ? avail.map((v) => 'v' + esc(v)).join(', ') : key === 'offline' ? '<span class="muted">when back online</span>' : `<span class="muted">${odd ? (list.length === 1 ? updNone(list[0]) : `nothing newer stored, ${odd} on another version`) : 'up to date'}</span>`}</td><td></td>
      <td class="r">${updIndiv && can.length ? `<button class="small primary" data-act="upd-group-go" data-ids="${nodeIds}" ${can.some((n) => n.running_jobs) ? 'title="Nodes with running jobs wait until they finish"' : ''}>Update ${can.length === 1 ? 'this node' : 'these ' + can.length}</button>` : updIndiv ? `<button class="small" disabled title="Nothing newer to install here">${odd ? 'No update' : 'Up to date'}</button>` : ''}</td></tr>`);
    if (!open) continue;
    const sorted = [...list].sort((a, b) => (updBusy(b) - updBusy(a)) || (!!b.update_to - !!a.update_to) || nodeName(a).localeCompare(nodeName(b), undefined, { numeric: true }));
    const shown = updAll.has(key) ? sorted : sorted.slice(0, UPD_ROWS);
    shown.forEach((n) => out.push(nodeUpdRow(n)));
    if (shown.length < sorted.length) out.push(`<tr><td></td><td colspan="6"><a href="#" data-act="upd-more" data-key="${esc(key)}">Show ${sorted.length - shown.length} more</a></td></tr>`);
  }
  return out;
}
// llama.cpp line: nodes keep one settled build and move it about once a week, one node first (llama_settled.go).
let llamaSettled = null, llamaFetched = 0;
function llamaLineHTML() {
  const s = llamaSettled;
  if (!s || !s.build && !s.pin) return '';
  const when = (t) => (t && t > '2000' ? new Date(t).toLocaleDateString(undefined, { month: 'short', day: 'numeric' }) : '');
  let text, btns = '';
  if (s.pin) text = `llama.cpp is pinned to <b>${esc(s.pin)}</b> in Settings.`;
  else if (s.trial) {
    text = `llama.cpp <b>${esc(s.build)}</b> on every node; <b>${esc(s.trial)}</b> is on trial on ${esc(s.trial_node)}` +
      (s.proven ? `, passed its check; the rest follow ${s.follows_at ? 'after ' + esc(when(s.follows_at)) : 'soon'}.` : ', waiting for it to load a model and pass a check.');
    if (s.proven) btns = `<button class="small" data-llama="promote">Move all now</button>`;
  } else {
    text = `llama.cpp <b>${esc(s.build)}</b> on every node, kept ${s.since ? 'since ' + esc(when(s.since)) : ''}${s.moves_at ? '; a newer build is tried on one node after ' + esc(when(s.moves_at)) : ''}.` + (s.force ? ' The next model load tries the newest build.' : '');
    if (!s.force) btns = `<button class="small" data-llama="update" title="The next node that loads a model tries the newest build; the others follow after it passes a check">Update llama.cpp</button>`;
  }
  const failed = s.failed && s.failed.length ? ` <span class="muted">Not adopted: ${esc(s.failed.join(', '))}.</span>` : '';
  return `<div class="upd-llama muted">${text}${failed} ${btns}</div>`;
}
async function loadLlamaSettled() {
  if (Date.now() - llamaFetched < 15000) return;
  llamaFetched = Date.now();
  try { const r = await post('/api/runtime/check', { action: 'status' }); llamaSettled = r.settled; renderUpdates(); } catch (e) { /* the line stays hidden */ }
}
$('upd-panel').addEventListener('click', async (e) => {
  const b = e.target.closest('[data-llama]');
  if (!b) return;
  try { const r = await post('/api/runtime/check', { action: b.dataset.llama }); llamaSettled = r.settled; renderUpdates(); toast(b.dataset.llama === 'update' ? 'The next model load tries the newest llama.cpp on one node.' : 'Nodes move to the new llama.cpp at their next load.', 4000); }
  catch (err) { toast(err.message); }
});

function renderUpdates() {
  renderGitHub();
  if (!$('upd-panel').classList.contains('hidden')) loadLlamaSettled();
  const rows = [];
  const cu = state.controller_update_to, ci = state.controller_image_to;
  rows.push(`<tr><td><span class="dot on"></span></td><td><b>Controller</b></td><td class="hide-ph">${esc(sysName(state.platform))}</td><td>v${esc(state.version)}</td>
    <td>${cu ? 'v' + esc(cu) : `<span class="muted">${ci ? `v${esc(ci)}, with its new image` : 'up to date'}</span>`}</td>
    <td>${ctlUpdating ? `<div class="prog"><span>installing and restarting…</span>${bar(100, 'good')}</div>` : ''}</td>
    <td class="r">${updIndiv && cu && !ctlUpdating ? `<button class="small primary" data-act="ctl-update">Update</button>` : updIndiv && !ctlUpdating ? `<button class="small" disabled title="${state.controller_container ? UPD_IMAGE : 'Nothing newer than what the controller runs'}">${state.controller_container ? 'By image' : 'Up to date'}</button>` : ''}
      ${state.controller_rollback_to && !ctlUpdating ? `<button class="small" data-act="ctl-rollback" title="Restart the controller on the previous version">Roll back to v${esc(state.controller_rollback_to)}</button>` : ''}</td></tr>`);
  // Many nodes: groups by platform (collapsed except the first with an update and any with work in progress), one line per group.
  const grouped = state.nodes.length >= NODE_FILTER_MIN;
  if (!grouped) for (const n of state.nodes) rows.push(nodeUpdRow(n));
  else rows.push(...updGroupRows(state.nodes));
  setHTML('upd-table', llamaLineHTML() + typedExeNote(state.controller_exe_update, "the controller's") + `<table><thead><tr><th class="u26"></th><th>Machine</th><th class="hide-ph">Platform</th><th>Running</th><th>Available</th><th>Progress</th><th><span class="sr-only">Actions</span></th></tr></thead><tbody>${rows.join('')}</tbody></table>`);
  // On a phone an empty Progress column only pushes the buttons out of view; it comes back while something installs.
  const ut = $('upd-table').querySelector('table'); if (ut) ut.classList.toggle('noprog', ![...ut.querySelectorAll('tbody td:nth-child(6)')].some((td) => td.textContent.trim()));
  const uc = updateCounts(), ro = state.rollout, ue = state.update_everything;
  const roRunning = ro && !ro.ended, ueRunning = ue && !ue.ended;
  const recent = (x) => x && x.ended && srvNow() - new Date(x.ended) < 24 * 3600e3;
  // A controller restart that waits for downloads, uploads or copies to finish (restart_hold.go).
  const hold = state.restart_hold, holdWaiting = hold && !hold.ended && hold.state === 'waiting';
  const holdFailed = hold && hold.state === 'failed' && recent(hold);
  const roText = () => ro.text + (!ro.rest ? '' : ro.state === 'rolling' ? `; ${ro.rest} more follow` : `; ${ro.rest} more wait until the first pass a quick check`);
  // One line for the whole run when Update everything is running or just ended badly, else the node rollout.
  const dots = (s) => s.replace(/[.…]+$/, '') + '…'; // still going on: the controller's own sentences end with a full stop
  const note = ueRunning || (ue && ue.state === 'failed' && recent(ue)) ? { text: ueRunning ? dots(roRunning ? roText() : ue.text) : ue.text, bad: ue.state === 'failed' }
    : roRunning ? { text: dots(roText()), bad: false }
    : recent(ro) && ro.state === 'failed' ? { text: `${ro.text} (${ago(ro.ended)})`, bad: true }
    : holdFailed ? { text: `${hold.text} (${ago(hold.ended)})`, bad: true } : null;
  const total = uc.nodes + (uc.ctl ? 1 : 0), working = roRunning || ueRunning || ctlUpdating || holdWaiting;
  const parts = [uc.nodes ? `${uc.nodes} node${uc.nodes === 1 ? '' : 's'}` : '', uc.ctl ? 'the controller' : ''].filter(Boolean);
  const to = state.controller_update_to || (state.nodes.find((n) => n.update_to) || {}).update_to;
  const g = state.github_updates || {};
  const open = updPanel === null ? !!(working || (note && note.bad)) : updPanel;
  const det = `<button type="button" class="small link-btn" data-act="upd-toggle" aria-expanded="${open}">${open ? '▾' : '▸'} Details</button>`;
  let bar0;
  if (working) {
    // Real progress: machines finished out of all the machines in this run. The nodes still waiting for their
    // turn (ro.rest) and the controller (last, when it has an update) count as not done yet; a node that is
    // downloading or installing earns part of a machine, so the bar moves while a long download runs.
    const flagged = state.nodes.filter((n) => n.update && (n.update_to || n.update.state === 'done') && (UPD_BUSY.includes(n.update.state) || n.update.state === 'done') && srvNow() - new Date(n.update.updated) < 3600e3);
    const done = flagged.filter((n) => n.update.state === 'done').length;
    const partial = flagged.reduce((a, n) => {
      const u = n.update;
      if (u.state === 'downloading') return a + (u.bytes_total ? 0.6 * u.bytes_done / u.bytes_total : 0.1);
      return a + (u.state === 'installing' ? 0.7 : u.state === 'restarting' ? 0.9 : u.state === 'sent' ? 0.05 : 0);
    }, 0);
    const units = flagged.length + (roRunning ? ro.rest || 0 : 0) + (uc.ctl ? 1 : 0);
    const pct = units ? Math.min(97, Math.max(6, 100 * (done + partial) / units)) : 6;
    const wbar = `<div class="bar"><i class="good live w${Math.round(pct)}"><b class="shimmer"></b></i></div>`;
    // While the restart waits: what it waits for (first three, the rest counted) and the two ways out of the wait.
    const hw = holdWaiting ? hold.waiting || [] : [];
    const holdLine = holdWaiting ? `<span class="sub" title="${esc(hw.join('\n'))}">${esc(hw.slice(0, 3).join(' · '))}${hw.length > 3 ? ` · ${hw.length - 3} more` : ''}</span>` : '';
    const holdBtns = holdWaiting ? `<button class="small" data-act="hold-cancel" title="Do not restart the controller now; it keeps running v${esc(state.version)}">Cancel</button><button class="small danger" data-act="hold-now" title="Restart now and cut these transfers off. Downloads to the controller continue by themselves afterwards; uploads and copies to nodes start again from where they stopped the next time.">Restart now</button>` : `<button id="btn-upd-all" disabled>Updating…</button>`;
    const headText = holdWaiting && !ueRunning ? dots(hold.text) : note ? note.text : ctlUpdating ? 'the controller is installing and restarting…' : '';
    bar0 = `<div class="upd-bar avail"><span class="ic" aria-hidden="true">⬆</span><span class="g"><b>Updating${to ? ' to v' + esc(to) : ''}</b>${headText ? ': ' + esc(headText) : ''}${holdLine}<div class="upd-prog">${wbar}</div></span>${det}${holdBtns}</div>`;
  } else if (note && note.bad) {
    bar0 = `<div class="upd-bar bad"><span class="ic" aria-hidden="true">⚠</span><span class="g"><b>Update stopped</b>: ${esc(note.text)}</span>${det}${total ? `<button id="btn-upd-all" class="primary" data-act="upd-all">Try again</button>` : ''}</div>`;
  } else if (total) {
    const sub = uc.offline ? `${uc.offline} offline node${uc.offline === 1 ? '' : 's'} update when back.` : '';
    bar0 = `<div class="upd-bar avail"><span class="ic" aria-hidden="true">⬆</span><span class="g"><b>${to ? 'v' + esc(to) + ' is available' : 'Updates are available'}</b> for ${parts.join(' and ')}<span class="sub">${esc(sub)}${g.checked && g.checked > '2000' ? ' Checked ' + ago(g.checked) + '.' : ''}</span></span>${det}<button class="small" data-act="gh-check" ${g.busy ? 'disabled' : ''} title="Looks for a newer release now">${g.busy && g.busy.startsWith('checking') ? 'Checking…' : 'Check now'}</button><button id="btn-upd-all" class="primary" data-act="upd-all" title="Updates ${esc(parts.join(' and '))}: one node first, a quick check, the other nodes in small groups, and the controller last (it restarts).">Update everything</button></div>`;
  } else {
    const src = !state.github_updates ? '' : !g.enabled ? 'automatic checks are off' : g.branch ? `following the ${esc(g.branch)} branch` : 'Stable channel';
    const gaps = state.nodes.filter((n) => n.version_gap), other = gaps.length; // on another version, with nothing stored to change that
    const stored = new Set((state.releases || []).map((r) => r.platform));
    const lack = [...new Set(gaps.filter((n) => !n.version_gap.newer && !(n.hello || {}).container && (n.hello || {}).os && !stored.has(n.hello.os + '-' + n.hello.arch)).map((n) => sysName(n.hello.os, n.hello.arch)))];
    const runs = `<b>v${esc(state.version)}</b>`;
    const image = ci || (state.nodes.find((n) => n.image_to) || {}).image_to; // newer, but only by another container image
    bar0 = `<div class="upd-bar ok${other || g.error ? ' unsure' : ''}"><span class="ic" aria-hidden="true">${other || g.error ? '•' : '✓'}</span><span class="g">${other ? `The controller runs ${runs}, ${other} node${other === 1 ? '' : 's'} another version${lack.length ? ` (no release stored for ${esc(lack.join(', '))})` : ''}` : `Everything runs ${runs}`}${image ? ` · <span title="${UPD_IMAGE}">v${esc(image)} is out: pull the new container image</span>` : ''}${g.error ? ` · <span title="${esc(g.error)}">the last check for a newer one failed${g.checked && g.checked > '2000' ? ' ' + ago(g.checked) : ''}</span>` : g.checked && g.checked > '2000' ? ' · checked ' + ago(g.checked) : ''}${src ? ' · ' + src : ''}</span>${det}<button class="small" data-act="gh-check" title="Looks for a newer release now">Check now</button></div>`;
  }
  setHTML('upd-bar', bar0);
  // The shimmer is rebuilt with the banner on each change; resuming at the clock's phase (a negative delay, since inline style attributes are blocked by the CSP) keeps it from restarting.
  const ph = -(Date.now() % 1400) + 'ms';
  document.querySelectorAll('#upd-bar .shimmer').forEach((b) => { b.style.animationDelay = ph; });
  $('upd-panel').classList.toggle('hidden', !open);
  $('btn-upd-indiv').setAttribute('aria-pressed', updIndiv);
  $('btn-upd-indiv').textContent = updIndiv ? 'Hide per-machine buttons' : 'Choose individually…';
  if (hold && !hold.ended && hold.state === 'restarting' && !ueRunning && !ctlWaiting && holdWatched !== hold.started) { holdWatched = hold.started; ctlWaiting = true; waitControllerBack(hold.version, 'update', () => { ctlWaiting = false; }); }
  if (ueRunning && ue.state === 'controller' && !ctlWaiting) { ctlWaiting = true; waitControllerBack(state.controller_update_to, 'update', () => { ctlWaiting = false; }); }
  const rel = state.releases || [];
  $('upl-n').textContent = rel.length ? `· ${rel.length} uploaded` : '';
  setHTML('releases', rel.length ? `<div class="table-wrap"><table><thead><tr><th>Platform</th><th>Version</th><th>Size</th><th>SHA-256</th><th>Uploaded</th><th><span class="sr-only">Actions</span></th></tr></thead><tbody>${
    rel.map((r) => `<tr><td title="${esc(r.platform)}">${esc(sysName(r.platform))}</td><td>v${esc(r.version)}</td><td>${bytes(r.bytes)}</td><td class="mono" title="${esc(r.sha256)}">${esc(r.sha256.slice(0, 12))}…</td><td>${ago(r.uploaded)}</td>
      <td class="r"><button class="small danger" data-act="del-release" data-platform="${esc(r.platform)}">Delete</button></td></tr>`).join('')}</tbody></table></div>` : '');
}
// The branch the person just chose while the save is in flight: renders keep showing it instead of the stale server value.
let ghPendingBranch = null;
function renderGitHub() {
  const g = state.github_updates || {};
  let t;
  if (g.busy) t = g.busy.startsWith('checking') ? `Checking ${g.host || 'GitHub'}…` : 'Downloading ' + g.busy.replace('downloading ', '') + '…';
  else {
    const h = g.check_hours || 6, every = h === 1 ? 'hour' : h + ' hours';
    const mode = !g.enabled ? 'Automatic checks are off (manual only; Settings)' : g.auto_install && g.branch ? `Checks every ${every}; automatic install is off while you follow a branch, so you press Update everything` : g.auto_install ? `Checks every ${every} and installs automatically` : `Checks every ${every}; you press Update everything`;
    t = `${mode}. ` + (g.repo ? `Repository: ${g.repo} (${g.host}). ` : '') + (g.checked && g.checked > '2000' ? `Last checked ${ago(g.checked)}${g.latest ? ', latest is v' + g.latest : ''}.` : 'Not checked yet.');
    if (g.hold) t += ` Auto-install skips v${g.hold} and older after a rollback.`;
    if (g.signed) t += ' Releases must carry a valid signature.';
    t += g.catalog ? ` Suggested models: list from v${g.catalog}.` : ' Suggested models: the list built into this version.';
  }
  $('gh-info').textContent = t;
  if (g.error) { const e = document.createElement('span'); e.className = 'error-msg'; e.style.display = 'block'; e.textContent = g.error; $('gh-info').appendChild(e); }
  $('btn-gh-check').disabled = !!g.busy;
  const sel = $('gh-channel');
  if (document.activeElement !== sel) ensureChannelOption(ghPendingBranch !== null ? ghPendingBranch : (g.branch || ''));
  $('gh-channel-note').textContent = g.branch ? 'Branch builds are untested code: nothing installs by itself, and Roll back is kept.' : '';
}
// The dropdown always shows the current choice; the other branches are read from the repository when it opens.
function ensureChannelOption(branch) {
  const sel = $('gh-channel');
  if (branch && ![...sel.options].some((o) => o.value === branch)) sel.add(new Option(branch + ' (branch build)', branch));
  if (sel.value !== branch) sel.value = branch;
}
let ghBranchesLoading = false;
async function loadBranches() {
  if (ghBranchesLoading) return;
  ghBranchesLoading = true;
  const sel = $('gh-channel');
  try {
    const r = await api('/api/github-updates/branches');
    if (r.error) throw new Error(r.error);
    sel.length = 1;
    for (const b of r.branches || []) sel.add(new Option(`${b.branch} (v${b.version})`, b.branch));
    // Show the choice being saved, else the saved one. Never the box's own value from before the list was rebuilt:
    // a redraw while the confirm question was open may have put it back to the old channel.
    const saved = (state && state.github_updates) ? state.github_updates.branch : r.selected;
    ensureChannelOption(ghPendingBranch !== null ? ghPendingBranch : (saved || ''));
  } catch (e) { toast('Could not list branches: ' + e.message, 6000); }
  ghBranchesLoading = false;
}
$('gh-channel').addEventListener('focus', loadBranches);
$('gh-channel').addEventListener('mousedown', loadBranches);
$('gh-channel').onchange = async () => {
  const b = $('gh-channel').value;
  const saved = () => (state.github_updates || {}).branch || '';
  // From the pick until the save is answered the box keeps the pick: page redraws while the confirm question is open
  // would otherwise put the old channel back, and the box then showed the old channel although the new one was saved.
  ghPendingBranch = b;
  if (b && !await askConfirm(`Follow branch "${b}"? Its builds are untested code. Nothing installs until you click Update, and Roll back stays available.`)) { ghPendingBranch = null; ensureChannelOption(saved()); return; }
  try {
    await post('/api/github-updates/channel', { branch: b });
    if (state.github_updates) state.github_updates.branch = b;
    toast(b ? 'Following ' + b : 'Back on Stable');
  } catch (e) { toast(e.message, 6000); }
  ghPendingBranch = null;
  ensureChannelOption(saved()); // also while the box has the focus, when renderGitHub leaves it alone
  refresh();
};
async function ghAction(path, msg) {
  try { await post(path); toast(msg); } catch (e) { toast(e.message, 6000); }
  refresh();
}
$('btn-gh-check').onclick = () => ghAction('/api/github-updates/check', 'Checked ' + ((state.github_updates || {}).host || 'GitHub'));
async function updateEverything() {
  const uc = updateCounts();
  const parts = [uc.nodes ? `${uc.nodes} node${uc.nodes === 1 ? '' : 's'}` : '', uc.ctl ? 'the controller' : ''].filter(Boolean).join(' and ');
  const order = uc.nodes ? 'One node goes first and is checked, then the others in small groups. A node that fails is rolled back and the rest are left as they are. ' : '';
  const ctl = uc.ctl ? 'The controller updates last and restarts: tasks on a local planner pick up where they stopped, Claude and OpenRouter tasks wait for you to press Resume, and it waits for running tasks and for model downloads, uploads and copies to nodes to finish first. ' : '';
  if (!await askConfirm(`Update ${parts}? ${order}${ctl}`.trim(), { ok: 'Update everything' })) return;
  try {
    const r = await post('/api/update-everything');
    toast(r.nodes ? `Updating ${r.canary} first${r.nodes > 1 ? `; ${r.nodes - 1} more follow once it passes` : ''}${r.controller ? ', then the controller' : ''}` : 'Updating the controller', 6000);
    refresh();
  } catch (e) { toast(e.message, 6000); }
}
$('btn-upd-indiv').onclick = () => { updIndiv = !updIndiv; renderUpdates(); };
// Wait for the restarted controller to answer on the expected version. versionWatch (app.js) then reloads the page, at once
// unless something not sent yet would be lost, such as a picture attached in Chat during the wait.
async function waitControllerBack(version, word, done) {
  const last = state.restart_hold || {}, old = last.ended ? last.started : ''; // a wait that was over before this one began (by its name: the two clocks may differ)
  // "Restarting" is said once the restart begins, not while it still waits for transfers (the bar shows those).
  let said = false;
  const say = () => { if (!said) { said = true; ctlUpdating = true; renderUpdates(); toast('Controller restarting…'); } };
  if (word !== 'update') say();
  for (let i = 0; i < 90; i++) {
    await new Promise((r) => setTimeout(r, 1000));
    try {
      const r = await fetch('/api/state', { credentials: 'same-origin' });
      const st = r.ok ? await r.json() : null;
      if (st && st.version === version) { await refresh(); ctlUpdating = false; if (done) done(); if (page === 'nodes') renderUpdates(); return; }
      const h = st && st.restart_hold;
      // Still waiting for transfers (the bar shows them): the 90 seconds start once the restart begins.
      if (word === 'update' && h && !h.ended && h.state === 'waiting') { i = -1; continue; }
      // An update that was cancelled or failed after this wait began ends it; an older one says nothing here.
      if (word === 'update' && h && h.ended && (h.state === 'cancelled' || h.state === 'failed') && h.started !== old) { ctlUpdating = false; if (done) done(); renderUpdates(); if (h.state === 'failed') toast(h.text, 6000); return; }
      say();
    } catch (e) { say(); }
  }
  ctlUpdating = false;
  if (done) done();
  toast(`The controller did not come back on the ${word === 'rollback' ? 'old' : 'new'} version yet. Reload this page in a minute. If it still does not answer, look at its log on that machine: journalctl -u outpost-controller`, 6000);
}
async function restartHoldAction(action) {
  if (action === 'now') {
    const n = ((state.restart_hold || {}).waiting || []).length;
    if (!await askConfirm(`Restart the controller now and cut off ${n === 1 ? 'the transfer' : 'the ' + n + ' transfers'} it is waiting for? Downloads to the controller continue by themselves once it is back; uploads and copies to nodes continue from where they stopped the next time they run.`, { ok: 'Restart now', danger: true })) return;
  }
  try {
    await post('/api/controller/restart-hold', { action });
    if (action === 'cancel') toast('The controller keeps running v' + state.version);
  } catch (e) { toast(e.message, 6000); }
  refresh();
}
async function rollbackController() {
  const to = state.controller_rollback_to;
  const tr = state.transfers || [];
  // A rollback does not wait (it is the way out of a broken version), so say what it would cut off.
  const cut = tr.length ? ` It restarts at once and cuts off ${tr.length === 1 ? 'a transfer' : tr.length + ' transfers'}: ${tr.slice(0, 3).join('; ')}${tr.length > 3 ? '…' : ''}. Downloads to the controller continue by themselves afterwards.` : '';
  if (!await askConfirm(`Roll the controller back to v${to}? It restarts on that version and stays there until you install an update.${cut}`)) return;
  try { await post('/api/controller/rollback'); } catch (e) { toast(e.message); return; }
  await waitControllerBack(to, 'rollback');
}

async function updateController() {
  if (!await askConfirm(`Update the controller to v${state.controller_update_to} and restart it? It first waits for model downloads, uploads and copies to nodes to finish. Working tasks on a local planner pick up where they stopped once their node is back; Claude and OpenRouter tasks wait for you to press Resume.`)) return;
  const target = state.controller_update_to;
  let r;
  try { r = await post('/api/controller/update'); } catch (e) { toast(e.message); return; }
  if (r && r.waiting && r.waiting.length) toast(`The controller restarts once ${r.waiting.length === 1 ? 'a transfer finishes' : r.waiting.length + ' transfers finish'}; the bar above shows them`, 6000);
  if (!ctlWaiting) { ctlWaiting = true; await waitControllerBack(target, 'update', () => { ctlWaiting = false; holdWatched = (state.restart_hold || {}).started || holdWatched; }); }
}
function uploadRelease(f, onProgress) {
  return new Promise((resolve, reject) => {
    const x = new XMLHttpRequest();
    x.open('POST', '/api/releases');
    x.withCredentials = true;
    x.setRequestHeader('X-Filename', f.name);
    x.upload.onprogress = (e) => { if (e.lengthComputable) onProgress(Math.round(100 * e.loaded / e.total)); };
    x.onerror = () => reject(new Error(NO_ANSWER));
    x.onload = () => {
      let body = {}; try { body = JSON.parse(x.responseText); } catch (e) {}
      x.status >= 200 && x.status < 300 ? resolve(body) : reject(new Error(failText(x, body)));
    };
    x.send(f);
  });
}
async function uploadFiles(files) {
  updPanel = true; $('upl').open = true; renderUpdates(); // show the list the new files land in
  const n = files.length, bad = [];
  for (const [i, f] of files.entries()) {
    const tag = (n > 1 ? `[${i + 1}/${n}] ` : '') + f.name;
    toast(`Uploading ${tag}…`, 60000);
    try {
      const body = await uploadRelease(f, (p) => toast(`Uploading ${tag}… ${p}%`, 60000));
      toast(`${tag}: ${body.platform} v${body.version}`);
    } catch (e) { bad.push(`${f.name}: ${e.message}`); toast(`${tag}: ${e.message}`, 4000); await new Promise((r) => setTimeout(r, 2500)); }
  }
  if (n > 1 && bad.length) toast(`Not uploaded: ${bad.join('; ')}`, 10000); // the ones after it took its message away
  refresh();
}
(() => {
  const mayUpload = () => page === 'nodes' && me.role === 'admin';
  const hasFiles = (e) => [...(e.dataTransfer?.types || [])].includes('Files');
  const ov = $('drop-overlay');
  let depth = 0;
  const hide = () => { depth = 0; ov.classList.add('hidden'); };
  // Whole page is the drop zone while Updates is showing; text drags are ignored.
  window.addEventListener('dragenter', (e) => { if (!mayUpload() || !hasFiles(e)) return; e.preventDefault(); depth++; ov.classList.remove('hidden'); });
  window.addEventListener('dragover', (e) => { if (!mayUpload() || !hasFiles(e)) return; e.preventDefault(); e.dataTransfer.dropEffect = 'copy'; });
  window.addEventListener('dragleave', (e) => { if (!mayUpload() || !hasFiles(e)) return; if (--depth <= 0) hide(); });
  window.addEventListener('drop', (e) => {
    if (!hasFiles(e)) return;
    e.preventDefault(); // never let the browser navigate to a dropped file
    const onUpdates = mayUpload();
    hide();
    if (onUpdates) uploadFiles([...e.dataTransfer.files]);
  });
  window.addEventListener('blur', hide);
  $('drop-input').onchange = (e) => { uploadFiles([...e.target.files]); e.target.value = ''; };
})();
