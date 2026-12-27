'use strict';
// Scheduled page (#/scheduled): every saved task with its schedule, next run, last runs, pause and
// resume, Pause all, and editing the saved request. Plain script, no modules: shares globals with
// app.js and new-task.js (schedText, openSched, templateAction) and loads after them (see index.html).

const scOpen = new Set(); // rows the user opened
let scMenuFor = null, scMenuBack = null;

// Times are shown by the controller's clock, the same clock the schedules use.
// The controller writes each time with its own offset at that moment, which differs across a summer time change; a time
// that comes in UTC is shown with today's.
function ctlOffset(iso) {
  const m = /([+-])(\d\d):(\d\d)$/.exec(iso);
  return m ? (m[1] === '-' ? -1 : 1) * (+m[2] * 60 + +m[3]) : (state && state.controller_utc_offset) || 0;
}
function ctlTime(iso, withDate) {
  const off = ctlOffset(iso);
  const d = new Date(new Date(iso).getTime() + off * 60000);
  const o = withDate ? { weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit', hourCycle: 'h23', timeZone: 'UTC' }
    : { weekday: 'short', hour: '2-digit', minute: '2-digit', hourCycle: 'h23', timeZone: 'UTC' };
  return d.toLocaleString([], o);
}
// The same moment on the browser's clock, only when that differs from the controller's (otherwise ''), so a
// schedule set for 02:00 does not make people guess which 02:00 it is.
const browserOffset = (iso) => -(iso ? new Date(iso) : new Date()).getTimezoneOffset();
const clocksDiffer = () => browserOffset() !== ((state && state.controller_utc_offset) || 0);
function yourTime(iso, withDate) {
  if (browserOffset(iso) === ctlOffset(iso)) return '';
  const o = withDate ? { weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' } : { weekday: 'short', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' };
  return new Date(iso).toLocaleString([], o);
}
const farFromNow = (iso) => Math.abs(new Date(iso) - srvNow()) > 6 * 86400e3;
function utcLabel(min) {
  if (!min) return 'UTC';
  const h = Math.floor(Math.abs(min) / 60), m = Math.abs(min) % 60;
  return `UTC${min < 0 ? '−' : '+'}${h}${m ? ':' + String(m).padStart(2, '0') : ''}`;
}

const RUN_WORKING = ['queued', 'planning', 'running', 'testing', 'building', 'fixing'];
const RUN_BAD = ['failed', 'cancelled', 'interrupted'];
// runClass: one square in the last-runs strip.
function runClass(r) {
  if (r.kind === 'skipped' || r.kind === 'missed') return 's';
  if (r.kind === 'not_started' || RUN_BAD.includes(r.status)) return 'f';
  if (RUN_WORKING.includes(r.status) || ['awaiting_answers', 'awaiting_approval', 'paused_cap'].includes(r.status)) return 'r';
  if (r.kind === 'late') return 'l';
  return r.status ? '' : 's';
}
function runLabel(r) {
  if (r.kind === 'skipped') return pill('skipped');
  if (r.kind === 'missed') return pill('skipped', 'missed');
  if (r.kind === 'not_started') return pill('failed', 'did not start');
  if (r.kind === 'chain' && !r.status) return pill('cancelled', 'chain');
  return r.status ? pill(r.status) : pill('cancelled', 'deleted');
}
function runTook(r) {
  if (!r.seconds) return '–';
  const m = Math.round(r.seconds / 60);
  return m < 1 ? '<1 min' : m < 120 ? m + ' min' : (m / 60).toFixed(1) + ' h';
}
function runNote(r) {
  const parts = [];
  if (r.kind === 'manual') parts.push('Run now.');
  if (r.kind === 'trigger') parts.push('Started by a token.');
  if (r.kind === 'event' && !r.note) parts.push('Started by an event.');
  if (r.note) parts.push(esc(r.note));
  if (r.task && r.status) parts.push(`<a href="#/tasks/${esc(r.task)}">Open task</a>`);
  return parts.join(' ');
}
const tplRunning = (t) => (t.runs || []).some((r) => r.task && RUN_WORKING.includes(r.status)) || RUN_WORKING.includes(t.last_status);
function tplWarn(t) {
  const r = (t.runs || [])[0];
  return !!(r && (runClass(r) === 'f' || r.kind === 'missed'));
}

// ---------- event triggers (triggers.go) ----------
const TRIG_EVENTS = [
  ['task_done', 'A task of mine finishes'], ['task_failed', 'A task of mine fails'], ['artifact_added', 'A file is uploaded to Artifacts'],
  ['node_online', 'A node comes back online', true], ['node_offline', 'A node goes offline', true], ['model_failed', 'A model fails to load', true],
];
const TRIG_MAX = 5;
const trigNodeEvent = (ev) => ['node_online', 'node_offline', 'model_failed'].includes(ev);
function trigText(tr) {
  const e = TRIG_EVENTS.find((x) => x[0] === tr.event);
  let s = e ? e[1] : tr.event;
  if (tr.project) s += ` in ${(projects.find((p) => p.id === tr.project) || {}).name || 'a project'}`;
  if (tr.match) s += ` matching ${tr.match}`;
  if (tr.node) { const n = nodeById(tr.node); s += ` (${n ? nodeName(n) : 'a removed node'})`; }
  return s;
}
const hasTriggers = (t) => (t.triggers || []).length > 0;
const startsOnOwn = (t) => !!t.schedule || hasTriggers(t);

function trigRowHTML(tr) {
  const admin = me.role === 'admin';
  const evs = TRIG_EVENTS.filter((e) => !e[2] || admin || e[0] === tr.event);
  let scope = '', match = '';
  // A node or project that has gone since keeps its own option, so saving the dialog does not widen the trigger to "any".
  const goneProj = tr.project && !projects.some((p) => p.id === tr.project) ? `<option value="${esc(tr.project)}" selected>A removed project</option>` : '';
  const goneNode = tr.node && !state.nodes.some((n) => n.id === tr.node) ? `<option value="${esc(tr.node)}" selected>A removed node</option>` : '';
  if (tr.event === 'artifact_added') {
    scope = `<select class="trig-scope" aria-label="Project"><option value="">Pick a project…</option>${goneProj}${projects.map((p) => `<option value="${esc(p.id)}"${p.id === tr.project ? ' selected' : ''}>${esc(p.name)}</option>`).join('')}</select>`;
    match = `<input class="trig-match" placeholder="Any file, or a pattern like *.csv" aria-label="File name pattern" value="${esc(tr.match || '')}" autocomplete="off">`;
  } else if (trigNodeEvent(tr.event)) {
    scope = `<select class="trig-scope" aria-label="Node"><option value="">Any node</option>${goneNode}${state.nodes.map((n) => `<option value="${esc(n.id)}"${n.id === tr.node ? ' selected' : ''}>${esc(nodeName(n))}</option>`).join('')}</select>`;
  } else {
    scope = `<select class="trig-scope" aria-label="Project"><option value="">In any project</option>${goneProj}${projects.map((p) => `<option value="${esc(p.id)}"${p.id === tr.project ? ' selected' : ''}>In ${esc(p.name)}</option>`).join('')}</select>`;
  }
  return `<div class="trig-row btns">
    <select class="trig-event" aria-label="Event">${evs.map((e) => `<option value="${e[0]}"${e[0] === tr.event ? ' selected' : ''}>${esc(e[1])}</option>`).join('')}</select>
    ${scope}${match}
    <button type="button" class="small trig-del" aria-label="Remove this trigger" title="Remove">✕</button></div>`;
}
function readTrigRows() {
  return [...document.querySelectorAll('#tpl-edit-trigs .trig-row')].map((row) => {
    const ev = row.querySelector('.trig-event').value, sc = row.querySelector('.trig-scope'), m = row.querySelector('.trig-match');
    const tr = { event: ev };
    if (sc && sc.value) { if (trigNodeEvent(ev)) tr.node = sc.value; else tr.project = sc.value; }
    if (m && m.value.trim()) tr.match = m.value.trim();
    return tr;
  });
}
function drawTrigRows(list) {
  $('tpl-edit-trigs')._h = null; // the rows are edited in place, so the last HTML written is no guide to what is shown
  setHTML('tpl-edit-trigs', list.map(trigRowHTML).join(''));
  // Sizes set here, not in markup: the page's CSP refuses style attributes, and style.css is left alone.
  document.querySelectorAll('#tpl-edit-trigs .trig-row').forEach((row) => {
    row.style.margin = '4px 0';
    row.querySelectorAll('select, input').forEach((el) => { el.style.flex = el.classList.contains('trig-event') ? '1 1 240px' : '1 1 150px'; el.style.width = 'auto'; el.style.minWidth = '0'; el.style.margin = '0'; });
  });
  $('tpl-edit-trig-add').classList.toggle('hidden', list.length >= TRIG_MAX);
}
// The Start when section lives in the Edit saved task dialog; it is added here so index.html stays as it is.
function ensureTrigSection() {
  if ($('tpl-edit-trigs')) return;
  const box = document.createElement('div');
  box.id = 'tpl-edit-trig-box';
  box.innerHTML = `<label>Start when</label><div id="tpl-edit-trigs"></div>
    <button type="button" class="small" id="tpl-edit-trig-add">Add a trigger</button>
    <p class="hint">Runs on its own like a schedule: plans on a node, commands only on sandboxed nodes, at most 4 hours. Events within 30 seconds start one run, at most 6 runs an hour, never while the last run still works. A run never starts its own saved task again.</p>`;
  $('tpl-edit-err').parentNode.insertBefore(box, $('tpl-edit-chain-hint').nextSibling);
  $('tpl-edit-trig-add').onclick = () => { const l = readTrigRows(); l.push({ event: 'task_done' }); drawTrigRows(l); };
  box.addEventListener('change', (e) => { if (e.target.classList.contains('trig-event')) { const l = readTrigRows(), i = [...box.querySelectorAll('.trig-event')].indexOf(e.target), sc = e.target.closest('.trig-row').querySelector('.trig-scope');
    const node = trigNodeEvent(e.target.value), keep = sc.value && (sc.getAttribute('aria-label') === 'Node') === node; // the project or node stays when the new event has one too
    l[i] = { event: e.target.value, ...(keep ? { [node ? 'node' : 'project']: sc.value } : {}) }; drawTrigRows(l); } });
  box.addEventListener('click', (e) => { const b = e.target.closest('.trig-del'); if (!b) return; const l = readTrigRows(); l.splice([...box.querySelectorAll('.trig-del')].indexOf(b), 1); drawTrigRows(l); });
}

function scRow(t) {
  const proj = t.request.project ? (projects.find((p) => p.id === t.request.project) || {}).name || 'project' : 'no project';
  const planner = t.request.planner ? (t.request.planner === 'auto' ? 'Auto (local)' : t.request.planner.startsWith('node:') ? (nodeById(t.request.planner.slice(5)) ? nodeName(nodeById(t.request.planner.slice(5))) : 'a node') : t.request.planner) : 'default planner';
  const sub = [esc(proj), 'planner ' + esc(planner)];
  if (t.request.node_label) sub.push('nodes labelled ' + esc(t.request.node_label));
  if (t.paused) sub.push('paused ' + esc(ctlTime(t.paused, true).replace(/,? \d\d:\d\d$/, '')));
  if (t.last_note) sub.push(`<span class="warn-text">${esc(t.last_note)}</span>`);
  const runs = (t.runs || []).slice().reverse();
  const strip = runs.length ? `<div class="sc-runs" title="Last ${runs.length} run${runs.length === 1 ? '' : 's'}, oldest first">${runs.map((r) => `<i class="${runClass(r)}" title="${esc(ctlTime(r.at, true))}: ${esc(r.kind === 'skipped' || r.kind === 'missed' ? r.kind : r.status || r.kind)}"></i>`).join('')}</div>` : '';
  const running = tplRunning(t);
  let when = '';
  if (!startsOnOwn(t)) when = '';
  else if (running) { const r = (t.runs || []).find((x) => RUN_WORKING.includes(x.status)); when = `<b>running now</b>${r ? 'started ' + esc(ctlTime(r.at).split(' ').pop()) : ''}`; }
  else if (t.paused) when = '<b>–</b>paused';
  else if (state.schedules_paused) when = '<b>–</b>all paused';
  else if (!t.schedule) when = `<b>on event</b>${esc(trigText(t.triggers[0]))}${t.triggers.length > 1 ? ` and ${t.triggers.length - 1} more` : ''}`;
  else if (t.next_run) { const far = farFromNow(t.next_run), you = yourTime(t.next_run, far); when = `<b>${esc(ctlTime(t.next_run, far))}</b>next run${you ? ` <span class="muted" title="The same moment on this browser's clock">· your time ${esc(you)}</span>` : ''}`; }
  const cls = ['sc-row', scOpen.has(t.id) ? 'open' : '', !startsOnOwn(t) || t.paused ? 'paused' : '', startsOnOwn(t) && !t.paused && tplWarn(t) ? 'warnrow' : ''].filter(Boolean).join(' ');
  const pills = (t.headless ? `<span class="pill st-ready" title="Runs without you: no questions, the plan approves itself">Headless</span> ` : '') + (t.paused ? pill('cancelled', 'Paused') + ' ' : '') + (t.schedule ? `<span class="pill st-ready">${esc(schedText(t))}</span>` : '') + (hasTriggers(t) ? ` <span class="pill st-ready" title="${esc(t.triggers.map(trigText).join('; '))}">On event</span>` : '');
  const second = startsOnOwn(t) ? (t.paused ? `<button class="small primary" data-act="sc-resume" data-id="${esc(t.id)}">Resume</button>` : `<button class="small" data-act="sc-pause" data-id="${esc(t.id)}">Pause</button>`)
    : `<button class="small" data-act="tpl-sched" data-id="${esc(t.id)}">Schedule…</button>`;
  const runCls = t.paused || !startsOnOwn(t) ? 'small' : 'small primary';
  const row = `<div class="${cls}" data-sc-row="${esc(t.id)}">
    <span class="sc-dot" aria-hidden="true"></span>
    <button class="sc-main" data-act="sc-toggle" data-id="${esc(t.id)}" aria-expanded="${scOpen.has(t.id)}">
      <span class="sc-name">${esc(t.name)} ${pills}</span>
      <span class="sc-sub">${sub.join(' · ')}</span>${strip}
    </button>
    <div class="sc-when">${when}</div>
    <div class="sc-acts"><button class="${startsOnOwn(t) ? runCls : 'small primary'}" data-act="tpl-run" data-id="${esc(t.id)}"${running ? ' disabled title="A run is still going"' : ''}>Run now</button>${second}<button class="small sc-more" data-act="sc-menu" data-id="${esc(t.id)}" aria-label="More actions for ${esc(t.name)}" aria-haspopup="menu">⋯</button></div>
  </div>`;
  if (!scOpen.has(t.id)) return row;
  const r = t.request;
  const opts = [r.review === false ? 'Peer review off' : 'Peer review on', ...(r.fix_rounds ? [`${r.fix_rounds} fix round${r.fix_rounds === 1 ? '' : 's'}`] : []), ...(r.test_minutes ? [`tests up to ${r.test_minutes} min`] : [])]; // what is not set follows the project or the default
  if (r.test_first) opts.push('tests first');
  if (r.mockup) opts.push('mockups first');
  const hist = (t.runs || []).length ? `<table class="sc-hist">${t.runs.map((x) => `<tr><td class="t">${esc(ctlTime(x.at, farFromNow(x.at)))}</td><td>${runLabel(x)}</td><td class="d">${runTook(x)}</td><td class="n">${runNote(x)}</td></tr>`).join('')}</table>`
    : '<p class="hint">No runs yet.</p>';
  return row + `<div class="sc-detail">
    <div><h3>Request</h3><div class="sc-req">${esc(r.prompt)}</div><div class="sc-opts">${opts.join(' · ')}</div>
      ${t.then ? `<p class="hint">Then runs <b>${esc(((state.templates || []).find((x) => x.id === t.then) || {}).name || 'a saved task that no longer exists')}</b> ${t.then_when === 'always' ? 'when this ends' : 'when this passes its tests'}.</p>` : ''}
      ${hasTriggers(t) ? `<p class="hint">Starts on its own when: ${t.triggers.map((x) => esc(trigText(x))).join('; ')}.</p>` : ''}
      ${t.headless ? `<p class="hint">Headless. Run URL: <code>POST ${esc(location.origin)}/api/templates/${esc(t.id)}/run</code> with a <b>Run saved tasks</b> token.</p>` : ''}<div class="btns"><button class="small" data-act="sc-edit" data-id="${esc(t.id)}">Edit request…</button><button class="small" data-act="tpl-sched" data-id="${esc(t.id)}">${t.schedule ? 'Edit schedule…' : 'Schedule…'}</button><button class="small" data-act="sc-edit" data-id="${esc(t.id)}">${hasTriggers(t) ? 'Edit triggers…' : 'Add a trigger…'}</button></div></div>
    <div><h3>Last runs</h3>${hist}</div>
  </div>`;
}

function renderScheduled() {
  if (!state) return;
  const list = state.templates || [];
  const all = !!state.schedules_paused;
  const sw = $('sc-pause-all'); sw.classList.toggle('on', all); sw.setAttribute('aria-checked', String(all));
  $('sc-tz').textContent = `A saved task is a request kept to run again. Schedules are planned on your nodes, so they never spend money. Times are the controller's clock (${utcLabel(state.controller_utc_offset || 0)})${clocksDiffer() ? `; this browser is on ${utcLabel(browserOffset())}, so next runs also show your time` : ''}.`;
  setHTML('sc-banner', all ? `<div class="sc-banner" role="status"><span aria-hidden="true">⏸</span><span><b>All schedules are paused.</b> Nothing starts on its own until you turn this off; Run now still works.</span><span class="spacer"></span><button class="small" data-admin data-act="sc-pause-all" data-on="0">Resume all</button></div>` : '');
  const sched = list.filter(startsOnOwn), plain = list.filter((t) => !startsOnOwn(t));
  let h = '';
  if (!list.length) h = `<div class="card sh-empty"><p><b>No saved tasks yet</b></p><p class="sub wrap">Switch a chat to <b>Task</b>, write a request and press <b>Save for later</b>, then <b>Schedule…</b> it here.</p></div>`;
  else {
    h += sched.length ? `<div class="card sc-list">${sched.map(scRow).join('')}</div>` : `<p class="hint">Nothing is scheduled yet. Press <b>Schedule…</b> on a saved task below, or open it and add a trigger.</p>`;
    if (plain.length) h += `<div class="section-head sc-group"><h2>Saved, not scheduled</h2></div><div class="card sc-list">${plain.map(scRow).join('')}</div>`;
  }
  setHTML('sc-list', h);
}

// ---------- the ⋯ menu ----------
function openScMenu(id, btn) {
  const t = (state.templates || []).find((x) => x.id === id);
  if (!t) return;
  scMenuFor = id; scMenuBack = btn;
  const item = (act, text, extra = '') => `<button role="menuitem" tabindex="-1" data-act="${act}" data-id="${esc(id)}" ${extra}>${text}</button>`;
  const m = $('sc-ctx');
  m.innerHTML = [item('sc-edit', 'Edit request…'), item('tpl-sched', t.schedule ? 'Edit schedule…' : 'Schedule…'), item('sc-use', 'Edit in a chat first'), item('sc-dup', 'Duplicate'),
    t.schedule ? item('sc-unsched', 'Remove schedule') : '', '<hr>', item('tpl-del', 'Delete…', 'class="danger"')].join('');
  m.setAttribute('aria-label', `Actions for ${t.name}`);
  const r = btn.getBoundingClientRect();
  placeMenu(m, r.right - 200, r.bottom + 4);
  m.querySelector('button').focus();
}
function closeScMenu(restore = true) {
  const m = $('sc-ctx');
  if (m.classList.contains('hidden')) return;
  m.classList.add('hidden'); m.innerHTML = '';
  if (restore && scMenuBack && document.body.contains(scMenuBack)) scMenuBack.focus();
  scMenuFor = scMenuBack = null;
}
document.addEventListener('click', (e) => { if (!e.target.closest('#sc-ctx') && !e.target.closest('[data-act="sc-menu"]')) closeScMenu(false); }, true);
$('sc-ctx').addEventListener('keydown', (e) => {
  const items = [...$('sc-ctx').querySelectorAll('button')];
  const i = items.indexOf(document.activeElement);
  if (e.key === 'Escape') { e.preventDefault(); closeScMenu(); }
  else if (e.key === 'ArrowDown') { e.preventDefault(); items[(i + 1) % items.length].focus(); }
  else if (e.key === 'ArrowUp') { e.preventDefault(); items[(i - 1 + items.length) % items.length].focus(); }
  else if (e.key === 'Tab') closeScMenu(false);
});

// ---------- edit the saved request ----------
let editTpl = null;
let tplWas = {}; // what the dialog showed when it was opened
const tplFields = () => ({ name: $('tpl-edit-name').value, prompt: $('tpl-edit-prompt').value, headless: $('tpl-edit-headless').checked, then: $('tpl-edit-then').value, then_when: $('tpl-edit-when').value, triggers: readTrigRows() });
function openTplEdit(id) {
  const found = (state.templates || []).find((t) => t.id === id);
  if (!found) return;
  editTpl = { ...found }; // one of its own for each opening, so a late answer knows its dialog
  $('tpl-edit-name').value = editTpl.name; $('tpl-edit-prompt').value = editTpl.request.prompt; $('tpl-edit-headless').checked = !!editTpl.headless;
  const others = (state.templates || []).filter((t) => t.id !== editTpl.id);
  $('tpl-edit-then').innerHTML = '<option value="">Nothing (no chain)</option>' + others.map((t) => `<option value="${esc(t.id)}">${esc(t.name)}</option>`).join('');
  $('tpl-edit-then').value = editTpl.then || '';
  $('tpl-edit-when').value = editTpl.then_when || 'passed';
  ensureTrigSection();
  drawTrigRows((editTpl.triggers || []).map((x) => ({ ...x })));
  tplWas = tplFields();
  $('tpl-edit-err').classList.add('hidden');
  openModal('modal-tpl-edit');
  setTimeout(() => $('tpl-edit-prompt').focus(), 0);
}
$('tpl-edit-go').onclick = async () => {
  const mine = editTpl, here = () => editTpl === mine && dialogOpen('modal-tpl-edit');
  try {
    // Only what was changed here is sent, so that a change made elsewhere while this was open stays.
    const now = tplFields(), body = Object.fromEntries(Object.entries(now).filter(([k, v]) => JSON.stringify(v) !== JSON.stringify(tplWas[k])));
    if ('prompt' in body) { body.request = { ...((state.templates || []).find((t) => t.id === editTpl.id) || editTpl).request, prompt: body.prompt }; delete body.prompt; }
    if (Object.keys(body).length) await post(`/api/templates/${editTpl.id}`, body);
    if (here()) closeModal('modal-tpl-edit');
    toast('Saved'); refresh();
  } catch (e) { if (!here()) { toast(`${mine.name}: ${e.message}`, 5000); return; } $('tpl-edit-err').textContent = e.message; $('tpl-edit-err').classList.remove('hidden'); }
};

async function scheduledAction(act, el) {
  const id = el.dataset.id;
  const t = (state.templates || []).find((x) => x.id === id);
  if (act !== 'sc-pause-all' && !t) return;
  closeScMenu(false);
  switch (act) {
    case 'sc-toggle': if (scOpen.has(id)) scOpen.delete(id); else scOpen.add(id); renderScheduled(); return;
    case 'sc-menu': openScMenu(id, el); return;
    case 'sc-pause': await post(`/api/templates/${id}`, { paused: true }); toast('Paused. It keeps its schedule and triggers; Resume starts it again.'); break;
    case 'sc-resume': await post(`/api/templates/${id}`, { paused: false }); toast('Resumed'); break;
    case 'sc-edit': openTplEdit(id); return;
    case 'sc-use': openTaskForm(t.request); return;
    case 'sc-dup': await post('/api/templates', { name: t.name + ' (copy)', request: t.request }); toast('Copied, without a schedule'); break;
    case 'sc-unsched': if (await askConfirm(`Remove the schedule from "${t.name}"? The saved task stays; Run now still works.`, { ok: 'Remove schedule' })) { await post(`/api/templates/${id}`, { schedule: { every: '' } }); toast('Schedule removed'); } break;
    case 'sc-pause-all': {
      const on = el.dataset.on === '1';
      await post('/api/schedules/pause', { paused: on }); toast(on ? 'All schedules paused' : 'Schedules running again'); break;
    }
    default: return;
  }
  refresh();
}
$('sc-pause-all').onclick = () => scheduledAction('sc-pause-all', { dataset: { on: state.schedules_paused ? '0' : '1' } }).catch((e) => toast(e.message));
$('sc-new').onclick = () => openTaskForm({}, () => toast('Write the request, then press Save for later'));
