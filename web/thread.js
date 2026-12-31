'use strict';
// Task thread, live output and the project file browser. Plain script, no modules: shares globals with app.js and loads after it (see index.html).

// ---------- task thread ----------
let pollSeq = 0, pollShown = 0; // answers can overtake each other on a slow link: an older one is not shown over a newer
async function pollTask() {
  clearTimeout(taskTimer);
  if (!onTask()) return;
  const id = curTask(), seq = ++pollSeq;
  let t;
  try { t = await api('/api/tasks/' + id); }
  catch (e) {
    if (id !== curTask() || e.message === SIGNED_OUT) return;
    if (e.status === 404 && taskDetail && taskDetail.id === id) { taskGone(taskDetail); return; }
    // The controller is restarting (or the network blipped): keep showing the
    // task as it was and try again shortly, so it comes back on its own.
    if (!taskDetail || /no such task/.test(e.message)) setHTML('tv-title', esc(e.message));
    taskTimer = setTimeout(pollTask, 1500);
    return;
  }
  if (id !== curTask() || seq < pollShown) return;
  pollShown = seq;
  taskDetail = t;
  await loadRounds();
  if (id !== curTask() || seq < pollShown) return;
  taskDetail = t; // a route change while the rounds loaded (the #/tasks redirect) reset it
  if (!ACTIVE.includes(taskDetail.status)) liveLast = {};   // nothing more to show once the task has ended
  renderTask(taskDetail);
  if (typeof pjMarkSeen === 'function') pjMarkSeen(id, taskDetail.updated);
  filesPendingOpen(taskDetail);
  // With the live stream open, "changed" events trigger refreshes; polling is only the fallback.
  const live = liveES && liveES.readyState === 1;
  taskTimer = pollLater(pollTask, live ? 15000 : WORKING.includes(taskDetail.status) ? 1500 : 4000);
}

// The task on the page was deleted, here in another tab or by somebody else.
function taskGone(t) {
  const typed = $('tm-text').value.trim();
  toast('This task was deleted.' + (typed ? ' What you were typing is in the message box.' : ''), 5000);
  taskDetail = null; planEdit = null; editing = null; $('tm-text').value = ''; tmDraft.done(); fbTaskGone(t.id);
  if (typed) setTimeout(() => chatBoxAdd(typed), 300); // the page it goes to is drawn by then
  location.hash = page === 'project' ? '#/projects/' + pageArg : page === 'chat' && pageArg ? '#/chat/' + pageArg : t.project_id ? '#/projects/' + t.project_id : '#/chat';
}

// ---------- live output (server-sent events) ----------
let liveES = null, liveCalls = {}, liveLast = {}, liveKick = null;   // liveLast: slot -> last finished call, shown until the next one starts
const liveExpanded = new Set();   // subtask ids whose live pane the user expanded (panes start collapsed)
function liveClose() {
  if (liveES) liveES.close();
  if (chatES) { chatES.close(); chatES = null; }
  liveES = null; liveCalls = {}; liveLast = {}; clearTimeout(liveKick);
}
function liveOpen(id) {
  if (!window.EventSource) return;
  const es = liveES = new EventSource(`/api/tasks/${id}/events`);
  // After the controller restarts the stream reconnects: reload the task at
  // once instead of waiting for the slow fallback poll.
  es.onopen = () => { if (onTask() && curTask() === id) { liveCalls = {}; liveLast = {}; clearTimeout(liveKick); liveKick = setTimeout(pollTask, 50); } };
  // A stream the browser gave up on (an error status while the controller
  // was starting) is opened again.
  es.onerror = () => {
    if (es.readyState !== 2) return;
    setTimeout(() => { if (liveES === es && onTask() && curTask() === id) { liveCalls = {}; liveLast = {}; liveOpen(id); } }, 2000);
  };
  liveES.onmessage = (e) => {
    let ev; try { ev = JSON.parse(e.data); } catch (_) { return; }
    if (ev.t === 'start') { delete liveLast[ev.sub || '']; liveCalls[ev.call] = { sub: ev.sub || '', label: ev.label, node: ev.node, text: ev.text || '', tok: ev.tok || 0, tps: ev.tps || 0, est: !!ev.est, read: ev.read || 0, total: ev.total || 0, left: ev.left || 0 }; }
    else if (ev.t === 'progress' && liveCalls[ev.call]) {
      const c = liveCalls[ev.call];
      Object.assign(c, { read: ev.read || 0, total: ev.total || 0, left: ev.left || 0 });
      const pre = document.querySelector(`[data-live="${ev.call}"]`);
      const m = pre && pre.parentNode.querySelector('.live-rate');
      if (m) { m.textContent = liveRate(c); return; }
    }
    else if (ev.t === 'reset' && liveCalls[ev.call]) Object.assign(liveCalls[ev.call], { text: '', tok: 0, tps: 0 });
    else if (ev.t === 'end') { const c = liveCalls[ev.call]; if (c && c.text) liveLast[c.sub] = Object.assign({ done: true }, c); delete liveCalls[ev.call]; }
    else if (ev.t === 'delta' && liveCalls[ev.call]) {
      const c = liveCalls[ev.call];
      c.text = (c.text + ev.text).slice(-LIVE_MAX); c.tok = ev.tok; c.tps = ev.tps;
      const pre = document.querySelector(`[data-live="${ev.call}"]`);
      if (pre) { setLiveText(pre, c); const m = pre.parentNode.querySelector('.live-rate'); if (m) m.textContent = liveRate(c); return; }
    }
    // Anything but a delta for an already visible pane changes the layout: re-render soon.
    clearTimeout(liveKick);
    liveKick = setTimeout(() => { if (onTask()) pollTask(); }, ev.t === 'changed' ? 250 : 50);
  };
}
const LIVE_MAX = 8000;   // characters shown per call; the controller keeps 64 KB
function liveRate(c) {
  if (c.tps) return `${c.est ? '~' : ''}${c.tps} tok/s`;
  // Before the first token: how far the node has read the prompt (llama.cpp's prompt progress).
  if (c.total && !c.text && c.read < c.total) {
    const left = c.left >= 90 ? `about ${Math.round(c.left / 60)} min left` : c.left > 0 ? `about ${c.left} s left` : '';
    return `reading the prompt: ${c.read.toLocaleString()} of ${c.total.toLocaleString()} tokens${left ? ', ' + left : ''}`;
  }
  return '';
}
function setLiveText(pre, c) {
  const stick = pre.scrollHeight - pre.scrollTop - pre.clientHeight < 24;
  pre.textContent = c.text;
  if (stick) pre.scrollTop = pre.scrollHeight;
}
// Running calls plus the last finished call of any slot that has none running.
function liveFor(match) {
  const out = Object.entries(liveCalls).filter(([, c]) => match(c));
  for (const [slot, c] of Object.entries(liveLast)) if (match(c) && !out.some(([, r]) => r.sub === slot)) out.push(['last:' + slot, c]);
  return out;
}
// st is the subtask's own status when the pane sits under a subtask: a call that ended is only
// "finished" once the subtask is done. Before that the output may still be checked or written again.
function livePane(c, id, st) {
  const ended = !st || st === 'done' ? 'finished' : st === 'written' || st === 'reviewing' ? 'written, being checked' : st === 'failed' ? 'ended' : 'output ended, not accepted yet';
  const open = liveExpanded.has(c.sub || '~');
  return `<details class="live" data-sub="${esc(c.sub || '~')}" ${open ? 'open' : ''}><summary>live output${c.node ? ` · ${esc(c.node)}${/ review /.test(c.label || '') ? ' checking' : ''}` : ''} <span class="live-rate">${c.done ? ended : esc(liveRate(c))}</span></summary><pre class="live-text" data-live="${esc(id)}">${esc(c.text)}</pre></details>`;
}
document.addEventListener('toggle', (e) => {
  const d = e.target;
  if (d.classList && d.classList.contains('live')) d.open ? liveExpanded.add(d.dataset.sub) : liveExpanded.delete(d.dataset.sub);
}, true);

// Images belong to the task they were added to: those of another task wait here, as its text does in the draft.
let tmImgTask = null;
const tmImgKept = new Map(); // task id -> images
function tmImgFor(id) {
  if (id === tmImgTask) return;
  const was = tmImg.swap(tmImgKept.get(id));
  tmImgKept.delete(id);
  if (tmImgTask && was.length) tmImgKept.set(tmImgTask, was);
  tmImgTask = id;
}
function threadReset() {
  editing = null;
  const th = $('thread'); th.innerHTML = ''; th._items = {};
  $('tm-text').value = '';
  tmImgFor(curTask());
  ['tv-title', 'tv-status', 'tv-spend'].forEach((id) => { $(id).innerHTML = ''; $(id)._h = null; });
}

// Keyed rendering: each thread item is only rebuilt when its HTML changes,
// so choices, typed text and focus inside a card survive polling.
function renderThreadItems(items) {
  const th = $('thread');
  th._items = th._items || {};
  const nearBottom = th.scrollHeight - th.scrollTop - th.clientHeight < 140;
  const keep = new Set(items.map((i) => i.key));
  for (const k of Object.keys(th._items)) if (!keep.has(k)) { th._items[k].remove(); delete th._items[k]; }
  let prev = null, grew = false;
  for (const it of items) {
    let el = th._items[it.key];
    if (!el) { el = document.createElement('div'); th._items[it.key] = el; grew = true; }
    if (el._h !== it.html && !pressHolds(el) && !(el.parentNode && Date.now() - selForce > 1500 && selectionIn(el))) { // text selected in this card: leave it alone until the selection is gone
      // keep each live pane's scroll position across the rebuild (bottom stays pinned)
      const pos = {};
      el.querySelectorAll('.live-text').forEach((p) => { const k = p.closest('.live')?.dataset.sub; if (k) pos[k] = { top: p.scrollTop, stick: p.scrollHeight - p.scrollTop - p.clientHeight < 24 }; });
      const back = typedBox(el);
      el.className = 'item ' + it.cls; swapHTML(el, it.html); el._h = it.html; grew = true;
      if (back) back(el);
      el.querySelectorAll('.live-text').forEach((p) => { const o = pos[p.closest('.live')?.dataset.sub]; if (o) p.scrollTop = o.stick ? p.scrollHeight : o.top; });
    }
    const want = prev ? prev.nextSibling : th.firstChild;
    if (want !== el) th.insertBefore(el, want);
    prev = el;
  }
  if (grew && (nearBottom || !th._scrolled)) { th.scrollTop = th.scrollHeight; th._scrolled = true; }
  restoreAnswerDrafts(); restoreCap(); restoreMsgEdit();
}
// The box that is being typed in is another one after its card was drawn again: that one gets the text, the focus and the caret.
function typedBox(el) {
  const a = document.activeElement;
  if (!a || !el.contains(a) || !a.matches(FOCUS_TEXT)) return null;
  const sel = a.id ? '#' + CSS.escape(a.id) : a.dataset.pm ? `[data-pm="${a.dataset.pm}"]` : '';
  if (!sel) return null;
  const v = a.value, from = a.selectionStart, to = a.selectionEnd;
  return (root) => {
    const now = root.querySelector(sel);
    if (!now) return;
    now.focus({ preventScroll: true });
    now.value = ''; now.value = v; // a number box tells no caret: writing the text puts it at the end
    if (from !== null) now.setSelectionRange(from, to);
  };
}

// A cap typed on the plan or the pause card stays when the card is drawn again or its box is hidden. The key names what
// it was typed over, so it ends with that plan or pause.
let capTyped = { key: '', v: '' };
const capKey = (t, box) => [box, t.id, t.round || 1, t.cap_usd].join(':');
const capKept = (t, box) => (t && capTyped.key === capKey(t, box) ? capTyped.v : null);
const capPlan = (t) => (t && planKeepsPaid(t) && parseFloat(capKept(t, 'ta-cap'))) || 0; // what approving sends; 0 leaves the task's cap
function restoreCap() {
  ['ta-cap', 'ta-newcap'].forEach((id) => { const el = $(id), v = capKept(taskDetail, id); if (el && v !== null && el.value !== v) el.value = v; });
  const el = $('ta-local');
  if (el && taskDetail && localPick.task === taskDetail.id && [...el.options].some((o) => o.value === localPick.v)) el.value = localPick.v;
}
let localPick = { task: '', v: '' }; // the local planner chosen on a pause card: its list is drawn again when a node changes
// The editor of a message goes away while the task works (started from another tab, say). What was typed in it comes back with it.
function restoreMsgEdit() {
  const ta = $('msg-edit-text');
  if (ta && editing && editing.now !== undefined && ta.value !== editing.now) ta.value = editing.now;
}

// Answer boxes ("Something else…" and an agent's question) keep what was typed, per task and question.
function answerKey(el) {
  const card = el.closest('.card-msg'), btn = card && card.querySelector('button[data-msg]');
  if (!btn || !curTask()) return '';
  const q = el.closest('fieldset.q');
  return `ans:${curTask()}:${btn.dataset.msg}:${q ? q.dataset.q : 'aq'}`;
}
function restoreAnswerDrafts() {
  document.querySelectorAll('#thread .opt-other, #thread input[id^="aq-"]').forEach((el) => {
    if (el.value || el.disabled) return;
    const k = answerKey(el), d = k && Drafts.get(k);
    if (d) el.value = d;
  });
  document.querySelectorAll('#thread fieldset.q:not([disabled])').forEach((f) => { // and which options were ticked
    if (f._kept) return;
    f._kept = true;
    let on; try { on = JSON.parse(Drafts.get(answerKey(f) + ':on')); } catch (e) { return; }
    if (Array.isArray(on)) f.querySelectorAll('.opt input').forEach((i) => { i.checked = on.includes(i.value); });
  });
}
$('thread').addEventListener('input', (e) => {
  if (['ta-cap', 'ta-newcap'].includes(e.target.id) && taskDetail) { capTyped = { key: capKey(taskDetail, e.target.id), v: e.target.value }; return; }
  if (e.target.id === 'ta-local') { localPick = { task: curTask(), v: e.target.value }; return; }
  if (e.target.id === 'msg-edit-text' && editing) { editing.now = e.target.value; return; }
  if (e.target.dataset.pm === 'cap') { pickModels.cap = e.target.value; return; }
  if (e.target.closest('#plan-edit')) { readPlanEditor(); return; }
  if (e.target.matches('fieldset.q .opt input')) {
    const f = e.target.closest('fieldset.q'), k = answerKey(f);
    if (k) Drafts.set(k + ':on', JSON.stringify([...f.querySelectorAll('.opt input:checked')].map((i) => i.value)));
    return;
  }
  if (!e.target.matches('.opt-other, input[id^="aq-"]')) return;
  const k = answerKey(e.target); if (k) Drafts.set(k, e.target.value);
});

function renderTask(t) {
  loadComments(t);
  setHTML('tv-title', esc(t.title || firstWords(t.prompt)));
  $('tv-title').title = $('tv-title').textContent; // a narrow pane cuts a long one short
  setHTML('tv-status', `${statusIcon(taskIconKey({ ...t, needs_you: (['awaiting_answers', 'awaiting_approval', 'paused_cap', 'interrupted'].includes(t.status) && !resuming(t) && !t.project_paused) || (t.status === 'done' && t.held) || (t.messages || []).some((m) => m.pending) }))}${esc(statusWord(t))}`);
  $('tv-status').className = 'status-chip';
  setHTML('tv-git', t.pr ? prChip(t.pr, `Pull request from ${t.git_branch} to ${t.git_base}`) : '');
  setHTML('tv-spend', t.planner === 'claude' || t.planner === 'openrouter' || t.cost_usd > 0 ? spendMeter(t) : '');
  $('tv-chat').classList.toggle('hidden', !(t.chat_id && !t.project_id));
  if (t.chat_id) $('tv-chat').href = '#/chat/' + t.chat_id;
  const files = t.files || [];
  $('tv-files-btn').classList.toggle('hidden', !files.length);
  $('tv-download').classList.toggle('hidden', !files.length || !['done', 'cancelled', 'failed'].includes(t.status));
  $('tv-download').href = `/api/tasks/${t.id}/download`;
  $('tv-stop').classList.toggle('hidden', !canStop(t));
  $('tv-stop').textContent = ['awaiting_approval', 'awaiting_answers'].includes(t.status) ? 'Cancel task' : 'Stop';
  // Stop next to Send while the task works (or waits to resume), so it is where the eye is.
  $('tm-stop').classList.toggle('hidden', !(WORKING.includes(t.status) || resuming(t)));
  renderThreadItems(threadItems(t));
  tickElapsed();
  renderComposer(t);
  if (tmImg.payload().length) tmImg.refresh(); // whether this task's planner can read them
  $('tv-more').dataset.task = t.id;
  if (!$('modal-activity').classList.contains('hidden')) renderActivity(t);
  if (!$('modal-files').classList.contains('hidden')) renderFiles(t);
}
const firstWords = (s) => { s = String(s || '').trim().split('\n')[0]; return cut(s, 70); };

function spendMeter(t) {
  const pct = t.cap_usd ? Math.min(100, 100 * t.cost_usd / t.cap_usd) : 0;
  const said = `Cloud model spend on this task: ${usd(t.cost_usd)} of a ${usd(t.cap_usd)} cap`;
  return `<button type="button" class="spend" data-act="task-cap" title="${said}. Click to change the cap." aria-label="${said}. Change the cap">${usd(t.cost_usd)}<span class="spend-bar"><i class="${pct >= 100 ? 'bad' : pct > 80 ? 'hot' : ''} w${Math.round(pct)}"></i></span><span class="spend-cap">${usd(t.cap_usd)}</span></button>`;
}

// The spend in the task's top bar opens the place where its cap is changed: the card of a task paused at it, else a box.
async function changeCap(t) {
  const card = t.status === 'paused_cap' && !t.cap_kind && $('ta-newcap');
  if (card) { card.scrollIntoView({ block: 'center' }); card.focus(); card.select(); return; }
  const asked = askShow({ title: 'Spending cap for this task', body: `${usd(t.cost_usd)} spent so far, in US dollars. The monthly caps apply as well.`, yes: 'Save', text: true, value: t.cap_usd.toFixed(2) });
  $('ask-input').inputMode = 'decimal';
  const v = await asked;
  $('ask-input').inputMode = '';
  if (v === null) return;
  const cap = Number(v.replace(/^\s*\$/, ''));
  if (!(cap > 0)) { toast('Enter an amount in US dollars, like 5', 4000); return; }
  await post(`/api/tasks/${t.id}/cap`, { cap_usd: cap }); toast(`Cap is now ${usd(cap)}`);
}

// The conversation, plus live cards for the current round.
function threadItems(t) {
  const items = [];
  const msgs = t.messages || [];
  const round = t.round || 1;
  const lastIdx = (kind) => { for (let i = msgs.length - 1; i >= 0; i--) if (msgs[i].kind === kind && !msgs[i].superseded) return i; return -1; };
  const lastQ = lastIdx('questions'), lastPlan = lastIdx('plan');
  const started = t.approved && ['running', 'testing', 'building', 'fixing', 'paused_cap', 'done', 'failed', 'cancelled', 'interrupted'].includes(t.status) && t.subtasks && t.subtasks.length;
  let progressPlaced = false;
  msgs.forEach((m, i) => {
    // The live progress card sits right after this round's approval.
    const approvedHere = started && !progressPlaced && m.round === round && m.kind === 'event' && /approved the (edited )?plan/.test(m.text || '');
    items.push(msgItem(t, m, i === lastQ && t.status === 'awaiting_answers', i === lastPlan && t.status === 'awaiting_approval'));
    if (approvedHere) { items.push({ key: 'progress-' + round, cls: 'card-row', html: progressCard(t) }); progressPlaced = true; }
  });
  if (started && !progressPlaced) items.push({ key: 'progress-' + round, cls: 'card-row', html: progressCard(t) });
  // Planner and other calls that belong to no subtask come after the tests and fixes card.
  if (t.activity && ['testing', 'fixing', 'building'].includes(t.status)) items.push({ key: 'activity', cls: 'card-row', html: activityCard(t) });
  const loose = liveFor((c) => !c.sub);
  if (loose.length) items.push({ key: 'live-loose', cls: 'card-row', html: `<div class="card-msg quiet"><div class="card-head">${loose.map(([, c]) => esc(c.node ? `Writing on ${c.node}` : 'Working')).join(' · ')}</div>${loose.map(([id, c]) => livePane(c, id)).join('')}</div>` });
  const tail = statusCard(t);
  if (tail) items.push(tail);
  const comments = commentsCard(t);
  if (comments) items.push(comments);
  return items;
}

// Editing a sent message (see tasks_edit.go for the rules the controller enforces).
let editing = null;   // { id, text } while a message is open in the editor
const PENCIL = '<svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M11.5 2.5l2 2L5 13l-3 1 1-3z"/></svg>';
function canEditMsg(t, m) {
  if (m.role !== 'user' || m.superseded || m.quotes || (m.kind !== 'text' && m.kind !== 'answers')) return false;
  const live = (t.messages || []).filter((x) => x.round === m.round && x.role === 'user' && !x.superseded && (x.kind === 'text' || x.kind === 'answers'));
  if (t.status === 'awaiting_answers' || t.status === 'awaiting_approval') return m.round === (t.round || 1) && !t.approved;
  if (['done', 'failed', 'cancelled', 'interrupted'].includes(t.status)) return !!live[0] && live[0].id === m.id;
  return false;
}

function msgItem(t, m, liveQuestions, livePlan) {
  const key = m.id;
  if (m.superseded) return supersededItem(t, m);
  if (m.kind === 'hand_edit') {
    const files = (m.files || []).map((f) => `<a href="#" data-act="view-file" data-path="${esc(f)}">${esc(f)}</a>`).join('');
    const hasRound = (taskRounds || []).some((r) => r.round === m.round);
    return { key, cls: 'card-row', html: `<div class="card-msg"><div class="card-head">Your edits</div><p>${esc(m.text)}</p>${files ? `<div class="changed">${files}</div>` : ''}${hasRound ? `<div class="card-actions"><button class="small" data-act="show-changes" data-round="${m.round}">Changes</button></div>` : ''}</div>` };
  }
  if (m.role === 'user') {
    const tag = m.kind === 'agent_answer' ? '<span class="bubble-tag">answer to the agent</span>' : m.kind === 'steer' ? '<span class="bubble-tag">note while working</span>' : m.kind === 'answers' ? '<span class="bubble-tag">answers</span>' : '';
    const pics = (m.images || []).length ? `<div class="bubble-imgs">${m.images.map((n) => `<a href="/api/tasks/${t.id}/image?name=${encodeURIComponent(n)}" target="_blank" rel="noopener"><img src="/api/tasks/${t.id}/image?name=${encodeURIComponent(n)}" alt="attached image" loading="lazy"></a>`).join('')}</div>` : '';
    if (editing && editing.id === m.id && canEditMsg(t, m)) {
      const rerun = ['done', 'failed', 'cancelled', 'interrupted'].includes(t.status);
      return { key, cls: 'from-user', html: `<div class="bubble-edit"><textarea id="msg-edit-text" rows="4">${esc(editing.text)}</textarea>
        <div class="bubble-edit-actions"><span class="hint">${rerun ? 'Saving puts back the files from this request on and plans again. The old answer stays in the thread, dimmed.' : 'Saving plans again from here. Later messages are kept, dimmed.'}</span>
        <button data-act="task-msg-cancel">Cancel</button><button class="primary" data-act="task-msg-save" data-msg="${esc(m.id)}">Save and plan</button></div></div>` };
    }
    const edited = m.edited ? '<span class="edited-mark">edited</span>' : '';
    const btn = canEditMsg(t, m) ? `<button class="msg-tool" data-act="task-msg-edit" data-msg="${esc(m.id)}" title="Edit message" aria-label="Edit message">${PENCIL}</button>` : '';
    return { key, cls: 'from-user', html: `<div class="bubble-row">${btn}<div class="bubble">${m.quotes ? quotedRequest(m) : tag + mdTyped(m.text)}${pics}${edited}</div></div>` };
  }
  if (m.ci_more && t.ci_stopped === m.ci_more && t.status === 'done') return { key, cls: 'event-row', html: `<span>${esc(m.text)}</span><div class="event-acts"><button class="small" data-act="task-ci-more">Try again</button><button type="button" class="link-btn" data-act="task-ci-limit" data-project="${esc(t.project_id)}">Change the limit…</button></div>` };
  if (m.remarks) return { key, cls: 'card-row', html: `<div class="card-msg"><div class="card-head">${esc(m.text)}</div><ul class="review-remarks">${m.remarks.map((r) => `<li dir="auto">${r.file ? `<code>${esc(r.file)}</code> ${esc(r.problem)}<pre>${esc(r.quote)}</pre>` : `${esc(r.problem)}<pre>${esc(r.quote)}</pre>`}</li>`).join('')}</ul></div>` };
  if (m.git_retry && t.git_retry && t.status === 'done' && m.id === (t.messages || []).findLast((x) => x.git_retry).id) return { key, cls: 'event-row event-bad', html: `<span>${esc(m.text)}</span><div class="event-acts"><button class="small" data-act="task-push">Try again</button></div>` };
  if (m.finish && !m.superseded && (!t.merged_sha || t.base_watch) && m.id === (t.messages || []).findLast((x) => x.finish).id) { // merging by itself (projects_finish.go)
    const kept = t.finish_off || t.finish_stopped, act = kept ? (t.status === 'done' ? 'on' : '') : 'off';
    if (act) return { key, cls: 'event-row', html: `<span>${esc(m.text)}</span><div class="event-acts"><button class="small" data-act="task-finish-${act}">${kept ? (t.finish_off && !t.base_watch ? 'Merge it when green' : 'Look again') : 'Leave it to me'}</button></div>` };
  }
  if (/^Pull request: https?:/.test(m.text || '') && t.pr && !t.merged_sha && t.status === 'done' && !m.superseded && t.review_only !== t.round) {
    const merges = (projectById(t.project_id) || {}).finish_pulls, said = (t.messages || []).some((x) => x.finish);
    const acts = (merges && !said ? '<button class="small" data-act="task-finish-on">Merge it when green</button>' : '') // opened before merging by itself was turned on
      + (t.git_branch && !(merges && said && !t.finish_off && !t.finish_stopped) ? '<button class="small" data-act="task-review" title="Outpost reads the pull request and fixes what it finds. It never merges it.">Review it</button>' : '');
    if (acts) return { key, cls: 'event-row', html: `<span>${esc(m.text)}</span><div class="event-acts">${acts}</div>` };
  }
  if (m.role === 'event' || m.kind === 'event') return { key, cls: 'event-row' + (/but the push failed|^Pull request: (?!https?:)/.test(m.text || '') ? ' event-bad' : ''), html: `<span>${esc(m.text)}</span>` };
  switch (m.kind) {
    case 'questions': return { key, cls: 'card-row', html: questionsCard(m, liveQuestions) };
    case 'agent_question': return { key, cls: 'card-row', html: agentQuestionCard(m, t.status === 'interrupted') };
    case 'plan': return { key, cls: 'card-row', html: planCard(t, m, livePlan) };
    case 'result': return { key, cls: 'card-row', html: resultCard(t, m) };
    case 'shots': case 'mockup': return { key, cls: 'card-row', html: shotsCard(t, m, msgs_lastMockup(t) === m.id) };
    case 'error': return { key, cls: 'card-row', html: `<div class="card-msg bad"><div class="card-head">Something went wrong</div>${m.id === lastFailure(t) ? failBody(t, m.text) : errorBody(m.text)}${m.id === lastFailure(t) ? '<div class="card-actions"><button class="primary" data-act="task-resume">Try again</button><span class="hint">or send a message to change course</span></div>' : ''}</div>` };
    default: return { key, cls: 'from-planner', html: `<div class="said md">${md(m.text)}</div>` };
  }
}

// The failure that Try again belongs to: the newest one of a task that is failed now. Older ones only tell what happened.
function lastFailure(t) {
  if (t.status !== 'failed') return '';
  const m = (t.messages || []).filter((x) => x.kind === 'error' && !x.superseded).pop();
  return m && m.round === (t.round || 1) ? m.id : '';
}
// The controller counts the subtasks that failed; this names them, with the reason and what they held up.
function failBody(t, text) {
  const bad = (t.subtasks || []).filter((x) => x.status === 'failed');
  if (!bad.length || !/^(\d+ subtasks? could not be completed|the remaining subtasks depend on)/.test(text || '')) return errorBody(text);
  const never = (t.subtasks || []).filter((x) => x.status === 'pending').length;
  return bad.slice(0, 3).map((x) => `<p><b dir="auto">${esc(subTitle(t.plan, x.id))}</b> failed${x.node_name ? ' on ' + esc(x.node_name) : ''}${x.error ? ':' : '.'}</p>${x.error ? errorBody(x.error) : ''}`).join('')
    + (bad.length > 3 ? `<p>${bad.length - 3} more failed; the list above has each reason.</p>` : '')
    + (never ? `<p class="card-note">${never === 1 ? '1 subtask was' : never + ' subtasks were'} not started because of this. Finished ones are kept.</p>` : '');
}
// A subtask by its title; the ids (t1, s2) are the planner's own.
const subTitle = (plan, id) => (((plan || {}).subtasks || []).find((x) => x.id === id) || {}).title || id;

// The old branch after an edit: kept in the thread, dimmed and short.
function supersededItem(t, m) {
  let what;
  if (m.role === 'user') what = `You: ${esc(firstWords(m.text))}`;
  else if (m.kind === 'plan') what = `Plan: ${esc((m.plan && m.plan.title) || '')}`;
  else if (m.kind === 'questions') what = 'Questions from the planner';
  else if (m.kind === 'result') what = `Result: ${esc(firstWords(m.text))}`;
  else what = esc(firstWords(m.text) || m.kind);
  return { key: m.id, cls: 'event-row superseded', html: `<span>${what}</span>${m.role === 'user' || m.kind === 'plan' ? ' <span class="muted">· replaced by an edit</span>' : ''}` };
}

function msgs_lastMockup(t) {
  const ms = (t.messages || []).filter((m) => m.kind === 'mockup');
  return ms.length ? ms[ms.length - 1].id : '';
}

// Screenshots of what a round built; for a mockup, one column per variant with a Pick button.
function shotsCard(t, m, pickable) {
  const mock = m.kind === 'mockup';
  const img = (n, cls) => `<a href="/api/tasks/${t.id}/shot?name=${encodeURIComponent(n)}" target="_blank" rel="noopener"><img class="${cls}" src="/api/tasks/${t.id}/shot?name=${encodeURIComponent(n)}" alt="screenshot" loading="lazy"></a>`;
  const cols = (m.shots || []).map((s) => `<figure class="shot"><figcaption><b>${esc(mock ? 'Variant ' + s.label.toUpperCase() : s.page)}</b>${mock ? ` <span class="muted mono">${esc(s.page)}</span>` : ''}</figcaption>
    <div class="shot-pair">${img(s.desktop, 'shot-desktop')}${img(s.phone, 'shot-phone')}</div>
    ${mock && pickable && t.mockup && t.status === 'done' ? `<button class="primary" data-act="task-pick" data-page="${esc(s.page)}">Build this one</button>` : ''}</figure>`).join('');
  return `<div class="card-msg shots"><div class="card-head">${mock ? 'Mockup variants' : 'Screenshots'}</div><p>${esc(m.text)}</p><div class="shot-grid">${cols}</div></div>`;
}

function questionsCard(m, live) {
  if (!live) {
    return `<div class="card-msg quiet"><div class="card-head">The planner asked</div><ul class="asked">${(m.questions || []).map((q) => `<li>${esc(q.question)}</li>`).join('')}</ul></div>`;
  }
  const allRec = (m.questions || []).length > 0 && (m.questions || []).every((q) => (q.recommended || []).length);
  const qs = (m.questions || []).map((q) => {
    const type = q.multi ? 'checkbox' : 'radio';
    return `<fieldset class="q" data-q="${esc(q.id)}" ${live ? '' : 'disabled'}><legend>${esc(q.question)}</legend>
      <div class="opts">${(q.options || []).map((o) => `<label class="opt"><input type="${type}" name="${esc(m.id + q.id)}" value="${esc(o)}" ${(q.recommended || []).includes(o) ? 'checked' : ''}><span>${esc(o)}${(q.recommended || []).includes(o) ? ' · suggested' : ''}</span></label>`).join('')}
      ${live ? `<input class="opt-other" placeholder="Something else…" aria-label="Your own answer to: ${esc(q.question)}">` : ''}</div></fieldset>`;
  }).join('');
  return `<div class="card-msg"><div class="card-head">A few questions before planning</div>${m.text ? `<p>${esc(m.text)}</p>` : ''}${qs}
    ${live ? `<div class="card-actions"><button class="primary" data-act="task-answer" data-msg="${esc(m.id)}">${allRec ? 'Looks right, plan it' : 'Send answers'}</button><span class="hint">${allRec ? 'The planner pre-selected what it would pick. Change any, or just continue.' : "Skip any you don't mind; the planner picks a sensible default."}</span></div>` : ''}</div>`;
}

// A question an agent asked while working; the answer goes straight back to it.
function agentQuestionCard(m, stopped) {
  const q = (m.questions || [])[0] || { question: m.text, options: [] };
  if (!m.pending) return `<div class="card-msg quiet"><div class="card-head">A worker asked</div><p class="ask-text">${esc(q.question)}</p></div>`;
  const opts = (q.options || []).map((o) => `<button class="small" data-act="task-agent-answer" data-msg="${esc(m.id)}" data-answer="${esc(o)}">${esc(o)}</button>`).join('');
  return `<div class="card-msg"><div class="card-head">A worker needs a decision</div><p class="ask-text">${esc(q.question)}</p>
    ${opts ? `<div class="card-actions">${opts}</div>` : ''}
    <div class="card-actions"><input class="opt-other" id="aq-${esc(m.id)}" placeholder="Your answer…" aria-label="Your answer"><button class="primary" data-act="task-agent-answer" data-msg="${esc(m.id)}">Send answer</button>${stopped ? '' : '<span class="hint">Only that worker waits; the rest keeps going.</span>'}</div></div>`;
}

// Editing the plan (server rules: tasks_rerun.go). planEdit holds the draft while the editor is open.
let planEdit = null;   // { id, plan } while the plan card is open in the editor
const canEditPlan = (t, m) => {
  const ms = t.messages || [], at = ms.indexOf(m);
  if (!m.plan || m.plan.mockup || m.plan.fallback || m.superseded || ms.slice(at + 1).some((x) => x.kind === 'plan' && !x.superseded)) return false;
  return t.status === 'awaiting_approval' || (t.approved && ['done', 'failed', 'cancelled'].includes(t.status));
};
function planEditor(t, m) {
  const wait = t.status === 'awaiting_approval';
  // News about the task draws the thread again: the editor stays as it is, with what was typed in it, until its rows change.
  // When the card was away for a while (the task worked), it is made again from what was typed (kept on every input).
  if (planEdit.html && planEdit.wait === wait && $('plan-edit')) return planEdit.html;
  if (planEdit.html) readPlanEditor();
  planEdit.wait = wait;
  const p = planEdit.plan;
  const inp = (cls, v, label, ph) => `<label class="pe-f"><span>${label}</span><input class="${cls}" value="${esc(v || '')}" placeholder="${esc(ph || '')}"></label>`;
  const subs = (p.subtasks || []).map((s, i) => `<div class="pe-sub" data-i="${i}"><div class="pe-sub-head"><b>${i + 1}.</b>
      <input class="pe-s-title" value="${esc(s.title)}" aria-label="Subtask title" placeholder="Title">
      <select class="small pe-s-diff" aria-label="Difficulty">${['easy', 'normal', 'hard'].map((d) => `<option value="${d}" ${(s.difficulty || 'normal') === d ? 'selected' : ''}>${d}</option>`).join('')}</select>
      <button class="msg-tool shown" data-act="task-pe-up" data-i="${i}" title="Move up" aria-label="Move up" ${i ? '' : 'disabled'}>↑</button>
      <button class="msg-tool shown" data-act="task-pe-down" data-i="${i}" title="Move down" aria-label="Move down" ${i < p.subtasks.length - 1 ? '' : 'disabled'}>↓</button>
      <button class="msg-tool shown" data-act="task-pe-del" data-i="${i}" title="Delete subtask" aria-label="Delete subtask">✕</button></div>
      <label class="pe-f"><span>Files (comma separated)</span><input class="pe-s-files" value="${esc((s.files || []).join(', '))}" ${s.kind === 'investigate' ? 'placeholder="none: this subtask investigates"' : ''}></label>
      ${p.subtasks.length > 1 ? `<fieldset class="pe-f pe-deps"><legend>Starts after</legend>${p.subtasks.map((o, k) => (o.id === s.id ? '' : `<label class="pe-dep"><input type="checkbox" class="pe-s-dep" value="${esc(o.id)}" ${(s.depends_on || []).includes(o.id) ? 'checked' : ''}> ${k + 1}. <span dir="auto">${esc(o.title || 'New subtask')}</span></label>`)).join('')}</fieldset>` : ''}
      <label class="pe-f"><span>Instructions</span><textarea class="pe-s-ins" rows="3">${esc(s.instructions)}</textarea></label></div>`).join('');
  return planEdit.html = `<div class="card-msg plan live" id="plan-edit"><div class="card-head">Edit plan</div>
    ${inp('pe-title', p.title, 'Title')}<label class="pe-f"><span>Summary</span><textarea class="pe-summary" rows="2">${esc(p.summary)}</textarea></label>
    <div class="pe-row">${inp('pe-lang', p.language, 'Language')}${inp('pe-setup', p.setup_command, 'Setup command')}${inp('pe-test', p.test_command, 'Test command')}${inp('pe-build', p.build_command, 'Build command')}</div>
    ${inp('pe-arts', (p.artifacts || []).join(', '), 'Build outputs (comma separated)')}
    <div class="pe-subs">${subs}</div>
    <div class="card-actions"><button class="small" data-act="task-pe-add">＋ Add subtask</button></div>
    <div class="card-actions"><button data-act="task-pe-cancel">Cancel</button><button data-act="task-pe-save">Save</button>
      <button class="primary" data-act="task-pe-run">${wait ? 'Save and approve' : 'Save and re-run'}</button>
      <span class="hint">${wait ? 'The old plan stays above, dimmed.' : 'Re-running puts back the files from the last run and starts clean. The earlier run stays above.'}</span></div></div>`;
}
// Read the editor fields back into planEdit.plan.
function readPlanEditor() {
  if ($('plan-edit') && planEdit) planEdit.plan = planFromEditor();
}
// The plan as it stands in the editor; planEdit itself is not changed, so asking does not redraw the card.
function planFromEditor() {
  const root = $('plan-edit');
  const v = (c) => (root.querySelector('.' + c) || {}).value || '';
  const list = (x) => x.split(',').map((a) => a.trim()).filter(Boolean);
  const p = { ...planEdit.plan };
  p.title = v('pe-title'); p.summary = v('pe-summary'); p.language = v('pe-lang'); p.setup_command = v('pe-setup'); p.test_command = v('pe-test'); p.build_command = v('pe-build');
  p.artifacts = list(v('pe-arts'));
  p.subtasks = [...root.querySelectorAll('.pe-sub')].map((el, i) => {
    const old = p.subtasks[i] || {}, q = (c) => el.querySelector('.' + c).value;
    return { ...old, title: q('pe-s-title'), difficulty: q('pe-s-diff'), files: list(q('pe-s-files')), depends_on: [...el.querySelectorAll('.pe-s-dep:checked')].map((c) => c.value), instructions: q('pe-s-ins') };
  });
  return p;
}

// Minutes for the plan card's time estimate (estimate.go); always "about".
function estMin(sec) { return sec < 90 ? '1 min' : Math.round(sec / 60) + ' min'; }

// "Pick models for each node" on the live plan card (tasks_models.go). The
// proposal comes from /model-plan, refreshed every 20 s; the switches live
// here so a re-render keeps them.
// Assumptions the user changed on the plan card, waiting for "Re-plan": { msg: message id, ch: {topic: new choice} }.
let asmEdit = { msg: '', ch: {} };
const asmChanges = (m) => (asmEdit.msg === m.id ? asmEdit.ch : {});
// One chip per assumption: the topic and a dropdown of the planner's options, plus Other… for the user's own.
function assumedBox(t, m, live) {
  const list = (m.plan || {}).assumptions || [];
  if (!list.length) return '';
  if (!live) return `<p class="plan-assumed"><b>Assumed</b> ${list.map((a) => `${esc(a.topic)}: ${esc(a.choice)}`).join(' · ')}</p>`;
  const ch = asmChanges(m);
  const chips = list.map((a) => {
    const cur = ch[a.topic] !== undefined ? ch[a.topic] : a.choice;
    const opts = a.options && a.options.length ? a.options.slice() : [a.choice];
    if (!opts.includes(cur)) opts.push(cur);
    return `<label class="as-chip${ch[a.topic] !== undefined ? ' as-changed' : ''}"><span class="as-topic">${esc(a.topic)}</span>
      <select data-asm="${esc(a.topic)}" data-msg="${esc(m.id)}" aria-label="${esc(a.topic)}">${opts.map((o) => `<option ${o === cur ? 'selected' : ''}>${esc(o)}</option>`).join('')}<option value="__other">Other…</option></select></label>`;
  }).join('');
  return `<div class="as-box"><div class="as-head">Assumed <span class="hint">change any and the plan is redone; nothing runs until you approve</span></div><div class="as-row">${chips}</div></div>`;
}
let planAdjust = ''; // id of the task whose plan card shows its adjustments
const pickModels = { task: '', at: 0, data: null, on: false, keep: false, cap: '' };
function pickModelsBlock(t) {
  if (pickModels.task !== t.id) Object.assign(pickModels, { task: t.id, at: 0, data: null, on: false, keep: false, cap: '' });
  if (Date.now() - pickModels.at > 20000) {
    pickModels.at = Date.now();
    api(`/api/tasks/${t.id}/model-plan`).then((r) => { if (pickModels.task !== t.id) return; pickModels.data = r; if (taskDetail && taskDetail.id === t.id) renderTask(taskDetail); }).catch(() => {});
  }
  const d = pickModels.data;
  const swaps = (d && d.swaps) || [], kept = (d && d.kept) || [];
  const allowed = kept.filter((k) => k.skip !== 'not allowed to change model').length + swaps.length;
  const head = `<div class="pm-head"><label class="pm-check"><input type="checkbox" data-pm="on" ${pickModels.on ? 'checked' : ''}> <b>Pick models for each node</b></label><span class="spacer"></span><span class="hint">Only nodes with Model control set to Automatic</span></div>`;
  if (!pickModels.on) return `<div class="pm">${head}</div>`;
  let body;
  if (!d) body = '<p class="hint">Working out the best model for each node…</p>';
  else if (!allowed) body = '<p class="hint">No node allows it yet. Set Model control to Automatic in a node\'s details on the Nodes page.</p>';
  else {
    const rows = swaps.map((s) => `<tr><td><b>${esc(s.node_name || s.node)}</b></td><td>${esc(s.label || s.model)}</td>
      <td>${s.download ? `<span class="pill st-loading">download ${bytes(s.bytes)}</span>` : '<span class="pill st-ready">on node</span>'}</td>
      <td class="sub">now: ${s.prev ? esc(s.prev) + (pickModels.keep ? '' : ' (put back afterwards)') : 'nothing loaded'}</td></tr>`).join('')
      + kept.map((k) => `<tr><td><b>${esc(k.node_name || k.node)}</b></td><td colspan="3" class="sub">Keeps ${k.model ? esc(k.model) : 'no model'}: ${esc(k.skip)}</td></tr>`).join('');
    body = `<table class="pm-table">${rows}</table>`;
  }
  return `<div class="pm">${head}${body}
    <div class="pm-opts"><label class="pm-check"><input type="checkbox" data-pm="restore" ${pickModels.keep ? '' : 'checked'}> Put each node's previous model back when the task ends</label>
    <label class="pm-check">Download cap <input type="number" data-pm="cap" min="1" step="1" value="${esc(String(pickModels.cap || (d && d.default_cap_gb) || 60))}" aria-label="Download cap in GB"> GB</label></div>
    <p class="hint">Models change before work starts, never during a subtask. If a load fails, that node keeps its current model.</p></div>`;
}

// Model changes a task made, under its progress card.
function modelSwapsNote(t) {
  const sw = t.model_swaps || [];
  if (!sw.length) return '';
  const word = { loading: 'loading', loaded: 'loaded', failed: 'could not load', restored: 'put back', kept: 'left loaded' };
  return `<p class="card-note">Models for this task: ${sw.map((s) => `${esc(s.node_name || s.node)} ${esc(s.model)} (${esc(word[s.state] || 'planned')}${s.state === 'restored' ? ': ' + esc(s.prev || 'no model') : s.state === 'kept' && s.error ? ': ' + esc(s.error) : ''})`).join(' · ')}</p>`;
}

function planCard(t, m, live) {
  if (planEdit && planEdit.id === m.id && canEditPlan(t, m)) return planEditor(t, m);
  const p = m.plan || {};
  const est = live && t.estimate ? t.estimate : null;
  const subEst = (s) => {
    const e = est && est.subtasks && est.subtasks[s.id];
    return e ? `<span class="st-est" title="Estimated time for this subtask on its likely node">~${estMin(e.seconds)} on ${esc(e.node_name)}</span>` : '';
  };
  const diffSel = (s) => live && planAdjust === t.id ? `<select class="small" data-diff="${esc(s.id)}" aria-label="Difficulty of ${esc(s.title)}" title="Hard subtasks go to the strongest model; easy ones to the fastest node">${['easy', 'normal', 'hard'].map((d) => `<option value="${d}" ${(s.difficulty || 'normal') === d ? 'selected' : ''}>${d}</option>`).join('')}</select>`
    : (s.difficulty && s.difficulty !== 'normal' ? `<span class="tag">${esc(s.difficulty)}</span>` : '');
  const subs = (p.subtasks || []).map((s) => `<li><details><summary><span class="st-title" dir="auto">${esc(s.title)}</span>${diffSel(s)}<span class="st-files">${s.kind === 'investigate' ? (s.edits ? 'works with tools, may change files' : 'investigates, writes no files') : s.files.map(esc).join(', ')}</span>${subEst(s)}</summary>
      <div class="st-ins">${mdTyped(s.instructions)}</div>${s.depends_on && s.depends_on.length ? `<p class="st-dep">Starts after ${s.depends_on.map((d) => esc(subTitle(p, d))).join(', ')}</p>` : ''}</details></li>`).join('');
  const facts = [p.language ? esc(p.language) : '', p.test_command ? `tests: <code>${esc(p.test_command)}</code>` : 'no automated tests', p.build_command ? `build: <code>${esc(p.build_command)}</code>` : '', p.fallback ? 'one agent task' : `${(p.subtasks || []).length} subtasks`,
    est ? `<span class="plan-est" title="${esc(`From each node's measured speed and the expected size of the files${est.rough ? '; some nodes have no measured speed yet, so this is rough' : ''}. Fix rounds after failing tests are not included.`)}">about ${estMin(est.seconds)} on ${est.nodes} node${est.nodes === 1 ? '' : 's'}${est.seconds - est.write_seconds > 1 ? ` (writing ${estMin(est.write_seconds)}, tests ${estMin(est.seconds - est.write_seconds)})` : ''}${est.rough ? ', rough' : ''}</span>` : ''].filter(Boolean).join(' · ');
  let actions = '';
  if (live) {
    const warn = [];
    if (p.test_command && !t.exec_nodes) warn.push('No node allows commands, so the tests will be skipped.');
    if (!t.workers_online) warn.push('No node has a model ready; work waits until one does.');
    const est = planKeepsPaid(t) && t.estimate_usd ? `Planning cost ${usd(t.cost_usd)}; the rest is estimated at about ${usd(Math.max(0, t.estimate_usd - t.cost_usd))}.` : '';
    const asmCh = asmChanges(m), asmN = Object.keys(asmCh).length;
    const adj = planAdjust === t.id, cloud = planKeepsPaid(t);
    if (p.fallback) {
      // The planner could not make a plan: one decision, no adjustments.
      actions = `${warn.length ? `<p class="card-note">${esc(warn.join(' '))}</p>` : ''}
        <p class="card-note">The planner could not make a usable plan. Run it as a single agent task instead?</p>
        <div class="card-actions"><button class="primary" data-act="task-approve">Run as one agent task</button>
        <span class="hint">or reply below to change the request</span></div>`;
    } else
    // One decision by default: Approve. Difficulty per subtask, per-node models and the cap sit behind "Adjust…".
    actions = `${adj ? pickModelsBlock(t) : ''}${adj && planPaid(t) ? `<div class="card-actions">${planAfterSelect(t)}</div>` : ''}${warn.length || est ? `<p class="card-note">${esc([est, ...warn].filter(Boolean).join(' '))}</p>` : ''}
      <div class="card-actions">${adj && cloud ? `<label class="chip-input">cap $<input id="ta-cap" type="number" min="0.10" step="0.10" value="${t.cap_usd}" aria-label="Spending cap in US dollars"></label>` : ''}
      ${asmN ? `<button class="primary" data-act="task-replan-asm">${esc(asmN === 1 ? 'Re-plan with ' + Object.values(asmCh)[0] : `Re-plan with ${asmN} changes`)}</button><button data-act="task-approve">Approve as it was</button>` : '<button class="primary" data-act="task-approve">Approve and start</button>'}
      <span class="hint">${!adj && cloud ? `Up to ${usd(capPlan(t) || t.cap_usd)} · ` : ''}<button type="button" class="link-btn" data-act="task-adjust" aria-expanded="${adj}">${adj ? 'Hide adjustments' : 'Adjust models, difficulty' + (cloud ? ', cap' : '') + '…'}</button> · or reply below to change the plan</span></div>`;
  }
  const editable = canEditPlan(t, m);
  if (editable && !live) {
    const failedSub = (t.subtasks || []).some((x) => x.status === 'failed');
    const needRetry = failedSub || t.test_status === 'failing' || t.status === 'failed';
    const tryAgain = !!lastFailure(t); // its card below has the button that goes on from here
    actions = `<div class="card-actions"><button data-act="task-rerun" data-mode="all">Re-run plan</button>
      ${needRetry && !tryAgain ? `<button data-act="task-rerun" data-mode="failed" title="Keep finished subtasks and their files; run the failed ones and the tests again">${failedSub ? 'Retry failed subtasks' : 'Retry tests and fixes'}</button>` : ''}
      <span class="hint">the whole plan again, from the start</span></div>`;
  }
  const pencil = editable ? `<button class="msg-tool shown" data-act="task-pe-open" data-msg="${esc(m.id)}" title="Edit plan" aria-label="Edit plan">${PENCIL}</button>` : '';
  return `<div class="card-msg plan ${live ? 'live' : ''}"><div class="card-head">Plan · ${esc(p.title || '')}${m.edited ? ' <span class="edited-mark inline">edited</span>' : ''}${pencil}</div>
    ${planByLine(t, live)}${assumedBox(t, m, live)}${m.text ? `<div class="plan-note">${mdTyped(m.text)}</div>` : ''}<div class="plan-summary">${mdTyped(p.summary || '')}</div><p class="plan-facts">${facts}</p>
    <ol class="plan-steps">${subs}</ol>${fileOpsNote(p)}${actions}</div>`;
}
// Files the plan removes or moves (fileops.go), shown before approval.
function fileOpsNote(p) {
  const del = p.delete || [], ren = p.rename || [], anew = p.rewrite || [];
  if (!del.length && !ren.length && !anew.length) return '';
  const parts = [];
  if (ren.length) parts.push(`Moves ${ren.map((r) => `<code>${esc(r.from)}</code> → <code>${esc(r.to)}</code>`).join(', ')}`);
  if (anew.length) parts.push(`Writes ${anew.map((f) => `<code>${esc(f)}</code>`).join(', ')} anew`);
  if (del.length) parts.push(`Deletes ${del.map((f) => `<code>${esc(f)}</code>`).join(', ')}`);
  return `<p class="card-note fileops">${parts.join('. ')}. Undo on this request puts them back.</p>`;
}

const ST_ICON = { pending: '', running: '', reviewing: '', written: '', done: '✓', failed: '✕' };
function progressCard(t) {
  const plan = t.plan || { subtasks: [] };
  const byId = {}; (t.subtasks || []).forEach((s) => { byId[s.id] = s; });
  const specs = plan.subtasks || [];
  const done = specs.filter((s) => (byId[s.id] || {}).status === 'done').length;
  const strip = specs.map((s) => `<i class="seg s-${(byId[s.id] || {}).status || 'pending'}" title="${esc(s.title)}"></i>`).join('');
  const rows = specs.map((s) => {
    const x = byId[s.id] || { status: 'pending' };
    let who = '';
    if (x.waiting) who = `${esc(x.node_name || 'a worker')} asked you a question`;
    else if (x.status === 'running' && s.kind === 'investigate') who = `${s.edits ? 'working' : 'investigating'} on ${esc(x.node_name || '…')}${x.agent_calls ? ` · ${x.agent_calls} tool calls` : ''}`;
    else if (x.status === 'running') who = `writing on ${esc(x.node_name || '…')}${x.attempts ? ` · try ${x.attempts + 1}` : ''}`;
    else if (s.kind === 'investigate' && (x.status === 'written' || x.status === 'done')) who = `${s.edits ? 'worked' : 'investigated'} on ${esc(x.node_name || 'the planner')}${x.agent_calls ? ` · ${x.agent_calls} tool calls` : ''}`;
    else if (x.status === 'reviewing' || x.status === 'written') who = `${esc(x.node_name || '')} wrote it · ${esc(x.reviewer || 'another node')} is checking`;
    else if (x.status === 'done') who = `${x.by_planner ? 'written by the planner' : esc(x.node_name || '')}${x.reviewer ? ` · checked by ${esc(x.reviewer)}${x.review_fixed ? ', who fixed it' : ''}` : ''}${x.best_of ? ` · best of several: ${esc(x.best_of_n > 1 ? x.best_of.split(' won: ')[0] + ' won' : x.best_of)}` : ''}`; // the judge's reason is long: Compare shows it
    else if (x.status === 'failed') who = esc(x.error || 'failed');
    else who = s.depends_on && s.depends_on.length ? `waits for ${s.depends_on.map((d) => esc(subTitle(plan, d))).join(', ')}` : 'waiting for a free node';
    const lives = liveFor((c) => c.sub === s.id).map(([id, c]) => livePane(c, id, x.status)).join('');
    const idle = ['done', 'failed', 'cancelled'].includes(t.status) && s.kind !== 'investigate' && (x.status === 'done' || x.status === 'failed');
    const redo = idle ? `<button class="small p-redo" data-act="task-redo" data-sub="${esc(s.id)}" title="Write this subtask again on a node you pick, then re-run the tests">Redo…</button>` : '';
    const cmp = x.best_of_n > 1 && x.status === 'done' ? `<button class="small p-cmp" data-act="task-bestof" data-sub="${esc(s.id)}" title="See the versions side by side with the judge's reason, and use a different one">Compare ${x.best_of_n}</button>` : '';
    return `<li class="p-${x.status}"><span class="p-ico" aria-hidden="true">${ST_ICON[x.status] || ''}</span><span class="p-title" dir="auto">${esc(s.title)}</span><span class="p-who">${who}</span>${cmp ? `<span class="p-redo p-acts">${cmp}${redo}</span>` : redo}${lives}</li>`;
  }).join('');
  let phase = '';
  if (t.activity) phase = '';   // the "Tests and fixes" card below says it in more detail
  else if (t.status === 'testing') phase = 'Running the tests…';
  else if (t.status === 'building') phase = 'Building…';
  else if (readingPull(t)) phase = 'Reviewing its own pull request.';
  else if (t.status === 'fixing') phase = t.try_now ? `Tests failed; starting over another way (try ${t.try_now}).` : `Tests failed; fixing (round ${t.fix_rounds + 1} of ${t.max_fix_rounds || 3}). The fixer reads, edits and re-runs on its own.`;
  else if (t.status === 'running' && !t.workers_online) phase = 'Waiting for a node with a model ready. Load one on the Nodes page.';
  const head = t.status === 'running' || t.status === 'testing' || t.status === 'building' || t.status === 'fixing'
    ? `Working · ${done} of ${specs.length} subtasks done` : `${done} of ${specs.length} subtasks done`;
  return `<div class="card-msg progress"><div class="card-head">${head}</div><div class="strip" role="img" aria-label="${done} of ${specs.length} subtasks done">${strip}</div>
    <ul class="p-list">${rows}</ul>${modelSwapsNote(t)}${phase ? `<p class="card-note">${esc(phase)}</p>` : ''}</div>`;
}

// "Tests and fixes": what the test-and-fix phase is doing right now and what it did, newest last.
// Elapsed times tick every second from the server's clock (see tickElapsed), so they stay right between polls.
const fmtDur = (sec) => { sec = Math.max(0, Math.round(sec)); return sec < 60 ? `${sec}s` : sec < 3600 ? `${Math.floor(sec / 60)}m ${String(sec % 60).padStart(2, '0')}s` : `${Math.floor(sec / 3600)}h ${String(Math.floor(sec / 60) % 60).padStart(2, '0')}m`; };
const ACT_CLS = { running: 'p-running', ok: 'p-done', bad: 'p-failed', warn: 'p-warn' };
const ACT_ICO = { ok: '✓', bad: '✕', warn: '!' };
function activityCard(t) {
  const a = t.activity, skew = Date.now() - new Date(a.server_time).getTime();
  const rows = (a.steps || []).map((x) => {
    const start = new Date(x.start).getTime() + skew;
    const dur = x.status === 'running' ? `<span data-since="${start}"></span>` : fmtDur((new Date(x.end).getTime() - new Date(x.start).getTime()) / 1000);
    return `<li class="${ACT_CLS[x.status] || 'p-done'}"><span class="p-ico" aria-hidden="true">${ACT_ICO[x.status] || ''}</span><span class="p-title" dir="auto">${esc(x.text)}</span><span class="p-who">${dur}</span></li>`;
  }).join('');
  const round = readingPull(t) ? '' : t.status === 'fixing' || t.fix_rounds ? ` · fix round ${Math.min(a.round, a.max_rounds)} of ${a.max_rounds}` : '';
  return `<div class="card-msg progress activity"><div class="card-head">${readingPull(t) ? 'Review' : 'Tests and fixes'}${t.try_now ? ` · try ${t.try_now}` : ''}${round}</div>
    <ul class="p-list">${rows}</ul>${a.stall ? `<p class="card-note stall">⚠ ${esc(a.stall)}</p>` : ''}</div>`;
}
function tickElapsed() {
  document.querySelectorAll('[data-since]').forEach((el) => { el.textContent = fmtDur((Date.now() - Number(el.dataset.since)) / 1000); });
}
setInterval(tickElapsed, 1000);

// Build outputs: one link each (opens in the file browser), plus zips. Sizes use the same bytes() as the file browser.
function artifactsBlock(t) {
  const arts = t.artifacts || [];
  if (t.build_status === 'failed') return `<details class="testout"><summary>The build failed</summary><pre class="out">${esc(t.build_output || '')}</pre></details>`;
  if (!arts.length) return '';
  const links = arts.map((a) => `<a href="/api/tasks/${t.id}/artifact?path=${encodeURIComponent(a.path)}" data-act="view-file" data-path="${esc(a.path)}" data-art="1">${esc(a.path)} <span class="muted">(${bytes(a.bytes)})</span></a>`).join('');
  const publish = me && me.role === 'admin' && arts.some((a) => /^(.*\/)?outpost-(linux|darwin|windows)-(amd64|arm64)(\.exe)?$/.test(a.path))
    ? '<button class="small" data-act="task-publish" title="Upload the outpost-&lt;platform&gt; binaries as releases. Updating the controller and nodes stays a click on the Nodes page.">Publish release</button>' : '';
  return `<div class="changed"><span class="hint">Build outputs</span>${links}</div>
    <div class="card-actions">${publish}<a href="/api/tasks/${t.id}/artifacts.zip" class="btn small">artifacts.zip</a><a href="/api/tasks/${t.id}/download?artifacts=1" class="btn small">Source and build outputs .zip</a></div>`;
}

function resultCard(t, m) {
  const latest = m.round === (t.round || 1);
  const files = (m.files || []).map((f) => `<a href="#" data-act="view-file" data-path="${esc(f)}">${esc(f)}</a>`).join('');
  const lost = latest && t.status === 'done' && (t.losses || []).length > 0;
  const failing = /tests still fail/.test(m.text), tone = failing || lost ? 'warn' : 'good';
  const head = lost ? (t.held ? 'Not committed yet: most of a file is gone' : 'Finished, but most of a file is gone') : failing ? 'Finished with failing tests' : 'Finished';
  return `<div class="card-msg result ${tone}"><div class="card-head">${head}</div>${lost ? lossBlock(t, m) : ''}<p>${esc(lost ? m.text.replace(/ Look at this first: .*$/s, '') : m.text)}</p>${statsLine(m.stats, m.text)}
    ${files ? `<details class="changed-files"><summary class="hint">${(m.files || []).length} file${(m.files || []).length === 1 ? '' : 's'} ${m.round > 1 ? 'changed in this request' : 'written'}</summary><div class="changed">${files}</div></details>` : ''}
    ${latest ? artifactsBlock(t) : ''}
    ${latest && t.test_output && (t.test_status !== 'passed' || t.before_note) ? `<details class="testout"><summary>Last test output</summary><pre class="out">${esc(t.test_output)}</pre></details>` : ''}
    ${resultActions(t, m, latest, lost)}</div>`;
}

// Files that lost most of what they had though nobody asked for it (tasks_losses.go). Held: nothing is committed until a person decides.
function lossBlock(t, m) {
  const n = (x) => Number(x || 0).toLocaleString('en-US');
  const rows = t.losses.slice(0, 5).map((l) => `<li><code>${esc(l.path)}</code> ${l.lines > 1 ? `lost ${n(l.gone)} of its ${n(l.lines)} lines` : 'was replaced'} <span class="muted">(${bytes(l.before)} before, ${bytes(l.after)} now)</span></li>`).join('');
  const more = t.losses.length > 5 ? `<li>${t.losses.length - 5} more</li>` : '';
  const undo = (taskRounds || []).some((r) => r.round === m.round && r.undoable);
  return `<div class="loss"><ul>${rows}${more}</ul><p>Your request did not ask for that, so this may be a mistake.${t.held ? ' Nothing is committed or pushed until you decide.' : ''}</p>
    <div class="card-actions"><button type="button" class="primary" data-act="show-changes" data-round="${m.round}">Show changes</button>${undo ? `<button type="button" data-act="task-undo-last" data-round="${m.round}">Undo this request</button>` : ''}${t.held ? '<button type="button" data-act="task-commit-held">Commit it anyway</button>' : ''}</div></div>`;
}

// Two visible actions, Download .zip and Show changes; patches and the coding-assistant hand-off sit under More.
function resultActions(t, m, latest, lost) {
  const hasRound = (taskRounds || []).some((r) => r.round === m.round);
  const more = [];
  const changes = hasRound && !lost ? `<button type="button" data-act="show-changes" data-round="${m.round}">Show changes</button>` : '';
  if (hasRound) more.push(`<a href="/api/tasks/${t.id}/patch?round=${m.round}" title="This request's changes as a git diff (git apply)">.patch for this request</a>`);
  if (latest) {
    more.push(`<a href="/api/tasks/${t.id}/handoff" title="The files plus HANDOFF.md and instruction files for Claude Code, Codex, Gemini CLI, GitHub Copilot and Cursor">Hand off to a coding assistant</a>`);
    if ((taskRounds || []).length) more.push(`<a href="/api/tasks/${t.id}/patch" title="Every change Outpost made, as one git diff">All changes .patch</a>`);
  }
  const menu = more.length ? `<details class="menu"><summary class="small" aria-label="More ways to get the result">More</summary><div class="menu-list">${more.join('')}</div></details>` : '';
  if (!latest) return menu ? `<div class="card-actions">${changes}${menu}</div>` : '';
  // The tests were skipped because no node allowed commands; now one does, so they can run without writing the files again.
  const tests = t.status === 'done' && t.test_status === 'skipped' && t.plan && t.plan.test_command && t.exec_nodes
    ? '<button type="button" data-act="task-rerun" data-mode="failed" title="Runs the tests on these files, and fixes them if a test fails">Run the tests</button>' : '';
  // Work that went to a repository is reviewed there, so its pull request comes first.
  const pull = t.pr ? `<a href="${esc(t.pr)}" target="_blank" rel="noopener" class="btn${lost ? '' : ' primary'}">Open pull request</a>` : '';
  return `<div class="card-actions">${pull}<a href="/api/tasks/${t.id}/download" class="btn${pull || lost ? '' : ' primary'}">Download .zip</a>${tests}${changes}${menu}<span class="hint">Want changes? Send a follow-up below; it builds on these files.</span></div>`;
}

// Redo one subtask (tasks_redo.go).
let redoSub = null;
function openRedo(t, sid) {
  const s = ((t.plan || {}).subtasks || []).find((x) => x.id === sid);
  if (!s) return;
  redoSub = { task: t.id, sub: sid };
  $('redo-title').textContent = s.title;
  const nodes = (state ? state.nodes : []).filter((n) => n.online && n.heartbeat && n.heartbeat.loaded_model);
  setHTML('redo-node', `<option value="strongest">The strongest free node</option>${nodes.map((n) => `<option value="${esc(n.id)}">${esc(nodeName(n))} (${esc(n.heartbeat.loaded_model)})</option>`).join('')}<option value="planner">The planner (${esc(t.planner_label || 'planner')})</option>`);
  $('redo-note').value = '';
  openModal('modal-redo'); $('redo-note').focus();
}
$('redo-go').onclick = async () => {
  const mine = redoSub;
  if (!mine) return;
  try { await post(`/api/tasks/${redoSub.task}/subtasks/${encodeURIComponent(redoSub.sub)}/redo`, { node: $('redo-node').value, note: $('redo-note').value }); if (redoSub === mine) closeModal('modal-redo'); toast('Redoing'); pollTask(); }
  catch (e) { toast(e.message); }
};

// Best-of-N comparison (bestofn_compare.go): every version side by side, the
// judge's reason, and "Use this version" while the task is stopped.
let bo = null; // { task, sub, data, file }
let boAsk = 0;
async function openBestOf(t, sid) {
  const ask = ++boAsk;
  try {
    const data = await api(`/api/tasks/${t.id}/subtasks/${encodeURIComponent(sid)}/bestof`);
    if (ask !== boAsk || curTask() !== t.id) return; // another comparison or page was opened meanwhile
    bo = { task: t.id, sub: sid, data, file: data.files[0] };
    renderBestOf();
    openModal('modal-bestof');
  } catch (e) { toast(e.message); }
}
function renderBestOf() {
  const d = bo.data;
  $('bo-title').textContent = d.title;
  const byLabel = (l) => d.cands.find((c) => c.label === l);
  const win = byLabel(d.winner);
  const judged = d.judge ? `${d.judge} judged: ${d.reason}` : d.reason || 'picked without a judge';
  $('bo-why').textContent = `${d.cands.length} nodes wrote this subtask. ${judged} (version ${d.winner}, from ${win ? win.node_name : '?'}).` +
    (d.picked ? ` You then picked version ${d.picked}.` : '');
  setHTML('bo-files', d.files.length > 1 ? d.files.map((f) => `<button role="tab" class="small${f === bo.file ? ' on' : ''}" aria-selected="${f === bo.file}" data-bo-file="${esc(f)}">${esc(f)}</button>`).join('') : `<span class="hint">${esc(d.files[0] || '')}</span>`);
  // Lines that the version in use does not have are marked, so the differences stand out.
  const ref = byLabel(d.current || d.picked || d.winner) || win;
  const refLines = new Set(((ref && ref.files[bo.file]) || '').split('\n'));
  const col = (c) => {
    const text = c.files[bo.file] || '';
    const lines = text.split('\n');
    if (lines.length && lines[lines.length - 1] === '') lines.pop();
    const uniq = c === ref ? 0 : lines.filter((l) => !refLines.has(l)).length;
    const body = lines.map((l) => c !== ref && !refLines.has(l) ? `<span class="bo-uniq">${esc(l) || ' '}</span>` : esc(l)).join('\n');
    const tags = [
      c.label === d.winner ? '<span class="pill">Judge’s pick</span>' : '',
      c.label === d.current ? '<span class="pill good">In use</span>' : '',
      c.dropped ? `<span class="pill bad" title="${esc(c.dropped)}">Failed syntax check</span>` : '',
    ].join('');
    const meta = [c.model, c.tok_per_s ? c.tok_per_s.toFixed(1) + ' tok/s' : '', lines.length + ' lines', c === ref ? '' : uniq + (uniq === 1 ? ' line differs' : ' lines differ')].filter(Boolean).map(esc).join(' · ');
    const use = d.can_pick && c.label !== d.current ? `<button class="small" data-bo-use="${esc(c.label)}">Use this version</button>` : '';
    return `<section class="bo-col${c.label === d.current ? ' cur' : ''}" aria-label="Version ${esc(c.label)}">
      <div class="bo-head"><b>${esc(c.label)}</b><span class="nv-ell">${esc(c.node_name)}</span>${tags}<span class="nv-grow"></span>${use}</div>
      <div class="bo-meta">${meta}</div>${c.dropped ? `<div class="bo-meta bad">${esc(c.dropped)}</div>` : ''}
      <pre class="out bo-code">${body || '<span class="muted">(empty)</span>'}</pre></section>`;
  };
  setHTML('bo-cols', d.cands.map(col).join(''));
  $('bo-cols').dataset.n = String(d.cands.length);
  $('bo-note').textContent = d.can_pick
    ? `Use this version writes its ${d.files.length === 1 ? 'file' : 'files'} into the task (Undo on the latest request puts the old ones back) and runs the tests again. Subtasks that build on this one were written against the version in use, and later fixes to ${d.files.length === 1 ? 'this file' : 'these files'} are replaced.`
      + (d.current ? '' : ' The files have changed since (a fix or an edit), so no version matches them exactly.')
    : 'You can use a different version once the task has finished or is stopped.';
}
$('bo-files').addEventListener('click', (e) => { const b = e.target.closest('[data-bo-file]'); if (b && bo) { bo.file = b.dataset.boFile; renderBestOf(); } });
$('bo-cols').addEventListener('click', async (e) => {
  const b = e.target.closest('[data-bo-use]');
  const mine = bo;
  if (!b || !mine) return;
  b.disabled = true;
  try {
    const r = await post(`/api/tasks/${bo.task}/subtasks/${encodeURIComponent(bo.sub)}/bestof`, { label: b.dataset.boUse });
    if (bo === mine) closeModal('modal-bestof');
    toast(r.tests ? `Using version ${b.dataset.boUse}; running the tests again` : `Using version ${b.dataset.boUse}`);
    pollTask();
  } catch (err) { b.disabled = false; toast(err.message); }
});

// The one-line summary under a Finished card (stats.go).
function statsLine(s, said) {
  if (!s) return '';
  said = said || ''; // the sentence above the line: what it already says is not said twice
  const dur = (sec) => sec < 90 ? `${sec} s` : sec < 5400 ? `${Math.round(sec / 60)} min` : `${(sec / 3600).toFixed(1)} h`;
  const parts = [];
  if (s.seconds) parts.push(dur(s.seconds));
  if ((s.nodes || []).length) parts.push(`written by ${s.nodes.map(esc).join(', ')}`);
  if (s.retried) parts.push(`${s.retried} subtask${s.retried === 1 ? '' : 's'} retried`);
  if (s.fix_rounds && !/fix round/.test(said)) parts.push(`${s.fix_rounds} fix round${s.fix_rounds === 1 ? '' : 's'}`);
  if (s.files) parts.push(`${s.files} file${s.files === 1 ? '' : 's'}, <span class="st-done">+${s.lines_added || 0}</span> <span class="st-failed">−${s.lines_removed || 0}</span> lines`);
  if (s.cost_usd && !/cost so far/.test(said)) parts.push(`${usd(s.cost_usd)} cloud`);
  return parts.length ? `<p class="stats-line">${parts.join(' · ')}</p>` : '';
}

// A card for states that need the person, at the end of the thread.
function statusCard(t) {
  const locals = state ? state.nodes.filter((n) => n.online && n.heartbeat && n.heartbeat.loaded_model)
    .map((n) => `<option value="node:${n.id}">${esc(nodeName(n))} (${esc(n.heartbeat.loaded_model)})</option>`).join('') : '';
  switch (t.status) {
    case 'planning':
      return { key: 'tail-planning', cls: 'from-planner', html: `<div class="said thinking">Thinking it through with ${esc(t.planner_label)}<span class="dots" aria-hidden="true"><i></i><i></i><i></i></span></div>` };
    case 'paused_cap':
      if (t.cap_kind === 'monthly') {
        return { key: 'tail-mcap', cls: 'card-row', html: `<div class="card-msg warn"><div class="card-head">Paused at the monthly cap</div>
        <p>This month's cloud spend for all tasks has reached the monthly cap. Raise it on the <a href="#/spending">Usage page</a> to keep going with the cloud model, finish with a local planner, or leave it: it continues on its own when the next month starts.</p>
        ${locals ? `<div class="card-actions"><select id="ta-local" class="chip-select">${locals}</select><button data-act="task-local">Finish with this local planner</button></div>` : ''}</div>` };
      }
      if (t.cap_kind === 'project') {
        return { key: 'tail-pcap', cls: 'card-row', html: `<div class="card-msg warn"><div class="card-head">Paused at the project's monthly cap</div>
        <p>This project's cloud spend for the month has reached its cap. The project's owner can raise it in the <a href="#/projects/${esc(t.project_id)}">project's settings</a> to keep going with the cloud model. You can also finish with a local planner, or leave it: it continues on its own when the next month starts.</p>
        ${locals ? `<div class="card-actions"><select id="ta-local" class="chip-select">${locals}</select><button data-act="task-local">Finish with this local planner</button></div>` : ''}</div>` };
      }
      if (t.cap_kind === 'credit' || t.cap_kind === 'down') {
        return { key: 'tail-away', cls: 'card-row', html: `<div class="card-msg warn"><div class="card-head">${t.cap_kind === 'credit' ? 'Paused: no credit' : 'Paused: the cloud model is unavailable'}</div>
        <p>${esc(t.paused_why || '')} Finished work is kept.</p>
        <div class="card-actions"><button class="primary" data-act="task-resume">Resume</button></div>
        ${locals ? `<div class="card-actions"><select id="ta-local" class="chip-select">${locals}</select><button data-act="task-local">Finish with this local planner</button></div>` : ''}</div>` };
      }
      return { key: 'tail-cap', cls: 'card-row', html: `<div class="card-msg warn"><div class="card-head">Paused at the spending cap</div>
        <p>Spent ${usd(t.cost_usd)} of ${usd(t.cap_usd)}. Raise the cap to keep going with the cloud model, or finish with a local planner.</p>
        <div class="card-actions"><label class="chip-input">new cap $<input id="ta-newcap" type="number" min="0.10" step="0.10" value="${(Math.ceil(t.cap_usd * 2 * 10) / 10).toFixed(2)}"></label><button class="primary" data-act="task-raise">Raise cap and continue</button></div>
        ${locals ? `<div class="card-actions"><select id="ta-local" class="chip-select">${locals}</select><button data-act="task-local">Finish with this local planner</button></div>` : ''}</div>` };
    case 'queued': { // another task has the same files (projects_samefiles.go)
      const w = t.file_wait; if (!w) return null;
      const files = w.files.slice(0, 5).map((f) => `<code>${esc(f)}</code>`).join(', ') + (w.files.length > 5 ? ` and ${w.files.length - 5} more` : '');
      const other = w.other ? "Another person's task" : `<a href="#/tasks/${esc(w.task)}">${esc(w.title || 'another task')}</a>`;
      const text = w.merge ? `${other} changed the same files (${files}). ${w.pr ? 'Merge or close its pull request, and this task starts' : 'Once its pull request is merged or closed, this task starts'} from the newest files.${w.unsure ? ' The git server could not be asked yet whether that is done.' : ''}`
        : `${other} is changing the same files (${files})${w.needs ? ' and needs you first' : ''}. This task starts when they are free.`;
      return { key: 'tail-files', cls: 'card-row', html: `<div class="card-msg${w.pr || w.needs ? ' warn' : ''}"><div class="card-head">${w.merge ? 'Waiting for a pull request' : 'Waiting for another task'}</div>
        <p>${text}</p>
        <div class="card-actions">${w.pr && /^https:\/\//.test(w.pr) ? `<a class="btn small primary" href="${esc(w.pr)}" target="_blank" rel="noopener">Open the pull request</a>` : ''}<button class="small" data-act="task-start-now" title="The two pull requests may then need a merge by hand">Start now</button></div></div>` };
    }
    case 'interrupted':
      if (t.project_paused) {
        return { key: 'tail-pjpause', cls: 'card-row', html: `<div class="card-msg"><div class="card-head">Paused with the project</div>
        <p>Finished work is kept. It goes on when you resume <a href="#/projects/${esc(t.project_id)}">the project</a>.</p></div>` };
      }
      if (resuming(t)) {
        const node = state && state.nodes.find((n) => 'node:' + n.id === t.planner);
        return { key: 'tail-resuming', cls: 'from-planner', html: `<div class="said thinking">The controller restarted. Picking up where it stopped as soon as ${node ? esc(nodeName(node)) : 'its node'} is back with its model loaded; finished subtasks are kept<span class="dots" aria-hidden="true"><i></i><i></i><i></i></span></div>` };
      }
      if (stoppedAsking(t)) {
        return { key: 'tail-int-ask', cls: 'card-row', html: `<div class="card-msg"><div class="card-head">Waiting for your answer</div><p>The controller restarted while this task waited for you. It goes on where it stopped once you answer the question above.</p></div>` };
      }
      return { key: 'tail-int', cls: 'card-row', html: `<div class="card-msg warn"><div class="card-head">Interrupted</div><p>The controller restarted while this task was active. Tasks on a local planner resume on their own when a node is ready (unless turned off in Settings); otherwise Resume picks up where it stopped; finished subtasks are kept.</p>
        <div class="card-actions"><button class="primary" data-act="task-resume">Resume</button></div></div>` };
  }
  return null;
}

// The controller restarted while an agent waited for an answer: the answer carries the task on, no Resume is needed.
function stoppedAsking(t) {
  return t.status === 'interrupted' && t.paused_from !== 'paused_cap' && (t.messages || []).some((m) => m.kind === 'agent_question' && m.pending);
}

function renderComposer(t) {
  const box = $('tm-text');
  const modes = {
    awaiting_answers: ['Or answer in your own words…', 'Your reply goes to the planner with the questions above.'],
    planning: ['Steer the planner, for example "use SQLite, keep it to one file"…', 'Sent after the planner\'s current answer. Use Send now to interrupt it instead.'],
    awaiting_approval: ['Ask for changes to the plan…', 'The planner revises the plan; nothing runs until you approve.'],
    running: ['Steer the work, for example "use SQLite, not JSON files"…', 'Notes apply to subtasks that start from now on, reviews and test fixes.'],
    paused_cap: ['Steer the work…', 'Notes apply to the rest of this request.'],
    interrupted: ['Ask for something new…', 'Resume first to finish the current request; a message starts a new one on these files.'],
  };
  if (resuming(t)) modes.interrupted = ['Ask for something new…', 'It resumes on its own; a message starts a new request on these files instead.'];
  else if (stoppedAsking(t)) modes.interrupted = ['Ask for something new…', 'Answer the question first to finish the current request; a message starts a new one on these files.'];
  modes.testing = modes.building = modes.fixing = modes.running;
  const [ph, hint] = modes[t.status] || ['Ask for a follow-up change…', 'Builds on this project\'s files: the planner plans only what changes.'];
  if (box.placeholder !== ph) box.placeholder = ph;
  setHTML('tm-hint', esc(hint));
  // Notes sent while the planner is answering wait here until it takes them.
  const q = t.queued || [];
  $('tm-queue').classList.toggle('hidden', !q.length);
  setHTML('tm-queue', q.length ? `<div class="queue-head"><span>${q.length === 1 ? 'Queued · goes in after the current answer' : q.length + ' queued · go in after the current answer'}</span><button type="button" class="link-btn" data-q="now" title="Stop the planner's current answer, drop it, and plan again with ${q.length === 1 ? 'this note' : 'these notes'}">Send now</button></div>` +
    q.map((n) => `<div class="queue-item"><span class="queue-text">${esc(n.text)}${(n.images || []).length ? ` <i><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-image"/></svg> ${n.images.length}</i>` : ''}</span><button type="button" class="icon-btn" data-q="rm" data-id="${esc(n.id)}" aria-label="Remove this queued note" title="Remove">✕</button></div>`).join('') : '');
}
$('tm-queue').addEventListener('click', async (e) => {
  const b = e.target.closest('button[data-q]');
  if (!b || !curTask()) return;
  try {
    if (b.dataset.q === 'now') await post(`/api/tasks/${curTask()}/send-now`);
    else await api(`/api/tasks/${curTask()}/queued/${encodeURIComponent(b.dataset.id)}`, { method: 'DELETE' });
  } catch (err) { toast(err.message, 4000); }
  pollTask(); refresh();
});

let tmSending = false; // a second Enter before the first is accepted sends nothing
async function sendTaskMessage() {
  const box = $('tm-text'), text = box.value.trim();
  const id = curTask();
  if (!text && id && tmImg.payload().length) { box.focus(); toast('Write what to do with the image first'); return; }
  if (!text || !id || tmSending) return;
  if (tmImg.busy()) { toast('An image is still being read. Wait for it, or remove it.', 4000); return; }
  // A message makes the planner plan again, and the plan open in the editor is then an old one.
  if (planEdit && $('plan-edit') && JSON.stringify(planFromEditor()) !== planEdit.orig
    && !await askConfirm('Send this message? The planner makes a new plan, and your unsaved edits to this one are dropped.', { ok: 'Send', danger: true })) return;
  tmSending = true; $('tm-send').disabled = true;
  const typed = box.value, imgs = tmImg.mark(); // what is typed or added while this one is on its way stays
  try {
    await postOnce(`/api/tasks/${id}/messages`, { text, images: tmImg.payload() }, sendId(box, tmImg.payload().length));
    sendIdDone(box);
    if (curTask() === id) {
      if (box.value.startsWith(typed)) box.value = box.value.slice(typed.length).trimStart();
      tmDraft.done(); Drafts.set('task:' + id, box.value);
      tmImg.drop(imgs); autoGrow(box); $('thread')._scrolled = false;
    } else { // another task is open now: its box and draft are its own
      const d = Drafts.get('task:' + id);
      Drafts.set('task:' + id, d.startsWith(typed) ? d.slice(typed.length).trimStart() : typed.startsWith(d) ? '' : d);
      tmImgKept.set(id, (tmImgKept.get(id) || []).filter((x) => !imgs.includes(x)));
    }
  } catch (e) { toast(e.message, 4000); }
  tmSending = false; $('tm-send').disabled = false;
  pollTask(); refresh();
}
$('tm-send').onclick = sendTaskMessage;
// The ⋯ in the header: the same actions as the sidebar's task menu, plus Files, Activity, Download and Start a project.
$('tv-more').addEventListener('click', (e) => {
  e.preventDefault(); e.stopPropagation();
  const id = curTask();
  if (!id) return;
  if (ctxTaskId === id) { closeTaskMenu(); return; }
  const r = $('tv-more').getBoundingClientRect();
  openTaskMenu(id, Math.max(6, r.right - 220), r.bottom + 4, $('tv-more'), true);
  $('tv-more').setAttribute('aria-expanded', String(ctxTaskId === id));
});
$('tm-stop').onclick = async () => {
  const id = curTask();
  if (!id || !await askConfirm('Stop this task? Files written so far are kept, and you can send a message later to continue.')) return;
  try { await post(`/api/tasks/${id}/cancel`); toast('Stopped'); } catch (e) { toast(e.message, 4000); }
  pollTask(); refresh();
};
composerAttach($('tm-text'), sendTaskMessage);
const autoGrow = (el) => boxFit(el, 220);
$('tm-text').addEventListener('input', (e) => autoGrow(e.target));

// Answers from the live questions card (the only one whose fieldsets are enabled).
function collectAnswers() {
  const answers = {};
  document.querySelectorAll('.q:not([disabled])').forEach((f) => {
    const id = f.dataset.q, picked = [...f.querySelectorAll('input:checked')].map((i) => i.value);
    const other = (f.querySelector('.opt-other') || {}).value;
    if (other && other.trim()) {
      if (f.querySelector('input[type=radio]')) picked.length = 0; // one answer only: the typed one is it
      picked.push(other.trim());
    }
    if (picked.length) answers[id] = picked;
  });
  return answers;
}

function renderActivity(t) {
  const ev = $('tv-events'), end = ev.scrollHeight - ev.scrollTop - ev.clientHeight < 24;
  setHTML(ev, (t.events || []).map((e) => `<div class="${e.level}"><span class="time">${clock(e.time)}</span><span class="msg">${esc(e.text)}</span></div>`).join(''));
  if (end) ev.scrollTop = ev.scrollHeight; // scrolled up to read: it stays there
}
// The file browser: the task's files as folders, then its build outputs under their own
// heading (they live apart from the source on the controller, so they get no tick box).
function renderFiles(t) {
  const files = (t.files || []).slice().sort((x, y) => x.path.localeCompare(y.path));
  const arts = (t.artifacts || []).slice().sort((x, y) => x.path.localeCompare(y.path));
  setHTML('files-hint', `${files.length} file${files.length === 1 ? '' : 's'} in the project so far${arts.length ? ` and ${arts.length} build output${arts.length === 1 ? '' : 's'}` : ''}. Click one to read it.`);
  const idle = ['done', 'failed', 'cancelled', 'interrupted'].includes(t.status);
  const same = fbCtx.kind === 'task' && fbTask === t.id, ticked = same ? [...document.querySelectorAll('#tv-files .fb-tick:checked')].map((c) => c.value) : [];
  if (!same) { fbTask = t.id; fbClear(); } // the pane still held a file of another task or project
  fbCtx = { kind: 'task' }; fbModeTask(true);
  setHTML('tv-files', fbTree(files, { src: 'file' }) + (arts.length ? `<div class="fb-dir fb-sec">Build outputs</div>${fbTree(arts, { src: 'art', depth0: 1, del: idle })}` : ''));
  if (ticked.length) document.querySelectorAll('#tv-files .fb-tick').forEach((c) => { c.checked = ticked.includes(c.value); }); // a new file in the list draws it again
  $('files-dl').href = `/api/tasks/${t.id}/download`;
}
// A card elsewhere (the project's Artifacts row) can ask for the file browser of a task
// that is still loading: it opens once that task's details arrive.
let filesPending = null;
function filesOpenFor(task, path, art) {
  if (taskDetail && taskDetail.id === task && curTask() === task) { filesPending = null; if (path) viewFile(path, art); else openTaskFiles(taskDetail); return; }
  filesPending = { task, path, art };
}
function filesPendingOpen(t) {
  if (!filesPending || filesPending.task !== t.id) return;
  const p = filesPending; filesPending = null;
  if (p.path) viewFile(p.path, p.art); else openTaskFiles(t);
}
// The file list of a task, with one file open already: the one shown last, or else the read-me, a file of the last
// result, the first one.
function openTaskFiles(t) {
  renderFiles(t);
  openModal('modal-files');
  if (fbDirty()) return;
  // Read again: the file may have changed since, and an edit made from the old text would undo that.
  if (fbPath && ((fbArt ? t.artifacts : t.files) || []).some((f) => f.path === fbPath)) { viewFile(fbPath, fbArt); return; }
  if (fbPath) fbClear();
  const all = (t.files || []).map((f) => f.path).sort((a, b) => a.localeCompare(b));
  const last = (t.messages || []).filter((m) => m.kind === 'result' && !m.superseded).pop();
  const pick = all.find((p) => /^readme(\.\w+)?$/i.test(p)) || ((last && last.files) || []).find((p) => all.includes(p)) || all[0];
  if (pick) viewFile(pick);
}

let taskRounds = [];
async function loadRounds() {
  const id = curTask();
  if (!id) return;
  let r = [];
  try { r = (await api(`/api/tasks/${id}/rounds`)).rounds || []; } catch (e) { /* none to show */ }
  if (curTask() === id) taskRounds = r;
}

// A small keyword highlighter; it only colours, never changes the text. It works on escaped text, so an entity
// such as &#39; is one piece: its # starts no comment and its digits are no number.
const HL_REST = '|(&#?\\w+;)|\\b(func|function|def|class|return|if|else|elif|for|while|import|from|package|const|let|var|struct|type|fn|pub|use|true|false|null|nil|None|True|False|self|this|new|try|catch|except|throw|async|await)\\b|\\b(?:\\d+(?:\\.\\d+)?)\\b';
const HL_STR = '&quot;(?:[^&\\n]|&(?!quot;))*?&quot;|&#39;[^\\n]*?&#39;|\\/\\/[^\\n]*';
const HL_PLAIN = new RegExp(`(${HL_STR})${HL_REST}`, 'g'), HL_HASH = new RegExp(`(${HL_STR}|#[^\\n]*)${HL_REST}`, 'g');
function highlight(code, path) {
  const e = esc(code);
  if (!/\.(go|js|ts|py|rs|c|h|cpp|java|sh|json|html|css|rb|php|cs|kt|swift)$/i.test(path)) return e;
  const re = /\.(py|sh|rb|php)$/i.test(path) ? HL_HASH : HL_PLAIN; // elsewhere # is a color, an #include, a private field
  return e.replace(re, (m, str, ent, kw) => (ent ? m : `<span class="${str ? 'hl-s' : kw ? 'hl-k' : 'hl-n'}">${m}</span>`));
}
function numbered(code, path) {
  const lines = highlight(code, path).split('\n');
  return lines.map((l, i) => `<span class="ln">${i + 1}</span>${l}`).join('\n');
}

// Line diff: trims the shared start and end, then a longest-common-subsequence table.
function diffLines(a, b) {
  const x = a === '' ? [] : a.split('\n'), y = b === '' ? [] : b.split('\n');
  let s = 0;
  while (s < x.length && s < y.length && x[s] === y[s]) s++;
  let ex = x.length, ey = y.length;
  while (ex > s && ey > s && x[ex - 1] === y[ey - 1]) { ex--; ey--; }
  const mid = [], n = ex - s, m = ey - s;
  if (n * m > 4e6) {
    for (let i = s; i < ex; i++) mid.push(['-', x[i]]);
    for (let j = s; j < ey; j++) mid.push(['+', y[j]]);
  } else {
    const L = Array.from({ length: n + 1 }, () => new Uint32Array(m + 1));
    for (let i = n - 1; i >= 0; i--) for (let j = m - 1; j >= 0; j--)
      L[i][j] = x[s + i] === y[s + j] ? L[i + 1][j + 1] + 1 : Math.max(L[i + 1][j], L[i][j + 1]);
    let i = 0, j = 0;
    while (i < n && j < m) {
      if (x[s + i] === y[s + j]) { mid.push([' ', x[s + i]]); i++; j++; }
      else if (L[i + 1][j] >= L[i][j + 1]) mid.push(['-', x[s + i++]]);
      else mid.push(['+', y[s + j++]]);
    }
    while (i < n) mid.push(['-', x[s + i++]]);
    while (j < m) mid.push(['+', y[s + j++]]);
  }
  const all = [];
  for (let i = 0; i < s; i++) all.push([' ', x[i]]);
  all.push(...mid);
  for (let i = ex; i < x.length; i++) all.push([' ', x[i]]);
  return all;
}
// Unified view: changed lines with 3 lines of context.
function unified(a, b) {
  const d = diffLines(a, b), keep = d.map(() => false);
  d.forEach((r, i) => { if (r[0] !== ' ') for (let k = Math.max(0, i - 3); k <= Math.min(d.length - 1, i + 3); k++) keep[k] = true; });
  let out = '', gap = false;
  d.forEach((r, i) => {
    if (!keep[i]) { gap = true; return; }
    if (gap && out) out += '<span class="d-gap">…</span>';
    gap = false;
    out += `<span class="d-${r[0] === '+' ? 'add' : r[0] === '-' ? 'del' : 'ctx'}">${r[0]} ${esc(r[1])}</span>`; // each is a line of its own (display: block)
  });
  return out || '<span class="d-ctx">(no differences)</span>';
}

let changesRound = 0, changesTask = ''; // the dialog's own: its buttons act on the task it shows, whatever page is open by then
async function showChanges(round) {
  changesRound = round;
  const id = curTask(), first = !taskRounds.some((x) => x.round < round), here = () => curTask() === id && changesRound === round;
  let r;
  try { r = await api(`/api/tasks/${id}/changes?round=${round}`); } catch (e) { if (here()) toast(e.message); return; }
  if (!here()) return; // another task, or another request's changes, was opened meanwhile
  // A first run only creates files, so there is nothing earlier to compare with: say so briefly instead of opening an empty
  // dialog. A later request that only added files does open it: Undo and Rewind are there.
  if (!r.files.length || (first && r.files.every((f) => f.status === 'added'))) { toast('No changes to show yet: this run created the files.', 4000); return; }
  setHTML('ch-body', '<span class="muted">Loading…</span>'); ['ch-undo', 'ch-rewind', 'ch-rewind-files'].forEach((i) => $(i).classList.add('hidden'));
  changesTask = id;
  $('ch-title').textContent = `Changes in request ${round}`; openModal('modal-changes');
  try {
    setHTML('ch-hint', `${r.files.length} file${r.files.length === 1 ? '' : 's'} changed. Shown against the files as they are now.`);
    setHTML('ch-body', r.files.map((f) => `<details open><summary class="mono">${esc(f.path)} <span class="muted">${f.status === 'added' ? 'new file' : f.status === 'deleted' ? 'deleted' : 'changed'}${f.gone && f.status !== 'deleted' ? ', since deleted' : ''}</span></summary><pre class="out code diff">${unified(f.before, f.after)}</pre></details>`).join(''));
    $('ch-undo').classList.toggle('hidden', !r.undoable);
    $('ch-rewind').classList.toggle('hidden', !r.rewindable);
    $('ch-rewind-files').classList.toggle('hidden', !r.rewindable);
  } catch (e) { setHTML('ch-body', `<span class="error-msg">${esc(e.message)}</span>`); }
}

// cardShown is the message id of the newest plan on the page: the controller refuses an approval of an older one.
function cardShown(kind) { const m = ((taskDetail && taskDetail.messages) || []).filter((x) => x.kind === kind && !x.superseded).pop(); return m ? m.id : ''; }
async function taskAction(act, el) {
  const id = curTask();
  try {
    switch (act) {
      case 'task-redo': openRedo(taskDetail, el.dataset.sub); return;
      case 'task-bestof': openBestOf(taskDetail, el.dataset.sub); return;
      case 'task-replan-asm': {
        const m = ((taskDetail && taskDetail.messages) || []).filter((x) => x.kind === 'plan' && x.plan).pop();
        const ch = m ? asmChanges(m) : {};
        const parts = ((m && m.plan.assumptions) || []).filter((a) => ch[a.topic] !== undefined).map((a) => `${a.topic}: ${ch[a.topic]} (was: ${a.choice})`);
        if (!parts.length) return;
        await post(`/api/tasks/${id}/messages`, { text: `Change these assumptions and plan again: ${parts.join('; ')}. Keep the other assumptions.` });
        asmEdit = { msg: '', ch: {} }; toast('Planning again'); break;
      }
      case 'task-adjust': planAdjust = planAdjust === id ? '' : id; renderTask(taskDetail); return;
      case 'task-replan-with': pickOpen(el, { mode: 'replan', task: id, seen: cardShown('plan'), pick: { planner: 'auto', model: '', after: '' } }); return;
      case 'task-approve': {
        const pm = pickModels.task === id && pickModels.on; // also with the adjustments folded away again
        await post(`/api/tasks/${id}/approve`, { seen: cardShown('plan'), after_plan: taskDetail && taskDetail.id === id ? planAfterNow(taskDetail) : '', cap_usd: taskDetail && taskDetail.id === id ? capPlan(taskDetail) : 0, auto_models: pm, keep_models: pm && pickModels.keep, model_cap_gb: pm ? parseFloat(pickModels.cap) || 0 : 0 });
        break;
      }
      case 'task-pick': await post(`/api/tasks/${id}/pick`, { page: el.dataset.page }); toast('Building from that variant'); break;
      case 'task-msg-edit': {
        const m = ((taskDetail && taskDetail.messages) || []).find((x) => x.id === el.dataset.msg);
        if (!m) return;
        editing = { id: m.id, text: m.text };
        renderTask(taskDetail);
        const ta = $('msg-edit-text'); if (ta) { ta.focus(); ta.setSelectionRange(ta.value.length, ta.value.length); }
        return;
      }
      case 'task-pe-open': {
        const m = ((taskDetail && taskDetail.messages) || []).find((x) => x.id === el.dataset.msg);
        if (!m) return;
        planEdit = { id: m.id, plan: JSON.parse(JSON.stringify(m.plan)) };
        renderTask(taskDetail);
        if ($('plan-edit')) { $('plan-edit').scrollIntoView({ block: 'start' }); if (matchMedia('(hover: hover)').matches) $('plan-edit').querySelector('.pe-title').focus({ preventScroll: true }); } // a phone would open its keyboard over the plan
        readPlanEditor(); planEdit.orig = JSON.stringify(planEdit.plan);   // baseline for the unsaved-changes check
        return;
      }
      case 'task-pe-cancel': planEdit = null; renderTask(taskDetail); return;
      case 'task-pe-add': case 'task-pe-up': case 'task-pe-down': case 'task-pe-del': {
        if (!planEdit) return; // just saved: the editor is about to close
        readPlanEditor();
        const subs = planEdit.plan.subtasks, i = parseInt(el.dataset.i, 10);
        if (act === 'task-pe-add') {
          let n = subs.length + 1; while (subs.some((x) => x.id === 's' + n)) n++;
          subs.push({ id: 's' + n, title: '', files: [], depends_on: [], instructions: '', difficulty: 'normal' });
        } else if (act === 'task-pe-del') {
          const gone = subs.splice(i, 1)[0];
          subs.forEach((x) => { x.depends_on = (x.depends_on || []).filter((d) => d !== gone.id); });
        } else {
          const j = act === 'task-pe-up' ? i - 1 : i + 1;
          if (j >= 0 && j < subs.length) [subs[i], subs[j]] = [subs[j], subs[i]];
        }
        planEdit.html = '';
        renderTask(taskDetail);
        return;
      }
      case 'task-pe-save': case 'task-pe-run': {
        if (!planEdit) return;
        readPlanEditor();
        if (act === 'task-pe-run' && taskDetail.status !== 'awaiting_approval' && !await askConfirm('Put the files back as they were before the last run and run this plan from the start?')) return;
        if (!planEdit) return; // saved already, by a second press
        const mine = planEdit;
        await post(`/api/tasks/${id}/plan/edit`, { plan: planEdit.plan, run: act === 'task-pe-run', seen: planEdit.id, after_plan: taskDetail && taskDetail.id === id ? planAfterNow(taskDetail) : '', cap_usd: taskDetail && taskDetail.id === id ? capPlan(taskDetail) : 0 });
        if (planEdit === mine) planEdit = null; // not the editor of another task, opened meanwhile
        toast(act === 'task-pe-run' ? 'Running the edited plan' : 'Plan saved');
        break;
      }
      case 'task-rerun': {
        const whole = el.dataset.mode !== 'failed';
        if (whole && !await askConfirm('Put the files back as they were before the last run and run the same plan from the start?')) return;
        await post(`/api/tasks/${id}/rerun`, { mode: whole ? 'all' : 'failed' });
        toast(whole ? 'Re-running the plan' : el.textContent === 'Run the tests' ? 'Running the tests' : 'Retrying');
        break;
      }
      case 'task-msg-cancel': editing = null; renderTask(taskDetail); return;
      case 'task-msg-save': {
        const text = (($('msg-edit-text') || {}).value || '').trim();
        if (!text) { toast('Write a message first'); return; }
        const mine = editing;
        await post(`/api/tasks/${id}/messages/${encodeURIComponent(el.dataset.msg)}/edit`, { text });
        if (editing === mine) editing = null;
        break;
      }
      case 'task-answer': {
        const answers = collectAnswers();
        await post(`/api/tasks/${id}/answers`, { answers, seen: el.dataset.msg });
        Drafts.clearPrefix('ans:' + id + ':' + el.dataset.msg + ':');
        break;
      }
      case 'task-agent-answer': {
        const msg = el.dataset.msg, answer = el.dataset.answer || ($('aq-' + msg) || {}).value || '';
        if (!answer.trim()) { toast('Write an answer first'); return; }
        await post(`/api/tasks/${id}/agent-answer`, { id: msg, answer });
        Drafts.clear('ans:' + id + ':' + msg + ':aq');
        break;
      }
      case 'task-publish': {
        const r = await post(`/api/tasks/${id}/publish`);
        const bad = Object.entries(r.refused || {}).map(([k, v]) => `${k}: ${v}`);
        toast(`${(r.published || []).length} published (Nodes page, Details)` + (bad.length ? `. Refused: ${bad.join('; ')}` : '. Update the controller and nodes from the Nodes page.'), bad.length ? 9000 : 4000);
        return;
      }
      case 'task-cancel': if (!await askConfirm('Stop this task? Files written so far are kept, and you can send a message later to continue.')) return; await post(`/api/tasks/${id}/cancel`); break;
      case 'task-cap': if (taskDetail && taskDetail.id === id) await changeCap(taskDetail); break;
      case 'task-raise': {
        const cap = parseFloat($('ta-newcap').value), spent = (taskDetail && taskDetail.cost_usd) || 0;
        if (!(cap > spent)) { toast(`Enter a cap above the ${usd(spent)} already spent`, 4000); return; } // it would stop again at once
        await post(`/api/tasks/${id}/resume`, { cap_usd: cap }); toast('Continuing'); break;
      }
      case 'task-local': await post(`/api/tasks/${id}/resume`, { planner: $('ta-local').value }); toast('Continuing with the local planner'); break;
      case 'task-start-now': await post(`/api/tasks/${id}/start-now`); toast('Starting'); break;
      case 'task-resume': await post(`/api/tasks/${id}/resume`); toast('Trying again'); break;
      case 'task-push': await post(`/api/tasks/${id}/push`); toast('Trying again'); break;
      case 'task-ci-more': await post(`/api/tasks/${id}/ci-more`); toast('Trying again'); break;
      case 'task-review': await post(`/api/tasks/${id}/review`); toast('Reviewing it'); break;
      case 'task-finish-off': await post(`/api/tasks/${id}/finish`, { on: false }); toast('It waits for you now'); break;
      case 'task-finish-on': await post(`/api/tasks/${id}/finish`, { on: true }); toast('Looking at it again'); break;
      case 'task-ci-limit': openPjSettings(el.dataset.project, '', 'checks'); break;
      case 'task-delete': if (!await askConfirm('Delete this task, its conversation and its files?')) return; await api(`/api/tasks/${id}`, { method: 'DELETE' }); Drafts.clear('task:' + id); Drafts.clearPrefix('ans:' + id + ':'); fbTaskGone(id); location.hash = '#/chat'; refresh(); return;
      case 'task-activity': if (taskDetail) { renderActivity(taskDetail); openModal('modal-activity'); $('tv-events').scrollTop = $('tv-events').scrollHeight; } return;
      case 'show-changes': showChanges(parseInt(el.dataset.round, 10)); return;
      case 'rewind-round': case 'rewind-files': {
        const only = act === 'rewind-files';
        if (!await askConfirm(only ? `Put the files back as they were after request ${changesRound}? The thread stays as it is.` : `Put the files back as they were after request ${changesRound}? Later requests stay in the thread, dimmed.`)) return;
        await post(`/api/tasks/${changesTask}/rewind`, { round: changesRound, files_only: only }); closeModal('modal-changes'); toast('Rewound'); break;
      }
      case 'undo-round': if (!await askConfirm('Put the files back as they were before this request?')) return; await post(`/api/tasks/${changesTask}/undo?round=${changesRound}`); closeModal('modal-changes'); toast('Round undone'); break;
      case 'task-undo-last': if (!await askConfirm('Put the files back as they were before this request?')) return; await post(`/api/tasks/${id}/undo?round=${el.dataset.round}`); toast('Request undone'); await loadRounds(); break;
      case 'task-commit-held': {
        const seen = ((taskDetail && taskDetail.losses) || []).map((l) => l.sum);
        if (!await askConfirm('Commit this result as it is? What is gone from the files stays in the repository\'s history.')) return;
        await post(`/api/tasks/${id}/commit`, { seen }); toast('Committing'); break;
      }
      case 'task-files': if (taskDetail) openTaskFiles(taskDetail); return;
    }
  } catch (e) { toast(e.message, 4000); }
  $('thread')._scrolled = false;
  pollTask(); refresh();
}

// Zip the ticked files: a form post, so the browser streams the download.
$('files-zip').onclick = () => {
  const paths = [...document.querySelectorAll('.fb-tick:checked')].map((c) => c.value);
  if (!paths.length) { toast('Select the files to zip first'); return; }
  const f = document.createElement('form');
  f.method = 'POST'; f.action = `/api/tasks/${curTask()}/zip`;
  const i = document.createElement('input');
  i.type = 'hidden'; i.name = 'paths'; i.value = paths.join('\n');
  f.appendChild(i); document.body.appendChild(f); f.submit(); f.remove();
};

// art: a build output (served by /artifact) instead of a project file. The viewer
// (fbShow, files.js) picks a fitting view for the file's type.
async function viewFile(path, art) {
  if (taskDetail) renderFiles(taskDetail);
  openModal('modal-files');
  if (!art && fbDirty() && fbEdit.path === path) return; // still being edited: its text is in the box
  const id = curTask();
  if (!await fbLeave() || curTask() !== id) return;
  fbTask = id; fbArt = !!art; fbEditing(false);
  const base = `/api/tasks/${curTask()}/${art ? 'artifact' : 'file'}?path=${encodeURIComponent(path)}`;
  const idle = taskDetail && ['done', 'failed', 'cancelled'].includes(taskDetail.status);
  await fbShow(path, { base, dl: art ? base : base + '&download=1', title: (art ? 'Build output · ' : '') + path, edit: !art && idle, del: art && idle ? 'art' : '' });
}
// Hand edits (tasks_handedit.go): the viewer turns into a text box.
let fbTask = null; // the task whose file the pane shows
let fbArt = false; // that file is a build output
let fbEdit = null; // the edit going on: {task, path, box: the text as the box held it when opened or last saved, crlf}
const fbDirty = () => !!fbEdit && $('fb-editor').value !== fbEdit.box;
// Before the box is used for something else. False: the person goes on editing.
async function fbLeave() { return !fbDirty() || askConfirm(`Discard your edits to ${fbEdit.path}?`, { ok: 'Discard', danger: true }); }
function fbClear() {
  fbEditing(false); fbPath = null; fbText = '';
  fbMedia(''); $('fb-title').textContent = ''; fbPlain('Pick a file.');
  ['fb-dl', 'fb-edit', 'fb-preview', 'fb-open', 'fb-del'].forEach((id) => $(id).classList.add('hidden'));
}
// A deleted task: nothing is left to save its open edit to, so leaving asks nothing.
function fbTaskGone(id) {
  if (fbTask === id) fbClear();
  if (tmImgTask === id) tmImg.clear(); else tmImgKept.delete(id);
}
function fbEditing(on) {
  $('fb-body').classList.toggle('hidden', on || !$('fb-media').classList.contains('hidden')); $('fb-editor').classList.toggle('hidden', !on);
  $('fb-save').classList.toggle('hidden', !on); $('fb-cancel').classList.toggle('hidden', !on);
  $('fb-edit').classList.toggle('hidden', on); $('fb-dl').classList.toggle('hidden', on);
  fbEdit = null;
  if (!on) return;
  const ed = $('fb-editor'), crlf = (fbText.match(/\r\n/g) || []).length;
  ed.value = fbText; ed.focus();
  fbEdit = { task: fbTask, path: fbPath, box: ed.value, crlf: crlf * 2 > (fbText.match(/\n/g) || []).length }; // the box gives every line end as \n
}
$('fb-edit').onclick = () => fbEditing(true);
$('fb-preview').onclick = () => { closeModal('modal-files'); pvFile(fbPath, fbText); };
$('fb-cancel').onclick = () => { fbEditing(false); $('fb-edit').classList.remove('hidden'); };
async function fbSaveEdit() {
  const e = fbEdit, box = $('fb-editor').value, content = e.crlf ? box.replace(/\n/g, '\r\n') : box;
  await post(`/api/tasks/${e.task}/file`, { path: e.path, content });
  e.box = box; // what was typed since is not saved yet
  if (fbTask === e.task && fbPath === e.path) fbText = content;
}
$('fb-save').onclick = async () => {
  if (!fbDirty()) { $('fb-cancel').click(); return; }
  const { task: id, path } = fbEdit;
  try {
    await fbSaveEdit();
    toast('Saved as your edit; Changes and Undo work on it');
    await loadRounds();
    if (curTask() === id && fbTask === id && fbPath === path && !fbDirty()) { if ($('modal-files').classList.contains('hidden')) fbClear(); else viewFile(path); } // not if the person went on meanwhile
    pollTask();
  } catch (e) { toast(e.message); }
};
$('fb-editor').addEventListener('keydown', (e) => {
  if (e.key === 'Tab' && !e.shiftKey) { e.preventDefault(); document.execCommand('insertText', false, '\t'); }
  if (e.key === 's' && (e.metaKey || e.ctrlKey)) { e.preventDefault(); $('fb-save').click(); }
});

// Read-only share links (taskshare.go): make, copy and revoke the links of one task.
let shareTask = null;
async function renderShareList() {
  const box = $('share-list'), id = shareTask;
  try {
    const list = await api(`/api/tasks/${id}/shares`);
    if (shareTask !== id) return; // the dialog is another task's now
    box.innerHTML = list.length ? list.map((s) => `<div class="row"><span>Made ${esc(ago(s.created))} · ${s.expires ? (s.expired ? 'expired' : 'expires ' + esc(new Date(s.expires).toLocaleDateString())) : 'never expires'} · ${s.views} view${s.views === 1 ? '' : 's'}${s.last_used ? ', last ' + esc(ago(s.last_used)) : ''}</span> <button class="small danger" data-share-revoke="${esc(s.id)}">Revoke</button></div>`).join('') : 'None yet.';
  } catch (e) { if (shareTask === id) box.textContent = 'Could not load the links: ' + e.message; }
}
function openShareDialog(id) {
  shareTask = id;
  $('share-new').classList.add('hidden'); $('share-url').value = ''; $('share-err').classList.add('hidden');
  $('share-list').textContent = 'Loading…'; renderShareList();
  openModal('modal-share');
}
$('share-make').addEventListener('click', async () => {
  $('share-err').classList.add('hidden');
  const id = shareTask;
  try {
    const r = await post(`/api/tasks/${id}/shares`, { expires_days: Number($('share-days').value) });
    if (shareTask !== id) return;
    $('share-url').value = location.origin + r.path;
    $('share-new').classList.remove('hidden');
    $('share-url').select();
    renderShareList();
  } catch (e) { if (shareTask !== id) return; $('share-err').textContent = e.message; $('share-err').classList.remove('hidden'); }
});
$('share-copy').addEventListener('click', async () => { try { await copyText($('share-url').value); toast('Link copied'); } catch (e) { toast('Copy failed: ' + e.message); } });
$('share-list').addEventListener('click', async (e) => {
  const b = e.target.closest('[data-share-revoke]');
  if (!b) return;
  try { await api(`/api/tasks/${shareTask}/shares/${encodeURIComponent(b.dataset.shareRevoke)}`, { method: 'DELETE' }); toast('Link revoked'); renderShareList(); }
  catch (er) { toast('Revoke failed: ' + er.message); }
});
