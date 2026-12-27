'use strict';
// The task controls of the chat's Task mode (options, starters), saved and scheduled tasks. Plain script, no modules: shares globals with app.js and loads after it (see index.html).

// ---------- task options ----------
// Claude and OpenRouter cost money: only for people who may spend it.
const mayPay = () => me.role === 'admin' || !!me.paid;
function plannerOptions(selected) {
  const opts = [], pay = mayPay(), ask = ' (ask an admin for paid models)';
  opts.push(`<option value="auto" ${selected === 'auto' ? 'selected' : ''}>Planner: Auto (local, best ready node)</option>`);
  opts.push(`<option value="auto_api" ${pay ? '' : 'disabled'} ${selected === 'auto_api' ? 'selected' : ''}>Planner: Auto (local + API: nodes first, else Claude or OpenRouter)</option>`);
  opts.push(`<option value="claude" ${state.has_claude_key && pay ? '' : 'disabled'} ${selected === 'claude' ? 'selected' : ''}>Planner: Claude${!pay ? ask : state.has_claude_key ? '' : ' (add an API key in Settings)'}</option>`);
  const orOk = state.has_openrouter_key && state.openrouter_model;
  opts.push(`<option value="openrouter" ${orOk && pay ? '' : 'disabled'} ${selected === 'openrouter' ? 'selected' : ''}>Planner: ${!pay ? 'OpenRouter' + ask : state.has_openrouter_key ? (state.openrouter_model ? esc(state.openrouter_label) : 'OpenRouter (pick a model in Settings)') : 'OpenRouter (add an API key in Settings)'}</option>`);
  for (const n of state.nodes) {
    const hb = n.online && n.heartbeat, model = hb && hb.loaded_model;
    const v = 'node:' + n.id;
    opts.push(`<option value="${v}" ${selected === v ? 'selected' : ''}>Planner: ${esc(nodeName(n))}${model ? ' (' + esc(model) + ')' : ' (no model loaded)'}</option>`);
  }
  return opts.join('');
}
function claudeModelOptions(selected, short) {
  // The list comes from Anthropic through the controller (claude_settings.go); before it is here, only the chosen model is known.
  const list = (settings && settings.claude_models) || (selected ? [{ id: selected, label: selected }] : []);
  const opt = (m) => {
    const price = m.in ? `$${m.in} / $${m.out} per M tokens` : '', note = m.gone ? ' · no longer offered' : m.retires ? ' · retiring' : '';
    return `<option value="${esc(m.id)}" ${m.id === selected ? 'selected' : ''} title="${m.in ? `${m.guess ? 'Price not known yet, counted as ' : ''}$${m.in} in / $${m.out} out per million tokens` : ''}">${esc(short ? m.label.replace(/^Claude /, '') : m.label)}${short || !price ? '' : m.guess ? ` (price not known, counted as ${price})` : ` (${price})`}${note}</option>`;
  };
  const older = list.filter((m) => !m.newest);
  return list.filter((m) => m.newest).map(opt).join('') + (older.length && older.length < list.length ? `<optgroup label="Other models">${older.map(opt).join('')}</optgroup>` : older.map(opt).join(''));
}
const STARTERS = [
  ['Four small text tools', 'Four independent Python command-line tools in separate files: word count, find-duplicate-lines, CSV-to-JSON and JSON-to-CSV. Each is under 60 lines, with its own small unit test.'],
  ['A tiny to-do web app', 'A to-do list app in four small independent parts: a Go REST API with in-memory storage, a plain HTML/JS page that calls it, a Go test file for the handlers, and a short README with curl examples.'],
  ['A unit converter in 4 languages', 'The same small unit converter (length, weight, temperature) written separately in Python, Go, JavaScript and Bash, each as one file under 80 lines with a few built-in test cases.'],
  ['A string utility library', 'A small Python package with four independent modules (slugify, truncate-with-ellipsis, case conversion, simple templating), each with its own pytest file.'],
  ['A log summarizer', 'Four small independent scripts that read a sample nginx access log: top paths, status code counts, top client IPs and requests per hour. Include the sample log and one test per script.'],
  ['A mini static site', 'A tiny static website made of four independent pieces: index.html, about.html, one shared style.css and a small Python script that checks all internal links work.'],
  ['Four classic algorithms', 'Four separate Python files, each with one algorithm and a few tests: binary search, merge sort, Dijkstra on a small graph, and an LRU cache.'],
  ['A habit tracker page', 'A single-page habit tracker split into four files: index.html, style.css, app.js for adding and ticking habits in localStorage, and streak.js for the streak counting with a small Node test.'],
  ['Small data cleaning scripts', 'Four independent Python scripts that each clean one aspect of a messy sample CSV: trim whitespace, normalise dates, remove duplicate rows and flag missing values. Include the sample file and a test each.'],
  ['A flashcard quiz', 'A terminal flashcard quiz in four small parts: a JSON card loader, a quiz loop with random order, a score tracker that saves results, and a sample deck, each with a small test.'],
  ['A simple bank ledger', 'A tiny ledger in Go split into four small files: account type with deposit and withdraw, transaction history, a text report formatter and a small CLI main, with one test file for the first three.'],
  ['A markdown note toolkit', 'Four independent Python scripts working on a folder of markdown notes: list all headings, find broken links, count words per note and build a table of contents file. Include three sample notes and a test each.'],
];
// Task mode of the chat shows a random few of these in the empty chat, the same few until the page is reloaded.
const STARTERS_SHOWN = 3;
let ntInit = false;
let ntFiles = [];
let ntOrder = null;
function startersHTML() {
  if (!ntOrder) {
    ntOrder = STARTERS.map((_, i) => i);
    for (let i = ntOrder.length - 1; i > 0; i--) { const j = Math.floor(Math.random() * (i + 1)); [ntOrder[i], ntOrder[j]] = [ntOrder[j], ntOrder[i]]; }
  }
  return `<div class="starters" id="nt-starters">${ntOrder.slice(0, STARTERS_SHOWN).map((i) => `<button class="starter" data-act="starter" data-i="${i}"><b>${esc(STARTERS[i][0])}</b><span>${esc(STARTERS[i][1])}</span></button>`).join('')}</div><div id="nt-saved"></div>`;
}
// The task controls under the chat box (Task mode): fills the planner, project and label choices from the cluster.
function renderTaskOpts() {
  const df = $('nt-fix').options[0], dt = $('nt-testmin').options[0];
  if (state.default_fix_rounds) df.textContent = `Default (${state.default_fix_rounds})`;
  if (state.default_test_minutes) dt.textContent = `Default (${state.default_test_minutes} min)`;
  if (!ntInit) {
    ntInit = true;
    $('nt-cap').value = state.default_cap_usd || 2;
    if (!settings) api('/api/settings').then((s) => { settings = settings || s; pickButton(); }).catch(() => {}); // the names of the Claude models
  }
  // The project choice is for a new plain chat only: a project's own chat starts its task there, an open chat keeps its place.
  const psel = $('nt-project'), pcur = psel.value;
  setHTML(psel, `<option value="" ${pcur === '' ? 'selected' : ''}>Project: none</option>` + projects.map((p) => `<option value="${p.id}" ${p.id === pcur ? 'selected' : ''}>Project: ${esc(p.name)}</option>`).join(''));
  psel.classList.toggle('hidden', !!chatProject || !!chatCur);
  const labels = state.labels || [], lcur = $('nt-label').value;
  setHTML('nt-label', `<option value="">any</option>` + labels.map((l) => `<option value="${esc(l)}" ${l === lcur ? 'selected' : ''}>labelled ${esc(l)}</option>`).join(''));
  $('nt-label-wrap').classList.toggle('hidden', !labels.length);
  $('nt-cap-wrap').classList.toggle('hidden', !pickPaid(taskChoice().planner));
  pickButton();
  renderOptLine();
}
// One line that says what "Start task" will use; the controls sit behind "Change options".
function renderOptLine() {
  const parts = [];
  if (pickPaid(taskChoice().planner)) parts.push('cap $' + ($('nt-cap').value || 0));
  parts.push($('nt-review').checked ? 'peer review on' : 'peer review off');
  if ($('nt-mockup').checked) parts.push('mockups first');
  if ($('nt-testfirst').checked) parts.push('tests first');
  if (+$('nt-fix').value) parts.push(`${$('nt-fix').value} fix round${$('nt-fix').value === '1' ? '' : 's'}`);
  if (+$('nt-testmin').value) parts.push(`tests up to ${$('nt-testmin').value} min`);
  if ($('nt-label').value) parts.push(`only nodes labelled ${$('nt-label').value}`);
  setHTML('nt-optline', esc(parts.join(' · ')));
}
$('nt-opt-toggle').addEventListener('click', () => {
  const box = $('nt-opts'), show = box.classList.contains('hidden');
  box.classList.toggle('hidden', !show);
  $('nt-opt-toggle').setAttribute('aria-expanded', show);
  $('nt-opt-toggle').textContent = show ? 'Hide options' : 'Change options';
});
['nt-cap', 'nt-review', 'nt-mockup', 'nt-testfirst', 'nt-fix', 'nt-testmin', 'nt-label'].forEach((id) => $(id).addEventListener('change', renderOptLine));
$('nt-cap').addEventListener('input', renderOptLine);
$('nt-project').addEventListener('change', renderTaskOpts); // a project can have its own planner
$('nt-files').addEventListener('change', () => {
  ntFiles = Array.from($('nt-files').files);
  $('nt-attach-n').textContent = ntFiles.length ? `${ntFiles.length} file${ntFiles.length === 1 ? '' : 's'}` : 'Attach';
  $('nt-attach-chip').classList.toggle('hidden', !ntFiles.length); // the + menu attaches; the chip only shows what is attached
});
// The request the Task choice sends: the text plus every option in the controls.
function taskBody(text) {
  return { prompt: text, ...pickBody(), cap_usd: parseFloat($('nt-cap').value) || 0, review: $('nt-review').checked, mockup: $('nt-mockup').checked, test_first: $('nt-testfirst').checked, fix_rounds: +$('nt-fix').value, test_minutes: +$('nt-testmin').value, project: chatProject || (chatCur ? '' : $('nt-project').value), node_label: $('nt-label').value, images: chatImg.payload() };
}
// The documents under the chat box (attached, dropped or pasted there, in Ask or in Task mode) as files for the task.
function chatDocFiles() {
  return chatImg.docs().map((d) => new File([Uint8Array.from(atob(d.data.slice(d.data.indexOf(',') + 1)), (c) => c.charCodeAt(0))], d.name));
}
// POST the request: plain JSON, or multipart when files are attached (the same two shapes POST /api/tasks reads).
async function taskPost(url, body, id = onceId()) {
  $('nt-err').classList.add('hidden');
  let r;
  const files = ntFiles.concat(chatDocFiles()), nt = ntFiles, sent = chatImg.mark();
  const size = files.reduce((n, f) => n + f.size, 0);
  if (size > 50 * 1024 ** 2) throw new Error(`The attached files are ${bytes(size)} together, and a task takes at most 50 MB. Put big files in the project's Artifacts instead.`);
  if (files.length) {
    const fd = new FormData();
    fd.append('payload', JSON.stringify(body));
    files.forEach((f) => fd.append('files', f, f.name));
    const resp = await send(url, { method: 'POST', body: fd, headers: { 'Idempotency-Key': id } });
    r = await resp.json().catch(() => ({}));
    if (!resp.ok) throw new Error(failText(resp, r));
  } else r = await postOnce(url, body, id);
  taskPick = null; pickButton(); // the next task starts from the default, never from a paid model left on
  // Only what was sent goes: files added while the answer was on its way, perhaps in another chat, stay.
  if (ntFiles === nt) { ntFiles = []; $('nt-files').value = ''; $('nt-attach-n').textContent = 'Attach'; $('nt-attach-chip').classList.add('hidden'); }
  chatImg.drop(sent);
  return r;
}
function taskErr(e) { $('nt-err').textContent = e.message; $('nt-err').classList.remove('hidden'); }

// ---------- saved tasks and schedules (templates.go) ----------
const DAYS = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];
const DAYS_LONG = ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday'];
function schedText(t) {
  const s = t.schedule;
  if (!s) return '';
  if (s.every === 'hours') return (s.hours === 1 ? 'Every hour' : `Every ${s.hours} hours`) + ` from ${s.at}`;
  if (s.every === 'monthly') return `Monthly on day ${s.day} at ${s.at}`;
  if (s.every === 'days') {
    const d = (s.days || []).slice().sort((a, b) => ((a + 6) % 7) - ((b + 6) % 7));
    const txt = d.join() === '1,2,3,4,5' ? 'Weekdays' : d.join() === '6,0' ? 'Weekends' : d.map((x) => DAYS[x]).join(', ');
    return `${txt} at ${s.at}`;
  }
  return (s.every === 'weekly' ? `Every ${DAYS_LONG[s.weekday || 0]}` : 'Every day') + ` at ${s.at}`;
}
// nextRunText: the weekday is enough within a week; further out (monthly) the date is shown too.
function nextRunText(iso) {
  const d = new Date(iso);
  const far = d - srvNow() > 6 * 86400e3;
  return d.toLocaleString([], far ? { weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' } : { weekday: 'short', hour: '2-digit', minute: '2-digit' });
}
function renderSaved() {
  const list = state.templates || [];
  if (!list.length) { setHTML('nt-saved', ''); return; }
  setHTML('nt-saved', `<div class="section-head"><h2>Saved tasks</h2><span class="spacer"></span><a class="link-btn" href="#/scheduled">Scheduled page →</a></div><div class="card saved-list">${list.map((t) => {
    const last = t.last_task ? ` · last run <a href="#/tasks/${esc(t.last_task)}">${ago(t.last_run)}</a>${t.last_status ? ' ' + pill(t.last_status) : ''}` : '';
    const sched = t.schedule ? `<span class="pill st-ready">${esc(schedText(t))}</span> ` : '';
    return `<div class="rowline"><span class="nv-min nv-grow"><b>${esc(t.name)}</b> ${sched}<span class="sub">${t.request.project ? esc((projects.find((p) => p.id === t.request.project) || {}).name || 'project') + ' · ' : ''}${t.request.node_label ? 'nodes labelled ' + esc(t.request.node_label) + ' · ' : ''}${t.next_run ? 'next ' + nextRunText(t.next_run) : 'not scheduled'}${last}</span>${t.last_note ? `<div class="sub warn-text">${esc(t.last_note)}</div>` : ''}</span>
      <button class="small" data-act="tpl-use" data-id="${esc(t.id)}" title="Put the request in the chat box to change it first">Edit first</button><button class="small" data-act="tpl-sched" data-id="${esc(t.id)}">Schedule…</button><button class="small primary" data-act="tpl-run" data-id="${esc(t.id)}">Run now</button><button class="small danger" data-act="tpl-del" data-id="${esc(t.id)}" aria-label="Delete saved task">×</button></div>`;
  }).join('')}</div>`);
}
$('nt-save-tpl').onclick = async () => {
  const prompt0 = $('chat-text').value.trim();
  if (!prompt0) { $('chat-text').focus(); toast('Write the request first'); return; }
  const name = await askText('Name for this saved task', cut(prompt0.split('\n')[0], 60, ''));
  if (name === null) return;
  const request = taskBody(prompt0); delete request.images;
  try { await post('/api/templates', { name, request }); toast(ntFiles.length || chatImg.payload().length || chatImg.docs().length ? 'Saved (attachments and images are not kept)' : 'Saved under Saved tasks'); refresh(); } catch (e) { toast(e.message); }
};
let schedTpl = null;
function openSched(id) {
  const t = (state.templates || []).find((x) => x.id === id);
  if (!t) return;
  schedTpl = { ...t }; // one of its own for each opening, so a late answer knows its dialog
  const s = schedTpl.schedule || {};
  $('sched-name').textContent = schedTpl.name;
  $('sched-every').value = s.every || ''; $('sched-day').value = s.every === 'weekly' ? String(s.weekday || 0) : '1'; // Sunday is 0 and is left out of the JSON
  $('sched-at').value = s.at || '02:00';
  $('sched-hours').value = String(s.hours || 6); $('sched-mday').value = String(s.day || 1);
  const days = s.days || [1, 2, 3, 4, 5];
  document.querySelectorAll('#sched-days-wrap input').forEach((c) => { c.checked = days.includes(+c.value); });
  $('sched-err').classList.add('hidden');
  schedShow(); openModal('modal-sched');
}
function schedValue() {
  return { every: $('sched-every').value, at: $('sched-at').value, weekday: +$('sched-day').value, hours: +$('sched-hours').value, day: +$('sched-mday').value,
    days: [...document.querySelectorAll('#sched-days-wrap input:checked')].map((c) => +c.value) };
}
function schedShow() {
  const e = $('sched-every').value;
  $('sched-day-wrap').classList.toggle('hidden', e !== 'weekly');
  $('sched-hours-wrap').classList.toggle('hidden', e !== 'hours');
  $('sched-mday-wrap').classList.toggle('hidden', e !== 'monthly');
  $('sched-days-wrap').classList.toggle('hidden', e !== 'days');
  $('sched-at-label').textContent = e === 'hours' ? 'starting at' : 'at';
  const v = schedValue();
  let p = e ? schedText({ schedule: v }) + ' (controller time).' : 'Not scheduled.';
  if (e === 'monthly' && v.day > 28) p += ' In shorter months it runs on the last day.';
  $('sched-preview').textContent = p;
}
['sched-every', 'sched-hours', 'sched-day', 'sched-mday', 'sched-at'].forEach((id) => $(id).addEventListener('input', schedShow));
$('sched-every').addEventListener('change', schedShow);
$('sched-days-wrap').addEventListener('change', schedShow);
$('sched-go').onclick = async () => {
  const every = $('sched-every').value, mine = schedTpl, here = () => schedTpl === mine && dialogOpen('modal-sched');
  try {
    await post(`/api/templates/${mine.id}`, { schedule: schedValue() });
    if (here()) closeModal('modal-sched');
    toast(every ? 'Scheduled' : 'Schedule removed'); refresh();
  } catch (e) { if (!here()) { toast(`${mine.name}: ${e.message}`, 5000); return; } $('sched-err').textContent = e.message; $('sched-err').classList.remove('hidden'); }
};
async function templateAction(act, id) {
  const t = (state.templates || []).find((x) => x.id === id);
  if (!t) return;
  if (act === 'tpl-run') { const r = await post(`/api/templates/${id}/run`, {}); location.hash = '#/tasks/' + r.id; refresh(); }
  else if (act === 'tpl-sched') openSched(id);
  else if (act === 'tpl-del') { if (await askConfirm(`Delete the saved task "${t.name}"${t.schedule ? ' and its schedule' : ''}?`)) { await api('/api/templates/' + id, { method: 'DELETE' }); toast('Deleted'); refresh(); } }
  else if (act === 'tpl-use') openTaskForm(t.request);
}

// openTaskForm opens Task mode in a chat (a new plain chat, or the project's own page when q.project is set) and
// puts a whole request in it: the text and every option (a saved task, a duplicated task, "Make this a task").
// A planner, project or label that no longer exists falls back to the current choice; `then` gets what was not kept.
function openTaskForm(q, then) {
  q = q || {};
  const dest = q.project && projects.some((p) => p.id === q.project) ? '#/projects/' + q.project : '#/chat';
  const until = Date.now() + 5000;
  const fill = async () => {
    // A project's page opens its conversation once the list has arrived, and that puts the switch back to Ask.
    if (dest !== '#/chat' && location.hash === dest && chatProject !== q.project && Date.now() < until) { setTimeout(fill, 50); return; }
    if (page === 'chat' && !chatProject && chatCur) chatNew(); // a fresh plain chat; a project page keeps its conversation
    const typed = $('chat-text').value.trim();
    if (q.prompt && typed && typed !== q.prompt.trim() && !await askConfirm('Replace what is typed in the chat box? The request of this task takes its place.', { ok: 'Replace' })) return;
    if (!there()) return;
    pjModeSet('task', true);
    const missed = ntFill(q);
    if (then) then(missed);
  };
  // Leaving a page with unsaved changes asks first: the form waits for the answer, and is left alone when they stay.
  const there = () => location.hash === dest && (dest === '#/chat' ? page === 'chat' && !pageArg : page === 'project' && pageArg === q.project);
  let last = 0;
  const wait = () => {
    if (!$('modal-leave').classList.contains('hidden')) last = Date.now() + 1500;
    else if (there()) { fill(); return; }
    else if (!last) last = Date.now() + 1500;
    if (Date.now() < last) setTimeout(wait, 50);
  };
  if (location.hash === dest) setTimeout(wait, 0);
  else { window.addEventListener('hashchange', () => setTimeout(wait, 80), { once: true }); location.hash = dest; }
}
function ntFill(q) {
  renderTaskOpts();
  const has = (id, v) => v && [...$(id).options].some((o) => o.value === v);
  const missed = [];
  const box = $('chat-text'); if (q.prompt) box.value = q.prompt; box.style.height = 'auto'; box.style.height = Math.min(box.scrollHeight, window.innerHeight * 0.4) + 'px';
  taskPick = null;
  if (q.planner) {
    const p = q.planner, ok = p === 'auto' || (p.startsWith('node:') ? !!nodeById(p.slice(5)) : !paidOff() && (p === 'auto_api' || (p === 'claude' ? state.has_claude_key : orReady())));
    if (ok) taskPick = { planner: p, model: q.claude_model || '', after: q.after_plan || '' }; else missed.push('planner');
  }
  if (!chatProject && !chatCur) { if (q.project && has('nt-project', q.project)) $('nt-project').value = q.project; else { $('nt-project').value = ''; if (q.project) missed.push('project'); } }
  $('nt-review').checked = q.review !== false; $('nt-mockup').checked = !!q.mockup; $('nt-testfirst').checked = !!q.test_first;
  $('nt-fix').value = String(q.fix_rounds || 0); $('nt-testmin').value = String(q.test_minutes || 0);
  if (q.cap_usd) $('nt-cap').value = q.cap_usd;
  if (!q.node_label || has('nt-label', q.node_label)) $('nt-label').value = q.node_label || ''; else missed.push('node label');
  renderTaskOpts(); box.focus();
  return missed;
}
