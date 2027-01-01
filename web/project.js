'use strict';
// ---------- projects ----------
// #/projects lists the projects as cards. #/projects/<id> is one project: in the middle the
// same conversation view as the Chat page (chat.js, moved in by pjPlaceChat) with the
// project's planner as its default model and an Ask | Task | Research switch, and the
// Threads panel on the right (artifacts, the project's conversations, then its tasks grouped
// as Needs you, Working, Idle and Resolved). #/projects/<id>/chats/<chat> opens one
// conversation (#/projects/<id> the most recent). Files and settings open as dialogs.

let pjData = null, pjDataFor = '', pjFetchedAt = 0, pjFetching = false;
let pjAgain = false, pjConvsAgain = false; // asked for while an answer was on its way, which may be from before the change: it is read once more
const pjWide = () => matchMedia('(min-width: 900px)').matches;
function pjPanelPref() { try { const v = localStorage.getItem('pj-panel'); return v === null ? null : v === '1'; } catch (e) { return null; } }
let pjPanelOpen = pjPanelPref() ?? pjWide();
// Without a saved choice the panel opens only once the project has tasks; an empty one is just empty headings.
const pjPanelDefault = (id) => pjWide() && (projectTasks(id).length > 0 || (pjConvsFor === id && pjConvs.some(pjIsThread)));
// Whether this visit has seen a thread: the panel opens with the first one, however the news of it comes (the task
// list, the chat list, or the task list of a reload), and not again after ✕.
let pjHadThreads = false;

// 
const projectById = (id) => (projects || []).find((p) => p.id === id);
const projectTasks = (id) => (tasks || []).filter((t) => t.project_id === id);
const RESTING = ['done', 'failed', 'cancelled'];
const canResolve = (t) => RESTING.includes(t.status) && !t.needs_you;

// projectGroup puts a task in one of the four Threads sections.
function projectGroup(t) {
  if (t.status === 'interrupted' && t.project_paused) return 'paused';
  if (t.needs_you) return 'waiting';
  if (ACTIVE.includes(t.status) || resuming(t)) return 'working';
  return t.resolved ? 'resolved' : 'idle';
}
// What a project's card counts: what its Threads pane lists. The controller counts the threads; the tasks that
// belong to none of them are added here.
function projectCounts(id) {
  const n = (projectById(id) || {}).threads || {}, ids = new Set(n.ids || []);
  const c = { paused: 0, waiting: n.waiting || 0, working: n.working || 0, idle: n.idle || 0, resolved: n.resolved || 0 };
  projectTasks(id).filter((t) => !ids.has(t.chat_id)).forEach((t) => { c[projectGroup(t)]++; });
  return c;
}

// Clusters of many projects get a filter row (like the Nodes page); a few projects need none.
const PJ_FILTER_MIN = 6;
let pjListQ = '', pjListChip = 'all';
$('pj-q').oninput = (e) => { pjListQ = e.target.value; renderProjects(); };
$('projects-filter').onclick = (e) => {
  const b = e.target.closest('[data-pjchip]'); if (!b) return;
  pjListChip = b.dataset.pjchip;
  document.querySelectorAll('#projects-filter [data-pjchip]').forEach((x) => x.classList.toggle('on', x === b));
  renderProjects();
};
function renderProjects() {
  if (page === 'project') { renderProjectPage(); return; }
  const all = projects || [];
  $('projects-filter').classList.toggle('hidden', all.length < PJ_FILTER_MIN);
  const pq = fold(pjListQ.trim()), shownP = all.length < PJ_FILTER_MIN ? all : all.filter((p) => (!pq || fold(p.name).includes(pq)) && (pjListChip === 'all' || projectCounts(p.id)[pjListChip] > 0));
  const cards = shownP.map((p) => {
    const c = projectCounts(p.id);
    const ts = projectTasks(p.id), last = ts.reduce((m, t) => (new Date(t.updated) > new Date(m) ? t.updated : m), (p.threads && p.threads.active) || 0);
    const pills = [c.waiting ? `<span class="pill pj-needs">${c.waiting} need${c.waiting === 1 ? 's' : ''} you</span>` : '', c.working ? `<span class="pill pj-work">${c.working} working</span>` : '',
      c.idle ? `<span class="pill">${c.idle} idle</span>` : '', c.resolved ? `<span class="pill">${c.resolved} resolved</span>` : ''].join('');
    return `<div class="pj-card-wrap ${ctxProjId === p.id ? 'menu-open' : ''}" data-proj="${esc(p.id)}"><a class="pj-card pj-card-link" href="#/projects/${esc(p.id)}" aria-keyshortcuts="Shift+F10 F2 Delete"><span class="pj-card-name" dir="auto">${p.pinned ? '<span class="pin-mark" aria-label="Pinned"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-pin"/></svg></span>' : ''}▤ ${esc(p.name)}</span>
      <span class="pj-card-sub">${p.files} file${p.files === 1 ? '' : 's'} · ${p.git_url ? 'git → ' + esc(pjGitTo(p)) : 'plain folder'}${p.tasks ? ` · ${p.tasks} task${p.tasks === 1 ? '' : 's'}` : ''}${last ? ' · active ' + ago(last) : ''}${pjIsOwner(p) ? (p.shared_with ? ' · <svg class="gly" aria-hidden="true" focusable="false"><use href="#i-users"/></svg> shared with ' + p.shared_with : '') : ' · <svg class="gly" aria-hidden="true" focusable="false"><use href="#i-users"/></svg> shared by ' + esc(p.shared_by || 'the owner')}</span>
      <span class="pj-card-pills">${p.paused_at ? '<span class="pill">⏸ Paused</span>' : ''}${pills}</span></a>
      <button class="side-task-more pj-card-more" data-proj-menu="${esc(p.id)}" aria-haspopup="menu" aria-expanded="${ctxProjId === p.id}" aria-label="Actions for ${esc(p.name)}" title="Actions">⋯</button></div>`;
  }).join('');
  setHTML('projects-list', `<div class="pj-cards">${cards}${all.length && !shownP.length ? '<p class="hint">No projects match.</p>' : ''}${(projects || []).length ? '' : `<button class="pj-card pj-card-new" data-act="proj-new">＋ New project<span class="pj-card-sub">An empty folder, or a clone of a git repository</span></button>`}</div>`); // the header button covers it once there are cards
}

// ---------- sharing (projectshare.go) ----------
const pjIsOwner = (p) => !p.role || p.role === 'owner';
const pjCanEdit = (p) => pjIsOwner(p) || p.role === 'edit';
async function openPjShare(id) {
  const p = projectById(id); if (!p || !pjIsOwner(p)) return;
  let rows, names;
  try { [rows, names] = await Promise.all([api(`/api/projects/${encodeURIComponent(id)}/share`), api('/api/users/names')]); } catch (e) { toast(e.message, 4000); return; }
  const left = names.filter((n) => !rows.some((r) => r.user_id === n.id));
  const roleSel = (cur, attr) => `<select ${attr} aria-label="Access"><option value="use" ${cur === 'use' ? 'selected' : ''}>Can use</option><option value="edit" ${cur === 'edit' ? 'selected' : ''}>Can edit</option></select>`;
  setHTML('pj-share-body', `<p class="hint">People you share with can chat and run tasks in <b>${esc(p.name)}</b> with its files and instructions. Their chats and tasks stay their own. They can read every file in the project.</p>
    ${left.length ? `<div class="share-add"><select id="pj-share-who" aria-label="Add a person"><option value="">Add a person…</option>${left.map((n) => `<option value="${esc(n.id)}">${esc(n.name)}</option>`).join('')}</select>${roleSel('use', 'id="pj-share-role"')}<button class="primary" id="pj-share-add">Add</button></div>` : '<p class="hint">Everyone on this controller already has access, or there is nobody else yet (add people under Users).</p>'}
    <div class="share-row"><span class="grow"><b>${esc(me.name || 'You')}</b> <span class="muted">· you</span></span><span class="muted">Owner</span></div>
    ${rows.map((r) => `<div class="share-row"><span class="grow"><b>${esc(r.name)}</b> <span class="muted">· added ${ago(r.added)}</span></span>${roleSel(r.role, `data-share-role="${esc(r.user_id)}"`)}<button class="small danger" data-share-rm="${esc(r.user_id)}">Remove</button></div>`).join('')}
    <p class="hint share-note"><b>Can use:</b> chat, run tasks, read and download files. <b>Can edit:</b> also change instructions and settings, and write files. Only you can rename, delete, share or change git, and manage the searchable files. Tasks of other people never push to git. Deleting the project deletes everyone's conversations in it.</p>
    <div class="modal-foot"><span class="spacer"></span><button class="primary" id="pj-share-done">Done</button></div>`);
  const again = () => { closeModal('modal-pj-share'); return refresh().then(() => openPjShare(id)); };
  const b = $('pj-share-body');
  if ($('pj-share-add')) $('pj-share-add').onclick = async () => {
    if (!$('pj-share-who').value) { toast('Pick a person'); return; }
    try { await post(`/api/projects/${encodeURIComponent(id)}/share`, { user_id: $('pj-share-who').value, role: $('pj-share-role').value }); await again(); } catch (e) { toast(e.message, 4000); }
  };
  b.querySelectorAll('[data-share-role]').forEach((s) => { s.onchange = async () => { try { await post(`/api/projects/${encodeURIComponent(id)}/share`, { user_id: s.dataset.shareRole, role: s.value }); toast('Saved'); [...s.options].forEach((o) => { o.defaultSelected = o.value === s.value; }); } catch (e) { toast(e.message, 4000); const was = [...s.options].find((o) => o.defaultSelected); if (was) s.value = was.value; } }; });
  b.querySelectorAll('[data-share-rm]').forEach((x) => { x.onclick = async () => { try { await api(`/api/projects/${encodeURIComponent(id)}/share/${encodeURIComponent(x.dataset.shareRm)}`, { method: 'DELETE' }); await again(); } catch (e) { toast(e.message, 4000); } }; });
  $('pj-share-done').onclick = () => closeModal('modal-pj-share');
  openModal('modal-pj-share');
}

// ---------- one project ----------
async function pjFetch(force) {
  const id = pageArg;
  if (pjFetching && force) pjAgain = true;
  if (!id || pjFetching || (!force && pjDataFor === id && Date.now() - pjFetchedAt < 3000)) return;
  pjFetching = true;
  try {
    const d = await api(`/api/projects/${encodeURIComponent(id)}/overview`);
    if (pageArg === id) { pjData = d; pjDataFor = id; pjFetchedAt = Date.now(); renderProjectPage(); }
  } catch (e) { if (pageArg === id) { if (pjDataFor !== id) pjData = null; pjDataFor = id; pjFetchedAt = Date.now(); renderProjectPage(); } } // what was read before stays on screen
  pjFetching = false;
  const again = pjAgain; pjAgain = false;
  if (page === 'project' && pageArg && (again || pageArg !== id)) { pjFetch(true); return; } // another project was opened meanwhile, or something changed
  pjConvsFetch();
}
let pjRouteFor = ''; // the project the page was last routed to; '' after leaving the page
function projectRoute() {
  const fresh = pjRouteFor !== pageArg; // a fresh visit; opening or closing a task in the pane keeps the composer, the conversation and the panel
  if (pjDataFor !== pageArg) { pjData = null; pjCtx.mem = pjCtx.stash = null; }
  if (fresh) {
    chatReset(); chatWant = ''; BoxKeep.park(pageArg); // until the list says which conversation it is, the box belongs to none
    if (typeof chatImg !== 'undefined') chatImg.clear();
    pjQuery = ''; pjView = ''; $('pj-find-in').value = '';
    pjConvs = []; pjConvsFor = ''; pjConvSel = ''; chatProject = ''; // the conversation view is opened again for this project
    pjPanelOpen = pjPanelPref() ?? pjPanelDefault(pageArg);
    pjHadThreads = false;
    if (!pjWide()) pjPanelOpen = false; // the phone opens the panel by hand, as a sheet
  }
  if (paneChat) pjConvSel = paneChat;
  pjRouteFor = pageArg;
  if (paneTask || paneChatSide || paneRes !== null) pjPanelOpen = true;
  pjPlaceChat();
  renderProjectPage();
  pjFetch(true);
  if (chatCur && chatShows(chatCur.id)) chatStream(chatCur.id); // route() closed the live stream
}

// ---------- the conversation in the middle ----------
// The Chat page's view (#chat-main) is moved into the project page while it shows a project, and back
// to the Chat page afterwards, so one set of code (chat.js) serves both; route() calls this.
const pjChatMain = document.getElementById('chat-main');
const pjChatHome = { parent: pjChatMain.parentElement, next: pjChatMain.nextElementSibling };
function pjPlaceChat() {
  const host = $('pj-conv'); // the project chat stays here; a thread in the pane is shown in a frame (pjFrame)
  const inProj = pjChatMain.parentElement === $('pj-conv') || pjChatMain.parentElement === $('pj-panel');
  if (page === 'project') { if (pjChatMain.parentElement !== host) host.append(pjChatMain); }
  else if (inProj) {
    pjChatHome.parent.insertBefore(pjChatMain, pjChatHome.next);
    if (page !== 'chat') chatProject = '';
  }
}
let pjConvs = [], pjConvsFor = '', pjConvSel = '', pjConvAll = false, pjConvsFetching = false, pjCardsSig = '';
async function pjConvsFetch() {
  const id = pageArg;
  if (pjConvsFetching) pjConvsAgain = true;
  if (page !== 'project' || !id || pjConvsFetching) return;
  pjConvsFetching = true;
  try {
    const list = await api('/api/chats?project=' + encodeURIComponent(id));
    if (page === 'project' && pageArg === id) { pjConvs = list; pjConvsFor = id; pjConvSync(); renderProjectPage(); }
  } catch (e) { /* offline: the list stays as it was */ }
  pjConvsFetching = false;
  const again = pjConvsAgain; pjConvsAgain = false;
  if (page === 'project' && pageArg && (again || pageArg !== id)) pjConvsFetch();
}
// Show the selected conversation: the one in the address, else the one used last in this visit, else the most recent.
function pjConvSync() {
  if (page !== 'project' || pjConvsFor !== pageArg) return;
  const pid = pageArg;
  const main = pjMainChat();
  const id = pjConvSel === 'new' ? '' : pjConvSel || main || (pjConvs[0] ? pjConvs[0].id : '');
  if (chatProject === pid && chatWant === id) return;
  chatOpenProject(pid, id);
}
// chat.js tells the project page when the conversation it shows was (re)loaded: keep the list's title and count current.
function pjConvChanged(c) {
  const row = pjConvs.find((x) => x.id === c.id);
  if (row) { row.title = c.title; row.messages = (c.messages || []).length; row.busy = c.busy; renderProjectPage(); }
}
// The project chat: the conversation in the middle of the page. Its answers can start threads, the other
// conversations of the project, which open in the pane (project_threads.go).
function pjMainChat() {
  const r = pjConvsFor === pageArg && pjConvs.find((c) => c.main);
  return r ? r.id : '';
}
const pjIsThread = (c) => !!c && !c.main && c.id !== pjMainChat();
const pjConvHref = (c) => (pjIsThread(c) && pjWide() ? `#/projects/${c.project_id || pageArg}/pane/${c.id}` : `#/projects/${c.project_id || pageArg}/chats/${c.id}`);
const chatHref = (c) => (c.project_id ? `#/projects/${c.project_id}/chats/${c.id}` : '#/chat/' + c.id);
function pjPlannerName(p) {
  const v = (p && p.planner) || '';
  if (v === 'claude') return 'Claude';
  if (v === 'openrouter') return (state && state.openrouter_label) || 'OpenRouter';
  if (v.startsWith('node:')) { const n = nodeById(v.slice(5)); return n ? nodeName(n) : ''; }
  return v === 'auto' || v === 'auto_api' ? 'Auto' : '';
}
function pjPlannerLabel() { const n = pjPlannerName(projectById(chatProject)); return 'Project planner' + (n ? ` (${n})` : ''); }
// The empty conversation: a quiet greeting and up to three starters. A starter fills the message box (it never sends), so it can be edited first.
// The same three stay above the message box of the project chat while it is empty (pjStartersRow), so they are always one click away.
const PJ_STARTERS = [
  { mode: 'ask', icon: '↺', label: 'Pick up recent work', text: 'Look at this project\'s recent threads, tasks and files and tell me where things stand and what to pick up next.' },
  { mode: 'ask', icon: '☰', label: 'Make a plan', text: 'Make a step-by-step plan for what to do next in this project. Ask me first about anything that is unclear.' },
  { act: 'context', icon: '＋', label: 'Add context' },
];
function pjEmptyHead() {
  const p = chatProject && projectById(chatProject);
  if (!p) return '';
  const chips = PJ_STARTERS.map((s, i) => `<button type="button" class="pj-starter" data-starter="${i}"><span aria-hidden="true">${s.icon}</span> ${esc(s.label)}</button>`).join('');
  const who = me && me.name && me.name !== 'admin' ? `Hi ${esc(me.name)}, here` : 'Here';
  return `<div class="pj-empty"><p class="pj-greet">${who} are a few ways to begin on <bdi>${esc(cut(p.name, 60))}</bdi>.</p><div class="pj-starters">${chips}</div></div>`;
}
// The quiet row above the message box of the project chat once it has messages: shown while the box is empty and nothing is being answered.
function pjStartersRow() {
  const el = $('pj-starts'); if (!el) return;
  const top = document.querySelector('.chat-top');
  const show = !!chatProject && !EMBED && page === 'project' && top && top.classList.contains('is-main') && chatCur && (chatCur.messages || []).length === 0 && !chatCur.busy && !$('chat-text').value.trim();
  el.classList.toggle('hidden', !show);
  if (show) setHTML(el, PJ_STARTERS.map((s, i) => `<button type="button" class="pj-starter" data-starter="${i}"><span aria-hidden="true">${s.icon}</span> ${esc(s.label)}</button>`).join(''));
}
document.addEventListener('click', (e) => {
  const b = e.target.closest('.pj-starter'); if (!b) return;
  const s = PJ_STARTERS[+b.dataset.starter]; if (!s) return;
  if (s.act === 'context') { pjSetTab('context'); if (!pjPanelOpen || paneTask || paneChatSide || paneRes !== null) { if (paneTask || paneChatSide || paneRes !== null) location.hash = '#/projects/' + pageArg; setPjPanel(true); } return; }
  pjModeSet(s.mode, true);
  const t = $('chat-text'), was = PJ_STARTERS.some((x) => x.text === t.value.trim()) ? '' : t.value.trimEnd(); // what is being written stays
  t.value = was ? was + '\n\n' + s.text : s.text; t.dispatchEvent(new Event('input', { bubbles: true })); t.focus(); t.setSelectionRange(t.value.length, t.value.length);
});

// Ask | Task | Research: what Send does: the switch of a plain chat, the ＋ menu in a project (chatskills.js). Research uses the chat engine's research mode for that message; the model
// box is set to it and put back when the switch goes back to Ask or Task.
let pjMode = 'ask', pjPrevNode = 'planner';
function pjModeSet(mode, quiet) {
  const node = $('chat-node');
  if (mode === 'research' && node.value !== 'research') { pjPrevNode = node.value; node.value = 'research'; }
  else if (mode !== 'research' && node.value === 'research') node.value = [...node.options].some((o) => o.value === pjPrevNode) && pjPrevNode !== 'research' ? pjPrevNode : chatProject ? 'planner' : 'auto';
  pjMode = mode; pjResearchOpt();
  document.querySelectorAll('#pj-mode [data-mode]').forEach((b) => b.setAttribute('aria-pressed', String(b.dataset.mode === mode)));
  $('chat-send').textContent = mode === 'task' ? 'Start task' : mode === 'research' ? 'Research' : 'Send';
  $('chat-taskopts').classList.toggle('hidden', mode !== 'task');
  if (mode === 'task') renderTaskOpts();
  if (typeof skillRender === 'function') skillRender(); // the chip that says so in a project
  pickButton();
  if (!quiet) { if (!chatCur) chatPickRender(); $('chat-text').focus(); }
}
// The Research switch is the way to pick research, so the model box lists it only while it is on.
function pjResearchOpt() {
  const o = [...$('chat-node').options].find((x) => x.value === 'research');
  if (o) o.hidden = pjMode !== 'research';
}
// Picking Research in the model box is the same as the Research switch.
function pjModeFromNode() {
  const r = $('chat-node').value === 'research';
  if (r && pjMode !== 'research') { pjMode = 'research'; pjModeSet('research', true); }
  else if (!r && pjMode === 'research') pjModeSet('ask', true);
}
$('pj-mode').addEventListener('click', (e) => { const b = e.target.closest('[data-mode]'); if (b) pjModeSet(b.dataset.mode); });
// Task: start the message as a task in this project, with the project's settings, and record it in the conversation.
async function pjStartTask(text) {
  if (!text) { $('chat-text').focus(); toast('Write what the task should do first'); return; }
  // A page added from a link is outside text: a chat marks it so, a task has no such mark.
  const linked = chatImg.docs().find((d) => d.web);
  if (linked) { toast(`${linked.name} came from a link, which only Ask can read. Remove it to start the task`, 6000); return; }
  $('chat-send').disabled = true;
  try {
    const body = taskBody(text), sent = $('chat-text').value, proj = chatProject;
    if (chatCur) {
      const id = chatCur.id;
      const r0 = await taskPost(`/api/chats/${encodeURIComponent(id)}/task`, body, sendId($('chat-text'), chatSendMore()));
      toast('Task started');
      chatBoxDone(sent, id, '', proj);
      if (proj && chatShows(id)) pjModeSet('ask', true); // in a project this was for one message
      tasksSeq++; await refresh();
      if (!chatShows(id)) return; // another chat is open now
      await chatLoad(id);
      if (chatShows(id) && !chatProject && r0.task && matchMedia('(min-width: 900px)').matches) location.hash = `#/chat/${id}/tasks/${r0.task}`; // show the plan beside the chat
    } else {
      const r = await taskPost('/api/chats/task', body, sendId($('chat-text'), chatSendMore()));
      toast('Task started');
      chatBoxDone(sent, '', r.chat, proj);
      tasksSeq++; await refresh();
      const pid = proj || body.project;
      if (!chatVisible() || chatWant || chatProject !== proj) { /* something else was opened meanwhile: it stays on screen */ }
      else if (EMBED) { location.replace(`#/projects/${pid}/chats/${r.chat}`); embedTell({ thread: r.chat }); return; } // the page around it names the thread now
      else location.hash = pid ? `#/projects/${pid}/chats/${r.chat}` : '#/chat/' + r.chat + (matchMedia('(min-width: 900px)').matches ? '/tasks/' + r.task : '');
    }
    pjConvsFetch();
  } catch (e) { taskErr(e); toast(e.message, 4000); }
  chatButtons();
}

// One line per task a message started, live, under it: status icon, title, status and the
// button that answers it when it waits on you. The full detail is in the Threads pane.
// A task opens beside its conversation (the route sends one a plain chat started to #/chat/<chat>/tasks/<id>).
const pjTaskHref = (t) => '#/tasks/' + esc(t.id);
// The plan's steps under a task card: waiting, working, done and failed, by title (open while the task works).
const PJ_STEP_ICON = { pending: 'queued', running: 'work', reviewing: 'work', done: 'done', failed: 'failed' };
const PJ_STEPS = 5; // steps shown before "Show more"
function pjSteps(t, f) {
  const st = (f && f.steps) || [];
  if (st.length < 2) return '';
  const done = st.filter((x) => x.status === 'done').length;
  // A long plan starts at the last finished step, so what is being worked on is in sight.
  const from = st.length <= PJ_STEPS ? 0 : Math.max(0, Math.min(st.findIndex((x) => x.status !== 'done') < 0 ? st.length : st.findIndex((x) => x.status !== 'done') - 1, st.length - PJ_STEPS));
  const li = (x) => `<li class="${x.status === 'done' ? 'done' : ''}">${statusIcon(PJ_STEP_ICON[x.status] || 'queued', x.status)}<span dir="auto">${esc(x.title)}</span></li>`;
  const rest = [...st.slice(0, from), ...st.slice(from + PJ_STEPS)];
  if (!WORKING.includes(t.status)) return `<details class="pj-steps"><summary>${done} of ${st.length} steps done</summary><ul>${st.map(li).join('')}</ul></details>`;
  return `<div class="pj-steps live"><ul>${st.slice(from, from + PJ_STEPS).map(li).join('')}</ul>${rest.length ? `<details data-tk="s-${esc(t.id)}" ${chatThinkOpen['s-' + t.id] ? 'open' : ''}><summary>Show ${rest.length} more</summary><ul>${rest.map(li).join('')}</ul></details>` : ''}</div>`;
}
function pjTaskLine(t, f) {
  const tone = taskTone(t);
  const href = pjTaskHref(t);
  const act = t.needs_you ? `<a class="pj-open btn small primary" href="${href}">${t.status === 'awaiting_approval' ? 'Review plan' : t.status === 'awaiting_answers' ? 'Answer' : 'Open'}</a>` : '';
  return `<div class="pj-tline pj-lab dn ${t.resolved ? 'resolved' : ''}"><span class="pj-curve" aria-hidden="true"></span>${statusIcon(taskIconKey(t))}<a class="pj-ttitle" href="${href}">${esc(t.title)}</a>
    <span class="pj-tmeta ${tone === 'needs' ? 'needs' : tone === 'bad' ? 'bad' : ''}">${esc(pjTaskMeta(t, !(WORKING.includes(t.status) && f && (f.subtasks || []).length)))}</span>${WORKING.includes(t.status) ? pjBar(f && (f.subtasks || []).length ? f.subtasks : ['work']) : ''}${act}</div>${pjSteps(t, f)}${pjFileChips(t, f)}`;
}
function pjTaskCards(ids) {
  if (!(ids || []).length) return '';
  const byId = {}; (tasks || []).forEach((t) => { byId[t.id] = t; });
  const feed = {}; ((pjData && pjDataFor === chatProject && pjData.feed) || []).forEach((f) => { feed[f.id] = f; });
  const html = ids.filter((id) => byId[id]).map((id) => pjTaskLine(byId[id], feed[id])).join('');
  return html ? `<div class="pj-cards-under">${html}</div>` : '';
}
// One dot per piece of the work (a thread's tasks, a task's steps, a research's sub-questions), in order: a finished one is
// solid, the one being worked on now breathes, one not started is hollow. Shown while something is still open; at most eight.
function pjBar(states) {
  const st = (states || []).map((s) => (['done', 'succeeded', 'skipped'].includes(s) ? 'done' : ['written', 'reviewing'].includes(s) ? 'chk' : ['work', 'working', 'running', 'fixing', 'testing'].includes(s) ? 'work' : ['failed', 'stopped'].includes(s) ? 'bad' : 'todo'));
  if (!st.length || st.every((s) => s === 'done' || s === 'bad')) return '';
  const done = st.filter((s) => s === 'done').length, tip = `${done} of ${st.length} done`;
  // More than eight would not fit beside a title: one bar that fills by share instead.
  const segs = st.length > 8 ? `<i class="d-share sh${Math.round(10 * done / st.length)}"></i>` : st.map((s) => `<i class="d-${s}"></i>`).join('');
  return `<span class="pj-segs" role="img" aria-label="${tip}" title="${tip}">${segs}</span>`;
}
// The label above an answer that is about something that came back (a task or research Outpost reported on): a curve, the
// state, what it was. It links to the task or the research where the message says which one.
function pjAbout(m, i) {
  const pid = chatProject || pageArg;
  let icon = 'done', text = esc(m.auto), href = '';
  const tk = /^Task (\w+): (.*)$/.exec(m.auto || '');
  if (tk) {
    const id = (/^\[From Outpost, not the owner\] Task ".*" \(([\w-]+)\)/.exec(m.text || '') || [])[1];
    icon = tk[1] === 'finished' ? 'done' : tk[1] === 'stopped' ? 'stopped' : 'failed';
    text = `Task${tk[1] === 'finished' ? '' : ' ' + esc(tk[1])} · ${esc(tk[2])}`;
    if (id && (tasks || []).some((t) => t.id === id)) href = '#/tasks/' + esc(id);
  } else if (m.auto === 'Research finished') {
    const msgs = (chatCur && chatCur.messages) || [];
    let r = null; for (let k = i - 1; k >= 0; k--) if (msgs[k].research) { r = msgs[k]; break; }
    const q = r && r.question;
    text = 'Research' + (q ? ' · ' + esc(q) : '');
    if (r && typeof chatRsPane === 'function' && chatRsPane()) href = chatRsHref(r.id);
  }
  return `<div class="pj-auto pj-lab up"><span class="pj-curve" aria-hidden="true"></span>${statusIcon(icon)}${href ? `<a href="${href}">${text}</a>` : `<span>${text}</span>`}</div>`;
}
// One light line per thread an answer started or sent a message to: its state, its title and moving dots while it works;
// it opens the thread in the pane.
function pjThreadCards(ids, sent) {
  if (!(ids || []).length) return '';
  const html = ids.map((id) => {
    const c = pjConvs.find((x) => x.id === id), g = c ? pjThreadGroup(c) : 'idle';
    const more = g === 'waiting' ? '<span class="pj-tmeta needs">Needs you</span>' : g === 'working' ? '<span class="pj-wdots" role="img" aria-label="Working"><i></i><i></i><i></i></span>' : '';
    return `<div class="pj-tline pj-thline pj-lab dn ${paneChatSide === id ? 'open' : ''}" data-thread="${esc(id)}"><span class="pj-curve" aria-hidden="true"></span>${pjThreadIcon(c)}${(sent || []).includes(id) ? '<span class="pj-tmeta">Sent to</span>' : ''}<a class="pj-ttitle" href="${pjThreadHref(id)}" title="${esc((c && c.line) || 'Open the thread')}">${esc(c ? c.title : 'Thread')}</a>${more}</div>`;
  }).join('');
  return `<div class="pj-cards-under">${html}</div>`;
}
// What the person wrote in a thread, as one light line: the thread answered it there.
function pjHeard(m) {
  const h = m.heard, said = (h.said || []).at(-1) || '';
  return `<div class="chat-answer pj-heard" data-mid="${esc(m.id)}"><span class="pj-curve" aria-hidden="true"></span><span class="pj-heard-t"><span class="muted">You ${h.picked ? 'chose' : 'wrote'} in</span> <a href="${pjThreadHref(h.thread)}">${esc(h.title || 'Thread')}</a><span class="muted">: <q dir="auto">${esc(cut(said, 90))}</q></span>${h.did ? `<span class="pj-heard-d" dir="auto">${esc(h.did)}</span>` : ''}</span></div>`;
}
const pjThreadHref = (id) => (pjWide() ? `#/projects/${esc(chatProject || pageArg)}/pane/${esc(id)}` : `#/projects/${esc(chatProject || pageArg)}/chats/${esc(id)}`);
// Where a thread stands: the controller says it (needs, working, failed, done), with a line about it.
function pjThreadGroup(c) {
  if (c.busy || c.state === 'working') return 'working';
  return c.resolved ? 'resolved' : c.state === 'needs' ? 'waiting' : c.state === 'paused' ? 'paused' : 'idle';
}
function pjThreadIcon(c) {
  const g = c ? pjThreadGroup(c) : 'idle';
  return g === 'working' ? statusIcon('work', 'Working') : g === 'waiting' ? statusIcon('needs', 'Needs you') : g === 'paused' ? statusIcon('paused', 'Paused') : c && c.state === 'failed' && g !== 'resolved' ? statusIcon('failed', 'Failed') : statusIcon('done', 'Done');
}
// The grouped status list Outpost posts when threads and tasks the project chat started have settled
// (project_status_post.go): a summary line, then Needs you, Failed, Done and Still working, one line each
// with a link to the thread or task and chips for its pull requests. It is a snapshot of when it was posted.
const PJ_ST_GROUPS = [['needs', 'Needs you', 'needs'], ['answered', 'Answered', 'done'], ['failed', 'Failed', 'failed'], ['done', 'Done', 'done'], ['working', 'Still working', 'work']];
function pjPRChip(u) {
  if (!/^https:\/\//.test(u || '')) return '';
  const n = /\/(pulls?|merge_requests)\/(\d+)/.exec(u);
  const label = n ? `${n[1] === 'merge_requests' ? 'MR' : 'PR'} ${n[2]}` : 'Pull request';
  return `<a class="pj-pr" href="${esc(u)}" target="_blank" rel="noopener" title="${esc(u)}"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-branch"/></svg>${esc(label)}</a>`;
}
// What the controller knows was not checked: shown whatever the answer says.
const pjCheck = (it) => (it.check ? ` <span class="pj-check">${esc(it.check)}</span>` : '');
function pjStatusList(m) { // the summary line and the groups
  const st = m.status || {}, pid = chatProject || pageArg;
  const href = (it) => it.kind === 'task' ? '#/tasks/' + esc(it.id) : (pjWide() ? `#/projects/${esc(pid)}/pane/${esc(it.id)}` : `#/projects/${esc(pid)}/chats/${esc(it.id)}`);
  const groups = PJ_ST_GROUPS.map(([key, name, icon]) => {
    const items = (st.items || []).filter((it) => (it.ask && it.ask.closed ? 'answered' : it.state) === key);
    if (!items.length) return '';
    const rows = items.map((it) => it.ask ? `<li class="with-ask">${statusIcon(icon, name)}<span><a class="pj-st-t" href="${href(it)}">${esc(it.title || 'Thread')}</a></span>${askCard(it.ask, it)}</li>` : `<li>${statusIcon(icon, name)}<span><a class="pj-st-t" href="${href(it)}">${esc(it.title || (it.kind === 'task' ? 'Task' : 'Thread'))}</a>${it.line || (it.prs || []).length ? ': ' : ''}${esc(it.line || '')}${pjCheck(it)}${(it.prs || []).map(pjPRChip).join('')}</span>${pjAnswerBtn(it)}</li>`).join('');
    return `<div class="pj-st-g"><div class="pj-st-h">${name}</div><ul>${rows}</ul></div>`;
  }).join('');
  return `<div class="pj-st-sum md">${md(st.summary || '')}</div>${groups}`;
}
// The label above what the project chat says about a thread: a curve, its state, its title and its pull requests.
function pjFrom(it) {
  const icon = it.ask && it.ask.closed ? 'done' : (PJ_ST_GROUPS.find((g) => g[0] === it.state) || [])[2] || 'done', task = it.kind === 'task';
  return `<div class="pj-auto pj-lab up"><span class="pj-curve" aria-hidden="true"></span>${statusIcon(icon)}<a href="${task ? '#/tasks/' + esc(it.id) : pjThreadHref(it.id)}">${esc(it.title || (task ? 'Task' : 'Thread'))}</a>${pjCheck(it)}${(it.prs || []).map(pjPRChip).join('')}</div>`;
}
// The button that takes the person to what waits, while it still does.
function pjAnswerBtn(it) {
  if (it.state !== 'needs') return '';
  const c = pjConvs.find((x) => x.id === it.id), t = it.kind === 'task' ? taskById(it.id) : pjThreadTasks(it.id).find((x) => x.needs_you);
  if (it.kind === 'task' ? !t || !t.needs_you : !c || pjThreadGroup(c) !== 'waiting') return '';
  return ` <a class="btn small primary pj-ans" href="${t ? pjTaskHref(t) : pjThreadHref(it.id)}">${pjNeedsWord(t)}</a>`;
}
const pjNeedsWord = (t) => (!t || t.status === 'awaiting_answers' ? 'Answer' : t.status === 'awaiting_approval' ? 'Review plan' : 'Open');
const pjThreadTasks = (id) => (tasks || []).filter((t) => t.chat_id === id).sort((a, b) => new Date(a.created) - new Date(b.created));
// A report about threads: only where it comes from is shown, because the answer under it says what came out. When there
// is no such answer, the list itself is shown, so a result is never lost.
function pjStatusPost(m, i) {
  const next = chatCur.messages[i + 1], items = ((m.status || {}).items || []).filter((it) => it.state !== 'working');
  const told = next ? next.role === 'assistant' && !next.error : chatCur.busy;
  if (items.length === 1 && told) return pjFrom(items[0]);
  const ago = m.at && typeof pjAgo === 'function' ? ` · ${esc(pjAgo(m.at))}` : '';
  const head = `<div class="pj-st-top"><span class="pj-curve" aria-hidden="true"></span>${esc(m.auto)}<span class="muted">${ago}</span></div>`;
  return told && (!next || next.status) ? `<div class="pj-status head">${head}</div>` : `<div class="pj-status">${head}${pjStatusList(m)}</div>`; // the answer is the list, or will be
}
// The question of the one thread an answer reports on: under the answer, which says what the thread did.
function pjAskUnder(i) {
  const was = chatCur.messages[i - 1], items = (((was || {}).status || {}).items || []).filter((it) => it.state !== 'working');
  return was && was.role === 'user' && items.length === 1 && items[0].ask ? askCard(items[0].ask, items[0]) : '';
}
// What Outpost says about threads itself, without a model: one thread reads as an answer, more as a list.
function pjStatusAnswer(m) {
  const items = (m.status || {}).items || [], it = items[0];
  if (items.length !== 1 || it.state === 'working') return `<div class="pj-status">${pjStatusList(m)}</div>`;
  if (it.ask) return pjFrom(it) + askCard(it.ask, it);
  return `${pjFrom(it)}<div class="chat-text md pj-answer-text"><p>${it.state === 'needs' ? 'This thread needs you: ' : ''}${esc(it.line || '')}${pjAnswerBtn(it)}</p></div>`;
}
// ---------- messages the project chat passed on ----------
// A thread shows the person's own words as they wrote them, and what the project chat added apart from them, folded.
const pjOpened = new Set(); // long forwarded messages opened with Show more
function pjForwarded(m, extra, acts) {
  const own = m.fwd || [], n = own.length, main = `#/projects/${esc(chatProject)}/chats/${esc(chatCur.parent_id)}`;
  const go = (id, text) => `<a href="${main}" data-show-msg="${esc(id || '')}">${text}</a>`;
  const key = 'n-' + m.id;
  const said = [m.coord, m.also].filter(Boolean).join('\n\n');
  const notes = said ? `<details class="pj-notes" data-tk="${esc(key)}" ${chatThinkOpen[key] ?? !n ? 'open' : ''}><summary>From the project chat</summary><div class="pj-notes-b"><div class="md">${md(said)}</div>${go(n ? own[n - 1].id : '', 'View project chat')}</div></details>` : '';
  if (!n && !extra) return notes;
  const bubble = (f) => {
    const long = f.text.length > 420 || f.text.split('\n').length > 7, open = pjOpened.has(m.id + f.id);
    return `<div class="bubble"><div class="${long && !open ? 'pj-clamp' : ''}">${mdTyped(f.text)}</div>${long ? `<button type="button" class="link-btn pj-more" data-fwd-more="${esc(m.id + f.id)}">${open ? 'Show less' : 'Show more'}</button>` : ''}</div>`;
  };
  return `${notes}<div class="bubble-row"><div class="bubble-col pj-ucol" data-mid="${esc(m.id)}">${extra ? `<div class="bubble">${extra}</div>` : ''}${own.map(bubble).join('')}${acts}<div class="pj-fwd">${go(n ? own[0].id : '', n > 1 ? `${n} messages forwarded from project chat` : 'Forwarded from project chat')} ⤴</div></div></div>`;
}
$('chat-msgs').addEventListener('click', (e) => {
  const b = e.target.closest('[data-fwd-more]'); if (!b) return;
  const k = b.dataset.fwdMore;
  if (pjOpened.has(k)) pjOpened.delete(k); else pjOpened.add(k);
  chatRender();
});
document.addEventListener('click', (e) => {
  const a = e.target.closest && e.target.closest('[data-show-msg]');
  if (!a || e.metaKey || e.ctrlKey || e.shiftKey || e.button) return;
  e.preventDefault();
  if (EMBED) { embedTell({ show: a.dataset.showMsg }); return; }
  location.hash = a.getAttribute('href'); pjShowMsg(a.dataset.showMsg);
}, true);
// Scroll the project chat to a message and mark it for a moment; the chat may still be on its way.
function pjShowMsg(id, tries = 20) {
  const i = id && chatCur && !chatCur.parent_id ? chatCur.messages.findIndex((x) => x.id === id) : -1;
  if (i < 0) { if (id && tries) setTimeout(() => pjShowMsg(id, tries - 1), 150); return; }
  if (i < chatFrom) chatShowEarlier(i);
  const el = document.querySelector(`#chat-msgs [data-mid="${CSS.escape(id)}"]`); if (!el) return;
  el.scrollIntoView({ block: 'center' }); el.classList.add('pj-flash'); setTimeout(() => el.classList.remove('pj-flash'), 1800);
}
// The quiet line above the message box: in the project chat which threads are working or need the person (on a wide
// window the list beside it says that already), in a thread which step its task is at.
function pjWorkLine() {
  const el = $('pj-work'); if (!el) return;
  let html = '';
  const dots = '<span class="pj-wdots" aria-hidden="true"><i></i><i></i><i></i></span>';
  if (chatProject && page === 'project' && chatCur) {
    if (chatIsThread()) {
      const t = pjThreadTasks(chatCur.id).find((x) => projectGroup(x) === 'working');
      const f = t && ((pjData && pjDataFor === chatProject && pjData.feed) || []).find((x) => x.id === t.id), st = (f && f.steps) || [];
      const at = st.find((x) => x.status === 'running' || x.status === 'reviewing');
      if (t) html = `<a class="pj-wl" href="${pjTaskHref(t)}">${dots}<span class="pj-wl-t" dir="auto">${esc(at ? at.title : statusWord(t))}</span>${st.length > 1 ? `<span class="pj-wl-n">${st.filter((x) => x.status === 'done').length}/${st.length} done</span>` : ''}</a>`;
    } else if (!pjWide() || !pjPanelOpen) {
      const th = pjConvs.filter(pjIsThread), needs = th.filter((c) => pjThreadGroup(c) === 'waiting'), work = th.filter((c) => pjThreadGroup(c) === 'working');
      const list = needs.length ? needs : work, more = list.length - 1;
      if (list.length) html = `<a class="pj-wl" href="${pjThreadHref(list[0].id)}">${needs.length ? statusIcon('needs') : dots}<b>${needs.length ? 'Needs you' : 'Working'}</b><span class="pj-wl-t" dir="auto">${esc(list[0].title)}</span>${more ? `<span class="pj-wl-n">and ${more} more</span>` : ''}</a>`;
    }
  }
  el.classList.toggle('hidden', !html);
  if (html) setHTML(el, html);
}
// A change in those cards redraws the conversation; nothing else does on a state push.
function pjEventsFor() { return pjData && pjDataFor === chatProject && pjData.events ? pjData.events : []; }
function pjEventSig() { const e = pjEventsFor(); return e.length ? e.length + '@' + e[e.length - 1].at : ''; }
// A quiet line for a change to the project, with the place to manage it.
const PJ_EV_ACT = { skills: ['proj-skills', 'Manage'], instructions: ['proj-ctx-instr', 'Manage'], planner: ['proj-planner-pick', 'Manage'], upload: ['proj-arts', 'View'], memory: ['proj-open-ctx', 'Manage'] };
function pjEventLine(e) {
  const a = e.kind !== 'upload' && e.kind !== 'memory' && !pjCanEdit(projectById(chatProject) || {}) ? null : PJ_EV_ACT[e.kind];
  return `<div class="pj-auto pj-ev"><span>${esc(e.text)}</span>${a ? ` <a href="#" data-act="${a[0]}" data-id="${esc(chatProject)}">${a[1]}</a>` : ''}</div>`;
}
function pjCardsSigFor() {
  if (!chatCur) return '';
  const ev = chatProject ? pjEventSig() : '';
  const ids = new Set(), th = new Set(); chatCur.messages.forEach((m) => { (m.tasks || []).forEach((id) => ids.add(id)); [...(m.threads || []), ...(m.sent_to || []), ...((m.status || {}).items || []).map((it) => it.id)].forEach((id) => th.add(id)); });
  const threads = [...th].map((id) => { const c = pjConvs.find((x) => x.id === id); return [id, c && c.title, c && pjThreadGroup(c), c && c.line].join('|'); }).join(';') + '|' + paneChatSide; // the lines of threads (pjThreadCards)
  if (!ids.size) return ev + threads;
  const feed = {}; ((pjData && pjDataFor === chatProject && pjData.feed) || []).forEach((f) => { feed[f.id] = f; });
  return ev + threads + '#' + (tasks || []).filter((t) => ids.has(t.id)).map((t) => [t.id, t.title, t.status, t.done, t.total, t.round, t.updated, t.resolved, t.needs_you, (feed[t.id] || {}).result, ((feed[t.id] || {}).subtasks || []).join('')].join('|')).join(';');
}
// What the answer was written with: the files it read, as chips that open the viewer.
function pjKnownFiles() {
  const known = new Set(((pjData && pjDataFor === chatProject && pjData.files) || []).map((f) => f.path));
  ((chatCur && chatCur.messages) || []).forEach((m) => (m.reads || []).forEach((r) => { const x = /^Read (\S+)/.exec(r); if (x) known.add(x[1]); }));
  return known;
}
// A research answer's question above it, and where the report was saved below it (Artifacts, so tasks can use it).
// A project research run is a message of its own, kept while it works: its lanes show live with a Stop button.
const RS_LIVE = ['planning', 'lanes', 'writing'];
function pjRsLive(m) { return m.research && RS_LIVE.includes(m.research.stage) ? researchLive(m.research).replace('</div>', ' <button class="small" data-act="proj-chat-stop">Stop</button></div>') : ''; }
function pjResearchHead(m) { return m.research && m.question ? `<div class="pj-rs-q"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-search"/></svg> Research: ${esc(m.question)}</div>` : ''; }
function pjResearchSaved(m) { return m.saved ? `<div class="pj-rs-saved muted">Saved to the project's <a href="#" data-act="proj-open-stash">Artifacts</a> (searchable) as ${esc(m.saved)}, so tasks can use it.</div>` : ''; }
// The planner could not answer (no key, no node): a way to pick another.
function pjPlannerFix(m) {
  if (/project's monthly spending cap/.test(m.error)) return `<div class="card-actions"><button class="small" data-act="proj-settings" data-id="${esc(chatProject)}">Open project settings</button></div>`;
  return /planner|API key/i.test(m.error) && m.error !== 'stopped' ? `<div class="card-actions"><button class="small" data-act="proj-planner-pick" data-id="${esc(chatProject)}">Pick this project's planner</button> <a href="#/settings" data-act="proj-planner-settings">Open Settings → Tasks</a></div>` : '';
}

function pjStrip(subs, cls = 'strip') {
  return subs && subs.length ? `<span class="${cls}" aria-hidden="true">${subs.map((s) => `<i class="seg s-${esc(s)}"></i>`).join('')}</span>` : '';
}
function pjTaskMeta(t, cnt = true) {
  const bits = [statusWord(t)];
  if (cnt && t.total && t.status !== 'awaiting_approval' && ACTIVE.includes(t.status)) bits.push(`${t.done} of ${t.total} subtasks`);
  if (t.round > 1) bits.push('request ' + t.round);
  return bits.join(' · ');
}
// pjReads shows what the planner looked at while answering, one chip per tool call.
function pjReads(list) {
  if (!list || !list.length) return '';
  return `<div class="pj-reads">${list.map((r) => {
    const pc = /^(.*) \[chat:([\w-]+)(?::([\w-]+))?\]$/.exec(r); // a past chat a chat looked up (recall.go): opens it, in its project if it has one
    if (pc) return `<a href="${pc[3] ? `#/projects/${esc(pc[3])}/chats/${esc(pc[2])}` : `#/chat/${esc(pc[2])}`}" class="pj-read" title="Open this chat">${esc(pc[1])}</a>`;
    const x = chatProject && !/ from skill /.test(r) && /^Read (\S+)(?: (\d+))?/.exec(r); // a project file; a skill's file has no page to open
    return x ? `<a href="#" class="pj-read" data-act="proj-file" data-path="${esc(x[1])}"${x[2] ? ` data-line="${esc(x[2])}"` : ''}>${esc(r)}</a>` : `<span class="pj-read">${esc(r)}</span>`;
  }).join('')}</div>`;
}

// pjLinkRefs turns project file names in an answer (app.go, src/app.go:42)
// into links that open the file viewer at that line. Code blocks and links are left alone.
function pjLinkRefs(html, known) {
  if (!known.size) return html;
  const base = {}; known.forEach((p) => { const b = p.split('/').pop(); base[b] = base[b] === undefined ? p : null; });
  const tpl = document.createElement('template'); tpl.innerHTML = html;
  const walk = document.createTreeWalker(tpl.content, NodeFilter.SHOW_TEXT);
  const nodes = []; while (walk.nextNode()) nodes.push(walk.currentNode);
  const re = /([\p{L}\p{M}\p{N}_./-]{1,300}\.[A-Za-z0-9]{1,8})(?::(\d+)(?:-\d+)?)?/gu;
  nodes.forEach((n) => {
    if (n.parentElement && n.parentElement.closest('a, pre')) return;
    const s = n.nodeValue; let last = 0, frag = null, m;
    re.lastIndex = 0;
    while ((m = re.exec(s))) {
      const name = m[1].replace(/^\.\//, '');
      const path = known.has(name) ? name : base[name];
      if (!path) continue;
      frag = frag || document.createDocumentFragment();
      frag.append(s.slice(last, m.index));
      const a = document.createElement('a');
      a.href = '#'; a.className = 'pj-ref'; a.dataset.act = 'proj-file'; a.dataset.path = path;
      if (m[2]) a.dataset.line = m[2];
      a.textContent = m[0]; frag.append(a); last = m.index + m[0].length;
    }
    if (frag) { frag.append(s.slice(last)); n.replaceWith(frag); }
  });
  return tpl.innerHTML;
}

// The read-only file viewer for project files, scrolled to a line when given.
let pjfAsk = 0; // counts the files asked for: a slow answer must not land under the name of the next one
async function openPjFile(path, line) {
  const id = pageArg, ask = ++pjfAsk;
  $('pjf-title').textContent = path + (line ? `:${line}` : '');
  $('pjf-dl').href = `/api/projects/${encodeURIComponent(id)}/file?path=${encodeURIComponent(path)}&download=1`;
  $('pjf-body').textContent = 'Loading…'; $('pjf-body')._h = null; // or setHTML skips the same file opened again
  openModal('modal-pj-file');
  try {
    const r = await send(`/api/projects/${encodeURIComponent(id)}/file?path=${encodeURIComponent(path)}`);
    const text = await r.text();
    if (ask !== pjfAsk) return;
    if (!r.ok) { $('pjf-body').textContent = 'This file is not in the project now (a later task may have moved or deleted it).'; return; }
    setHTML('pjf-body', numbered(text, path).split('\n').map((l, i) => i + 1 === +line ? `<span class="pj-hl">${l}</span>` : l).join('\n'));
    const hl = $('pjf-body').querySelector('.pj-hl');
    if (hl) hl.scrollIntoView({ block: 'center' });
  } catch (e) { if (ask === pjfAsk) $('pjf-body').textContent = e.message; }
}

// The newest screenshot a task made, for the small preview under its row.
function pjLatestShot(id) {
  const arts = (pjData && pjDataFor === pageArg && pjData.artifacts) || [];
  let best = null;
  arts.forEach((a) => { if (a.task_id === id && a.kind === 'shot' && a.preview && (!best || new Date(a.time) > new Date(best.time))) best = a; });
  return best;
}
// One task in the Threads pane: status icon, title (up to two lines), a one-line
// subtitle (the last result note once it rests, else what it is doing), the time on the
// right, and a third line with the progress strip or the button that answers it.
// Which tasks changed since this browser last had them open (kept per browser; tasks that
// changed before the first visit with this feature count as seen).
const pjSeen = (() => { try { const v = JSON.parse(localStorage.getItem('outpost.taskSeen') || 'null'); if (v && v.base) return v; } catch (e) { /* none yet */ } return { base: Date.now(), seen: {} }; })();
// Another tab may have marked others meanwhile: both are kept.
function pjSeenMerge(raw) {
  try {
    const v = JSON.parse(raw || 'null');
    if (v && v.seen) for (const [k, at] of Object.entries(v.seen)) if (!(pjSeen.seen[k] >= at)) pjSeen.seen[k] = at;
  } catch (e) { /* unreadable: this tab's own */ }
}
addEventListener('storage', (e) => { if (e.key === 'outpost.taskSeen') { pjSeenMerge(e.newValue); if (page === 'project') renderProjectPage(); } });
function pjSeenSave() { try { localStorage.setItem('outpost.taskSeen', JSON.stringify(pjSeen)); } catch (e) { /* only for this visit */ } }
const pjUnread = (t) => !t.resolved && new Date(t.updated).getTime() > Math.max(pjSeen.base, pjSeen.seen[t.id] || 0);
function pjMarkSeen(id, updated) {
  const at = Math.max(Date.now(), new Date(updated || 0).getTime());
  if ((pjSeen.seen[id] || 0) >= at) return;
  try { pjSeenMerge(localStorage.getItem('outpost.taskSeen')); } catch (e) { /* only for this visit */ }
  pjSeen.seen[id] = at;
  const keys = Object.keys(pjSeen.seen);
  if (keys.length > 500) keys.sort((a, b) => pjSeen.seen[a] - pjSeen.seen[b]).slice(0, keys.length - 500).forEach((k) => delete pjSeen.seen[k]);
  pjSeenSave();
}
function prChip(url, tip) {
  const n = /\/(pulls?|merge_requests)\/(\d+)/.exec(url);
  return `<a class="pj-chip pj-pr" href="${esc(url)}" target="_blank" rel="noopener" title="${esc(tip || url)}">⇄ ${n ? (n[1] === 'merge_requests' ? '!' : '#') + n[2] : 'Pull request'}</a>`;
}
function pjRow(t, f) {
  const g = projectGroup(t);
  const tone = taskTone(t);
  const note = f && f.result && g !== 'working' && g !== 'waiting' ? f.result.split('\n').find((l) => l.trim()) : '';
  const sub = (note || statusWord(t)) + (t.round > 1 && !note ? ' · request ' + t.round : '');
  let extra = '';
  if (g === 'waiting') extra = `<a href="#/tasks/${esc(t.id)}" tabindex="-1" class="btn small primary">${t.status === 'awaiting_approval' ? 'Review' : t.status === 'awaiting_answers' ? 'Answer' : 'Open'}</a>`;
  else if (g === 'working' && f && f.subtasks.length) extra = `${pjStrip(f.subtasks, 'strip pj-mini')}<span class="pj-cnt">${t.done}/${t.total}</span>`;
  const pr = f && f.pr ? prChip(f.pr) : '';
  const shot = pjLatestShot(t.id);
  const thumb = shot ? `<a class="pj-thumb" href="${esc(shot.url)}" target="_blank" rel="noopener" title="${esc(shot.name)}"><img src="${esc(shot.preview)}" alt="${esc(shot.name)}" loading="lazy"></a>` : '';
  if (pr || thumb) extra += `<span class="pj-chips">${pr}</span>${thumb}`;
  const rb = canResolve(t) ? `<button class="pj-rb" data-act="proj-resolve" data-id="${esc(t.id)}" data-on="${t.resolved ? '' : '1'}" title="${t.resolved ? 'Reopen (move back to Idle)' : 'Mark resolved'}" aria-label="${t.resolved ? 'Reopen' : 'Mark resolved'}: ${esc(t.title)}">${t.resolved ? '↺' : '✓'}</button>` : '';
  return `<div class="pj-row g-${g}">${statusIcon(g === 'resolved' ? 'done' : taskIconKey(t))}
    <a class="pj-row-main" href="#/tasks/${esc(t.id)}"><span class="pj-row-t" dir="auto">${esc(t.title)}</span><span class="pj-row-m ${tone === 'needs' ? 'needs' : tone === 'bad' && g !== 'resolved' ? 'bad' : ''}" title="${esc(sub)}">${esc(sub)}</span></a>
    <span class="pj-row-r">${pjUnread(t) ? '<i class="pj-dot" role="img" aria-label="Updated since you last looked" title="Updated since you last looked"></i>' : ''}${rb}<span>${ago(t.updated).replace(' ago', '')}</span></span>
    ${extra ? `<div class="pj-row-x">${extra}</div>` : ''}</div>`;
}
// One thread in the pane: its state, title, age and what it is doing or came to; the pull requests, pictures and the
// button that answers it hang below. Its tasks have no rows of their own.
function pjConvRow(c, feed = {}) {
  const active = paneChatSide === c.id || chatWant === c.id, g = pjThreadGroup(c), mine = pjThreadTasks(c.id);
  const sub = c.busy === 'waiting' && !c.line ? 'Waiting for a node' : c.line || `${c.messages} message${c.messages === 1 ? '' : 's'}`;
  const now = mine.find((t) => projectGroup(t) === 'working'), f = now && feed[now.id], needs = mine.find((t) => t.needs_you);
  const prs = [...new Set(mine.map((t) => feed[t.id] && feed[t.id].pr).filter(Boolean))];
  const shot = mine.map((t) => pjLatestShot(t.id)).filter(Boolean).pop();
  const hang = [g === 'waiting' ? `<a class="btn small primary" tabindex="-1" href="${needs ? pjTaskHref(needs) : pjThreadHref(c.id)}">${pjNeedsWord(needs)}</a>` : '',
    g === 'working' && f && f.subtasks.length ? `${pjStrip(f.subtasks, 'strip pj-mini')}<span class="pj-cnt">${now.done}/${now.total}</span>` : '',
    prs.length ? `<span class="pj-chips">${prs.slice(-3).map((u) => prChip(u)).join('')}${prs.length > 3 ? `<span>and ${prs.length - 3} more</span>` : ''}</span>` : '',
    shot ? `<a class="pj-thumb" href="${esc(shot.url)}" target="_blank" rel="noopener" title="${esc(shot.name)}"><img src="${esc(shot.preview)}" alt="${esc(shot.name)}" loading="lazy"></a>` : ''].join('');
  const unread = !active && g !== 'resolved' && pjUnread(c);
  const rb = g === 'working' ? '' : `<button class="pj-rb" data-act="proj-th-resolve" data-id="${esc(c.id)}" data-on="${c.resolved ? '' : '1'}" title="${c.resolved ? 'Reopen (move back to Idle)' : 'Mark resolved'}" aria-label="${c.resolved ? 'Reopen' : 'Mark resolved'}: ${esc(c.title)}">${c.resolved ? '↺' : '✓'}</button>`;
  return `<div class="pj-row pj-conv-row g-${g} ${active ? 'active' : ''} ${ctxChat === c.id ? 'menu-open' : ''}" data-chat="${esc(c.id)}">${pjThreadIcon(c)}
    <a class="pj-row-main" href="${esc(pjConvHref(c))}" ${active ? 'aria-current="true"' : ''}><span class="pj-row-t pj-1" dir="auto">${esc(c.title)}</span><span class="pj-row-m ${g === 'waiting' ? 'needs' : c.state === 'failed' && g === 'idle' ? 'bad' : ''}" title="${esc(sub)}">${esc(sub)}</span></a>
    <span class="pj-row-r">${unread ? '<i class="pj-dot" role="img" aria-label="Updated since you last looked" title="Updated since you last looked"></i>' : ''}${rb}<button class="pj-rb pj-conv-more" data-chat-menu="${esc(c.id)}" aria-haspopup="menu" aria-expanded="${ctxChat === c.id}" aria-label="Actions for ${esc(c.title)}" title="Actions">⋯</button><span>${ago(c.updated).replace(' ago', '')}</span></span>
    ${hang ? `<div class="pj-row-x pj-hang">${hang}</div>` : ''}</div>`;
}
// The rows of the Threads pane by group: the threads, and the tasks that belong to none of them (a schedule or a program
// started them, or they are from before threads did all the work). The project chat itself is not listed: it is the page.
function pjGroups(p) {
  const feed = {}; ((pjData && pjDataFor === p.id && pjData.feed) || []).forEach((f) => { feed[f.id] = f; });
  const threads = (pjConvsFor === p.id ? pjConvs : []).filter(pjIsThread), ids = new Set(threads.map((c) => c.id));
  const groups = { pinned: [], waiting: [], paused: [], working: [], idle: [], resolved: [] };
  threads.forEach((c) => groups[pjListGroup(c)].push({ c, at: c.updated, text: fold([c.title, c.line, ...pjThreadTasks(c.id).map((t) => t.title)].join(' ')), html: () => pjConvRow(c, feed) }));
  projectTasks(p.id).filter((t) => !ids.has(t.chat_id)).forEach((t) => groups[projectGroup(t)].push({ t, at: t.updated, text: pjTaskText(t, feed[t.id]), html: () => pjRow(t, feed[t.id]) }));
  Object.values(groups).forEach((g) => g.sort((x, y) => new Date(y.at) - new Date(x.at)));
  return groups;
}
const ART_ICON = { shot: '▭', build: '⚙', result: '▣', pr: '⇄', resource: '▤', upload: '▤', folder: '▱' };
const ART_KIND = { shot: 'Screenshot', build: 'Build', result: 'Result', pr: 'Pull request', resource: 'Searchable', upload: 'Uploaded', folder: 'Uploaded folder' };
function pjArtCard(a) {
  const ext = a.kind === 'resource' || a.kind === 'upload' ? (a.name.split('.').pop() || '').slice(0, 5).toUpperCase() : '';
  const pv = a.preview ? `<img src="${esc(a.preview)}" alt="" loading="lazy">` : `<span>${ART_ICON[a.kind] || '▤'}${ext && ext !== a.name.toUpperCase() ? `<small>${esc(ext)}</small>` : ''}</span>`;
  const ext2 = a.kind === 'shot' || a.kind === 'pr' ? 'target="_blank" rel="noopener"' : '';
  const sub = a.kind === 'resource' ? 'Searchable' : a.kind === 'folder' ? `${a.files} file${a.files === 1 ? '' : 's'} · ${bytes(a.bytes)}` : a.task_title || ART_KIND[a.kind] || '';
  // Result files and build outputs open in the task's file browser, as folders and files.
  const fb = (a.kind === 'result' || a.kind === 'build') && a.task_id ? `data-act="proj-art-files" data-task="${esc(a.task_id)}"${a.kind === 'build' ? ` data-path="${esc(a.path || '')}"` : ''}`
    : a.kind === 'upload' || a.kind === 'folder' ? `data-act="proj-art-up" data-path="${esc(a.path || '')}"${a.kind === 'folder' ? ' data-dir="1"' : ''}` : '';
  return `<a class="pj-acard k-${esc(a.kind)}" href="${esc(a.url)}" ${ext2} ${fb} title="${esc(a.name)}${sub ? ' · ' + esc(sub) : ''}">
    <span class="pj-apv k-${esc(a.kind)}">${pv}</span><span class="pj-acap"><span class="pj-aname" dir="auto">${esc(a.name)}</span>${a.time && +new Date(a.time) > 0 ? `<span class="pj-awhen">${esc(ago(a.time).replace(' ago', ''))}</span>` : ''}</span></a>`;
}
// Which Threads sections are folded, kept per browser (Resolved starts folded).
const pjFolded = new Set((() => { try { const v = JSON.parse(localStorage.getItem('outpost.pjFolded') || 'null'); return Array.isArray(v) ? v : ['resolved']; } catch (e) { return ['resolved']; } })());
function pjFold(key) {
  if (pjFolded.has(key)) pjFolded.delete(key); else pjFolded.add(key);
  try { localStorage.setItem('outpost.pjFolded', JSON.stringify([...pjFolded])); } catch (e) { /* only for this visit */ }
}
// Search over the pane (titles, result notes, status words, conversation titles) and the full Resolved list.
let pjQuery = '', pjView = '';
const PJ_RES_PEEK = 5, PJ_RES_MAX = 150; // resolved rows shown in the group, and in the full list
const pjTaskText = (t, f) => fold(t.title + ' ' + ((f && f.result) || '') + ' ' + statusWord(t));
const PJ_IDLE_ROWS = 8; // idle rows before "Show more"
const PJ_ARTS_ROW = 12; // cards in the scrolling row before "View all"
function renderPjPanel(p) {
  const groups = pjGroups(p), n = Object.values(groups).flat().length;
  const got = pjData && pjDataFor === p.id, arts = (got && pjData.artifacts) || [], artsN = Math.max(arts.length, (got && pjData.artifacts_total) || 0); // the newest 200 are sent
  const head = (key, name, n, extra = '') => `<div class="pj-sec-h"><button class="pj-toggle" data-act="proj-fold" data-key="${key}" aria-expanded="${!pjFolded.has(key)}"><b>${name}</b><span class="pj-n">· ${n}</span><span class="pj-chev" aria-hidden="true">${pjFolded.has(key) ? '›' : '⌄'}</span></button>${extra}</div>`;
  const q = fold(pjQuery.trim());
  const sec = (key, name, extra = '') => {
    let g = groups[key];
    if (q) g = g.filter((r) => r.text.includes(q));
    if (!g.length) return '';
    const folded = !q && pjFolded.has(key);
    let rows = g, more = '';
    if (key === 'resolved' && !q && g.length > PJ_RES_PEEK) { rows = g.slice(0, PJ_RES_PEEK); more = `<button class="link-btn pj-showres" data-act="proj-res-all">View all ${g.length} resolved ›</button>`; }
    if (key === 'idle' && !q && g.length > PJ_IDLE_ROWS + 1) { if (!pjConvAll) rows = g.slice(0, PJ_IDLE_ROWS); more = `<button class="link-btn pj-showres" data-act="proj-convs-all">${pjConvAll ? 'Show fewer' : `Show more · ${g.length - PJ_IDLE_ROWS}`}</button>`; }
    return `<section class="pj-sec g-${key}">${head(key, name, g.length, extra)}${folded ? '' : rows.map((r) => r.html()).join('') + more}</section>`;
  };
  if (pjView === 'resolved' && !q) { // the full Resolved list, newest first
    const g = groups.resolved;
    return `<section class="pj-sec resolved"><div class="pj-sec-h"><button class="small" data-act="proj-res-back">‹ Back</button><b>Resolved</b><span class="pj-n">· ${g.length}</span></div>${g.slice(0, PJ_RES_MAX).map((r) => r.html()).join('')}${g.length > PJ_RES_MAX ? `<p class="pj-none">Showing the newest ${PJ_RES_MAX}. Search above to find older ones.</p>` : ''}</section>`;
  }
  if (q) { // a search shows matches in every group, Resolved open
    const body = sec('pinned', 'Pinned') + sec('waiting', 'Needs you') + sec('paused', 'Paused') + sec('working', 'Working') + sec('idle', 'Idle') + sec('resolved', 'Resolved');
    return body || `<p class="pj-none">Nothing matches “${esc(pjQuery.trim())}”.</p>`;
  }
  const shown = arts.slice(0, PJ_ARTS_ROW);
  const up = pjCanEdit(p) ? '<span class="spacer"></span><button class="link-btn" data-act="proj-art-up" title="Upload files or folders to this project, or open the ones already uploaded">Upload…</button>' : '';
  const artsSec = arts.length ? `<section class="pj-sec arts">${head('arts', 'Artifacts', artsN, up)}
      ${pjFolded.has('arts') ? '' : `<div class="pj-arts-wrap"><div class="pj-arts" id="pj-arts-row">${shown.map(pjArtCard).join('')}${arts.length > 4 ? `<button class="pj-acard pj-aall" data-act="proj-arts">View all ${artsN}</button>` : ''}</div>
        <button class="pj-ascroll prev" data-act="proj-arts-scroll" data-dir="-1" aria-label="Scroll Artifacts left" tabindex="-1">‹</button><button class="pj-ascroll next" data-act="proj-arts-scroll" data-dir="1" aria-label="Scroll Artifacts right" tabindex="-1">›</button></div>`}</section>`
    : `<section class="pj-sec arts"><div class="pj-sec-h"><b>Artifacts</b><span class="pj-n">${got ? '· 0' : ''}</span>${up}</div><p class="pj-none">${got ? `Screenshots, builds, result files, files you upload, pull requests and the project's ${pjIsOwner(p) ? '<button class="link-btn" data-act="proj-stash">searchable files</button>' : 'searchable files'} show here.` : 'Loading…'}</p></section>`;
  const none = n ? '' : `<div class="pj-none pj-th-empty"><div class="pj-th-icons" aria-hidden="true">${statusIcon('work')}${statusIcon('needs')}${statusIcon('done')}</div><p>The project chat gives each piece of work a thread. They show up here, with what they are doing and anything waiting on you.</p></div>`;
  return `${artsSec}
    ${sec('pinned', 'Pinned')}
    ${sec('waiting', 'Needs you')}
    ${sec('paused', 'Paused')}
    ${sec('working', 'Working')}
    ${sec('idle', 'Idle', groups.idle.length > 1 && !pjFolded.has('idle') ? '<span class="spacer"></span><button class="link-btn" data-act="proj-resolve-all">Resolve all</button>' : '')}
    ${none}${sec('resolved', 'Resolved')}`;
}
// The scroll arrows on the artifacts row show only while there is more to that side.
function pjArtsArrows() {
  const r = $('pj-arts-row');
  if (!r) return;
  const w = r.parentElement;
  w.classList.toggle('can-prev', r.scrollLeft > 2);
  w.classList.toggle('can-next', r.scrollLeft + r.clientWidth < r.scrollWidth - 2);
  if (!r._arrows) { r._arrows = true; r.addEventListener('scroll', pjArtsArrows, { passive: true }); }
}

function renderProjectPage() {
  if (page !== 'project') return;
  if (!pjHadThreads && pjPanelDefault(pageArg)) { pjHadThreads = true; if (!EMBED && pjPanelPref() === null) pjPanelOpen = true; }
  const p = projectById(pageArg);
  $('pj-wrap').classList.toggle('panel-open', pjPanelOpen);
  pjPaneChrome();
  if (!p) {
    $('pj-name').textContent = projects ? 'Project not found' : 'Loading…';
    $('pj-conv').classList.toggle('gone', !!projects);
    setHTML('pj-gone', projects ? `<div class="pj-empty"><h3>This project does not exist any more.</h3><p><a href="#/projects">All projects</a></p></div>` : '');
    setHTML('pj-threads', '');
    pjPauseBanner(null);
    rkBanner(null);
    return;
  }
  document.title = pageTitle(p.name);
  $('pj-name').textContent = p.name;
  // The header stays one slim row: the name opens the project's menu, and the file count, test command and git branch are its tooltip.
  $('pj-name-btn').title = `${p.files} file${p.files === 1 ? '' : 's'}${p.test_command ? ` · tests ${p.test_command}` : ''}${p.git_url ? ` · git → ${pjGitTo(p)}${p.last_push ? ' · pushed ' + ago(p.last_push) : ''}` : ''}`;
  pjPauseBanner(p);
  rkBanner(p);
  setHTML('pj-sub', (p.paused_at ? '<span class="pill">⏸ Paused</span> ' : '') + (pjIsOwner(p) ? (p.shared_with ? `<span class="pill share-pill">Shared with ${p.shared_with}</span>` : '') : `<span class="pill share-pill">Shared by ${esc(p.shared_by || 'the owner')} · can ${p.role}</span>`));
  const waiting = pjGroups(p).waiting.length;
  $('pj-threads-n').textContent = waiting || '';
  $('pj-threads-n').classList.toggle('hidden', !waiting);
  $('pj-threads-btn').setAttribute('aria-expanded', String(pjPanelOpen));
  $('pj-threads-btn').classList.toggle('on', pjPanelOpen);
  $('pj-conv').classList.remove('gone'); setHTML('pj-gone', '');
  if (typeof chatTopSync === 'function') chatTopSync();
  pjThreadBar(); pjWorkLine();
  const sig = pjCardsSigFor();
  if (sig !== pjCardsSig) { pjCardsSig = sig; if (chatCur && chatShows(chatCur.id)) chatRender(); } // the task cards under the messages follow the tasks
  if (!paneTask && pjTabNow() === 'threads') { setHTML('pj-threads', renderPjPanel(p)); pjArtsArrows(); }
  if (!paneTask && pjTabNow() === 'context' && pjPanelOpen) { setHTML('pj-context', renderPjContext(p)); pjCtxLoad(p.id); }
  if ($('modal-pj-files') && !$('modal-pj-files').classList.contains('hidden')) renderPjFiles(p);
  if (!pjData || pjDataFor !== p.id || Date.now() - pjFetchedAt > 3000) pjFetch();
}

// The banner over a paused project: what waits, what is still finishing, and Resume.
function pjPauseBanner(p) {
  const el = $('pj-paused'), on = !!(p && p.paused_at);
  el.classList.toggle('hidden', !on);
  if (!on) { setHTML('pj-paused', ''); return; }
  const ts = projectTasks(p.id), held = ts.filter((t) => t.status === 'interrupted' && t.project_paused).length;
  const busy = ts.filter((t) => WORKING.includes(t.status)).length;
  const edit = pjCanEdit(p), pid = esc(p.id);
  const said = [`Paused by ${p.paused_by ? esc(p.paused_by) : 'you'} ${srvNow() - new Date(p.paused_at) < 60000 ? 'just now' : esc(ago(p.paused_at))}.</b> Nothing starts on its own.`,
    busy ? `${busy} task${busy === 1 ? ' is' : 's are'} still finishing a step.` : held ? `${held} task${held === 1 ? ' waits' : 's wait'} for Resume.` : ''].join(' ');
  setHTML('pj-paused', `<span aria-hidden="true">⏸</span><span><b>${said}</span><span class="spacer"></span>${edit && busy ? `<button class="small" data-act="proj-pause-now" data-id="${pid}" title="Drop the step under way; it is done again on Resume">Stop it now</button>` : ''}${edit ? `<button class="small primary" data-act="proj-resume" data-id="${pid}">Resume</button>` : ''}`);
}
async function pjPause(id, how) {
  if (how === 'resume') await post(`/api/projects/${encodeURIComponent(id)}/resume`, {});
  else await post(`/api/projects/${encodeURIComponent(id)}/pause`, { now: how === 'now' });
  await refresh();
  renderProjects();
}

// A thread in the main view (always so on a phone, which shows one thing at a time) has a way up on the left, and on a
// phone the button on the right goes to the project chat, as it does from the list of threads.
const pjThreadShown = () => page === 'project' && !EMBED && !!chatCur && !!chatCur.parent_id && chatShows(chatCur.id);
function pjThreadBar() {
  chatPlaceholder();
  const th = pjThreadShown(), phone = !pjWide();
  $('pj-up').classList.toggle('hidden', !th);
  document.querySelector('.pj-bar').classList.toggle('in-thread', th);
  $('pj-up').textContent = phone ? 'Threads ›' : '‹ Project chat';
  $('pj-threads-w').textContent = th && phone ? 'Chat' : 'Threads';
  $('pj-threads-btn').title = th && phone ? 'Go to the project chat' : "Show the project's threads and artifacts";
}
function pjHome() { // the project chat in the main view, whatever was open there
  pjConvSel = ''; const h = '#/projects/' + pageArg;
  if (location.hash === h) { pjConvSync(); renderProjectPage(); } else location.hash = h;
}
$('pj-up').onclick = () => { if (pjWide()) pjHome(); else setPjPanel(true); };
function setPjPanel(open) {
  if (!pjWide() && pjThreadShown() && !open && pjPanelOpen) { pjPanelOpen = false; pjHome(); renderProjectPage(); return; } // from the list to the project chat
  if (!open && paneTask) { pjPanelOpen = false; location.hash = '#/projects/' + pageArg; return; } // closing the pane closes the task in it
  if (!open && paneRes !== null && page === 'project') { pjPanelOpen = false; location.hash = '#/projects/' + pageArg; return; }
  if (!open && paneChatSide) { pjPanelOpen = false; location.hash = '#/projects/' + pageArg; return; } // closing the pane closes the thread in it; the project chat stays
  pjPanelOpen = open;
  if (pjWide()) { try { localStorage.setItem('pj-panel', open ? '1' : '0'); } catch (e) {} }
  renderProjectPage();
  if (open && !pjWide()) $('pj-panel-close').focus();
}
// The project pane has one width, whether it lists the threads or shows one of them or a task.
const pjResizer = sideResizer({ wrap: $('pj-wrap'), panel: $('pj-panel'), cssVar: '--pj-panel-w', key: 'outpost.pjPanelW', def: 480, min: 380, max: 1200, label: 'Resize the project pane' });

// ---------- the pane's tabs and a task inside it ----------
const pjTabNow = () => pjTab;
let pjTab = (() => { try { return localStorage.getItem('outpost.pjTab') === 'context' ? 'context' : 'threads'; } catch (e) { return 'threads'; } })();
function pjSetTab(tab) {
  pjTab = tab;
  try { localStorage.setItem('outpost.pjTab', tab); } catch (e) { /* only for this visit */ }
  renderProjectPage();
}
// The task page's section moves into the pane while a task is open there and back afterwards,
// so the one task view (thread.js) serves both; route() calls this after it shows and hides pages.
const pjTaskSec = document.querySelector('section[data-page="task"]');
const pjTaskHome = { parent: pjTaskSec.parentElement, next: pjTaskSec.nextElementSibling };
function pjPlaceTask() {
  const host = page === 'chat' && paneTask ? $('chat-pane') : $('pj-panel');
  const inPane = pjTaskSec.parentElement === $('pj-panel') || pjTaskSec.parentElement === $('chat-pane');
  const resOpen = page === 'chat' && paneRes !== null && !paneTask; // research of a plain chat, in the same pane
  $('chat-wrap').classList.toggle('panel-open', page === 'chat' && (!!paneTask || resOpen));
  $('chat-pane-rs').classList.toggle('hidden', !resOpen);
  $('chat-pane-full').classList.toggle('hidden', resOpen);
  if (resOpen) { chatPaneResizer.refresh(); chatPaneRender(); }
  $('chat-wrap').classList.toggle('pane-task', page === 'chat' && !!paneTask);
  if ((page === 'project' || page === 'chat') && paneTask) {
    if (pjTaskSec.parentElement !== host) host.append(pjTaskSec);
    pjTaskSec.classList.remove('hidden');
    pjTaskSec.classList.add('in-pane');
    if (page === 'chat') { $('chat-pane-full').href = '#/tasks/' + paneTask + '/full'; chatPaneResizer.refresh(); }
  } else if (inPane) {
    pjTaskHome.parent.insertBefore(pjTaskSec, pjTaskHome.next);
    pjTaskSec.classList.remove('in-pane');
  }
  if (page !== 'project') pjRouteFor = '';
}
function pjPaneChrome() {
  const inTask = !!paneTask, inChat = !!paneChatSide, inRes = page === 'project' && paneRes !== null && !inTask && !inChat, inSub = inTask || inChat || inRes; // a task, a conversation or the project chat's research open in the pane
  $('pj-rs').classList.toggle('hidden', !inRes);
  if (inRes && typeof chatPaneRender === 'function') chatPaneRender();
  $('pj-wrap').classList.toggle('pane-task', inSub);
  $('pj-wrap').classList.toggle('pane-chat', inChat);
  pjFrame(inChat ? paneChatSide : '');
  pjStepButtons();
  $('pj-tabs').classList.toggle('hidden', inSub);
  $('pj-find').classList.toggle('hidden', inSub || pjTabNow() !== 'threads');
  $('pj-pane-back').classList.toggle('hidden', !inSub);
  const up = inTask && pjPaneUp().includes('/pane/') ? 'Thread' : 'Threads';
  setHTML('pj-pane-back', `‹<span class="pj-back-w"> ${up}</span>`);
  $('pj-pane-back').title = up === 'Thread' ? 'Back to the thread (Esc)' : 'Back to the list of threads (Esc)';
  $('pj-pane-back').setAttribute('aria-label', $('pj-pane-back').title.replace(' (Esc)', ''));
  $('pj-pane-full').classList.toggle('hidden', !inTask && !(inChat && paneChatSide !== 'new'));
  if (inTask) $('pj-pane-full').href = '#/tasks/' + paneTask + '/full';
  else if (inChat) $('pj-pane-full').href = `#/projects/${pageArg}/chats/${paneChatSide}`;
  $('pj-pane-full').title = inChat ? 'Open this thread in the main view' : 'Open this task as a full page';
  $('pj-pane-full').setAttribute('aria-label', $('pj-pane-full').title);
  $('pj-threads').classList.toggle('hidden', inSub || pjTabNow() !== 'threads');
  $('pj-context').classList.toggle('hidden', inSub || pjTabNow() !== 'context');
  ['threads', 'context'].forEach((k) => { const b = $('pj-tab-' + k); b.setAttribute('aria-selected', String(pjTabNow() === k)); b.tabIndex = pjTabNow() === k ? 0 : -1; b.classList.toggle('on', pjTabNow() === k); });
  $('pj-panel').setAttribute('aria-label', inRes ? 'Research' : inChat ? 'Thread' : inTask ? 'Task' : pjTabNow() === 'context' ? 'Context' : 'Threads');
  pjResizer.refresh();
}

// ---------- the Context tab ----------
// What the project's work reads from, in one place: its instructions, its memory (Settings →
// Memory facts for this project; the project conversation and its tasks' planners start with
// them), its files and its searchable files. Each section folds; "Add context" adds to any of them.
const pjCtx = { mem: null, memAt: 0, stash: null, stashFor: '', stashAt: 0, loading: false, again: '', openDirs: new Set() };
const pjCtxFolded = new Set((() => { try { const v = JSON.parse(localStorage.getItem('outpost.pjCtxFolded') || 'null'); return Array.isArray(v) ? v : []; } catch (e) { return []; } })());
async function pjCtxLoad(id, force) {
  if (pjCtx.loading) { if (force) pjCtx.again = id; return; }
  const sid = pjData && pjDataFor === id && pjIsOwner(projectById(id) || {}) ? pjData.stash_id || '' : ''; // the folder is the owner's: for the others it answers 404
  const now = Date.now();
  const wantMem = force || !pjCtx.mem || now - pjCtx.memAt > 10000;
  const indexing = pjCtx.stash && (pjCtx.stash.resources || []).some((r) => r.status && r.status !== 'ready');
  const wantStash = sid && (force || pjCtx.stashFor !== sid || now - pjCtx.stashAt > (indexing ? 2000 : 10000));
  if (!wantMem && !wantStash) return;
  pjCtx.loading = true;
  try {
    const [mem, st] = await Promise.all([wantMem ? api('/api/memory').catch(() => null) : null, wantStash ? api('/api/stash/' + encodeURIComponent(sid)).catch(() => null) : null]);
    if (mem) { pjCtx.mem = mem.memories || []; pjCtx.memAt = Date.now(); }
    if (st) { pjCtx.stash = st; pjCtx.stashFor = sid; pjCtx.stashAt = Date.now(); }
  } finally { pjCtx.loading = false; }
  if (pjCtx.again) { const next = pjCtx.again; pjCtx.again = ''; if (pageArg === next) { pjCtxLoad(next, true); return; } } // changed while that answer was on its way
  if (page === 'project' && pageArg === id && pjTab === 'context' && !paneTask) setHTML('pj-context', renderPjContext(projectById(id)));
  if (indexing || (pjCtx.stash && (pjCtx.stash.resources || []).some((r) => r.status && r.status !== 'ready'))) setTimeout(() => { if (page === 'project' && pageArg === id && pjTab === 'context') pjCtxLoad(id); }, 2000);
}
function pjCtxHead(key, name, n, extra = '') {
  const f = pjCtxFolded.has(key);
  return `<div class="pj-sec-h"><button class="pj-toggle" data-act="proj-ctx-fold" data-key="${key}" aria-expanded="${!f}"><span class="pj-chev" aria-hidden="true">${f ? '›' : '⌄'}</span><b>${name}</b><span class="pj-n">${n}</span></button><span class="spacer"></span>${extra}</div>`;
}
const PJ_FILE_ICON = '<svg class="pj-ci" viewBox="0 0 16 16" aria-hidden="true"><path d="M4 1.5h5l3 3v10H4z" fill="none" stroke="currentColor" stroke-width="1.2"/><path d="M9 1.5v3h3" fill="none" stroke="currentColor" stroke-width="1.2"/></svg>';
const PJ_DIR_ICON = '<svg class="pj-ci" viewBox="0 0 16 16" aria-hidden="true"><path d="M1.5 3.5h4l1.5 1.5h7.5v8h-13z" fill="none" stroke="currentColor" stroke-width="1.2"/></svg>';
// pjTree turns the flat file list into rows: folders (folded unless opened) then files.
function pjTree(files) {
  const dir = () => ({ dirs: Object.create(null), files: [] }), root = dir(); // no prototype: a folder may be called constructor
  files.forEach((f) => {
    const parts = f.path.split('/'); let n = root;
    parts.slice(0, -1).forEach((d) => { n = n.dirs[d] = n.dirs[d] || dir(); });
    n.files.push(f);
  });
  const count = (n) => n.files.length + Object.values(n.dirs).reduce((a, d) => a + count(d), 0);
  const rows = (n, base, depth) => Object.keys(n.dirs).sort().map((d) => {
    const path = base + d + '/', open = pjCtx.openDirs.has(path), kid = n.dirs[d];
    return `<button class="pj-crow dir pj-d${Math.min(depth, 6)}" data-act="proj-ctx-dir" data-path="${esc(path)}" aria-expanded="${open}"><span class="pj-chev" aria-hidden="true">${open ? '⌄' : '›'}</span>${PJ_DIR_ICON}<span class="pj-cn" dir="auto">${esc(d)}</span><span class="pj-cm">${count(kid)}</span></button>${open ? rows(kid, path, depth + 1) : ''}`;
  }).join('') + n.files.slice().sort((a, b) => a.path.localeCompare(b.path)).map((f) => `<button class="pj-crow pj-d${Math.min(depth, 6)}" data-act="proj-file" data-path="${esc(f.path)}" title="${esc(f.path)}"><span class="pj-chev"></span>${PJ_FILE_ICON}<span class="pj-cn" dir="auto">${esc(f.path.split('/').pop())}</span><span class="pj-cm">${bytes(f.bytes)}</span></button>`).join('');
  return rows(root, '', 0);
}
function renderPjContext(p) {
  if (!p) return '';
  const ov = pjData && pjDataFor === p.id ? pjData : null;
  const instr = (p.instructions || '').trim();
  const mem = (pjCtx.mem || []).filter((m) => m.project === p.id);
  const shared = (pjCtx.mem || []).filter((m) => !m.project).length;
  const memOff = typeof settings !== 'undefined' && settings && settings.memory_on === false;
  const files = ov ? ov.files || [] : [], total = ov ? ov.files_total || 0 : 0;
  const st = ov && ov.stash_id && pjCtx.stashFor === ov.stash_id ? pjCtx.stash : null;
  const res = st ? st.resources || [] : [];
  const sec = (key, name, n, body, extra) => `<section class="pj-sec ctx ${key}">${pjCtxHead(key, name, n, extra)}${pjCtxFolded.has(key) ? '' : body}</section>`;
  const add = (act, label) => `<button class="pj-cadd" data-act="${act}" title="${label}" aria-label="${label}">＋</button>`;
  const own = pjIsOwner(p), edit = pjCanEdit(p);
  const instrBody = instr && !edit ? `<p class="pj-cnote" dir="auto">${esc(instr).replace(/\n/g, '<br>')}</p>` // somebody who can only use the project reads them here
    : instr ? `<button class="pj-crow" data-act="proj-ctx-instr"><span class="pj-chev"></span><svg class="pj-ci" viewBox="0 0 16 16" aria-hidden="true"><path d="M3 2.5h10v11H3zM5.5 5.5h5M5.5 8h5M5.5 10.5h3" fill="none" stroke="currentColor" stroke-width="1.2"/></svg><span class="pj-cn">Project instructions</span><span class="pj-cp">${esc(instr.replace(/\s+/g, ' ').slice(0, 160))}</span></button>`
    : '<p class="pj-cnote">No instructions yet. They are standing rules every task and the project chat follow, such as the language, test style or what never to touch.' + (edit ? ' <button class="link-btn" data-act="proj-ctx-instr">Add instructions</button>' : '') + '</p>';
  const memBody = (pjCtx.mem === null ? '<p class="pj-cnote">Loading…</p>' : mem.map((m) => `<div class="pj-crow mem"><span class="pj-chev"></span><svg class="pj-ci" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="5.5" fill="none" stroke="currentColor" stroke-width="1.2"/><path d="M8 5v3.2l2 1.3" fill="none" stroke="currentColor" stroke-width="1.2"/></svg><span class="pj-cn wrap" dir="auto">${esc(m.text)}</span><span class="pj-cm">${esc(ago(m.created).replace(' ago', ''))}</span><button class="pj-rb" data-act="proj-ctx-forget" data-id="${esc(m.id)}" title="Forget" aria-label="Forget: ${esc(m.text)}">✕</button></div>`).join('')
    + `<p class="pj-cnote">${memOff ? '<b>Memory is off</b> in Settings, so none of this is used now. ' : ''}${mem.length ? '' : 'Nothing remembered for this project yet. '}The project chat and the planner of each task here start with these${shared ? `, plus ${shared} fact${shared === 1 ? '' : 's'} kept for everywhere` : ''}. <a href="#/settings">Settings → Memory</a></p>`);
  const filesBody = files.length ? `<div class="pj-tree">${pjTree(files)}</div>${total > files.length ? `<p class="pj-cnote">Showing ${files.length} of ${total} files. Download the .zip for all of them.</p>` : ''}`
    : `<p class="pj-cnote">${ov ? 'No files yet. Tasks write the project\'s files here; each task starts from them.' : 'Loading…'}</p>`;
  const resWait = !ov || (own && !!ov.stash_id && !st);
  const resBody = !own ? '<p class="pj-cnote">Only the project\'s owner can see and change these. Tasks search them for passages that match the request.</p>' : (resWait ? '<p class="pj-cnote">Loading…</p>' : res.map((r) => {
    const stTxt = r.status === 'ready' ? `${r.passages} passage${r.passages === 1 ? '' : 's'}` : r.status === 'error' || r.error ? 'could not read' : r.total ? `indexing ${r.done || 0}/${r.total}` : esc(r.status || '');
    return `<div class="pj-crow res"><span class="pj-chev"></span><span class="pj-kind">${esc((r.kind || 'text').toUpperCase().slice(0, 4))}</span><a class="pj-cn" dir="auto" href="#/artifacts/${esc(ov.stash_id)}" title="${esc(r.name)}${r.error ? ' · ' + esc(r.error) : ''}">${esc(r.name)}</a><span class="pj-cm ${r.error ? 'bad' : ''}">${stTxt}</span><button class="pj-rb" data-act="proj-ctx-unstash" data-id="${esc(r.id)}" title="Remove from searchable Artifacts" aria-label="Remove ${esc(r.name)} from searchable Artifacts">✕</button></div>`;
  }).join(''))
    + `<p class="pj-cnote">${res.length || resWait ? '' : 'No searchable files yet. '}PDF, Word, Excel, OpenDocument, CSV or text. A task's planner on a node is given the passages that match its request; they are never sent to Claude or OpenRouter, and nodes never keep them.${ov && ov.stash_id ? ` <a href="#/artifacts/${esc(ov.stash_id)}">Open them as a folder</a>` : ''}</p>`;
  return `<div class="pj-ctx-top"><span class="muted">What this project's work reads from</span><span class="spacer"></span>
      <details class="menu pj-addctx"><summary class="small">＋ Add context</summary><div class="menu-list" role="menu">
        ${edit ? '<button role="menuitem" data-act="proj-ctx-instr">Instructions…</button>' : ''}
        <button role="menuitem" data-act="proj-ctx-remember">Memory note…</button>
        ${own ? '<button role="menuitem" data-act="proj-ctx-upload">Searchable files…</button>' : ''}</div></details></div>
    ${sec('instr', 'Instructions', instr ? 1 : 0, instrBody)}
    ${sec('mem', 'Memory', pjCtx.mem === null ? '' : mem.length, memBody, add('proj-ctx-remember', 'Remember something for this project'))}
    ${sec('files', 'Files', ov ? total : '', filesBody)}
    ${sec('stash', 'Searchable files', own && !resWait ? res.length : '', resBody, own ? add('proj-ctx-upload', 'Add searchable files to Artifacts') : '')}`;
}
// Upload chosen files into the project's searchable Artifacts (made on first use) one by one.
async function pjStashUpload(fileList) {
  const id = pageArg, files = [...fileList];
  if (!files.length) return;
  const { id: sid } = await post(`/api/projects/${encodeURIComponent(id)}/stash`);
  let ok = 0;
  for (const f of files) {
    try {
      const r = await send(`/api/stash/${encodeURIComponent(sid)}/resources?name=${encodeURIComponent(f.name)}`, { method: 'POST', body: f });
      if (!r.ok) throw new Error(failText(r, await r.json().catch(() => null)));
      ok++;
    } catch (e) { toast(`${f.name}: ${e.message}`, 5000); }
  }
  if (ok) toast(`Added ${ok} document${ok === 1 ? '' : 's'} to Artifacts (searchable)`);
  await pjFetch(true); pjCtxLoad(id, true);
}
$('pj-threads-btn').onclick = () => { if (!pjWide() && pjThreadShown() && !pjPanelOpen) { pjHome(); return; } if (pjPanelOpen && pjTab !== 'threads' && !paneTask) { pjSetTab('threads'); return; } setPjPanel(!pjPanelOpen); };
$('pj-pane-back').onclick = () => { location.hash = pjPaneUp(); };
// Back from a task goes to the thread it belongs to, and from a thread to the list.
function pjPaneUp() {
  const t = paneTask && taskById(paneTask), c = t && pjConvs.find((x) => x.id === t.chat_id);
  return '#/projects/' + pageArg + (c && pjIsThread(c) ? '/pane/' + c.id : '');
}
// ---------- a thread in the pane ----------
// The pane shows a thread as the UI itself in a frame (EMBED in app.js), so the project chat and a thread
// are both live side by side. id '' empties the frame, which stops its live updates.
// The frame's address is replaced, never set through src: that would add an entry to the tab's history, and Back
// would then take the frame to the thread before while the page around it still names this one.
function pjFrame(id) {
  const f = $('pj-frame');
  f.classList.toggle('hidden', !id);
  if (!id) { if (f.dataset.chat) { f.dataset.chat = ''; f.contentWindow.location.replace('about:blank'); } return; }
  const key = pageArg + '/' + id;
  if (f.dataset.chat === key) return;
  if (id === 'new' && pjConvsFor !== pageArg) return; // it is told which chat is the project chat: drawn again when the list is here
  f.dataset.chat = key;
  pjFrameGo(f);
}
function pjFrameGo(f) {
  const [pid, id] = f.dataset.chat.split('/'), parent = id === 'new' ? '&parent=' + encodeURIComponent(pjMainChat()) : '';
  f.contentWindow.location.replace(`${location.origin}/?embed=1${parent}#/projects/${pid}/chats/${id}`);
}
// Another page can win: the empty one of a thread closed a moment before, or, on Back after a reload, the one the
// browser itself puts back in the frame. What was asked for last is opened then.
$('pj-frame').addEventListener('load', (e) => {
  const f = e.target, [pid, id] = (f.dataset.chat || '').split('/');
  try { if (id && f.contentWindow.location.hash !== `#/projects/${pid}/chats/${id}`) pjFrameGo(f); } catch (x) { /* the browser's own error page */ }
});
// The frame says where it goes: a new thread got its id, or a link in it leads somewhere else.
window.addEventListener('message', (e) => {
  if (e.origin !== location.origin || !e.data || !e.data.outpost || e.source !== $('pj-frame').contentWindow) return;
  if (threadViewMessage(e.data)) return; // a file to show beside it, or the next thread (filebeside.js, threadstep.js)
  if (e.data.esc) { if (page === 'project' && paneChatSide && !document.querySelector('.overlay:not(.hidden), .menu[open], .ctx-menu:not(.hidden)')) location.hash = '#/projects/' + pageArg; return; }
  if (e.data.thread && page === 'project' && paneChatSide === 'new') {
    $('pj-frame').dataset.chat = pageArg + '/' + e.data.thread; // already showing it: no reload
    location.replace(`#/projects/${pageArg}/pane/${e.data.thread}`);
    pjConvsFetch();
  } else if (typeof e.data.go === 'string' && /^#\//.test(e.data.go)) { location.hash = e.data.go; if (typeof e.data.say === 'string') toast(e.data.say); }
  else if (typeof e.data.show === 'string') pjShowMsg(e.data.show);
  else if (e.data.changed && page === 'project') pjConvsFetch();
});
$('pj-find-in').addEventListener('input', (e) => { pjQuery = e.target.value; renderProjectPage(); });
$('pj-find-in').addEventListener('keydown', (e) => { if (e.key === 'Escape' && pjQuery) { e.stopPropagation(); e.target.value = ''; pjQuery = ''; renderProjectPage(); } });
$('pj-tabs').onclick = (e) => { const b = e.target.closest('[data-tab]'); if (b) pjSetTab(b.dataset.tab); };
$('pj-tabs').onkeydown = (e) => { // arrow keys move between the two tabs
  if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
  e.preventDefault(); pjSetTab(pjTab === 'threads' ? 'context' : 'threads'); $('pj-tab-' + pjTab).focus();
};
// On a wide screen a task link anywhere on the project page (the Threads pane, a card in the
// conversation) opens the task inside the pane; a modified click or a phone opens its page.
$('pj-wrap').addEventListener('click', (e) => {
  if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || !pjWide() || page !== 'project') return;
  const a = e.target.closest('a[href^="#/tasks/"]');
  if (!a || a.target === '_blank' || a.id === 'pj-pane-full') return;
  const id = a.getAttribute('href').slice(8).split(/[/?#]/)[0];
  if (!id) return;
  e.preventDefault();
  location.hash = `#/projects/${pageArg}/tasks/${id}`;
});
$('pj-panel-close').onclick = () => { setPjPanel(false); $('pj-threads-btn').focus(); };
$('pj-menu').onclick = openSide;
window.addEventListener('keydown', (e) => { // Esc in the pane goes back from an open task or conversation to the list
  if (e.key === 'Escape' && !e.defaultPrevented && page === 'project' && (paneTask || paneChatSide || paneRes !== null) && !/^(INPUT|TEXTAREA|SELECT)$/.test(e.target.tagName) && !document.querySelector('.overlay:not(.hidden), .menu[open], .ctx-menu:not(.hidden)')) location.hash = pjPaneUp();
});
window.addEventListener('keydown', (e) => {
  if (e.key === 'Escape' && !e.defaultPrevented && page === 'project' && pjPanelOpen && !pjWide() && !document.querySelector('.overlay:not(.hidden)')) setPjPanel(false);
});

// ---------- Files, settings, artifacts and new-project dialogs ----------
function renderPjFiles(p) {
  const got = pjData && pjDataFor === p.id, files = (got && pjData.files) || [];
  const total = (got && pjData.files_total) || files.length;
  const sug = pjCanEdit(p) ? (p.suggestions || []).length : 0;
  setHTML('pj-files-body', `<p class="hint">${pjCanEdit(p) ? 'Project instructions are under <b>Instructions…</b> in the project\'s menu: click its name at the top of the page.' : 'Project instructions are in the <b>Context</b> tab beside the project chat.'}${sug ? ` <button class="link-btn" data-act="proj-edit" data-id="${esc(p.id)}">${sug} suggested rule${sug === 1 ? '' : 's'} waiting</button>` : ''}</p>
    <h4 class="pj-h4">Files <span class="muted">${got ? total : ''}</span></h4>
    ${files.length ? `<ul class="pj-files">${files.map((f) => `<li><a href="#" class="mono" data-act="proj-file" data-path="${esc(f.path)}">${esc(f.path)}</a><span class="muted">${bytes(f.bytes)}</span></li>`).join('')}</ul>${total > files.length ? `<p class="hint">Showing the first ${files.length}. The .zip has them all.</p>` : ''}` : `<p class="hint">${got ? 'No files yet. The first task writes them.' : 'Loading…'}</p>`}`);
}
function openPjFiles() { const p = projectById(pageArg); if (!p) return; $('pj-files-zip').href = `/api/projects/${encodeURIComponent(p.id)}/download`; renderPjFiles(p); openModal('modal-pj-files'); }

// Where a project's tasks commit to.
const pjGitTo = (p) => p.git_tasks ? 'a branch per task' : p.git_branch;
// What a token for this repository needs, and where to make one. Only github.com, gitlab.com and codeberg.org have a
// page whose address is known; elsewhere the words say where to look. A GitHub link fills the permissions in.
function gitTokenHelp(url) {
  const link = (u, text) => `<a href="${u}" target="_blank" rel="noopener noreferrer">${text}</a>`;
  const host = (/^(?:https?:\/\/|ssh:\/\/)?(?:[^@/]*@)?(?:www\.)?([^/:]+)/i.exec((url || '').trim()) || [])[1] || '';
  switch (host.toLowerCase()) {
    case 'github.com': case '': return `On GitHub: ${link('https://github.com/settings/personal-access-tokens/new?name=Outpost&contents=write&pull_requests=write&actions=read&statuses=read', 'make a fine-grained token')} (the link fills in the permissions), choose <b>Only select repositories</b> and pick this one. It needs Contents and Pull requests (read and write), Actions and Commit statuses (read). To start workflows from the project chat, set Actions to read and write.`;
    case 'gitlab.com': return `On GitLab: ${link('https://gitlab.com/-/user_settings/personal_access_tokens?name=Outpost&scopes=api,write_repository', 'make a token')} with the <b>api</b> and <b>write_repository</b> scopes. Your role in the project must be Developer or higher.`;
    case 'codeberg.org': return `On Codeberg: ${link('https://codeberg.org/user/settings/applications', 'make a token')} with <b>write:repository</b>, and <b>read:user</b> for commits in your name.`;
  }
  return 'On a server of your own: GitLab needs the <b>api</b> and <b>write_repository</b> scopes (User settings, Access tokens). Gitea and Forgejo need <b>write:repository</b>, and <b>read:user</b> for commits in your name (Settings, Applications). GitHub Enterprise needs Contents and Pull requests, read and write.';
}
// Keeps the words under a token box in step with the address above it.
function tokenHelpFor(url, help, fixed) {
  const show = () => setHTML(help, gitTokenHelp(url ? url.value : fixed));
  if (url) url.addEventListener('input', show);
  show();
}

// The three git boxes of a form. A branch per task needs pushing, and is what most people want with pull requests:
// ticking pull requests ticks it too, and it can be taken off again. In a new link, a token ticks all three until
// one of them was touched: that is what a token is for.
function gitBoxes(push, pr, tasks, branch, token, merge) {
  let own = false;
  const show = () => { if (merge && !(push.checked && pr.checked && tasks.checked)) merge.checked = false; if (branch) { branch.disabled = tasks.checked; branch.title = tasks.checked ? 'Not used while each task gets its own branch' : ''; } };
  push.onchange = () => { own = true; if (!push.checked) pr.checked = tasks.checked = false; show(); };
  pr.onchange = () => { own = true; if (pr.checked) push.checked = tasks.checked = true; show(); };
  tasks.onchange = () => { own = true; if (tasks.checked) push.checked = true; show(); };
  if (merge) merge.onchange = () => { if (merge.checked) push.checked = pr.checked = tasks.checked = true; };
  if (token) token.oninput = () => { if (!own) { push.checked = pr.checked = tasks.checked = !!token.value.trim(); show(); } };
  show();
}

// The Claude models a project can have: first "follow Settings", which names the model that is there now.
function pjModelOptions(own) {
  const def = state && state.claude_model;
  return `<option value="" ${own ? '' : 'selected'}>Default (${esc(def ? claudeName(def) : 'the one in Settings')})</option>`
    + claudeModelOptions(own) + (own && !claudeList().some((m) => m.id === own) ? `<option value="${esc(own)}" selected>${esc(own)} · no longer offered</option>` : '');
}

let pjSetWas = null; // what the settings dialog showed when it was opened
// The sections of the dialog, and which section each field sits in (for the dot that marks unsaved changes).
const PJ_SECS = [['general', 'General'], ['repo', 'Repository'], ['models', 'Models &amp; spending'], ['checks', 'Checks'], ['skills', 'Skills'], ['nodes', 'Nodes &amp; permissions']];
const PJ_SEC_OF = { name: 'general', instructions: 'general', git_push: 'repo', git_pr: 'repo', git_tasks: 'repo', finish_pulls: 'repo', git_base: 'repo', git_token: 'repo', git_ssh_key: 'repo', cg_url: 'repo', cg_rest: 'repo', ci_api: 'repo', ci_repo: 'repo', planner: 'models', claude_model: 'models', monthly_cap_usd: 'models', setup_command: 'checks', format_command: 'checks', test_command: 'checks', fix_rounds: 'checks', test_minutes: 'checks', ci_fix_limit: 'checks', review: 'checks', node_label: 'nodes', agent_commands: 'nodes' };
function pjSetFields(id) {
  const f = (k) => $('pj-set-body').querySelector(`[data-pf=${k}]`);
  const o = { instructions: $('pj-edit-instr').value, review: f('review').checked, fix_rounds: +f('fix_rounds').value, test_minutes: +f('test_minutes').value, ci_fix_limit: +f('ci_fix_limit').value, node_label: f('node_label').value };
  if (f('cg_url')) { o.cg_url = f('cg_url').value.trim(); o.cg_rest = JSON.stringify(['cg_base', 'cg_branch', 'cg_token', 'cg_key'].map((k) => f(k).value.trim()).concat(['cg_push', 'cg_pr', 'cg_tasks'].map((k) => f(k).checked))); } // Save connects it (pjConnectRepo)
  if (f('git_push')) { o.git_push = f('git_push').checked; o.git_pr = f('git_pr').checked; o.git_tasks = f('git_tasks').checked; o.finish_pulls = f('finish_pulls').checked; o.git_base = f('git_base').value.trim(); o.git_token = f('git_token').value.trim(); }
  if (f('git_ssh_key')) o.git_ssh_key = f('git_ssh_key').value.trim();
  if (f('ci_api')) { o.ci_api = f('ci_api').value; o.ci_repo = f('ci_repo').value.trim(); } // drawn once the controller has answered (ciserver.js)
  if (pjIsOwner(projectById(id) || {})) Object.assign(o, { name: $('pj-edit-name').value.trim(), planner: f('planner').value, claude_model: f('claude_model').value, monthly_cap_usd: +f('monthly_cap_usd').value || 0, setup_command: f('setup_command').value, test_command: f('test_command').value, format_command: f('format_command').value, agent_commands: f('agent_commands').value });
  return o;
}
// Marks the sections that hold something not saved yet, and names them beside Save.
function pjSetMarks(id) {
  if (!pjSetWas || pjSetWas.id !== id || !$('pj-set-note')) return;
  const changed = new Set(Object.entries(pjSetFields(id)).filter(([k, v]) => v !== pjSetWas[k]).map(([k]) => PJ_SEC_OF[k]));
  $('pj-set-body').querySelectorAll('[data-psec]').forEach((b) => b.classList.toggle('chg', changed.has(b.dataset.psec)));
  const names = PJ_SECS.filter(([k]) => changed.has(k)).map(([, t]) => t);
  setHTML('pj-set-note', names.length ? 'Unsaved changes in ' + names.join(', ') : '');
}
function pjSetSection(sec) {
  const body = $('pj-set-body');
  if (!body.querySelector(`[data-psec=${sec}]`)) sec = 'general';
  body.querySelectorAll('[data-psec]').forEach((b) => { if (b.dataset.psec === sec) b.setAttribute('aria-current', 'page'); else b.removeAttribute('aria-current'); });
  body.querySelectorAll('[data-sec]').forEach((d) => d.classList.toggle('hidden', d.dataset.sec !== sec));
  body.querySelector('.pset-body').scrollTop = 0;
  pjShowSection();
}
// On a phone the sections are one row that scrolls sideways: the open one must show.
function pjShowSection() {
  const nav = $('pj-set-body').querySelector('.pset-nav'), cur = nav.querySelector('[aria-current]');
  const n = nav.getBoundingClientRect(), c = cur.getBoundingClientRect();
  nav.scrollLeft += Math.max(0, c.right - n.right + 10) + Math.min(0, c.left - n.left - 10);
}
// A saved token or key is never shown: its row says that there is one, and Replace opens an empty box.
// Remove puts "-" in the box, which the controller takes as "forget it" when the dialog is saved.
function pjSecret(k, id, label, saved, box) {
  return `<label>${label}</label>${saved ? `<div class="pset-saved" data-secret="${k}"><span class="pset-said">One is saved, encrypted. It is never shown again.</span><button type="button" data-sdo="replace">Replace…</button><button type="button" class="danger" data-sdo="remove">Remove</button><button type="button" class="hidden" data-sdo="undo">Keep it</button></div>` : ''}<div class="${saved ? 'hidden' : ''}" data-secret-box="${k}">${box}</div>`;
}
function pjWireSecrets(id) {
  $('pj-set-body').querySelectorAll('[data-secret]').forEach((row) => {
    const k = row.dataset.secret, wrap = $('pj-set-body').querySelector(`[data-secret-box=${k}]`), input = wrap.querySelector('[data-pf]');
    const q = (w) => row.querySelector(`[data-sdo=${w}]`), said = row.querySelector('.pset-said'), was = said.textContent;
    const set = (mode) => {
      input.value = mode === 'remove' ? '-' : '';
      wrap.classList.toggle('hidden', mode !== 'replace');
      q('replace').classList.toggle('hidden', mode !== '');
      q('remove').classList.toggle('hidden', mode !== '');
      q('undo').classList.toggle('hidden', mode === '');
      said.textContent = mode === 'remove' ? 'It will be removed when you save. Whatever needs it stops working.' : mode === 'replace' ? 'The saved one is replaced when you save.' : was;
      if (mode === 'replace') input.focus(); else q(mode ? 'undo' : 'replace').focus();
      pjSetMarks(id);
    };
    q('replace').onclick = () => set('replace');
    q('remove').onclick = () => set('remove');
    q('undo').onclick = () => set('');
  });
}
const pjSetDirty = (id) => !!pjSetWas && pjSetWas.id === id && Object.entries(pjSetFields(id)).some(([k, v]) => v !== pjSetWas[k]);
const PJ_RULES_MAX = 8000; // the controller cuts the rest off (maxInstructions)
const pjRulesLong = (t) => { const n = [...t.trim()].length; return n > PJ_RULES_MAX ? `Project instructions hold at most ${PJ_RULES_MAX.toLocaleString('en-US')} characters, and these are ${n.toLocaleString('en-US')}. Shorten them, or put them in an OUTPOST.md in the files.` : ''; };
// What the project's files suggest for the empty command boxes. Filling one in is a press, and saving is still Save.
async function pjSuggestCommands(id, setup, test, line) {
  if (test.value) return;
  let s;
  try { s = await api(`/api/projects/${encodeURIComponent(id)}/suggested-commands`); } catch (e) { return; }
  if (!line.isConnected || !s.test_command || test.value) return; // another project's dialog by now, or typed meanwhile
  const withSetup = s.setup_command && !setup.value;
  line.innerHTML = `The files suggest <code>${esc(s.test_command)}</code>${withSetup ? `, with the setup command <code>${esc(s.setup_command)}</code>` : ''}. <button type="button" class="link-btn">Use it</button>`;
  line.querySelector('button').onclick = () => { test.value = s.test_command; if (withSetup) setup.value = s.setup_command; line.classList.add('hidden'); test.focus(); };
  line.classList.remove('hidden');
}

function openPjSettings(id = pageArg, focus, section) {
  const p = projectById(id); if (!p) return;
  if (!pjCanEdit(p)) { toast('You can use this project but not change it. Ask its owner for edit access.', 4000); return; }
  const own = pjIsOwner(p), pid = esc(p.id);
  const sel = (k, opts, cur, word, dflt) => `<select id="pj-set-${k}" data-pf="${k}" data-id="${pid}">${opts.map((v) => `<option value="${v}" ${(cur || 0) === v ? 'selected' : ''}>${v ? word(v) : 'Default (' + word(dflt) + ')'}</option>`).join('')}</select>`;
  const ownerOnly = own ? '' : 'readonly title="Only the owner can change the commands that run on the nodes"';
  const tick = (k, on, title, hint) => `<label class="toggle pset-tick"><input type="checkbox" data-pf="${k}" data-id="${pid}" ${on ? 'checked' : ''}><span><b>${title}</b>${hint}</span></label>`;
  const cmd = (k, label, cur, ph, hint) => `<label for="pj-set-${k}">${label}</label><input id="pj-set-${k}" data-pf="${k}" data-id="${pid}" value="${esc(cur || '')}" ${ownerOnly} placeholder="${ph}" autocomplete="off" spellcheck="false">${hint}`;
  const ssh = !!p.git_url && !/^https?:/i.test(p.git_url);
  const general = `<label for="pj-edit-name">Name</label><input id="pj-edit-name" maxlength="120" value="${esc(p.name)}" ${own ? '' : 'readonly title="Only the owner can rename the project"'}>
    <label for="pj-edit-instr">Instructions</label>
    <p class="hint">Standing rules for every task and chat in this project, added after the ones in Settings and before an <code>OUTPOST.md</code>, <code>AGENTS.md</code> or <code>CLAUDE.md</code> in the files.</p>
    <textarea id="pj-edit-instr" rows="12" spellcheck="false" placeholder="For example: Tests use pytest. Keep Python 3.9 compatible.">${esc(p.instructions || '')}</textarea>
    <div class="draft-row"><button type="button" class="small" id="pj-edit-draft" title="The project's planner reads the files and writes a first draft here. Nothing is saved until you press Save.">Draft from the files</button><span class="hint" id="pj-edit-draft-note"></span></div>
    ${(p.suggestions || []).map((s) => `<div class="note u6 nv-note"><span class="nv-grow"><b>Suggested after a failed task:</b> ${esc(s.text)} <span class="muted">(${esc(s.task_title || '')})</span></span><button class="small primary" data-act="project-suggest" data-id="${pid}" data-sid="${esc(s.id)}" data-do="add">Add to instructions</button><button class="small" data-act="project-suggest" data-id="${pid}" data-sid="${esc(s.id)}" data-do="dismiss">Dismiss</button></div>`).join('')}
    ${own ? `<div class="pset-danger"><p class="hint">Deletes the project with its tasks, chat and files. A git remote is not touched.</p><button type="button" class="danger" data-act="project-delete" data-id="${pid}">Delete project…</button></div>` : ''}`;
  const repo = !own ? '' : p.git_url ? `<div class="pset-repo"><code>${esc(p.git_url)}</code>${p.files ? `<p class="hint">Connected · ${p.files} file${p.files === 1 ? '' : 's'}</p>` : '<p class="note warn">Connected, but the project has no files from it. The repository may be empty, or nothing is on its base branch.</p>'}<p class="hint">${p.git_tasks ? 'A branch for each task' : `Commits go to branch <code>${esc(p.git_branch)}</code>`}${p.last_push ? ' · last push ' + ago(p.last_push) : ''}${p.last_pr ? ` · <a href="${esc(p.last_pr)}" target="_blank" rel="noopener">last pull request</a>` : ''}</p></div>
    ${pjSecret('git_token', p.id, 'Access token', p.git_token_set, `<input id="pj-set-token" type="password" data-pf="git_token" data-id="${pid}" aria-label="Access token" placeholder="paste a token" autocomplete="off"><p class="hint">Needed to push and to open pull requests. Stored encrypted.</p><p class="hint tok-help" id="pj-set-token-help"></p>`)}
    ${ssh ? pjSecret('git_ssh_key', p.id, 'SSH private key', p.git_ssh_key_set, `<textarea rows="3" data-pf="git_ssh_key" data-id="${pid}" aria-label="SSH private key" autocomplete="off" spellcheck="false"></textarea>`) : ''}
    <label for="pj-set-base">Base branch</label><input id="pj-set-base" data-pf="git_base" data-id="${pid}" value="${esc(p.git_base || '')}" placeholder="the repository's default branch" autocomplete="off" spellcheck="false"><p class="hint">Work starts from it and pull requests go to it. Empty means the repository's default branch.</p>
    <h4>When a task finishes</h4>
    ${tick('git_push', p.git_push, 'Push the work', 'Each finished round is committed and pushed to the server.')}
    ${tick('git_pr', p.git_pr, 'Open a pull request', 'GitHub, GitLab, Gitea or Forgejo. Needs an access token.')}
    ${tick('git_tasks', p.git_tasks, 'Give each task its own branch', 'Starts from the newest base branch, so tasks can work at the same time.')}
    ${tick('finish_pulls', p.finish_pulls, 'Merge it when its checks are green', 'Outpost merges your tasks\' pull requests into the base branch by itself. Anything unclear waits for you, and each task has a button to keep its pull request for yourself.')}`
    : `<p class="hint pset-top">Not connected to a repository. Connecting clones it and lays this project's files over it as changes. Nothing is pushed until you turn that on.</p>
    <div data-cg="${pid}">
      ${p.git_connecting ? '<p class="note" role="status">Cloning a repository into this project now. It can take a few minutes; close these settings and open them again to see the result.</p>' : p.git_connect_error ? `<p class="note warn">The last try to connect failed: ${esc(p.git_connect_error)}</p>` : ''}
      <label>Git URL <span class="hint">(https://… or ssh://… or git@host:path)</span></label><input data-pf="cg_url" data-id="${pid}" placeholder="https://github.com/me/repo.git" autocomplete="off">
      <label>Base branch <span class="hint">(work starts from it and pull requests go to it; empty = the repository's default branch)</span></label><input data-pf="cg_base" data-id="${pid}" placeholder="for example dev" autocomplete="off" spellcheck="false">
      <label>Branch to commit to <span class="hint">(made from the base branch if missing; default outpost)</span></label><input data-pf="cg_branch" data-id="${pid}" placeholder="outpost">
      <label>Access token <span class="hint">(for an HTTPS address; stored encrypted)</span></label><input data-pf="cg_token" data-id="${pid}" type="password" autocomplete="new-password">
      <p class="hint tok-help" data-pf="cg_help"></p>
      <label>or SSH private key <span class="hint">(optional; stored encrypted)</span></label><textarea rows="3" data-pf="cg_key" data-id="${pid}" autocomplete="off"></textarea>
      <label class="toggle pset-tick"><input type="checkbox" data-pf="cg_push" data-id="${pid}"><span><b>Push each finished round</b></span></label>
      <label class="toggle pset-tick"><input type="checkbox" data-pf="cg_pr" data-id="${pid}"><span><b>Also open a pull request</b>GitHub, GitLab, Gitea or Forgejo. Needs an HTTPS token.</span></label>
      <label class="toggle pset-tick"><input type="checkbox" data-pf="cg_tasks" data-id="${pid}"><span><b>Give each task its own branch</b>From the newest base branch, so tasks can work at the same time.</span></label>
      <p><button type="button" class="small primary" data-act="project-git-connect" data-id="${pid}" ${p.git_connecting ? 'disabled' : ''}>Connect repository</button></p>
      <div data-pf="cg_state" data-id="${pid}" role="status"></div>
    </div>`;
  const models = `<label for="pj-set-planner">Planner</label>
    <select id="pj-set-planner" data-pf="planner" data-id="${pid}" ${own ? '' : 'disabled title="Only the owner can change the planner"'}><option value="">Default planner (set in Settings → Tasks)</option>${plannerOptions(p.planner || '__none__')}</select>
    <p class="hint">Plans this project's tasks and answers its chat. With Claude or OpenRouter each answer is a small paid call, shown on the Usage page as "${esc(p.name)} · project chat".</p>
    <label for="pj-set-model">Claude model</label>
    <select id="pj-set-model" data-pf="claude_model" data-id="${pid}" ${own ? '' : 'disabled title="Only the owner can change the Claude model"'}>${pjModelOptions(p.claude_model || '')}</select>
    <p class="hint">Used when Claude plans or answers.</p>
    ${own ? `<label for="pj-set-cap">Monthly spending cap, US dollars</label><input id="pj-set-cap" type="number" min="0" step="1" data-pf="monthly_cap_usd" data-id="${pid}" value="${p.monthly_cap_usd || ''}" placeholder="no cap of its own"><p class="hint">${usd(p.month_spent_usd || 0)} spent this month on Claude and OpenRouter. The cap in Settings applies as well.</p>` : ''}`;
  const checks = `<p class="hint pset-top">How a task checks its work, in this order. A failure goes to the fix rounds. A task's own options still win.</p>
    ${cmd('setup_command', 'Setup command', p.setup_command, 'none, for example go mod download', '<p class="hint">Runs in the task\'s copy before its commands and tests, in place of the plan\'s. The network opens when it names an installer.</p>')}
    ${cmd('format_command', 'Format or lint check', p.format_command, 'none, for example ruff check .', '<p class="hint">Passes when it exits 0. For gofmt use <code>test -z "$(gofmt -l .)"</code></p>')}
    ${cmd('test_command', 'Test command', p.test_command, 'none, for example go test ./...', '<p class="hint">Runs on a node. Empty: the planner picks one for each task.</p><p class="hint hidden" id="pj-set-suggest"></p>')}
    <div class="row2"><div><label for="pj-set-fix_rounds">Fix rounds</label>${sel('fix_rounds', [0, 1, 2, 3, 5, 8], p.fix_rounds, (v) => v, (state && state.default_fix_rounds) || 3)}</div><div><label for="pj-set-test_minutes">Test time limit</label>${sel('test_minutes', [0, 5, 10, 30, 60], p.test_minutes, (v) => v + ' min', (state && state.default_test_minutes) || 10)}</div></div>
    <label for="pj-set-ci_fix_limit">Fix attempts after failed CI checks</label>${sel('ci_fix_limit', [...new Set([0, 1, 2, 3, 5, 20, 50, p.ci_fix_limit || 0])].sort((a, b) => a - b), p.ci_fix_limit, (v) => v, 10)}<p class="hint">With pull requests on, a task goes on fixing until the repository's checks pass, or this many tries. Spending caps still apply.</p>
    ${tick('review', p.review !== false, 'Peer review', 'Another node checks each finished part and fixes its mistakes, when one is free.')}`;
  const nodes = `<label for="pj-set-label">Node label</label><input id="pj-set-label" data-pf="node_label" data-id="${pid}" value="${esc(p.node_label || '')}" placeholder="any node"><p class="hint">Tasks run only on nodes with this label. Empty means any node.</p>
    <label for="pj-set-agent">Commands the agent runs</label>
    <select id="pj-set-agent" data-pf="agent_commands" data-id="${pid}" ${own ? '' : 'disabled title="Only the owner can change the commands that run on the nodes"'}>${[['', 'Run all, flag risky ones (default)'], ['ask_risky', 'Ask before risky commands'], ['ask_all', 'Ask before every command']].map(([v, w]) => `<option value="${v}" ${(p.agent_commands || '') === v ? 'selected' : ''}>${w}</option>`).join('')}</select>
    <p class="hint">Risky means a download piped into a shell, an upload or remote connection, <code>git push</code>, <code>sudo</code> or reading secrets. A scheduled run that nobody watches skips what would need a question.</p>
    ${own ? `<div data-always="${pid}"></div>` : ''}`;
  const skills = own ? `<div data-rkskills="${pid}"></div>` : ''; // reposkills.js
  const html = { general, repo, models, checks, skills, nodes }, secs = PJ_SECS.filter(([k]) => html[k]);
  $('pj-set-title').textContent = 'Project settings · ' + p.name;
  $('pj-set-body')._h = null; // the same HTML as last time would be skipped, and what was typed before a Cancel would still be there
  setHTML('pj-set-body', `<div class="pset-main"><nav class="pset-nav" aria-label="Sections">${secs.map(([k, t]) => `<button type="button" data-psec="${k}">${t}</button>`).join('')}</nav>
    <div class="pset-body">${secs.map(([k]) => `<div class="hidden" data-sec="${k}">${html[k]}${k === 'repo' && own && me && me.role === 'admin' ? `<div data-ci="${pid}"></div>` : ''}</div>`).join('')}</div></div>
    <div class="modal-foot pset-foot"><span class="hint" id="pj-set-note" role="status"></span><span class="spacer"></span><button data-close>Cancel</button><button class="primary" data-act="project-save" data-id="${pid}">Save</button></div>`);
  // The dialog body is built here, after the page-load binding of [data-close], so bind Cancel now.
  $('pj-set-body').querySelectorAll('[data-close]').forEach((b) => { b.onclick = () => closeModal('modal-pj-settings'); });
  const pf = (k) => $('pj-set-body').querySelector(`[data-pf=${k}]`);
  $('pj-set-body').querySelectorAll('[data-psec]').forEach((b) => { b.onclick = () => pjSetSection(b.dataset.psec); });
  if (pf('git_push')) { gitBoxes(pf('git_push'), pf('git_pr'), pf('git_tasks'), null, null, pf('finish_pulls')); tokenHelpFor(null, $('pj-set-token-help'), p.git_url); }
  pjWireSecrets(p.id);
  if (pf('cg_url')) tokenHelpFor(pf('cg_url'), pf('cg_help'));
  if (pf('cg_push')) gitBoxes(pf('cg_push'), pf('cg_pr'), pf('cg_tasks'), pf('cg_branch'), pf('cg_token'));
  if (own) pjSuggestCommands(p.id, pf('setup_command'), pf('test_command'), $('pj-set-suggest'));
  $('pj-set-body').oninput = $('pj-set-body').onchange = () => pjSetMarks(p.id);
  $('pj-edit-name').onkeydown = (e) => { if (e.key === 'Enter' && !composing(e)) { e.preventDefault(); $('pj-set-body').querySelector('[data-act=project-save]').click(); } };
  $('pj-edit-draft').onclick = async () => {
    const btn = $('pj-edit-draft'), note = $('pj-edit-draft-note'), ta = $('pj-edit-instr'); // this dialog's own: another project's may be open when the answer comes
    btn.disabled = true; note.textContent = 'Reading the files…';
    try {
      const r = await post('/api/projects/' + encodeURIComponent(p.id) + '/draft-instructions', {});
      if (!ta.isConnected) return;
      ta.value = ta.value.trim() ? ta.value.trim() + '\n\n' + r.text : r.text;
      note.textContent = 'Draft added. Edit it, then Save.';
    } catch (e) { note.textContent = e.message; }
    btn.disabled = false;
  };
  pjSetWas = { ...pjSetFields(p.id), id: p.id, saved: p.instructions || '' };
  if (!settings) api('/api/settings').then((st) => { // the names and prices of the Claude models
    settings = settings || st;
    const el = pf('claude_model');
    if (el && el.isConnected) { const v = el.value; el.innerHTML = pjModelOptions(v); el.value = v; }
  }).catch(() => {});
  pjSetSection(focus ? 'general' : section || 'general');
  openModal('modal-pj-settings');
  pjShowSection(); // again now that the dialog can be measured
  pjCiServer(p.id);
  pjAlways(p.id);
  rkLoad(p.id);
  if (focus) { const el = $(focus === 'name' ? 'pj-edit-name' : 'pj-edit-instr'); el.focus(); if (focus === 'name') el.select(); }
}

const pjCanReview = (p) => pjIsOwner(p) && /^https:\/\/(www\.)?github\.com\//i.test(p.git_url || '');
function openPjReview(id) {
  const p = projectById(id); if (!p) return;
  const pid = esc(p.id);
  $('pj-pr-body')._h = null;
  setHTML('pj-pr-body', `<p class="hint">Paste a pull request from <code>${esc(p.git_url)}</code>. The project's planner reads the changes and writes a draft review here: a model on your cluster, or Claude or OpenRouter if you chose one (then the changes are sent to that service). Nothing is posted to GitHub unless you press Post, and the draft is not kept anywhere.</p>
    <div class="pr-row"><input data-pf="pr_url" data-id="${pid}" placeholder="https://github.com/owner/repo/pull/12" autocomplete="off" aria-label="Pull request address"><button type="button" class="small primary" data-act="pr-review-draft" data-id="${pid}">Draft a review</button></div>
    <div class="hidden" data-prbox="${pid}"><p class="hint" data-pf="pr_note" data-id="${pid}"></p><textarea rows="12" data-pf="pr_text" data-id="${pid}" aria-label="Draft review" spellcheck="false"></textarea>
    <p><button type="button" class="small" data-act="pr-review-post" data-id="${pid}" title="Needs the project's GitHub token with permission to comment">Post as a comment on GitHub…</button></p></div>
    <div class="modal-foot"><button data-close>Close</button></div>`);
  $('pj-pr-body').querySelector('[data-close]').onclick = () => closeModal('modal-pj-pr');
  openModal('modal-pj-pr');
  $('pj-pr-body').querySelector('[data-pf=pr_url]').focus();
}

function openPjArts() {
  const arts = (pjData && pjData.artifacts) || [];
  setHTML('pj-arts-body', !pjData ? '<p class="hint">Loading…</p>' : arts.length ? `${pjData.artifacts_total > arts.length ? `<p class="hint">The newest ${arts.length} of ${pjData.artifacts_total}.</p>` : ''}<div class="pj-arts all">${arts.map(pjArtCard).join('')}</div>` : '<p class="hint">Nothing yet.</p>');
  openModal('modal-pj-arts');
}

// Clear project chat…: empties the conversation on screen (the first one is kept, emptied; another one is deleted,
// since a chat cannot be emptied any other way). From the menu of a project that is not open, the first one.
async function pjClearConv(pid) {
  const p = projectById(pid) || {};
  const shown = page === 'project' && pageArg === pid && chatProject === pid && chatCur ? chatCur : null;
  const main = shown ? pjMainChat() : ''; // '' when the list has not marked one: then only a thread is another one
  if (shown && (main ? shown.id !== main : shown.parent_id)) {
    if (!await askConfirm('Delete this chat? The tasks it started are kept.', { danger: true, ok: 'Delete' })) return;
    await api(`/api/chats/${encodeURIComponent(shown.id)}`, { method: 'DELETE' });
    toast('Chat deleted'); pjConvAfterRemove(shown.id); return;
  }
  if (!await askConfirm(`Clear ${p.name ? p.name + '\'s' : 'this project\'s'} chat? The tasks it started are kept.`)) return;
  await api(`/api/projects/${encodeURIComponent(pid)}/chat`, { method: 'DELETE' });
  toast('Project chat cleared');
  if (page === 'project' && pageArg === pid) { pjConvsFetch(); if (shown && chatCur && chatCur.id === shown.id) chatLoad(shown.id); }
}
// A conversation went away (deleted or moved out of the project): drop it from the list and, when it was the one on
// screen, show the most recent of those left.
function pjConvAfterRemove(id) {
  pjConvs = pjConvs.filter((c) => c.id !== id);
  if (page === 'project' && chatWant === id) { pjConvSel = ''; location.hash = '#/projects/' + pageArg; pjConvSync(); }
  pjConvsFetch();
}
// Connects the repository named in the settings window: its own button and Save both come here. What happens is said
// under the button and stays there; a toast alone was gone before a slow clone failed.
async function pjConnectRepo(id, f, button) {
  const url = f('cg_url').value.trim();
  if (!url) { toast('Give the repository URL', 4000); return false; }
  const state = f('cg_state'), buttons = [button, f('cg_url').closest('[data-cg]').querySelector('[data-act=project-git-connect]')];
  buttons.forEach((b) => { b.disabled = true; });
  state.innerHTML = '<p class="note">Cloning the repository… a large one takes a few minutes.</p>';
  state.scrollIntoView({ block: 'nearest' });
  try {
    await post(`/api/projects/${id}/git`, { git_url: url, git_base: f('cg_base').value.trim(), git_branch: f('cg_branch').value.trim(), git_token: f('cg_token').value, git_ssh_key: f('cg_key').value, git_push: f('cg_push').checked, git_pr: f('cg_pr').checked, git_tasks: f('cg_tasks').checked });
  } catch (x) {
    buttons.forEach((b) => { b.disabled = false; });
    state.innerHTML = `<p class="note warn">Not connected: ${esc(x.message)}</p>`;
    if (!state.isConnected || $('modal-pj-settings').classList.contains('hidden')) toast('The repository was not connected: ' + x.message, 8000);
    else state.scrollIntoView({ block: 'nearest' });
    return false;
  }
  buttons.forEach((b) => { b.disabled = false; });
  const pj = projectById(id); if (pj) { pj.git_url = url; delete pj.git_connect_error; }
  return true;
}
async function projectAction(act, el) {
  const id = el.dataset.id;
  const f = (k) => document.querySelector(`#modal-pj-pr [data-pf="${k}"][data-id="${id}"], #modal-pj-settings [data-pf="${k}"][data-id="${id}"]`) || document.querySelector(`[data-pf="${k}"][data-id="${id}"]`);
  if (act === 'project-delete') {
    const pj = projectById(id) || {};
    if (!pjIsOwner(pj)) { toast('Only the owner can delete this project', 4000); return; }
    const n = pj.tasks || 0;
    if (!await askConfirm(`Delete the project ${pj.name ? '"' + pj.name + '"' : ''} and all its ${n ? n + ' task' + (n === 1 ? '' : 's') + ' and threads' : 'tasks and threads'}? Its files and project chat go too; its git remote is not touched.`)) return;
    let arts = 0;
    try { arts = ((await api(`/api/projects/${id}/overview`)).artifacts || []).filter((a) => a.kind !== 'pr').length; } catch (e) {}
    let keep = false;
    if (arts) {
      // Escape or clicking outside keeps them: the safe answer.
      keep = !await askShow({ title: `This project has ${arts} artifact${arts === 1 ? '' : 's'} (outputs, uploads, searchable files). Delete them too?`, body: 'Keep them in an archive moves the uploads and task outputs to the archive folder on the controller and keeps the searchable files as their own folder under Artifacts.', yes: 'Delete artifacts', no: 'Keep in archive', danger: true });
    }
    await api(`/api/projects/${id}${keep ? '?artifacts=archive' : ''}`, { method: 'DELETE' }); toast(keep ? 'Project deleted, artifacts archived' : 'Project deleted');
    closeModal('modal-pj-settings');
    projects = (projects || []).filter((q) => q.id !== id); renderSidePins();
    if (page === 'project' && pageArg === id) location.hash = '#/projects';
  } else if (act === 'pr-review-draft') {
    const url = f('pr_url').value.trim();
    if (!url) { toast('Paste a pull request address', 4000); return; }
    el.disabled = true; el.textContent = 'Drafting…'; toast('Reading the pull request and writing a draft. On a slow node this can take a few minutes.', 6000);
    try {
      const r = await post(`/api/projects/${id}/pr-review`, { url });
      if (!f('pr_text') || $('modal-pj-pr').classList.contains('hidden')) { toast('The draft review came after its window was closed. Open it and draft it again.', 6000); return; }
      f('pr_text').value = r.draft; f('pr_note').textContent = `${r.title} · ${r.files} file${r.files === 1 ? '' : 's'}${r.cut ? ' · the diff was too big, so the model saw only part of it' : ''}. A model's draft: read and edit it before posting.`;
      const bx = document.querySelector(`#modal-pj-pr [data-prbox="${id}"]`); bx.classList.remove('hidden'); bx.dataset.url = url; // Post goes to the address that was reviewed
    } catch (x) { toast(x.message, 8000); }
    el.disabled = false; el.textContent = 'Draft a review';
  } else if (act === 'pr-review-post') {
    const text = f('pr_text').value.trim();
    if (!text) { toast('The draft is empty', 4000); return; }
    const target = el.closest('[data-prbox]').dataset.url;
    if (!await askConfirm(`Post this as a comment on ${target}? Anyone who can see the pull request will see it, under the name of the account the project's GitHub token belongs to.`)) return;
    el.disabled = true;
    try {
      const r = await post(`/api/projects/${id}/pr-review/post`, { url: target, body: text });
      toast('Posted' + (r.url ? ': ' + r.url : ''), 7000);
    } catch (x) { toast(x.message, 8000); }
    el.disabled = false;
  } else if (act === 'project-git-connect') {
    const url = f('cg_url').value.trim(), box = el.closest('[data-cg]');
    if (!await pjConnectRepo(id, f, el)) return;
    toast('Connected to the repository', 4000);
    if (pjSetWas && pjSetWas.id === id) { delete pjSetWas.cg_url; delete pjSetWas.cg_rest; }
    if (box.isConnected) {
      box.innerHTML = `<p class="hint">Connected to <code>${esc(url)}</code>.</p>`;
      if (pjSetDirty(id)) pjSetMarks(id); else closeModal('modal-pj-settings'); // the dialog stays while something in it is not saved
    }
    setProjects(await api('/api/projects')); refresh();
  } else if (act === 'project-save') {
    const name = $('pj-edit-name').value.trim();
    if (!name) { toast('Give the project a name'); pjSetSection('general'); $('pj-edit-name').focus(); return; }
    const all = pjSetFields(id), was = pjSetWas && pjSetWas.id === id ? pjSetWas : { instructions: '' };
    // Only what was changed here is sent: this dialog may have been open for an hour, and somebody else's changes stay.
    const body = Object.fromEntries(Object.entries(all).filter(([k, v]) => v !== was[k]));
    const long = 'instructions' in body && pjRulesLong(body.instructions);
    if (long) { toast(long, 6000); pjSetSection('general'); $('pj-edit-instr').focus(); return; }
    if ('instructions' in body) body.was_instructions = was.saved || '';
    // A repository typed here and saved is connected, after everything else is saved: Save used to drop it.
    if (('cg_url' in body || 'cg_rest' in body) && !all.cg_url) { toast('Give the repository URL', 5000); pjSetSection('repo'); f('cg_url').focus(); return; }
    const connect = !!all.cg_url, box = connect ? f('cg_url').closest('[data-cg]') : null;
    delete body.cg_url; delete body.cg_rest;
    // The other server's workflows are saved by their own call (projects_ci_server.go).
    if ('ci_api' in body || 'ci_repo' in body) {
      await post(`/api/projects/${id}/ci-server`, { api: all.ci_api, repo: all.ci_repo });
      if (pjSetWas && pjSetWas.id === id) Object.assign(pjSetWas, { ci_api: all.ci_api, ci_repo: all.ci_repo });
      delete body.ci_api; delete body.ci_repo;
    }
    // A new token goes first: a base branch changed in the same save is looked up with it, not with the one being replaced.
    // A removal waits: the look-up still needs the saved one.
    if (body.git_token && body.git_token !== '-' && 'git_base' in body) { await post(`/api/projects/${id}`, { git_token: body.git_token }); const t = projectById(id); if (t) t.git_token_set = true; delete body.git_token; }
    // Merging by itself is a yes to one base branch, given by its own call (projects_finish.go): again when that branch changes.
    const finish = 'finish_pulls' in body || (all.finish_pulls && 'git_base' in body);
    delete body.finish_pulls;
    const r = Object.keys(body).length ? await saveText(`/api/projects/${id}`, body, 'was_instructions') : {};
    if (!r) return; // looks at the newer text first: the dialog stays
    if ('git_base' in body && r.git_base) body.git_base = r.git_base; // an empty box took the repository's default branch
    for (const k of ['git_token', 'git_ssh_key']) if (body[k]) { body[k + '_set'] = body[k] !== '-'; delete body[k]; }
    const pj = projectById(id); if (pj) { Object.assign(pj, body); delete pj.was_instructions; }
    if (pjSetWas && pjSetWas.id === id && Object.keys(body).length) Object.assign(pjSetWas, { ...all, finish_pulls: was.finish_pulls }); // should the next call be refused, the rest is saved
    if (finish) { await post(`/api/projects/${id}/finish`, { on: all.finish_pulls }); if (pj) pj.finish_pulls = all.finish_pulls; }
    if (connect) {
      if (pjSetWas && pjSetWas.id === id) { pjSetWas.cg_url = ''; delete pjSetWas.cg_rest; } // not saved until it is connected
      const others = Object.keys(body).length > 0;
      pjSetSection('repo'); // where it says what is happening
      pjSetMarks(id);
      if (!await pjConnectRepo(id, f, el)) { if (others) toast('Your other changes were saved. The repository was not connected.', 8000); return; }
      if (pjSetWas && pjSetWas.id === id) delete pjSetWas.cg_url;
      box.innerHTML = `<p class="hint">Connected to <code>${esc(all.cg_url)}</code>.</p>`;
      setProjects(await api('/api/projects'));
    }
    toast(r.note ? 'Saved. ' + r.note : connect ? 'Saved and connected to the repository' : 'Saved', r.note ? 8000 : undefined); if (el.isConnected) closeModal('modal-pj-settings'); renderSidePins(); renderProjects(); renderSideTasks();
  } else if (act === 'project-suggest') {
    const add = el.dataset.do === 'add', sid = el.dataset.sid, note = el.closest('.note'), pj = projectById(id) || {};
    const s = (pj.suggestions || []).find((x) => x.id === sid), plus = (t) => ((t || '').trim() + '\n' + (s ? s.text : '')).trim(); // as the controller adds it
    await post(`/api/projects/${id}/suggestions/${encodeURIComponent(sid)}/${el.dataset.do}`, {});
    toast(add ? 'Added to the instructions' : 'Dismissed');
    pj.suggestions = (pj.suggestions || []).filter((x) => x.id !== sid);
    if (add) pj.instructions = plus(pj.instructions);
    // Only the note goes from the dialog, and the rule comes into the box: what was typed there and not saved yet stays.
    if (note && note.isConnected) {
      if (add && pjSetWas && pjSetWas.id === id) {
        const ta = $('pj-edit-instr'), asSaved = ta.value === pjSetWas.instructions;
        pjSetWas.saved = plus(pjSetWas.saved);
        ta.value = asSaved ? pjSetWas.saved : plus(ta.value);
        pjSetWas.instructions = asSaved ? ta.value : pjSetWas.saved;
      }
      note.remove();
      ($('pj-set-body').querySelector('[data-act=project-suggest]') || $('pj-edit-draft')).focus({ preventScroll: true });
    }
    refresh();
  } else if (act === 'project-use') {
    // The link's own navigation is cancelled by the shared data-act click handler, so go there here.
    openTaskForm({ project: id });
  }
}

// proj-* actions from the project pages (dispatched by the shared click handler).
async function pjResolve(c, on) { await post(`/api/chats/${encodeURIComponent(c.id)}/meta`, { resolved: on }); c.resolved = on; }
async function projPageAction(act, el) {
  const id = el.dataset.id;
  switch (act) {
    case 'proj-new': npGit(false); npFiles = []; npFilesDraw(); openModal('modal-newproj'); $('np-name').focus(); return;
    case 'proj-skills': openPjSettings(id, '', 'skills'); return;
    case 'proj-skills-later': rkLater(id); return;
    case 'proj-resume': await pjPause(id, 'resume'); return;
    case 'proj-pause-now': await pjPause(id, 'now'); return;
    case 'proj-planner-pick': case 'proj-settings': openPjSettings(id, '', 'models'); return;
    case 'proj-planner-settings':
      location.hash = '#/settings';
      setTimeout(() => { const a = document.querySelector('#set-nav a[href="#set-tasks"]'); if (a) a.click(); }, 150);
      return;
    case 'proj-arts': openPjArts(); return;
    case 'proj-open-ctx': setPjPanel(true); pjSetTab('context'); return;
    case 'proj-art-up': closeModal('modal-pj-arts'); await openProjArts(pageArg, el.dataset.path || '', !!el.dataset.dir); return;
    case 'proj-art-files': {
      closeModal('modal-pj-arts');
      filesOpenFor(el.dataset.task, el.dataset.path || '', !!el.dataset.path);
      const want = '#/projects/' + pageArg + '/tasks/' + el.dataset.task;
      if (curTask() !== el.dataset.task) location.hash = matchMedia('(min-width: 900px)').matches ? want : '#/tasks/' + el.dataset.task;
      return;
    }
    case 'proj-convs-all': pjConvAll = !pjConvAll; renderProjectPage(); return;
    case 'proj-conv-new': location.hash = pjWide() && pjMainChat() ? `#/projects/${pageArg}/pane/new` : `#/projects/${pageArg}/chats/new`; if (!pjWide()) setPjPanel(false); return;
    case 'proj-res-all': pjView = 'resolved'; renderProjectPage(); return;
    case 'proj-res-back': pjView = ''; renderProjectPage(); return;
    case 'proj-fold': pjFold(el.dataset.key); renderProjectPage(); return;
    case 'proj-arts-scroll': { const r = $('pj-arts-row'); if (r) r.scrollBy({ left: +el.dataset.dir * Math.max(160, r.clientWidth - 80), behavior: 'smooth' }); return; }
    case 'proj-stash': openPjStash(); return;
    case 'proj-ctx-fold': { const k = el.dataset.key; if (pjCtxFolded.has(k)) pjCtxFolded.delete(k); else pjCtxFolded.add(k); try { localStorage.setItem('outpost.pjCtxFolded', JSON.stringify([...pjCtxFolded])); } catch (e) { /* only for this visit */ } renderProjectPage(); return; }
    case 'proj-ctx-dir': { const d = el.dataset.path; if (pjCtx.openDirs.has(d)) pjCtx.openDirs.delete(d); else pjCtx.openDirs.add(d); renderProjectPage(); return; }
    case 'proj-ctx-instr': pjCloseAddMenu(); openPjEdit(pageArg); setTimeout(() => $('pj-edit-instr') && $('pj-edit-instr').focus(), 0); return;
    case 'proj-ctx-remember': {
      pjCloseAddMenu();
      const pid = pageArg; let text = '';
      for (;;) { // asked again with what was typed when it is too long or could not be saved
        text = await askText('Remember for this project', text, { ok: 'Remember', body: 'One short fact the project chat and the planner of each task here should know, such as "The dice app must stay Python 3.9 compatible." Up to 300 characters.' });
        if (text === null || !text.trim()) return;
        const n = [...text.trim().replace(/\s+/g, ' ')].length;
        if (n > 300) { toast(`A note holds at most 300 characters, and this one has ${n}`, 5000); continue; }
        try { await post('/api/memory', { text: text.trim(), project: pid, source: 'added by hand' }); break; } catch (e) { toast(e.message, 5000); }
      }
      toast('Remembered'); pjCtxLoad(pid, true); return;
    }
    case 'proj-ctx-forget':
      if (!await askConfirm('Forget this? The project stops using it from the next message or task.')) return;
      await api('/api/memory/' + encodeURIComponent(el.dataset.id), { method: 'DELETE' }); pjCtxLoad(pageArg, true); return;
    case 'proj-ctx-upload': pjCloseAddMenu(); $('pj-ctx-file').click(); return;
    case 'proj-ctx-unstash': {
      const sid = pjData && pjData.stash_id;
      if (!sid || !await askConfirm('Remove this file from the project\'s searchable Artifacts? Tasks stop searching it.')) return;
      await api(`/api/stash/${encodeURIComponent(sid)}/resources/${encodeURIComponent(el.dataset.id)}`, { method: 'DELETE' });
      await pjFetch(true); pjCtxLoad(pageArg, true); return;
    }
    case 'proj-resolve': {
      const on = !!el.dataset.on;
      const t = taskById(id);
      const s = await post(`/api/tasks/${id}/meta`, { resolved: on });
      if (t) Object.assign(t, s, { resolved: on });
      tasksSeq++; renderProjectPage(); renderSideTasks();
      toast(on ? 'Resolved' : 'Moved back to Idle'); return;
    }
    case 'proj-resolve-all': {
      const list = pjGroups(projectById(pageArg)).idle.filter((r) => r.c || canResolve(r.t));
      await Promise.all(list.map((r) => (r.c ? pjResolve(r.c, true) : post(`/api/tasks/${r.t.id}/meta`, { resolved: true }).then((x) => Object.assign(r.t, x)))));
      tasksSeq++; renderProjectPage(); toast(`Resolved ${list.length}`); return;
    }
    case 'proj-th-resolve': {
      const c = pjConvs.find((x) => x.id === id), on = !!el.dataset.on;
      if (!c) return;
      await pjResolve(c, on); renderProjectPage(); toast(on ? 'Resolved' : 'Moved back to Idle'); return;
    }
    case 'proj-file': await openPjFile(el.dataset.path, el.dataset.line); return;
    case 'proj-chat-stop': if (chatCur) { await post(`/api/chats/${encodeURIComponent(chatCur.id)}/stop`); chatLoad(chatCur.id); } return;
    case 'proj-open-stash': openPjStash(); return;
    case 'proj-edit': closeModal('modal-pj-files'); openPjEdit(id); return;
  }
}

// The git fields stay out of sight until asked for: most projects start as an empty folder. One that still holds something is shown.
function npGit(ask) { const on = ask || ['np-url', 'np-base', 'np-branch', 'np-token', 'np-key', 'np-setup', 'np-test'].some((i) => $(i).value.trim()); $('np-git').classList.toggle('hidden', !on); $('np-git-show').classList.toggle('hidden', on); $('np-git-show').setAttribute('aria-expanded', String(on)); if (ask) $('np-url').focus(); }
$('np-git-show').onclick = () => npGit(true);
gitBoxes($('np-push'), $('np-pr'), $('np-tasks'), $('np-branch'), $('np-token'));
tokenHelpFor($('np-url'), $('np-token-help'));
// Context for a new project: files and folders that are uploaded to it once it exists (its Artifacts, as a drop on the project's pane does).
let npFiles = [];
function npFilesDraw() {
  const size = npFiles.reduce((n, f) => n + f.size, 0);
  setHTML('np-files', npFiles.length ? `<span>${npFiles.length} file${npFiles.length === 1 ? '' : 's'} · ${bytes(size)}</span> <span class="muted np-names">${esc(npFiles.slice(0, 4).map((f) => f.webkitRelativePath || f.name).join(', '))}${npFiles.length > 4 ? ' and ' + (npFiles.length - 4) + ' more' : ''}</span> <button type="button" class="link-btn" id="np-clear">Remove</button>` : '');
  $('np-drop').classList.toggle('has', npFiles.length > 0);
}
function npFilesAdd(list) { const have = new Set(npFiles.map((f) => (f.webkitRelativePath || f.name) + ':' + f.size)); [...list].forEach((f) => { const k = (f.webkitRelativePath || f.name) + ':' + f.size; if (!have.has(k)) { have.add(k); npFiles.push(f); } }); npFilesDraw(); }
$('np-add').onclick = $('np-add2').onclick = () => $('np-file').click();
$('np-file').onchange = (e) => { npFilesAdd(e.target.files); e.target.value = ''; };
$('np-files').onclick = (e) => { if (e.target.id === 'np-clear') { npFiles = []; npFilesDraw(); } };
$('np-ctx').addEventListener('dragover', (e) => { if (![...e.dataTransfer.types || []].includes('Files')) return; e.preventDefault(); e.stopPropagation(); e.dataTransfer.dropEffect = 'copy'; $('np-drop').classList.add('drop-on'); });
$('np-ctx').addEventListener('dragleave', () => $('np-drop').classList.remove('drop-on'));
$('np-ctx').addEventListener('drop', async (e) => { e.preventDefault(); e.stopPropagation(); $('np-drop').classList.remove('drop-on'); try { npFilesAdd(await dropFiles(e.dataTransfer)); } catch (x) { toast(x.message, 5000); } });
$('np-go').onclick = async () => {
  const err = $('np-err'); err.classList.add('hidden');
  const goal = $('np-goal').value.trim(), long = pjRulesLong(goal);
  if (long) { err.textContent = long; err.classList.remove('hidden'); $('np-goal').focus(); return; }
  // A clone can take minutes. What is typed for another project meanwhile stays, and who went elsewhere is left there.
  const boxes = ['np-name', 'np-goal', 'np-url', 'np-base', 'np-branch', 'np-token', 'np-key', 'np-setup', 'np-test'], files = [...npFiles];
  const typed = () => JSON.stringify([...boxes.map((i) => $(i).value), $('np-push').checked, $('np-pr').checked, $('np-tasks').checked]), sent = typed();
  $('np-go').disabled = true; $('np-go').textContent = $('np-url').value.trim() ? 'Cloning…' : 'Creating…';
  try {
    const r = await post('/api/projects', { name: $('np-name').value, git_url: $('np-url').value.trim(), git_base: $('np-base').value.trim(), git_branch: $('np-branch').value.trim(), git_token: $('np-token').value, git_ssh_key: $('np-key').value,
      setup_command: $('np-setup').value, test_command: $('np-test').value, git_push: $('np-push').checked, git_pr: $('np-pr').checked, git_tasks: $('np-tasks').checked });
    // The project exists from here on: what could not be added to it is said, and the project still opens.
    let left = '';
    if (r && r.id && goal) { try { await post('/api/projects/' + encodeURIComponent(r.id), { instructions: goal }); } catch (e) { left = 'its instructions were not saved (' + e.message + ')'; } }
    if (r && r.id && files.length) { $('np-go').textContent = 'Adding files…'; const bad = await pjArtUpload(r.id, files); if (bad) left = (left ? left + ' and ' : '') + 'the files were not added (' + bad + ')'; }
    const done = typed() === sent && npFiles.every((f) => files.includes(f)), here = done && !$('modal-newproj').classList.contains('hidden');
    if (done) {
      boxes.forEach((i) => { $(i).value = ''; }); $('np-url').dispatchEvent(new Event('input'));
      $('np-push').checked = $('np-pr').checked = $('np-tasks').checked = false; gitBoxes($('np-push'), $('np-pr'), $('np-tasks'), $('np-branch'), $('np-token')); npFiles = []; npFilesDraw();
      closeModal('modal-newproj');
    }
    toast(left ? 'Project created, but ' + left : 'Project created', left ? 7000 : undefined);
    await refresh();
    if (r && r.id && here) location.hash = '#/projects/' + r.id;
  } catch (e) { err.textContent = e.message; err.classList.remove('hidden'); if ($('modal-newproj').classList.contains('hidden')) toast('The project was not created: ' + e.message, 8000); }
  $('np-go').disabled = false; $('np-go').textContent = 'Create project';
};

// Name and instructions live in the Settings dialog; these keep the old entry points.
function openPjEdit(id, focusName) { openPjSettings(id, focusName ? 'name' : 'instr'); }

// ---------- pinned projects in the sidebar ----------
function renderSidePins() {
  const pins = (projects || []).filter((p) => p.pinned);
  const el = $('side-pins');
  el.classList.toggle('hidden', !pins.length);
  setHTML(el, pins.map((p) => {
    const w = projectCounts(p.id).waiting;
    const cls = [page === 'project' && pageArg === p.id ? 'active' : '', ctxProjId === p.id ? 'menu-open' : ''].join(' ');
    return `<div class="side-pin ${cls}" data-proj="${esc(p.id)}"><a class="side-pin-link" href="#/projects/${esc(p.id)}" aria-keyshortcuts="Shift+F10 F2 Delete">
      <span class="side-pin-name" dir="auto">${esc(p.name)}</span>${w ? `<span class="side-pin-n" title="${w} need${w === 1 ? 's' : ''} you">${w}</span>` : ''}</a>
      <button class="side-task-more" data-proj-menu="${esc(p.id)}" aria-haspopup="menu" aria-expanded="${ctxProjId === p.id}" aria-label="Actions for ${esc(p.name)}" title="Actions">⋯</button></div>`;
  }).join(''));
}

// ---------- project context menu ----------
// Right-click a project (its card, its pinned row in the sidebar, or the title
// on its page), press its ⋯ button, hold a finger on it, or press Shift+F10 /
// the menu key on a focused one. F2 opens Settings and Delete deletes directly.
let ctxProjId = null, ctxProjReturn = null;
function openProjMenu(id, x, y, from) {
  const p = projectById(id);
  if (!p) return;
  closeTaskMenu(false); closeProjMenu(false); closeGroupCtx(false);
  ctxProjId = id; ctxProjReturn = from || null;
  const item = (act, text, extra = '') => `<button role="menuitem" tabindex="-1" data-pctx="${act}" ${extra}>${text}</button>`;
  const m = $('proj-ctx');
  const own = pjIsOwner(p), edit = pjCanEdit(p);
  // One menu everywhere (the name in the project's header, a right-click on its card or pin). A letter beside an item runs it while the menu is open.
  const here = page === 'project' && pageArg === id; // Files and the like open on the project's own page
  const k = (key) => `<span class="kbd">${key}</span>`;
  m.innerHTML = [
    own ? item('pin', (p.pinned ? 'Unpin' : 'Pin') + k('P'), 'data-key="p"') : '',
    own ? item('rename', 'Rename…' + k('R'), 'data-key="r"') : '',
    edit ? item('settings', 'Instructions…' + k('I'), 'data-key="i"') : '',
    edit ? item('settings-all', 'Settings…' + k('S'), 'data-key="s"') : '',
    own ? item('share', 'Share…') : '',
    edit ? item(p.paused_at ? 'resume' : 'pause', p.paused_at ? 'Resume project' : 'Pause project') : '',
    '<hr>',
    here ? item('files', 'Files' + k('F'), 'data-key="f"') : '',
    pjCanReview(p) ? item('review', 'Review a pull request…') : '',
    here && typeof chatCur !== 'undefined' && chatCur && chatShows(chatCur.id) && (chatCur.messages || []).length ? item('export', 'Export project chat…') : '',
    here && own ? item('stash', 'Searchable files') : '',
    item('download', 'Download files (.zip)'),
    here ? '' : item('open-tab', 'Open in new tab'),
    here ? '' : item('new-task', 'New task in this project'),
    item('copy-link', 'Copy link'),
    own ? item('duplicate', 'Duplicate' + k('D'), 'data-key="d"') : '',
    '<hr>',
    item('clear-chat', 'Clear project chat…'),
    own ? item('delete', 'Delete…' + k('Del'), 'class="danger" data-key="delete"') : '',
    here ? '<hr>' + item('all', 'All projects') : '',
  ].join('');
  m.setAttribute('aria-label', `Actions for ${p.name}`);
  m.classList.remove('hidden');
  const r = m.getBoundingClientRect(), pad = 6;
  m.style.left = Math.max(pad, Math.min(x, innerWidth - r.width - pad)) + 'px';
  m.style.top = Math.max(pad, Math.min(y, innerHeight - r.height - pad)) + 'px';
  projMenuMarks();
  m.querySelector('button').focus();
}
function closeProjMenu(restoreFocus = true) {
  const m = $('proj-ctx');
  if (!m || m.classList.contains('hidden')) return;
  m.classList.add('hidden'); m.innerHTML = '';
  ctxProjId = null;
  projMenuMarks();
  if (restoreFocus && ctxProjReturn && document.body.contains(ctxProjReturn)) ctxProjReturn.focus();
  ctxProjReturn = null;
}
// projMenuMarks highlights the item whose menu is open without re-rendering it,
// so focus and the card under the pointer stay put.
function projMenuMarks() {
  document.querySelectorAll('[data-proj]').forEach((el) => el.classList.toggle('menu-open', el.dataset.proj === ctxProjId));
  document.querySelectorAll('[data-proj-menu]').forEach((b) => b.setAttribute('aria-expanded', String(b.dataset.projMenu === ctxProjId)));
  $('pj-name-btn').setAttribute('aria-expanded', String(!!ctxProjId && ctxProjId === pageArg && page === 'project'));
}
const projLink = (id) => location.origin + location.pathname + '#/projects/' + id;

async function deleteProject(id) {
  const p = projectById(id); if (!p) return;
  await projectAction('project-delete', { dataset: { id } });
  refresh();
}

async function runProjMenu(act, id) {
  const p = projectById(id);
  closeProjMenu(!['settings', 'settings-all', 'rename', 'files', 'review', 'duplicate', 'share'].includes(act));
  if (!p) return;
  try {
    switch (act) {
      case 'open-tab': openTab('#/projects/' + id); break;
      case 'share': openPjShare(id); break;
      case 'pause': await pjPause(id, 'pause'); break;
      case 'resume': await pjPause(id, 'resume'); break;
      case 'pin':
        await post(`/api/projects/${id}`, { pinned: !p.pinned }); p.pinned = !p.pinned;
        renderSidePins(); if (page === 'projects') renderProjects();
        toast(p.pinned ? 'Pinned to the sidebar' : 'Unpinned'); break;
      case 'new-task':
        openTaskForm({ project: id }); break;
      case 'duplicate': if (p.git_url) openPjDup(p); else await duplicateProject(id, false); break;
      case 'copy-link': await copyText(projLink(id)); toast('Link copied'); break;
      case 'download': location.href = `/api/projects/${encodeURIComponent(id)}/download`; break;
      case 'settings': openPjSettings(id, 'instr'); break;
      case 'rename': openPjSettings(id, 'name'); break;
      case 'settings-all': openPjSettings(id); break;
      case 'files': openPjFiles(); break;
      case 'review': openPjReview(id); break;
      case 'stash': openPjStash(); break;
      case 'all': location.hash = '#/projects'; break;
      case 'export': chatExportOpen(); break;
      case 'clear-chat': await pjClearConv(id); break;
      case 'delete': await deleteProject(id); break;
    }
  } catch (e) { toast(e.message, 4000); }
}

// duplicateProject copies a project; detach leaves the copy without its git repository.
async function duplicateProject(id, detach) {
  const at = pageArg;
  const r = await post(`/api/projects/${encodeURIComponent(id)}/duplicate`, { detach });
  await refresh();
  toast(`Made ${r.name}: the files, settings and instructions are copied; tasks and the project chat are not` + (detach ? '; it is not connected to the repository' : ''), 4000);
  if (page === 'project' && pageArg === at) location.hash = '#/projects/' + r.id; // not away from what was opened meanwhile
}
// A git project asks first: the copy would share the repository and its branch.
function openPjDup(p) {
  setHTML('pj-dup-body', `<div class="note warn">⚠ <b>${esc(p.name)}</b> is connected to <code>${esc(p.git_url)}</code> (branch <code>${esc(p.git_branch)}</code>).</div>
    <p class="hint">A copy that keeps the repository shares that branch: if you later turn pushing on in both, their commits land on the same branch. Pushing and pull requests start off in the copy either way.</p>
    <p class="hint"><b>Disconnect</b> makes the copy a plain folder with the same files, without the git history or the git settings.</p>
    <div class="modal-foot"><button data-dup="cancel">Cancel</button><span class="spacer"></span><button data-dup="keep">Keep the repository attached</button><button class="primary" data-dup="detach">Disconnect the copy</button></div>`);
  $('pj-dup-body').querySelectorAll('[data-dup]').forEach((b) => {
    b.onclick = async () => {
      const how = b.dataset.dup;
      closeModal('modal-pj-dup');
      if (how === 'cancel') return;
      try { await duplicateProject(p.id, how === 'detach'); } catch (e) { toast(e.message, 4000); }
    };
  });
  openModal('modal-pj-dup');
}

(function wireProjMenu() {
  const m = $('proj-ctx');
  const roots = [$('side-pins'), $('projects-list'), document.querySelector('.pj-bar .pj-title')];
  const linkOf = (el) => el.querySelector('.side-pin-link, .pj-card-link') || el;
  const idOf = (el) => el.dataset.proj || pageArg;
  roots.forEach((root) => {
    const sel = root.classList.contains('pj-title') ? '.pj-title' : '[data-proj]';
    root.addEventListener('contextmenu', (e) => {
      const el = e.target.closest(sel);
      if (!el || e.target.closest('select')) return;
      e.preventDefault();
      if (e.clientX || e.clientY) openProjMenu(idOf(el), e.clientX, e.clientY, linkOf(el));
      else { const r = el.getBoundingClientRect(); openProjMenu(idOf(el), Math.min(r.right - 24, r.left + 200), r.top + 28, linkOf(el)); }
    });
    longPress(root, sel, (el, x, y) => openProjMenu(idOf(el), x, y, linkOf(el)));
    root.addEventListener('keydown', (e) => {
      if (e.target.tagName === 'INPUT' || e.target.tagName === 'SELECT') return;
      const el = e.target.closest('[data-proj]');
      if (!el || !e.target.matches('.side-pin-link, .pj-card-link')) return;
      if (e.key === 'F2') { e.preventDefault(); openPjSettings(el.dataset.proj, 'name'); }
      else if (e.key === 'Delete') { e.preventDefault(); deleteProject(el.dataset.proj); }
    });
  });
  document.addEventListener('click', (e) => {
    const b = e.target.closest('[data-proj-menu], #pj-name-btn');
    if (!b) return;
    e.preventDefault(); e.stopPropagation();
    const id = b.dataset.projMenu || pageArg;
    if (ctxProjId === id) { closeProjMenu(); return; }
    const r = b.getBoundingClientRect();
    openProjMenu(id, r.left, r.bottom + 4, b);
  }, true);
  m.addEventListener('click', (e) => {
    const b = e.target.closest('[data-pctx]');
    if (b) runProjMenu(b.dataset.pctx, ctxProjId);
  });
  menuKeys(m, closeProjMenu);
  m.addEventListener('keydown', (e) => { // the letter shown beside an item
    if (e.ctrlKey || e.metaKey || e.altKey) return;
    const key = e.key === 'Backspace' ? 'delete' : e.key.toLowerCase();
    const b = [...m.querySelectorAll('[data-key]')].find((x) => x.dataset.key === key);
    if (b) { e.preventDefault(); b.click(); }
  });
  document.addEventListener('pointerdown', (e) => { if (ctxProjId && !m.contains(e.target) && !e.target.closest('[data-proj-menu], #pj-name-btn')) closeProjMenu(false); });
  $('side-scroll').addEventListener('scroll', () => closeProjMenu(false));
  window.addEventListener('resize', () => closeProjMenu(false));
  window.addEventListener('hashchange', () => closeProjMenu(false));
})();

// The conversation rows in the Threads pane and the ⋯ in the conversation's header open the chat menu (groups.js).
$('pj-threads').addEventListener('click', (e) => {
  const main = e.target.closest('.pj-conv-row .pj-row-main');
  if (main && pjWide() && e.button === 0 && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey) { // a thread opens in this pane, the project chat stays
    e.preventDefault(); location.hash = `#/projects/${pageArg}/pane/${main.closest('.pj-conv-row').dataset.chat}`; return;
  }
  if (!pjWide() && main) setPjPanel(false); // on a phone the pane is a sheet: choosing a conversation closes it
  const b = e.target.closest('[data-chat-menu]');
  if (!b) return;
  e.preventDefault(); e.stopPropagation();
  if (ctxChat === b.dataset.chatMenu) { closeGroupCtx(); return; }
  const r = b.getBoundingClientRect();
  openChatMenu(b.dataset.chatMenu, Math.max(6, r.right - 200), r.bottom + 4, b);
});
$('pj-threads').addEventListener('contextmenu', (e) => {
  const row = e.target.closest('.pj-conv-row');
  if (!row) return;
  e.preventDefault();
  openChatMenu(row.dataset.chat, e.clientX, e.clientY, row.querySelector('.pj-row-main'));
});
longPress($('pj-threads'), '.pj-conv-row', (el, x, y) => openChatMenu(el.dataset.chat, x, y, el.querySelector('.pj-row-main')));
$('chat-more').addEventListener('click', (e) => {
  e.preventDefault(); e.stopPropagation();
  if (!chatCur) return;
  if (ctxChat === chatCur.id) { closeGroupCtx(); return; }
  const r = $('chat-more').getBoundingClientRect();
  openChatMenu(chatCur.id, Math.max(6, r.right - 210), r.bottom + 4, $('chat-more'));
});
function pjCloseAddMenu() { const d = document.querySelector('.pj-addctx'); if (d) d.open = false; }
$('pj-ctx-file').onchange = async (e) => { const f = e.target.files; try { await pjStashUpload(f); } catch (x) { toast(x.message, 5000); } e.target.value = ''; };

// The task pane of the Chat page: closing it goes back to the chat's own address.
const chatPaneResizer = sideResizer({ wrap: $('chat-wrap'), panel: $('chat-pane'), cssVar: '--pj-panel-w', key: 'outpost.pjTaskW', def: 640, frac: 0.6, min: 380, max: 1200, label: 'Resize the task pane' }); // a task gets most of the room: 60% until the person drags it
$('chat-pane-close').onclick = () => { location.hash = '#/chat/' + pageArg; };

// "11m ago" under a message in a project conversation.
function pjAgo(at) {
  const t = new Date(at).getTime(); if (isNaN(t)) return '';
  const s = Math.max(0, Math.round((srvNow() - t) / 1000));
  if (s < 60) return 'just now';
  if (s < 3600) return Math.floor(s / 60) + 'm ago';
  if (s < 86400) return Math.floor(s / 3600) + 'h ago';
  return Math.floor(s / 86400) + 'd ago';
}
// The thread's status card: the tasks its messages started, done / current / waiting, as in the project chat's pane.
function pjThreadCard() {
  const ids = []; ((chatCur && chatCur.messages) || []).forEach((m) => (m.tasks || []).forEach((id) => { if (!ids.includes(id)) ids.push(id); }));
  const list = ids.map((id) => (tasks || []).find((t) => t.id === id)).filter(Boolean);
  if (list.length < 2) return ''; // one is shown with its steps where it was started
  const row = (t) => {
    const done = t.status === 'done', work = WORKING.includes(t.status);
    const mark = done ? '<span class="pj-ck done">✓</span>' : work ? statusIcon('work') : t.needs_you ? '<span class="pj-ck needs">!</span>' : '<span class="pj-ck">○</span>';
    return `<a class="pj-step ${done ? 'done' : ''}" href="${pjTaskHref(t)}">${mark}<span class="pj-step-t" dir="auto">${esc(t.title)}</span><span class="pj-tmeta">${esc(pjTaskMeta(t))}</span></a>`;
  };
  return `<div class="pj-stepcard">${list.map(row).join('')}</div>`;
}
