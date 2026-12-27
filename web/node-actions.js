'use strict';
// Nodes page: tick several nodes for one action (bulk bar), and the History list in a node's details.
// Bulk actions loop the same per-node routes the buttons use (at most NK_PARALLEL at a time) and report
// each failure by node name; Update goes through POST /api/nodes/update, which keeps the canary rollout.
// History comes from GET /api/nodes/{id}/events (controller_events: node_events.go).
const NK_PARALLEL = 4;
const nkPicked = new Set();
let nkBusy = false, nkResult = '';

// A tick box for a row; data-nk keeps its click away from the row (which opens the details panel).
const nkBox = (n) => `<input type="checkbox" class="nk-box" data-nk="one" data-id="${esc(n.id)}" ${nkPicked.has(n.id) ? 'checked' : ''} aria-label="Select ${esc(nodeName(n))}">`;
const nkGroupBox = (ns) => { const on = ns.filter((n) => nkPicked.has(n.id)).length; return `<label class="nk-grp" title="Select every node in this group"><input type="checkbox" aria-label="Select every node in this group" data-nk="group" data-ids="${ns.map((n) => esc(n.id)).join(',')}" ${on === ns.length ? 'checked' : ''}> select all</label>`; };

const nkPickedNodes = () => [...nkPicked].map(nodeById).filter(Boolean);
const nkPlan = (ns) => {
  const on = ns.filter((n) => n.online);
  return {
    pause: on.filter((n) => canPause(n) && !(n.heartbeat && n.heartbeat.paused)),
    resume: on.filter((n) => canPause(n) && n.heartbeat && n.heartbeat.paused),
    wake: ns.filter((n) => !n.online && n.can_wake),
    unload: on.filter((n) => nodeFacts(n).loaded && !n.lending_to && !(n.heartbeat.engine && !n.heartbeat.engine_managed)), // not a server its owner attached
    update: on.filter((n) => n.update_to),
    restart: on.filter((n) => !n.restarting),
  };
};

function renderNodeBulk(shown) {
  const el = $('node-bulk');
  if (!el) return;
  for (const id of [...nkPicked]) if (!nodeById(id)) nkPicked.delete(id); // a removed node cannot stay ticked
  const ns = nkPickedNodes();
  if (!ns.length && !nkResult) { el.classList.add('hidden'); setHTML(el, ''); return; }
  el.classList.remove('hidden');
  const p = nkPlan(ns);
  const btn = (k, label, tip) => `<button class="small" data-nk="${k}" ${p[k].length && !nkBusy ? '' : 'disabled'} title="${esc(tip)}">${label}${ns.length > 1 || !p[k].length ? ` <i>${p[k].length}</i>` : ''}</button>`;
  const allShown = shown && shown.length && shown.every((n) => nkPicked.has(n.id));
  setHTML(el, `<div class="nk-bar" role="group" aria-label="Actions for the selected nodes">
    <b>${ns.length} selected</b>
    ${shown && shown.length && !allShown ? `<a href="#" data-nk="all">Select all ${shown.length} shown</a>` : ''}
    <span class="nk-sep"></span>
    <button class="small" data-nk="set" ${nkBusy ? 'disabled' : ''} title="Change one setting on every selected node">Set…</button>
    <select class="small" data-nk="pause" aria-label="Pause the selected nodes" ${p.pause.length && !nkBusy ? '' : 'disabled'}><option value="">Pause… (${p.pause.length})</option>
      <option value="drain">Finish current work, then pause</option><option value="now">Pause now (running work moves)</option><option value="drain:60">Pause for 1 hour</option><option value="drain:480">Pause for 8 hours</option></select>
    ${btn('resume', 'Resume', 'Accept new work again')}${btn('wake', 'Wake', 'Send Wake-on-LAN to the sleeping or offline nodes that support it')}${btn('unload', 'Unload model', 'Unload the loaded model')}${btn('update', 'Update', 'Update to the newest uploaded release: one node per platform first, the rest after it passes')}${btn('restart', 'Restart', 'Restart the Outpost service')}
    <span class="spacer"></span>
    <button class="small" data-nk="clear">Clear</button></div>
    ${nkResult ? `<div class="nk-res" role="status">${nkResult}</div>` : ''}`);
}

// Runs fn(node) for each node, NK_PARALLEL at a time, and reports who failed and why.
async function nkRun(what, ns, fn, after) {
  nkBusy = true; nkResult = `${esc(what)}: working on ${ns.length}…`; renderNodes();
  const fails = [], was = [...nkPicked]; // nodes ticked while this runs are for the next action
  let next = 0;
  const worker = async () => { while (next < ns.length) { const n = ns[next++]; try { await fn(n); } catch (e) { fails.push(`${esc(nodeName(n))}: ${esc(e.message)}`); } } };
  await Promise.all(Array.from({ length: Math.min(NK_PARALLEL, ns.length) }, worker));
  nkBusy = false;
  const ok = ns.length - fails.length;
  nkResult = `${esc(what)}: ${ok} of ${ns.length} done${fails.length ? ` · <span class="bad">failed: ${fails.join(' · ')}</span>` : ''}${after ? ' · ' + after : ''}`;
  if (!fails.length) was.forEach((id) => nkPicked.delete(id));
  renderNodes(); refresh();
}

async function nkAction(kind, value) {
  const p = nkPlan(nkPickedNodes()), ns = p[kind] || [];
  if (!ns.length || nkBusy) return;
  const names = ns.length > 4 ? `${ns.length} nodes` : ns.map(nodeName).join(', ');
  const busy = ns.reduce((a, n) => a + (n.running_jobs || 0), 0);
  if (kind === 'restart') {
    if (!await askConfirm(`Restart Outpost on ${names}?${busy ? ` ${busy} running job${busy === 1 ? '' : 's'} will be cancelled.` : ''} Models are loaded again afterwards.`)) return;
    return nkRun('Restart', ns, (n) => post(`/api/nodes/${n.id}/restart`));
  }
  if (kind === 'unload') {
    if (!await askConfirm(`Unload the model on ${names}? Chats and tasks load one again when they need it.`)) return;
    return nkRun('Unload', ns, (n) => post(`/api/nodes/${n.id}/unload`));
  }
  if (kind === 'pause') {
    const [mode, mins] = value.split(':');
    if (mode === 'now' && busy && !await askConfirm(`Pause ${names} now? ${busy} running job${busy === 1 ? '' : 's'} will stop and go to other nodes.`)) return;
    return nkRun('Pause', ns, (n) => post(`/api/nodes/${n.id}/pause`, { mode, minutes: parseInt(mins || '0', 10) }));
  }
  if (kind === 'resume') return nkRun('Resume', ns, (n) => post(`/api/nodes/${n.id}/pause`, { mode: 'resume', minutes: 0 }));
  if (kind === 'wake') return nkRun('Wake', ns, (n) => post(`/api/nodes/${n.id}/wake`, {}), 'a node that wakes connects within a minute or two');
  if (kind === 'update') {
    if (!await askConfirm(`Update ${names}? One node per platform goes first and is checked, then the rest in small groups. A node that fails is rolled back and the rest are left as they are.`)) return;
    nkBusy = true; nkResult = 'Update: starting…'; renderNodes();
    const was = [...nkPicked];
    try {
      const r = await post('/api/nodes/update', { ids: ns.map((n) => n.id) });
      const sk = (r.skipped || []).map((s) => { const n = nodeById(s.id); return `${esc(n ? nodeName(n) : s.id)} (${esc(s.reason)})`; });
      nkResult = `Update: started on ${esc(r.canary)} first${r.waiting ? `, ${r.waiting} more follow if it passes` : ''}${sk.length ? ` · skipped: ${sk.join(', ')}` : ''}`;
      was.forEach((id) => nkPicked.delete(id));
    } catch (e) { nkResult = `<span class="bad">Update: ${esc(e.message)}</span>`; }
    nkBusy = false; renderNodes(); refresh();
  }
}

// Clicks on tick boxes and the bar stop here, before the page-wide handler (which would open the details panel).
document.addEventListener('click', (e) => {
  const el = e.target.closest && e.target.closest('[data-nk]');
  if (!el) return;
  e.stopImmediatePropagation();
  const k = el.dataset.nk;
  if (k === 'one' || k === 'group') return; // the change event below does the work, after the box has finished toggling
  if (el.tagName === 'A') e.preventDefault();
  if (k === 'all') { nodeOrder.forEach((id) => nkPicked.add(id)); renderNodes(); return; }
  if (k === 'clear') { nkPicked.clear(); nkResult = ''; renderNodes(); return; }
  if (k === 'pause') return; // the select's change event does the work
  if (k === 'set') { openBulkSet(); return; } // nodesettings.js
  nkAction(k);
}, true);
document.addEventListener('change', (e) => {
  const bx = e.target.closest && e.target.closest('input[data-nk]');
  if (bx) {
    const ids = bx.dataset.nk === 'group' ? bx.dataset.ids.split(',') : [bx.dataset.id];
    ids.forEach((id) => bx.checked ? nkPicked.add(id) : nkPicked.delete(id));
    nkResult = ''; renderNodes(); return;
  }
  const el = e.target.closest && e.target.closest('select[data-nk="pause"]');
  if (!el || !el.value) return;
  const v = el.value; el.value = '';
  nkAction('pause', v);
});

// ---- History in the node details ----
const nkEv = {}; // node id -> { at, list, err }
const nkEvAll = {};
const NK_EV_BAD = ['load_failed', 'update_failed', 'disconnected', 'wake_failed', 'crash', 'out_of_memory'];
function nodeHistoryBox(n) {
  if (me.role !== 'admin' || !me.name) return ''; // the controller tells it to admins only; without a name, who is signed in is not known yet
  const c = nkEv[n.id];
  if (!c || Date.now() - c.at > 15000) {
    if (!c || !c.busy) {
      const had = c;
      nkEv[n.id] = { ...(had || { list: [] }), at: Date.now(), busy: true };
      api(`/api/nodes/${encodeURIComponent(n.id)}/events`).then((r) => { nkEv[n.id] = { at: Date.now(), list: r.events || [] }; })
        .catch((e) => { nkEv[n.id] = { at: Date.now(), list: [], err: e.message }; })
        .finally(() => { if (nodeDrawer === n.id) renderNodes(); });
    }
  }
  const cur = nkEv[n.id];
  if (cur.err) return '';
  const all = !!nkEvAll[n.id], list = all ? cur.list : cur.list.slice(0, 8);
  const row = (ev) => `<tr class="${NK_EV_BAD.includes(ev.kind) ? 'nk-bad' : ''}"><td class="nk-t" title="${esc(new Date(ev.t).toLocaleString())}">${ago(ev.t)}</td><td>${esc(ev.text || ev.kind)}${ev.error ? `<div class="sub nk-err">${esc(ev.error)}</div>` : ''}${ev.detail ? `<div class="sub nk-detail">${esc(ev.detail)}</div>` : ''}</td></tr>`;
  return `<div class="section-head"><h2>History</h2><span class="sub u2">connections, models, updates, restarts, sleep</span></div>
    ${list.length ? `<div class="table-wrap nk-hist"><table><tbody>${list.map(row).join('')}</tbody></table></div>${cur.list.length > 8 ? `<div class="jobs-more"><a href="#" data-act="node-hist-more" data-id="${esc(n.id)}">${all ? 'Show fewer' : `Show all ${cur.list.length}`}</a></div>` : ''}`
      : '<div class="empty">Nothing recorded yet.</div>'}`;
}
