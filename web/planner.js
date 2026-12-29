'use strict';
// The model picker of the message box: who plans a task, or who answers. Local models, Claude and OpenRouter in one
// menu. A paid model does just the plan (or one message) unless the person picks more. Plain script, no modules:
// shares globals with app.js and loads after new-task.js and project.js (see index.html).
//
// A choice is one key: "auto", "auto_api", "node:<id>", "model:<name>" (any node with it), "claude:<model>" or
// "openrouter". In Ask the choice is kept in the hidden #chat-node box, in Task mode in taskPick.

let taskPick = null; // {planner, model, after}; null: the project's or the person's default
let askOnce = true;  // a paid model answers only the next message
let pickMenu = null; // the open menu: {mode: task | ask | replan, all, q, from, pick, task, seen}

const pickPaid = (k) => /^(claude|openrouter|cloud:)/.test(k || '');
// The project whose defaults apply here: the open one, or the one a new task goes into.
const pickProject = () => projectById(chatProject || (!chatCur && $('nt-project').value) || '');
// The Claude model used when none is picked: the project's own while it is offered, else the one in Settings.
function claudeDefault() {
  const p = pickProject(), own = p && p.claude_model;
  return own && claudeList().some((m) => m.id === own && !m.gone) ? own : (state && state.claude_model) || '';
}
const claudeList = () => (settings && settings.claude_models) || (state && state.claude_model ? [{ id: state.claude_model, label: state.claude_model }] : []);
const claudeName = (id) => (claudeList().find((m) => m.id === id) || { label: id || 'Claude' }).label;
const orReady = () => !!(state && state.has_openrouter_key && state.openrouter_model);
const paidOff = () => (!mayPay() ? 'An admin can allow you to use paid models.' : state.local_only ? 'Paid models are off in Local-only mode.' : '');

// The default for tasks and answers here, as it will really be used: a paid one that cannot be used falls back to Auto.
function pickDefault() {
  const p = pickProject(), raw = (p && p.planner) || (state && state.default_planner) || 'auto';
  if (['claude', 'openrouter', 'auto_api'].includes(raw) && paidOff()) return { raw, planner: 'auto' };
  if (raw === 'claude' && !state.has_claude_key) return { raw, planner: 'auto_api' };
  return { raw, planner: raw };
}
const pickKey = (c) => (c.planner === 'claude' ? 'claude:' + (c.model || claudeDefault()) : c.planner);
const pickFromKey = (k) => (k.startsWith('claude:') ? { planner: 'claude', model: k.slice(7) } : { planner: k, model: '' });
const taskChoice = () => taskPick || { planner: pickDefault().planner, model: '', after: 'auto' };
function askKey() {
  const v = $('chat-node').value;
  if (v === 'planner') return pickKey({ planner: pickDefault().planner });
  if (v.startsWith('cloud:')) return v.slice(6);
  return v === 'auto' || v === 'research' || v.startsWith('model:') ? v : 'node:' + v;
}
// What a task request says about its planner.
function pickBody(c = taskChoice()) {
  let planner = c.planner;
  if (!taskPick && c.planner === pickDefault().raw) planner = ''; // the controller fills in the default
  if (planner.startsWith('model:')) {
    const g = chatModelGroups().find((x) => x.id === planner), n = g && (g.nodes.find((x) => x.tone === 'on') || g.nodes[0]);
    planner = n ? 'node:' + n.id : 'auto';
  }
  return { planner, claude_model: c.planner === 'claude' ? c.model || '' : '', after_plan: c.after || '' };
}
// What a chat message says about who answers it.
function chatNodeBody() {
  const node = $('chat-node').value;
  return node.startsWith('cloud:') && askOnce ? { node, once: true } : { node };
}
// The hidden box lists only what is on the nodes; a paid choice adds itself.
function chatNodeSet(v) {
  const sel = $('chat-node'), has = () => [...sel.options].some((o) => o.value === v);
  if (!has() && chatProject && (v || '').startsWith('cloud:')) sel.add(new Option(pickName(v.slice(6)), v));
  // A chosen node that is offline or has no model for a moment (a restart, an update) stays the choice, and the button says so.
  const old = [...sel.options].find((o) => o.value === v && o.dataset.away);
  if (old) old.remove();
  if (!has() && v && state) { // "model:<name>" is no entry of its own while only one node has the model
    const n = nodeById(v), g = state.nodes.filter((x) => x.heartbeat && 'model:' + x.heartbeat.loaded_model === v);
    if (n || g.length) { const o = new Option(v, v); o.dataset.away = n ? (n.online ? 'no model loaded' : 'offline') : g.some((x) => x.online) ? 'any free node' : 'offline'; sel.add(o); }
  }
  sel.value = has() ? v : chatProject ? 'planner' : 'auto';
}
const chatNodeAway = () => { const o = $('chat-node').selectedOptions[0]; return (o && o.dataset.away) || ''; };
function pickName(k) {
  if (k === 'auto' || k === 'auto_api') return 'Auto';
  if (k.startsWith('claude:')) return claudeName(k.slice(7));
  if (k === 'openrouter') return (state && state.openrouter_label) || 'OpenRouter';
  if (k.startsWith('model:')) return k.slice(6);
  const n = nodeById(k.slice(5));
  return n ? (n.heartbeat && n.heartbeat.loaded_model) || nodeName(n) : 'a node that is gone';
}
// The button in the message box says in words what will happen.
function pickButton() {
  const b = $('pick-btn'); if (!b || !state) return;
  const task = pjMode === 'task', c = taskChoice(), k = task ? pickKey(c) : askKey(), paid = pickPaid(k);
  b.classList.toggle('hidden', pjMode === 'research');
  b.classList.toggle('on', paid);
  const tail = !paid ? (task ? '' : chatNodeAway()) : task ? (c.after ? 'plans, then local' : 'whole task') : $('chat-node').value === 'planner' ? '' : askOnce ? 'this message' : 'whole chat';
  setHTML(b, `<span class="pick-t">${paid ? '' : `<span class="muted">${task ? 'Planner' : 'Model'}</span> `}${esc(pickName(k))}${tail ? ` <span class="muted">${tail}</span>` : ''}</span><span class="muted" aria-hidden="true">▾</span>`);
  b.setAttribute('aria-label', `${task ? 'Who plans' : 'Who answers'}: ${pickName(k)}${tail ? ', ' + tail : ''}`);
}

// ---------- the menu ----------
// A rough cost from the model's price: a plan reads about 10,000 tokens and writes about 6,000, an answer 8,000 and 1,000.
function pickCost(m, ask) {
  if (!m || !m.out) return '';
  const usdN = ((ask ? 8 : 10) * m.in + (ask ? 1 : 6) * m.out) / 1000;
  return usdN < 0.01 ? 'under $0.01' : 'about $' + usdN.toFixed(2);
}
function pickRows(o) {
  const ask = o.mode === 'ask', def = pickKey({ planner: pickDefault().planner }), local = [{ k: 'auto', t: 'Auto', s: 'best free node' }], paid = [];
  if (!ask && (def === 'auto_api' || o.sel === 'auto_api' || o.all) && !paidOff()) local.push({ k: 'auto_api', t: 'Auto, then paid', s: 'if no node is ready' });
  const groups = chatModelGroups();
  groups.forEach((g, i) => {
    const one = g.nodes.length === 1, st = one && g.nodes[0].note !== 'local' ? ' · ' + g.nodes[0].note : '';
    local.push({ k: one ? 'node:' + g.id : g.id, t: g.name, s: one ? g.nodes[0].s + st : `any of ${g.nodes.length} nodes`, more: i >= 4 });
  });
  groups.filter((g) => g.nodes.length > 1).forEach((g) => g.nodes.forEach((n) => local.push({ k: 'node:' + n.id, t: g.name, s: n.s + (n.note !== 'local' ? ' · ' + n.note : ''), more: true })));
  [def, o.sel].forEach((k) => { if (k && k.startsWith('node:') && !local.some((r) => r.k === k)) { const n = nodeById(k.slice(5)); if (n) local.push({ k, t: nodeName(n), s: n.online ? 'no model loaded' : 'offline' }); } });
  if (!paidOff() && !(ask && !chatProject)) {
    if (state.has_claude_key) claudeList().filter((m) => !m.gone || 'claude:' + m.id === o.sel).forEach((m) => paid.push({ k: 'claude:' + m.id, t: m.label, s: [pickCost(m, ask), m.gone ? 'no longer offered' : m.retires ? 'retiring' : ''].filter(Boolean).join(' · '), more: !m.newest && claudeList().some((x) => x.newest) }));
    if (orReady()) paid.push({ k: 'openrouter', t: 'OpenRouter: ' + state.openrouter_label, s: '' });
  }
  const keep = (r) => !r.more || o.all || r.k === o.sel || r.k === def;
  const hit = (r) => !o.q || (r.t + ' ' + r.s).toLowerCase().includes(o.q.toLowerCase());
  const tag = (r) => ({ ...r, s: r.k === def ? [r.s, 'default'].filter(Boolean).join(' · ') : r.s });
  return { local: local.filter(keep).filter(hit).map(tag), paid: paid.filter(keep).filter(hit).map(tag), hidden: local.concat(paid).some((r) => !keep(r)), total: local.length + paid.length };
}
function pickMenuRender() {
  const o = pickMenu, m = $('pick-menu'); if (!o || !state) return;
  const ask = o.mode === 'ask', c = o.mode === 'replan' ? o.pick : taskChoice();
  o.sel = ask ? askKey() : pickKey(c);
  const rows = pickRows(o), off = paidOff(), selPaid = pickPaid(o.sel) && !(ask && $('chat-node').value === 'planner');
  const row = (r) => `<button type="button" class="pick-r" role="menuitemradio" aria-checked="${r.k === o.sel}" data-pick="${esc(r.k)}"><span class="ck" aria-hidden="true">${r.k === o.sel ? '✓' : ''}</span><span class="pick-n" title="${esc(r.t)}">${esc(r.t)}</span><span class="pick-s">${esc(r.s)}</span></button>`;
  let paid = rows.paid.map(row).join('');
  if (!paid && !o.q) {
    if (off) paid = `<p class="pick-hint">${esc(off)}</p>`;
    else if (ask && !chatProject) paid = '<p class="pick-hint">Claude and OpenRouter answer in a project, and can plan a task anywhere.</p>';
    else paid = me.role === 'admin' ? '<button type="button" class="pick-r link" data-pick-key><span class="ck"></span>Add a Claude or OpenRouter key…</button>' : '<p class="pick-hint">No API key is saved.</p>';
  }
  const once = ask ? askOnce : !!c.after, who = pickName(o.sel);
  const seg = (v, t) => `<button type="button" data-pick-for="${v}" class="${(v === 'less') === once ? 'on' : ''}" aria-pressed="${(v === 'less') === once}">${t}</button>`;
  const foot = !selPaid ? '' : `<div class="pick-foot"><div class="seg2" role="group" aria-label="Use ${esc(who)} for">${ask ? seg('less', 'This message') + seg('more', 'Whole chat') : seg('less', 'Just the plan') + seg('more', 'Whole task')}</div>
    <p>${ask ? 'A task it starts is planned by this model and built by your nodes.' : once ? 'Your nodes build, review and fix once you approve.' : 'It also rewrites what fails and fixes the tests, up to the cap.'}</p></div>`;
  const q = $('pick-q'), caret = q && document.activeElement === q ? [q.selectionStart, q.selectionEnd] : null; // the list is drawn again at each letter: typing goes on
  setHTML(m, `${o.all && rows.total > 8 ? `<input type="search" id="pick-q" placeholder="Search models" aria-label="Search models" value="${esc(o.q)}">` : ''}
    <div class="pick-list">${rows.local.length ? `<div class="pick-h">Your nodes</div>${rows.local.map(row).join('')}` : ''}${paid ? `<div class="pick-h">Paid</div>${paid}` : ''}${o.q && !rows.local.length && !rows.paid.length ? '<p class="pick-hint">No model matches.</p>' : ''}
    ${rows.hidden ? '<button type="button" class="pick-r link" data-pick-all><span class="ck"></span>Show all…</button>' : ''}</div>${foot}
    ${o.mode === 'replan' ? '<div class="pick-foot"><button type="button" class="primary" data-pick-go>Plan again</button></div>' : ''}`);
  if (caret && $('pick-q')) { $('pick-q').focus({ preventScroll: true }); $('pick-q').setSelectionRange(...caret); }
  pickPlace();
}
// Above the button, or below it where there is more room; on a phone the menu comes from the bottom of the screen (style.css).
function pickPlace() {
  const m = $('pick-menu'), s = m.style; s.left = s.top = s.bottom = s.maxHeight = '';
  if (!pickMenu || matchMedia('(max-width: 640px)').matches) return;
  const r = pickMenu.from.isConnected ? pickMenu.from.getBoundingClientRect() : pickMenu.at; pickMenu.at = r;
  const up = r.top > innerHeight - r.bottom;
  s.left = Math.max(8, Math.min(r.left, innerWidth - m.offsetWidth - 8)) + 'px';
  if (up) s.bottom = innerHeight - r.top + 6 + 'px'; else s.top = r.bottom + 6 + 'px';
  s.maxHeight = Math.max(160, (up ? r.top : innerHeight - r.bottom) - 16) + 'px';
}
function pickOpen(from, o) {
  pickMenu = { all: false, q: '', from, ...o };
  $('pick-shade').classList.remove('hidden'); $('pick-menu').classList.remove('hidden');
  from.setAttribute('aria-expanded', 'true');
  pickMenuRender();
  const on = $('pick-menu').querySelector('[aria-checked=true]') || $('pick-menu').querySelector('button');
  if (on) on.focus({ preventScroll: true });
  if (!settings) api('/api/settings').then((s) => { settings = settings || s; pickButton(); pickMenuRender(); }).catch(() => {}); // names and prices of the Claude models
}
function pickClose(back) {
  if (!pickMenu) return;
  const from = pickMenu.from; pickMenu = null;
  $('pick-menu').classList.add('hidden'); $('pick-shade').classList.add('hidden');
  from.setAttribute('aria-expanded', 'false');
  if (back !== false && from.isConnected) from.focus({ preventScroll: true });
}
function pickSet(k) {
  const paid = pickPaid(k), o = pickMenu, isDef = k === pickKey({ planner: pickDefault().planner });
  if (o.mode === 'ask') {
    if (paid) { askOnce = true; chatNodeSet('cloud:' + k); }
    else chatNodeSet(isDef && chatProject ? 'planner' : k.replace(/^node:/, ''));
    chatPickRender(); chatImg.refresh();
  } else {
    const c = { ...pickFromKey(k), after: paid || k === 'auto_api' ? 'auto' : '' };
    if (o.mode === 'replan') o.pick = c; else { taskPick = isDef ? null : c; renderTaskOpts(); }
  }
  pickButton();
  if (paid || o.mode === 'replan') pickMenuRender(); else pickClose(); // a paid model still has its one question
}
$('pick-btn').onclick = () => { if (pickMenu) pickClose(); else pickOpen($('pick-btn'), { mode: pjMode === 'task' ? 'task' : 'ask' }); };
menuKeys($('pick-menu'), pickClose);
// Esc closes it wherever the focus is: Safari gives a clicked button no focus.
document.addEventListener('keydown', (e) => { if (e.key === 'Escape' && pickMenu) { e.preventDefault(); e.stopPropagation(); pickClose(); } }, true);
$('pick-menu').addEventListener('input', (e) => { if (e.target.id === 'pick-q') { pickMenu.q = e.target.value; pickMenuRender(); } });
$('pick-menu').addEventListener('click', async (e) => {
  const b = e.target.closest('button'); if (!b || !pickMenu) return;
  if (b.dataset.pick) pickSet(b.dataset.pick);
  else if (b.dataset.pickFor) {
    const less = b.dataset.pickFor === 'less';
    if (pickMenu.mode === 'ask') askOnce = less;
    else if (pickMenu.mode === 'replan') pickMenu.pick.after = less ? 'auto' : '';
    else { taskPick = { ...taskChoice(), after: less ? 'auto' : '' }; renderTaskOpts(); }
    pickButton(); pickMenuRender();
  } else if ('pickAll' in b.dataset) { pickMenu.all = true; pickMenuRender(); const q = $('pick-q'); if (q && !chatTouch()) q.focus(); }
  else if ('pickKey' in b.dataset) { pickClose(false); location.hash = '#/settings'; setTimeout(() => { const a = document.querySelector('#set-nav a[data-sec=keys]'); if (a) a.click(); }, 300); }
  else if ('pickGo' in b.dataset) {
    const { task, pick, seen } = pickMenu, body = { ...pickBody(pick), planner: pickBody(pick).planner || pick.planner, seen };
    pickClose(); planAfter = { task: '', v: '' };
    try { await post(`/api/tasks/${task}/replan`, body); toast('Planning again'); await refresh(); } catch (err) { toast(err.message); }
  }
});
// Pressing elsewhere closes it. The press is looked at first: a click inside may have redrawn what was pressed.
document.addEventListener('pointerdown', (e) => { if (pickMenu && !e.target.closest('#pick-menu') && !(e.target.closest('#pick-btn') && pickMenu.from === $('pick-btn'))) pickClose(false); });
window.addEventListener('hashchange', () => pickClose(false));
window.addEventListener('resize', pickPlace);

// ---------- the plan card ----------
let planAfter = { task: '', v: '' }; // the choice under "Adjust…" of the plan on the page; a redraw or closing that part keeps it
const planAfterNow = (t) => {
  const v = !planPaid(t) ? '' : planAfter.task === t.id && planAfter.v ? planAfter.v : t.after_plan || 'same';
  return v.startsWith('node:') && state && !nodeById(v.slice(5)) ? 'auto' : v; // that node was removed since
};
const planKeepsPaid = (t) => planAfterNow(t) === 'same';
document.addEventListener('change', (e) => { if (e.target.id === 'ta-after' && taskDetail) { planAfter = { task: taskDetail.id, v: e.target.value }; renderTask(taskDetail); } });
const planPaid = (t) => t.planner === 'claude' || t.planner === 'openrouter';
// Who made this plan, what it cost and who goes on from here.
function planByLine(t, live) {
  const by = t.planned_by || t.planner_label;
  if (!live) return t.planned_by ? `<p class="plan-by">Planned by ${esc(by)}</p>` : '';
  const cost = t.cost_usd > 0 ? ' · ' + usd(t.cost_usd) : '';
  const next = !planPaid(t) ? '' : !planKeepsPaid(t) ? ' Your nodes take over when you approve.' : ' It stays on for the whole task.';
  return `<p class="plan-by">Planned by ${esc(by)}${cost}.${next} <button type="button" class="link-btn" data-act="task-replan-with" aria-haspopup="menu">Plan again with…</button></p>`;
}
// In the plan's adjustments: who does the rest.
function planAfterSelect(t) {
  if (!planPaid(t)) return '';
  const cur = planAfterNow(t);
  const opt = (v, l) => `<option value="${esc(v)}" ${v === cur ? 'selected' : ''}>${esc(l)}</option>`;
  const nodes = state.nodes.filter((n) => 'node:' + n.id === cur || (n.online && n.heartbeat && n.heartbeat.loaded_model));
  return `<label class="chip-input">after the plan <select id="ta-after" aria-label="Who takes over after the plan">${opt('auto', 'Auto (local)')}${nodes.map((n) => opt('node:' + n.id, `${nodeName(n)}${n.heartbeat && n.heartbeat.loaded_model ? ` (${n.heartbeat.loaded_model})` : ''}`)).join('')}${opt('same', `keep ${t.planner_label}`)}</select></label>`;
}
