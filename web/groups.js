'use strict';
// Sidebar groups (groups.go). Loads after app.js and shares its globals.
// The sidebar list is Pinned, then one collapsible section per group, then No group.
// Inside a group, working, waiting and lately failed items come first by status (statusRank in app.js); finished tasks, old failures and idle chats follow newest first under date headings (sideDayBucket).
// Tasks and chats both live in it. Move an item into a group by dragging its row onto
// a group, or from the row's menu: Move to group ▸.

let groups = [], sideChats = [], sideArchived = [], groupsAt = 0, sideSeq = 0, groupsPushed = false, groupsGot = 0, chatsGot = 0; // groupsGot, chatsGot: how often each list was pushed; groupsPushed: the state stream carries groups and chats
const lsGet = (k) => { try { return localStorage.getItem(k); } catch (e) { return null; } };
const lsSet = (k, v) => { try { localStorage.setItem(k, v); } catch (e) {} };
let groupClosed = (() => { try { return JSON.parse(lsGet('outpost.groupclosed') || '{}') || {}; } catch (e) { return {}; } })();
let sideDragging = false, addingGroup = false, pendingMove = null, renamingGroupId = null, ctxGroup = null, ctxChat = null;
const GROUP_COLORS = ['blue', 'green', 'purple', 'amber', 'red', 'teal'];
const groupById = (id) => groups.find((g) => g.id === id);
// A chat is looked up among the sidebar's (plain) chats, a project's conversations in its Threads pane, and the one on screen.
// A plain chat that holds nothing but the task it started is shown once, as that task (its row opens the chat with the
// task beside it). A search or filter lists it again, so its text can still be found.
const soloTaskChat = (c, withTask) => !c.project_id && !c.busy && c.messages <= 2 && withTask.has(c.id); // withTask: the ids of the chats that started a task
const chatById = (id) => sideChats.find((c) => c.id === id) || sideArchived.find((c) => c.id === id) || (typeof pjConvs !== 'undefined' && pjConvs.find((c) => c.id === id)) || (typeof chatCur !== 'undefined' && chatCur && chatCur.id === id ? chatCur : null);

// refreshGroups fetches the group list and the chat list for the sidebar (at most every 2.5 s unless forced).
// On the state stream they arrive with the state instead; this is the polling fallback.
async function refreshGroups(force) {
  if (!force && Date.now() - groupsAt < 2500) return;
  groupsAt = Date.now();
  const seq = sideSeq, gGot = groupsGot, cGot = chatsGot;
  const showArch = $('sf-show') && $('sf-show').value === 'archived';
  const [g, c, a] = await Promise.all([api('/api/groups').catch(() => null), api('/api/chats').catch(() => null), showArch ? api('/api/chats?archived=1').catch(() => null) : null]);
  if (seq !== sideSeq) return; // an edit happened meanwhile; the next poll has it
  if (g && gGot === groupsGot) groups = g; // else newer ones were pushed while this was on its way
  if (c && cGot === chatsGot) sideChats = c;
  if (a) sideArchived = a;
  renderSideTasks();
}

function groupTag(g, last) { return g ? `<span class="gtag gc-${esc(g.color)}"><i></i>${esc(g.name)}</span>${last ? '' : ' · '}` : ''; }

function sideChatHTML(c, tagGroup, snip) {
  const cls = [page === 'chat' && pageArg === c.id ? 'active' : '', ctxChat === c.id ? 'menu-open' : ''].join(' ');
  return `<div class="side-task side-chat ${cls}" draggable="true" data-chat="${esc(c.id)}">
    <a href="#/chat/${esc(c.id)}" class="side-task-link" draggable="false" title="${esc((c.title || 'New chat') + '\n' + (c.busy ? (c.busy === 'waiting' ? 'Waiting for a node' : 'Answering') : 'Chat') + ' · ' + ago(c.updated))}" aria-keyshortcuts="Shift+F10 Delete">
      ${statusIcon(c.busy ? 'chatbusy' : 'chat')}
      <span class="side-task-text">${sideTitleLine(c.id, `<span class="side-task-title" dir="auto">${esc(c.title)}</span>`)}
      ${sideMetaHTML(groupTag(tagGroup, true))}${snipHTML(snip)}</span></a>
    <button class="side-task-more" data-chat-menu="${esc(c.id)}" aria-haspopup="menu" aria-expanded="${ctxChat === c.id}" aria-label="Actions for ${esc(c.title)}" title="Actions">⋯</button></div>`;
}

function groupHeadHTML(g, count, needs, closed) {
  const name = renamingGroupId === g.id
    ? `<input class="side-rename" id="group-rename" value="${esc(g.name)}" maxlength="40" aria-label="New name for this group">`
    : `<span class="gname" dir="auto">${esc(g.name)}</span>`;
  const badge = needs ? `<span class="gamb" title="${needs} need${needs === 1 ? 's' : ''} you">${needs}</span>` : `<span class="gct">${count}</span>`;
  return `<div class="gsec-h gc-${esc(g.color)}${ctxGroup === g.id ? ' menu-open' : ''}" data-gtoggle="${esc(g.id)}" tabindex="0" role="button" aria-expanded="${!closed}" aria-keyshortcuts="Shift+F10 F2 Delete">
    <span class="gchev" aria-hidden="true">${closed ? '▸' : '▾'}</span><i class="gsq" aria-hidden="true"></i>${name}${badge}
    <button class="gmore" data-group-menu="${esc(g.id)}" aria-haspopup="menu" aria-label="Actions for ${esc(g.name)}" title="Actions">⋯</button></div>`;
}

// renderSideTasks draws the sidebar list. A rename or a drag in progress must survive polling.
// sideDayBucket names the date heading a finished task or idle chat sits under in the sidebar.
function sideDayBucket(t, start) { // start: when today began
  const day = 864e5;
  if (t >= start) return 'Today';
  if (t >= start - day) return 'Yesterday';
  if (t >= start - 7 * day) return 'Previous 7 days';
  if (t >= start - 30 * day) return 'Previous 30 days';
  return 'Older';
}
// Years of use leave thousands of finished tasks and chats, and the whole list is drawn again whenever one of them
// changes. So each section draws what works, waits or failed lately (its first `top` rows) and the newest of the rest;
// a button adds more.
const SIDE_ROWS = 150;
const SIDE_FAIL_DAYS = 30; // a failure nobody touched for this long no longer sits above newer work, but under its date
const sideMore = {}; // extra rows asked for, by section: a group's id, '_none' or '_archived'
const sideOpen = (i) => (i.t ? curTask() === i.t.id : page === 'chat' && pageArg === i.c.id); // the open item always has its row
const sideRows = (key, list, top) => { const n = top + SIDE_ROWS + (sideMore[key] || 0); return list.filter((i, k) => k < n || sideOpen(i)); };
function sideMoreHTML(key, list, top) {
  const left = list.length - sideRows(key, list, top).length;
  return left > 0 ? `<p class="side-empty side-morerow"><button class="link-btn" data-side-more="${esc(key)}">Show ${Math.min(SIDE_ROWS, left)} more</button> · ${left.toLocaleString()} not shown</p>` : '';
}
function renderSideTasks(force) {
  if (!tasks || ((renamingId || renamingGroupId) && !force) || sideDragging) return;
  renderGroupBar();
  sideDupWhen = new Map();
  if ($('sf-show').value === 'archived') { // only the archived chats, newest first; Unarchive is in each row's menu
    const list = sideArchived.map((c) => ({ c, g: '', time: new Date(c.updated).getTime() })).filter(sfKeep).sort((a, b) => b.time - a.time);
    setHTML('side-tasks', `<p class="side-empty sf-count" role="status">${list.length ? `${list.length} archived chat${list.length === 1 ? '' : 's'}` : 'No archived chats.'} <button class="link-btn" data-sf-clear>Show active</button></p>` + sideRows('_archived', list, 0).map((i) => sideChatHTML(i.c, null, sfSnippet('chat', i.c.id))).join('') + sideMoreHTML('_archived', list, 0));
    return;
  }
  if (!tasks.length && !sideChats.length && !groups.length) { setHTML('side-tasks', `<p class="side-empty">Tasks and chats you start show up here.</p>`); return; }
  const pnames = {};
  (projects || []).forEach((p) => { pnames[p.id] = p.name; });
  const withTask = new Set(tasks.map((t) => t.chat_id).filter(Boolean));
  const today = new Date().setHours(0, 0, 0, 0);
  const gid = (x) => (groupById(x.group_id) ? x.group_id : '');
  sfProjectOptions();
  const filtering = sfActive();
  const items = tasks.map((t) => ({ t, g: gid(t), time: new Date(t.created).getTime() }))
    .concat(sideChats.filter((c) => filtering || !soloTaskChat(c, withTask)).map((c) => ({ c, g: gid(c), time: new Date(c.updated).getTime() })))
    .filter(sfKeep);
  const byNewest = (a, b) => b.time - a.time;
  const snip = (it) => sfSnippet(it.t ? 'task' : 'chat', it.t ? it.t.id : it.c.id);
  const html = (it, tag) => it.t ? sideTaskHTML(it.t, pnames[it.t.project_id], tag ? groupById(it.g) : null, snip(it)) : sideChatHTML(it.c, tag ? groupById(it.g) : null, snip(it));
  const iconKey = (it) => it.t ? taskIconKey(it.t) : (it.c.busy ? 'chatbusy' : 'chat');
  const failOld = srvNow() - SIDE_FAIL_DAYS * 864e5;
  const rank = (it) => { const k = iconKey(it); return statusRank(['failed', 'testfail'].includes(k) && new Date(it.t.updated).getTime() < failOld ? 'done' : k); };
  // Working, waiting and lately failed items stay on top by status; finished tasks and idle chats follow newest first, under date headings.
  const SETTLED = statusRank('stopped');
  const settled = (it) => rank(it) >= SETTLED;
  items.forEach((it) => { if (it.t && settled(it)) it.time = new Date(it.t.updated).getTime(); }); // an old task that was followed up today finished today
  const byStatus = (a, b) => (settled(a) && settled(b) ? 0 : rank(a) - rank(b)) || byNewest(a, b);
  const pinned = items.filter((i) => i.t && i.t.pinned).sort(byNewest);
  const rest = items.filter((i) => !(i.t && i.t.pinned));
  sideDupWhen = new Map(); // same-title neighbours in the order shown get a time (USE-2)
  const searching = !!sfQ.trim(); // results are alike in the words looked for: each one gets its time
  const dupMark = (list) => list.forEach((it, i) => {
    if (searching) { sideDupWhen.set(it.t ? it.t.id : it.c.id, sideWhenText(it.time)); return; }
    const title = (x) => ((x.t ? x.t.title : x.c.title) || '').trim().toLowerCase();
    if (!title(it) || !((list[i - 1] && title(list[i - 1]) === title(it)) || (list[i + 1] && title(list[i + 1]) === title(it)))) return;
    sideDupWhen.set(it.t ? it.t.id : it.c.id, sideWhenText(it.time));
  });
  const lists = new Map(groups.concat([null]).map((g) => [g ? g.id : '', []]));
  rest.forEach((i) => lists.get(i.g).push(i));
  lists.forEach((list) => dupMark(list.sort(byStatus)));
  dupMark(pinned);
  const pinHTML = pinned.length ? `<div class="side-group">Pinned</div>` + pinned.map((i) => html(i, true)).join('') : '';
  // One collapsible section per group, then No group. Inside a group the order is by status.
  const sec = (g) => {
    const id = g ? g.id : '';
    const list = lists.get(id);
    const top = list.filter((i) => !settled(i)).length;
    const nd = list.filter((i) => i.t && taskTone(i.t) === 'needs').length;
    if ((!g || filtering) && !list.length) return '';
    const bare = !g && !groups.length; // no groups yet: the "No group" header would only be noise
    const closed = !bare && !!groupClosed[id || '_none'];
    const head = g ? groupHeadHTML(g, list.length, nd, closed)
      : bare ? '' : `<div class="gsec-h gc-none" data-gtoggle="_none" tabindex="0" role="button" aria-expanded="${!closed}"><span class="gchev" aria-hidden="true">${closed ? '▸' : '▾'}</span><i class="gsq" aria-hidden="true"></i><span class="gname">No group</span><span class="gct">${list.length}</span></div>`;
    const days = new Set(list.filter(settled).map((i) => sideDayBucket(i.time, today)));
    let last = null;
    const body = list.length ? sideRows(id || '_none', list, top).map((i) => {
      const b = settled(i) && days.size > 1 ? sideDayBucket(i.time, today) : ''; // no headings when everything is from the same day
      const h = b && b !== last ? `<div class="side-group side-day">${b}</div>` : '';
      if (b) last = b;
      return h + html(i, false);
    }).join('') + sideMoreHTML(id || '_none', list, top) : (g ? `<p class="side-empty gempty">Drag a task or chat here.</p>` : '');
    return `<div class="gsec${closed ? ' closed' : ''}" data-gsec="${esc(id)}">${head}${body}</div>`;
  };
  const out = pinHTML + groups.map(sec).join('') + sec(null);
  const head = filtering ? `<p class="side-empty sf-count" role="status">${sfCountText(items.length)}</p>` : '';
  $('side-tasks').classList.toggle('searching', searching);
  setHTML('side-tasks', head + (out || (filtering ? '' : `<p class="side-empty">Nothing here yet.</p>`)));
}

// ---------- search and filters ----------
// The search box matches every word against titles at once, and asks the
// controller (GET /api/search, tasks_search.go) for tasks and chats whose
// prompt, plan or messages contain them; those rows show a snippet. The Filter
// panel narrows by status, project and last activity. Nothing is remembered
// across reloads, so no task stays hidden by a forgotten filter.
let sfQ = '', sfMore = 0, sfHits = new Map(), sfSeq = 0, sfTimer = null;
const sfWords = () => fold(sfQ).replace(/"/g, ' ').split(/\s+/).filter(Boolean);
function sfActive() { return !!(sfQ.trim() || $('sf-status').value || $('sf-project').value || $('sf-age').value || $('sf-show').value); }
function sfSnippet(kind, id) { const h = sfQ.trim() && sfHits.get(kind + ':' + id); return h && h.snippet ? h.snippet : ''; }
function snipHTML(s) { return s ? `<span class="side-snip" dir="auto">${esc(s)}</span>` : ''; }
function sfCountText(n) { return n ? `${n} match${n === 1 ? '' : 'es'}${sfQ.trim() && sfMore ? ` · ${sfMore} older not shown` : ''}` : 'Nothing matches. <button class="link-btn" data-sf-clear>Clear search and filters</button>'; }
function sfKeep(it) {
  const st = $('sf-status').value, pr = $('sf-project').value, age = $('sf-age').value;
  const t = it.t;
  if (st) {
    if (!t) { if (st !== 'running' || !it.c.busy) return false; }
    else if (st === 'needs' ? taskTone(t) !== 'needs'
      : st === 'running' ? !(ACTIVE.includes(t.status) && taskTone(t) !== 'needs')
        : st === 'resolved' ? !t.resolved
          : t.status !== st) return false;
  }
  if (pr && (pr === '_none' ? t && t.project_id : !t || t.project_id !== pr)) return false;
  if (age) {
    const upd = new Date(t ? t.updated : it.c.updated).getTime(), days = (srvNow() - upd) / 864e5;
    if (age === 'old' ? days < 30 : days > +age) return false;
  }
  const words = sfWords();
  if (!words.length) return true;
  const title = fold(t ? t.title : it.c.title);
  return words.every((w) => title.includes(w)) || sfHits.has((t ? 'task:' + t.id : 'chat:' + it.c.id));
}
function sfProjectOptions() {
  const sel = $('sf-project');
  const opts = '<option value="">Any project</option><option value="_none">No project</option>' +
    (projects || []).map((p) => `<option value="${esc(p.id)}">${esc(p.name)}</option>`).join('');
  if (sel._h === opts) return;
  const v = sel.value;
  sel.innerHTML = opts; sel._h = opts;
  sel.value = [...sel.options].some((o) => o.value === v) ? v : '';
}
function sfBadge() {
  const n = ['sf-status', 'sf-project', 'sf-age', 'sf-show'].filter((id) => $(id).value).length;
  const b = $('sf-toggle');
  $('sf-n').textContent = n || '';
  b.setAttribute('aria-label', n ? `Filter by status, project or age (${n} set)` : 'Filter by status, project or age');
  b.classList.toggle('on', n > 0);
}
async function sfFetch() {
  const q = sfQ.trim(), seq = ++sfSeq;
  if (!q) { sfHits = new Map(); renderSideTasks(true); return; }
  try {
    const hits = await api('/api/search?q=' + encodeURIComponent(q));
    if (seq !== sfSeq) return;
    sfHits = new Map(hits.map((h) => [h.kind + ':' + h.id, h])); sfMore = hits.length ? hits[hits.length - 1].more || 0 : 0; // the controller sends the newest 100
  } catch (e) { if (seq === sfSeq) { sfHits = new Map(); sfMore = 0; } }
  renderSideTasks(true);
}
function sideSearch(q) {
  $('sf-q').value = q; sfQ = q;
  if (getComputedStyle($('side')).position === 'fixed') openSide(); // the drawer on narrow screens
  sfFetch();
  $('sf-q').focus();
}
async function archiveOlder() {
  const v = await askText('Archive chats older than how many days?', '30', { ok: 'Archive', body: 'Only chats outside projects with no new message for that long. They leave the sidebar; Archived chats in this filter shows them and brings any back.' });
  if (v === null) return;
  const days = parseInt(v, 10);
  if (!(days >= 1)) { toast('Enter a number of days, 1 or more'); return; }
  try {
    sideSeq++;
    const r = await post('/api/chats/archive-older', { days });
    toast(r.archived ? `Archived ${r.archived} chat${r.archived === 1 ? '' : 's'}` : 'No chats are that old');
    refreshGroups(true);
  } catch (e) { toast(e.message); }
}
function sfClear() {
  ['sf-status', 'sf-project', 'sf-age', 'sf-show'].forEach((id) => { $(id).value = ''; });
  $('sf-q').value = ''; sfQ = ''; sfHits = new Map(); sfSeq++;
  sfBadge(); renderSideTasks(true);
}
(function wireSideFilter() {
  $('sf-q').addEventListener('input', (e) => {
    sfQ = e.target.value;
    renderSideTasks(true); // titles match at once
    clearTimeout(sfTimer); sfTimer = setTimeout(sfFetch, 250);
  });
  // Enter opens the first result, once the box is not in the middle of a word made with an input method.
  $('sf-q').addEventListener('keydown', (e) => {
    if (e.key !== 'Enter' || composing(e) || !sfQ.trim()) return;
    e.preventDefault();
    const a = document.querySelector('#side-tasks .side-task-link');
    if (a) a.click();
  });
  $('sf-q').addEventListener('keydown', (e) => { if (e.key === 'Escape' && $('sf-q').value) { e.preventDefault(); e.stopPropagation(); sfClear(); } });
  $('sf-toggle').addEventListener('click', () => {
    const p = $('sf-panel'), show = p.classList.contains('hidden');
    p.classList.toggle('hidden', !show);
    $('sf-toggle').setAttribute('aria-expanded', String(show));
    if (show) $('sf-status').focus();
  });
  // The panel is a popover of the search box: Esc or a click elsewhere in the page closes it (the choices stay, shown by the count).
  const sfClose = (focus) => { if ($('sf-panel').classList.contains('hidden')) return false; $('sf-panel').classList.add('hidden'); $('sf-toggle').setAttribute('aria-expanded', 'false'); if (focus) $('sf-toggle').focus(); return true; };
  $('side-filter').addEventListener('keydown', (e) => { if (e.key === 'Escape' && sfClose(true)) { e.preventDefault(); e.stopPropagation(); } });
  document.addEventListener('pointerdown', (e) => { if (!e.target.closest('#side-filter, .overlay')) sfClose(false); });
  $('sf-add').addEventListener('click', () => startNewGroup());
  ['sf-status', 'sf-project', 'sf-age'].forEach((id) => $(id).addEventListener('change', () => { sfBadge(); renderSideTasks(true); }));
  $('sf-show').addEventListener('change', () => { sfBadge(); if ($('sf-show').value === 'archived') refreshGroups(true); renderSideTasks(true); });
  $('sf-archive-older').addEventListener('click', archiveOlder);
  $('sf-clear').addEventListener('click', sfClear);
  $('side-tasks').addEventListener('click', (e) => {
    if (e.target.closest('[data-sf-clear]')) sfClear();
    const more = e.target.closest('[data-side-more]');
    if (!more) return;
    const key = more.dataset.sideMore, row = more.parentElement.previousElementSibling, at = row && (row.dataset.task || row.dataset.chat);
    sideMore[key] = (sideMore[key] || 0) + SIDE_ROWS;
    renderSideTasks(true);
    if (e.detail || !at) return; // pressed with the keyboard: go on from the first row that was added
    const same = $('side-tasks').querySelector(`[data-task="${CSS.escape(at)}"], [data-chat="${CSS.escape(at)}"]`);
    let next = same && same.nextElementSibling;
    while (next && !next.querySelector('.side-task-link')) next = next.nextElementSibling;
    if (next) next.querySelector('.side-task-link').focus();
  });
})();

// ---------- the view switch and "New group" ----------
function renderGroupBar() {
  const add = addingGroup
    ? `<div class="gadd"><input id="group-new" maxlength="40" placeholder="Group name, Enter to save" aria-label="Name for the new group"></div>`
    : ''; // the ＋ beside the search box starts a new group
  const el = $('side-groupbar');
  const fresh = el._h !== add;
  setHTML(el, add);
  if (fresh && addingGroup && $('group-new')) wireNewGroupInput();
}
function wireNewGroupInput() {
  const inp = $('group-new');
  inp.focus();
  let done = false;
  const finish = async (save, enter) => {
    if (done) return; done = true;
    const name = inp.value.trim(), move = pendingMove;
    addingGroup = false; pendingMove = null;
    if (save && name) {
      try {
        sideSeq++;
        const g = await post('/api/groups', { name });
        if (!groupById(g.id)) groups.push(g); // the pushed list can be here first
        if (move) await moveItem(move.kind, move.id, g.id); else toast(`Group “${g.name}” created`);
      } catch (e) {
        toast(e.message);
        if (enter) { renderSideTasks(true); startNewGroup(move); if ($('group-new')) { $('group-new').value = name; $('group-new').dataset.refused = name; } return; } // a name that is taken: what was typed can be changed
      }
    }
    renderSideTasks(true);
  };
  inp.addEventListener('keydown', (e) => {
    if (composing(e)) return;
    if (e.key === 'Enter') { e.preventDefault(); finish(true, true); }
    else if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); finish(false); }
  });
  inp.addEventListener('blur', () => {
    if (inp.value.trim() !== inp.dataset.refused) { finish(true); return; }
    // Refused and left as it was: not asked again. The list moves up only after the press that took the focus, which can be the start of a drag.
    if (done) return; done = true;
    addingGroup = false; pendingMove = null;
    setTimeout(() => renderSideTasks(true), 300);
  });
}
function startNewGroup(move) {
  addingGroup = true; pendingMove = move || null; renderSideTasks(true);
  if ($('side-groupbar') && $('group-new')) $('group-new').scrollIntoView({ block: 'nearest' });
}

// ---------- moving items ----------
async function moveItem(kind, id, groupId) {
  const url = kind === 'chat' ? `/api/chats/${id}/meta` : `/api/tasks/${id}/meta`;
  const obj = kind === 'chat' ? chatById(id) : taskById(id);
  if (!obj || (obj.group_id || '') === (groupId || '')) { renderSideTasks(true); return; }
  try {
    const s = await post(url, { group: groupId || '' });
    sideSeq++;
    if (kind === 'chat') obj.group_id = groupId || ''; else { tasksSeq++; Object.assign(obj, s, { group_id: s.group_id || '' }); } // an empty group is left out of the answer
    toast(groupId ? `Moved to ${groupById(groupId).name}` : 'Taken out of its group');
  } catch (e) { toast(e.message); }
  renderSideTasks(true);
}

// ---------- group menus (chat rows, group headers) and the Move to group fold-out ----------
function placeMenu(m, x, y) {
  m.classList.remove('hidden');
  const r = m.getBoundingClientRect(), pad = 6;
  m.style.left = Math.max(pad, Math.min(x, innerWidth - r.width - pad)) + 'px';
  m.style.top = Math.max(pad, Math.min(y, innerHeight - r.height - pad)) + 'px';
}
function openChatMenu(id, x, y, from) {
  const c = chatById(id);
  if (!c) return;
  closeTaskMenu(false); closeProjMenu(false); closeGroupCtx(false);
  ctxChat = id; ctxReturn = from || null;
  const item = (act, text, extra = '') => `<button role="menuitem" tabindex="-1" data-gctx="${act}" ${extra}>${text}</button>`;
  const m = $('group-ctx');
  const inProject = !!c.project_id;
  m.innerHTML = [...(pjStepsFor(id) ? [item('prev', 'Previous thread<span class="kbd">Alt ↑</span>'), item('next', 'Next thread<span class="kbd">Alt ↓</span>'), '<hr>'] : []), item('open-tab', 'Open in new tab'), item('rename', 'Rename…'),
    inProject ? '' : item('group', 'Move to group<span class="hint-r">▸</span>', 'aria-haspopup="menu"'),
    item('project', (inProject ? 'Move to another project…' : 'Move to project…') + '<span class="hint-r">▸</span>', 'aria-haspopup="menu"'),
    inProject ? item('unproject', 'Remove from project') : '',
    inProject && page === 'project' && typeof chatCur !== 'undefined' && chatCur && chatCur.id === id ? item('instr', 'Instructions for this thread…') + item('export', 'Export…') : '',
    typeof chatCur !== 'undefined' && chatCur && chatCur.id === id && chatCur.messages.some((x) => x.role === 'assistant' && x.text) ? item('totask', 'Make this a task…') : '',
    c.parent_id ? item(c.pinned ? 'unpin' : 'pin', c.pinned ? 'Unpin' : 'Pin to top') : '',
    c.parent_id ? item(c.resolved ? 'reopen' : 'resolve', c.resolved ? 'Reopen' : 'Resolve') : '',
    inProject ? '' : item(c.archived ? 'unarchive' : 'archive', c.archived ? 'Unarchive' : 'Archive'),
    item('copy-link', 'Copy link'), '<hr>', item('delete', 'Delete…<span class="kbd">Del</span>', 'class="danger"')].join('');
  m.setAttribute('aria-label', `Actions for ${c.title}`);
  m.dataset.kind = 'chat'; m.dataset.id = id;
  placeMenu(m, x, y);
  renderSideTasks(true);
  if (page === 'project') renderProjectPage();
  m.querySelector('button').focus();
}
function openGroupMenu(id, x, y, from) {
  const g = groupById(id);
  if (!g) return;
  closeTaskMenu(false); closeProjMenu(false); closeGroupCtx(false);
  ctxGroup = id; ctxReturn = from || null;
  const item = (act, text, extra = '') => `<button role="menuitem" tabindex="-1" data-gctx="${act}" ${extra}>${text}</button>`;
  const i = groups.indexOf(g);
  const m = $('group-ctx');
  m.innerHTML = [item('rename', 'Rename…<span class="kbd">F2</span>'),
    `<div class="swatches" role="group" aria-label="Color">${GROUP_COLORS.map((c) => `<button role="menuitemradio" tabindex="-1" class="sw gc-${c}${g.color === c ? ' on' : ''}" data-gcolor="${c}" aria-checked="${g.color === c}" aria-label="${c}"><i></i></button>`).join('')}</div>`,
    i > 0 ? item('up', 'Move up') : '', i < groups.length - 1 ? item('down', 'Move down') : '', '<hr>',
    item('delete', 'Delete group…<span class="kbd">Del</span>', 'class="danger"')].join('');
  m.setAttribute('aria-label', `Actions for ${g.name}`);
  m.dataset.kind = 'group'; m.dataset.id = id;
  placeMenu(m, x, y);
  renderSideTasks(true);
  m.querySelector('button').focus();
}
function closeGroupCtx(restoreFocus = true) {
  closeGroupSub();
  const m = $('group-ctx');
  if (!m || m.classList.contains('hidden')) return;
  m.classList.add('hidden'); m.innerHTML = '';
  ctxChat = ctxGroup = null;
  renderSideTasks(true);
  if (page === 'project') renderProjectPage();
  if (restoreFocus && ctxReturn && document.body.contains(ctxReturn)) ctxReturn.focus();
  ctxReturn = null;
}

// The fold-out: the groups an item can go to. Beside the menu on a desktop, a bottom sheet on a phone.
let subFor = null;
function openGroupSub(kind, id, menuEl, focusFirst, what) {
  const obj = kind === 'chat' ? chatById(id) : taskById(id);
  if (!obj) return;
  what = what || 'group';
  subFor = { kind, id, what };
  const cur = obj.group_id || '';
  const s = $('group-sub');
  const rowSel = what === 'project' ? '[data-gctx="project"]' : '[data-ctx="group"], [data-gctx="group"]';
  if (what === 'project') {
    const curP = obj.project_id || '';
    s.innerHTML = `<div class="sub-title">Move to project</div>` + ((projects || []).filter((p) => p.id !== curP).map((p) => `<button role="menuitem" tabindex="-1" data-mvp="${esc(p.id)}">▤ ${esc(p.name)}</button>`).join('') || '<p class="side-empty">No other projects.</p>');
  } else s.innerHTML = `<div class="sub-title">Move to group</div>` + groups.map((g) => `<button role="menuitemradio" tabindex="-1" data-mv="${esc(g.id)}" aria-checked="${cur === g.id}"><i class="gsq gc-${esc(g.color)}" aria-hidden="true"></i>${esc(g.name)}${cur === g.id ? '<span class="ck">✓</span>' : ''}</button>`).join('')
    + (groups.length ? '<hr>' : '') + `<button role="menuitem" tabindex="-1" data-mv-new>＋ New group…</button>` + (cur ? `<button role="menuitem" tabindex="-1" data-mv="">Remove from group</button>` : '');
  s.classList.remove('hidden');
  const phone = matchMedia('(max-width: 860px)').matches;
  $('group-sub-scrim').classList.toggle('hidden', !phone);
  if (!phone) {
    const r = menuEl.getBoundingClientRect(), sr = s.getBoundingClientRect(), row = menuEl.querySelector(rowSel);
    const rr = row ? row.getBoundingClientRect() : r;
    const left = r.right + 4 + sr.width > innerWidth - 6 ? Math.max(6, r.left - sr.width - 4) : r.right + 4;
    s.style.left = left + 'px';
    s.style.top = Math.max(6, Math.min(rr.top - 6, innerHeight - sr.height - 6)) + 'px';
  } else { s.style.left = s.style.top = ''; }
  const row = menuEl.querySelector(rowSel);
  if (row) { row.setAttribute('aria-expanded', 'true'); row.classList.add('sub-open'); }
  const first = focusFirst && s.querySelector('button'); // none when there is no other project: the keys stay on the menu
  if (first) first.focus();
}
function closeGroupSub(focusRow) {
  const s = $('group-sub');
  if (!s || s.classList.contains('hidden')) return;
  s.classList.add('hidden'); s.innerHTML = ''; subFor = null;
  $('group-sub-scrim').classList.add('hidden');
  document.querySelectorAll('.sub-open').forEach((b) => { b.classList.remove('sub-open'); b.setAttribute('aria-expanded', 'false'); if (focusRow) b.focus(); });
}

async function deleteGroup(id) {
  const g = groupById(id);
  if (!g || !await askConfirm(`Delete the group “${g.name}”? Its tasks and chats are kept, they just leave the group.`, { danger: true, ok: 'Delete' })) return;
  try {
    sideSeq++; tasksSeq++;
    await api(`/api/groups/${id}`, { method: 'DELETE' });
    groups = groups.filter((x) => x.id !== id);
    tasks.forEach((t) => { if (t.group_id === id) t.group_id = ''; });
    sideChats.forEach((c) => { if (c.group_id === id) c.group_id = ''; });
    toast('Group deleted');
  } catch (e) { toast(e.message); }
  renderSideTasks(true);
}
function startRenameGroup(id) {
  const g = groupById(id);
  if (!g) return;
  renamingGroupId = id; renderSideTasks(true);
  const inp = $('group-rename');
  if (!inp) { renamingGroupId = null; return; }
  inp.focus(); inp.select();
  let done = false;
  const finish = async (save) => {
    if (done) return; done = true;
    const name = inp.value.trim();
    renamingGroupId = null;
    if (save && name && name !== g.name) {
      try { sideSeq++; Object.assign(g, await post(`/api/groups/${id}`, { name })); } catch (e) { toast('Rename failed: ' + e.message); }
    }
    renderSideTasks(true);
    const h = document.querySelector(`[data-gtoggle="${CSS.escape(id)}"]`);
    if (h && (!document.activeElement || document.activeElement === document.body)) h.focus(); // not away from the box that was clicked meanwhile
  };
  inp.addEventListener('keydown', (e) => {
    e.stopPropagation();
    if (composing(e)) return;
    if (e.key === 'Enter') { e.preventDefault(); finish(true); }
    else if (e.key === 'Escape') { e.preventDefault(); finish(false); }
  });
  inp.addEventListener('blur', () => finish(true));
  inp.addEventListener('click', (e) => { e.preventDefault(); e.stopPropagation(); });
}
async function patchGroup(id, body) {
  try {
    sideSeq++;
    await post(`/api/groups/${id}`, body);
    groups = await api('/api/groups');
  } catch (e) { toast(e.message); }
  renderSideTasks(true);
}

// Rename a chat or conversation (the chat's own title; the first message made the old one).
async function renameChat(id) {
  const c = chatById(id);
  if (!c) return;
  const name = await askText('Rename', c.title || '', { ok: 'Rename', body: '' });
  if (name === null || !String(name).trim() || String(name).trim() === c.title) return;
  sideSeq++;
  const r = await post(`/api/chats/${id}/meta`, { title: String(name).trim() });
  c.title = r.title;
  if (typeof chatCur !== 'undefined' && chatCur && chatCur.id === id) { chatCur.title = r.title; $('chat-title').textContent = r.title; }
  toast('Renamed'); renderSideTasks(true);
  if (typeof pjConvsFetch === 'function') pjConvsFetch();
}
// Move a chat into a project ('' takes it out). The sidebar lists plain chats and a project lists its own conversations,
// so the chat changes places; the one on screen follows it.
async function moveChatToProject(id, pid) {
  const c = chatById(id);
  const was = c ? c.project_id || '' : '';
  sideSeq++;
  const r = await post(`/api/chats/${id}/meta`, { project_id: pid });
  const there = r.project_id || '';
  if (c) c.project_id = there;
  const name = there ? ((projectById(there) || {}).name || 'the project') : '';
  if (there) sideChats = sideChats.filter((x) => x.id !== id);
  else if (c && !sideChats.some((x) => x.id === id)) sideChats.unshift(c);
  toast(there ? `Moved to ${name}` : 'Moved to Chat, out of the project');
  renderSideTasks(true);
  const onScreen = (page === 'chat' && pageArg === id) || (page === 'project' && chatWant === id);
  if (onScreen) {
    if (there && EMBED) embedTell({ go: `#/projects/${there}/chats/${id}` }); // a thread in the pane: the page around it goes along
    else if (there) location.hash = `#/projects/${there}/chats/${id}`;
    else if (page === 'project') { if (typeof pjConvAfterRemove === 'function') pjConvAfterRemove(id); }
  } else if (page === 'project' && was === pageArg && typeof pjConvAfterRemove === 'function') pjConvAfterRemove(id);
  if (page === 'project' && there === pageArg && typeof pjConvsFetch === 'function') pjConvsFetch();
  refreshGroups(true);
}

async function runGroupCtx(act, kind, id) {
  closeGroupCtx(act !== 'rename');
  try {
    if (kind === 'chat') {
      const c = chatById(id);
      if (act === 'open-tab') openTab(c ? chatHref(c) : '#/chat/' + id);
      else if (act === 'copy-link') { await copyText(location.origin + location.pathname + (c ? chatHref(c) : '#/chat/' + id)); toast('Link copied'); }
      else if (act === 'rename') await renameChat(id);
      else if (act === 'totask') chatToTask();
      else if (act === 'instr') chatInstrOpen();
      else if (act === 'export') chatExportOpen();
      else if (act === 'unproject') await moveChatToProject(id, '');
      else if (act === 'prev' || act === 'next') pjStep(act === 'next' ? 1 : -1);
      else if (act === 'pin' || act === 'unpin') { await pjPin(c, act === 'pin'); toast(act === 'pin' ? 'Pinned to the top of the list' : 'Unpinned'); if (EMBED) embedTell({ changed: true }); else { pjConvsFetch(); renderProjectPage(); } }
      else if (act === 'resolve' || act === 'reopen') {
        await pjResolve(c, act === 'resolve');
        toast(act === 'resolve' ? 'Resolved' : 'Moved back to Idle');
        if (EMBED) embedTell({ changed: true }); else { pjConvsFetch(); renderProjectPage(); }
      }
      else if (act === 'archive' || act === 'unarchive') {
        sideSeq++;
        await post(`/api/chats/${id}/meta`, { archived: act === 'archive' });
        if (c) { c.archived = act === 'archive'; if (c.archived) { sideChats = sideChats.filter((x) => x.id !== id); if (!sideArchived.some((x) => x.id === id)) sideArchived.unshift(c); } else { sideArchived = sideArchived.filter((x) => x.id !== id); if (!sideChats.some((x) => x.id === id)) sideChats.unshift(c); } }
        toast(act === 'archive' ? 'Archived. Find it under Filter → Archived chats.' : 'Brought back');
        renderSideTasks(true);
      }
      else if (act === 'delete') {
        if (!await askConfirm('Delete this chat?', { danger: true, ok: 'Delete' })) return;
        sideSeq++;
        await api(`/api/chats/${id}`, { method: 'DELETE' });
        sideChats = sideChats.filter((x) => x.id !== id); sideArchived = sideArchived.filter((x) => x.id !== id);
        if (page === 'chat' && pageArg === id) location.hash = '#/chat';
        if (page === 'project' && typeof pjConvAfterRemove === 'function') pjConvAfterRemove(id);
        toast('Chat deleted'); renderSideTasks(true);
      }
      return;
    }
    const g = groupById(id);
    if (!g) return;
    if (act === 'rename') startRenameGroup(id);
    else if (act === 'up') await patchGroup(id, { position: groups.indexOf(g) - 1 });
    else if (act === 'down') await patchGroup(id, { position: groups.indexOf(g) + 1 });
    else if (act === 'delete') await deleteGroup(id);
  } catch (e) { toast(e.message); }
}

(function wireGroups() {
  const side = $('side-tasks'), bar = $('side-groupbar'), m = $('group-ctx'), sub = $('group-sub');
  bar.addEventListener('click', (e) => {
    if (e.target.closest('[data-group-add]')) startNewGroup();
  });
  // Rows
  side.addEventListener('click', (e) => {
    const cm = e.target.closest('[data-chat-menu]');
    if (cm) {
      e.preventDefault(); e.stopPropagation();
      if (ctxChat === cm.dataset.chatMenu) { closeGroupCtx(); return; }
      const r = cm.getBoundingClientRect();
      openChatMenu(cm.dataset.chatMenu, r.left, r.bottom + 4, cm);
      return;
    }
    const gm = e.target.closest('[data-group-menu]');
    if (gm) {
      e.preventDefault(); e.stopPropagation();
      if (ctxGroup === gm.dataset.groupMenu) { closeGroupCtx(); return; }
      const r = gm.getBoundingClientRect();
      openGroupMenu(gm.dataset.groupMenu, r.left, r.bottom + 4, gm.closest('.gsec-h'));
      return;
    }
    const h = e.target.closest('[data-gtoggle]');
    if (h && !e.target.closest('input')) {
      const id = h.dataset.gtoggle === '_none' ? '_none' : h.dataset.gtoggle;
      groupClosed[id] = !groupClosed[id]; lsSet('outpost.groupclosed', JSON.stringify(groupClosed));
      renderSideTasks(true);
      const again = document.querySelector(`[data-gtoggle="${CSS.escape(id)}"]`);
      if (again && e.detail === 0) again.focus();
    }
  });
  side.addEventListener('contextmenu', (e) => {
    const chat = e.target.closest('.side-chat'), head = e.target.closest('.gsec-h[data-gtoggle]');
    if (!chat && !(head && head.dataset.gtoggle !== '_none')) return;
    if (renamingId || renamingGroupId) return;
    e.preventDefault();
    const pos = (el) => (e.clientX || e.clientY) ? [e.clientX, e.clientY] : (() => { const r = el.getBoundingClientRect(); return [r.right - 24, r.top + 28]; })();
    if (chat) { const [x, y] = pos(chat); openChatMenu(chat.dataset.chat, x, y, chat.querySelector('.side-task-link')); }
    else { const [x, y] = pos(head); openGroupMenu(head.dataset.gtoggle, x, y, head); }
  });
  side.addEventListener('keydown', (e) => {
    if (e.target.tagName === 'INPUT') return;
    const chat = e.target.closest('.side-chat'), head = e.target.closest('.gsec-h[data-gtoggle]');
    if (chat) {
      if (e.key === 'Delete' && e.target.classList.contains('side-task-link')) { e.preventDefault(); runGroupCtx('delete', 'chat', chat.dataset.chat); }
    } else if (head) {
      const id = head.dataset.gtoggle;
      if ((e.key === 'Enter' || e.key === ' ') && e.target === head) { e.preventDefault(); head.click(); }
      else if (id !== '_none' && e.key === 'F2') { e.preventDefault(); startRenameGroup(id); }
      else if (id !== '_none' && e.key === 'Delete') { e.preventDefault(); deleteGroup(id); }
    }
  });
  longPress(side, '.side-chat, .gsec-h[data-gtoggle]:not([data-gtoggle="_none"])', (el, x, y) => {
    if (el.classList.contains('side-chat')) openChatMenu(el.dataset.chat, x, y, el.querySelector('.side-task-link'));
    else openGroupMenu(el.dataset.gtoggle, x, y, el);
  });

  // Menus
  m.addEventListener('click', (e) => {
    const sw = e.target.closest('[data-gcolor]');
    if (sw) { const id = m.dataset.id; closeGroupCtx(); patchGroup(id, { color: sw.dataset.gcolor }); return; }
    const b = e.target.closest('[data-gctx]');
    if (!b) return;
    if (b.dataset.gctx === 'group') { openGroupSub(m.dataset.kind, m.dataset.id, m, true); return; }
    if (b.dataset.gctx === 'project') { openGroupSub(m.dataset.kind, m.dataset.id, m, true, 'project'); return; }
    runGroupCtx(b.dataset.gctx, m.dataset.kind, m.dataset.id);
  });
  menuKeys(m, closeGroupCtx);
  sub.addEventListener('click', async (e) => {
    const b = e.target.closest('[data-mv], [data-mv-new], [data-mvp]');
    if (!b || !subFor) return;
    const { kind, id } = subFor;
    closeTaskMenu(false); closeGroupCtx(false);
    if (b.hasAttribute('data-mvp')) { try { await moveChatToProject(id, b.dataset.mvp); } catch (x) { toast(x.message); } }
    else if (b.hasAttribute('data-mv-new')) startNewGroup({ kind, id });
    else await moveItem(kind, id, b.dataset.mv);
  });
  menuKeys(sub, () => closeGroupSub(true));
  // ArrowRight opens the fold-out from "Move to group", ArrowLeft closes it.
  document.addEventListener('keydown', (e) => {
    const row = e.target.closest && e.target.closest('[data-ctx="group"], [data-gctx="group"], [data-gctx="project"]');
    if (row && e.key === 'ArrowRight') {
      e.preventDefault();
      const menu = row.closest('.ctx-menu'), what = row.dataset.gctx === 'project' ? 'project' : 'group';
      if (menu.id === 'task-ctx') openGroupSub('task', ctxTaskId, menu, true); else openGroupSub(menu.dataset.kind, menu.dataset.id, menu, true, what);
    } else if (e.target.closest && e.target.closest('#group-sub') && e.key === 'ArrowLeft') { e.preventDefault(); closeGroupSub(true); }
  });
  // Hovering "Move to group" opens the fold-out (a pointer only; touch uses the tap).
  document.addEventListener('mouseover', (e) => {
    if (!matchMedia('(hover: hover)').matches) return;
    const menu = e.target.closest && e.target.closest('#task-ctx, #group-ctx');
    if (!menu || menu.classList.contains('hidden')) return;
    const row = e.target.closest('[data-ctx="group"], [data-gctx="group"], [data-gctx="project"]');
    const what = row && row.dataset.gctx === 'project' ? 'project' : 'group';
    if (row) { if (sub.classList.contains('hidden') || (subFor && subFor.what !== what)) { if (menu.id === 'task-ctx') openGroupSub('task', ctxTaskId, menu, false); else { closeGroupSub(); openGroupSub(menu.dataset.kind, menu.dataset.id, menu, false, what); } } }
    else if (!sub.classList.contains('hidden') && e.target.closest('button')) closeGroupSub();
  });
  document.addEventListener('pointerdown', (e) => {
    if (ctxChat || ctxGroup) { if (!m.contains(e.target) && !sub.contains(e.target) && !e.target.closest('[data-chat-menu], [data-group-menu], #chat-more')) closeGroupCtx(false); }
    else if (!sub.classList.contains('hidden') && !sub.contains(e.target) && !e.target.closest('#task-ctx')) closeGroupSub();
  });
  side.addEventListener('scroll', () => closeGroupCtx(false));
  window.addEventListener('resize', () => closeGroupCtx(false));
  window.addEventListener('hashchange', () => closeGroupCtx(false));
  $('group-sub-scrim').addEventListener('click', () => { closeGroupSub(); closeTaskMenu(false); closeGroupCtx(false); });

  // Drag and drop: a task or chat row onto a group section (By group view).
  const dragOf = (e) => { const r = e.target.closest && e.target.closest('.side-task'); return r ? (r.dataset.task ? { kind: 'task', id: r.dataset.task } : r.dataset.chat ? { kind: 'chat', id: r.dataset.chat } : null) : null; };
  let drag = null;
  side.addEventListener('dragstart', (e) => {
    drag = dragOf(e);
    if (!drag) return;
    sideDragging = true;
    e.dataTransfer.effectAllowed = 'move';
    e.dataTransfer.setData('text/plain', drag.kind + ':' + drag.id);
    closeTaskMenu(false); closeGroupCtx(false);
    e.target.closest('.side-task').classList.add('dragging');
    side.classList.add('dragging-items');
  });
  const secOf = (e) => e.target.closest && e.target.closest('.gsec');
  const clearOver = () => side.querySelectorAll('.gsec.dropping').forEach((x) => x.classList.remove('dropping'));
  side.addEventListener('dragover', (e) => {
    if (!drag) return;
    const s = secOf(e);
    if (!s) { clearOver(); return; }
    e.preventDefault(); e.dataTransfer.dropEffect = 'move';
    if (!s.classList.contains('dropping')) { clearOver(); s.classList.add('dropping'); }
  });
  side.addEventListener('dragleave', (e) => { if (!side.contains(e.relatedTarget)) clearOver(); });
  side.addEventListener('drop', (e) => {
    if (!drag) return;
    const s = secOf(e);
    if (!s) return;
    e.preventDefault();
    const d = drag; drag = null; sideDragging = false; side.classList.remove('dragging-items');
    moveItem(d.kind, d.id, s.dataset.gsec);
  });
  side.addEventListener('dragend', () => { drag = null; sideDragging = false; side.classList.remove('dragging-items'); clearOver(); renderSideTasks(true); });
})();
