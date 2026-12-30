'use strict';
// The review comments of a task's pull request, in its thread, with "Fix this" (review_fix.go). Everything in a
// comment was written by somebody else: it is shown as text, never as markup.

let rv = { key: '', task: '', data: null }; // key: the task and the state the comments were read in
let rvAsk = 0, rvSending = false;
const rvOpen = new Set(); // comments shown whole

// loadComments reads them when the thread opens, and again when the task has moved on.
function loadComments(t, again) {
  const key = `${t.id} ${t.round || 1} ${t.status} ${t.pr || ''}`;
  if (!again && rv.key === key) return;
  rv = { key, task: t.id, data: rv.task === t.id ? rv.data : null };
  const ask = ++rvAsk;
  if (!t.project_id || !t.pr) { rv.data = null; return; }
  api(`/api/tasks/${t.id}/comments`).then((data) => {
    if (ask !== rvAsk) return;
    if (curTask() !== t.id) { rv.key = ''; return; }
    rv.data = data;
    pollTask();
  }).catch((e) => {
    if (ask !== rvAsk) return;
    if (rv.data) toast(e.message);
    else rv.key = ''; // asked again with the next look at the task
  });
}

const rvPaused = (t) => !!(typeof projectById === 'function' && (projectById(t.project_id) || {}).paused_at);
const rvStopped = (t) => ['done', 'failed', 'cancelled', 'interrupted'].includes(t.status) && !rvPaused(t);

function rvRow(t, c, host) {
  const where = c.path ? `<code>${esc(c.path)}${c.line ? ':' + c.line : ''}</code>` : c.kind === 'summary' ? 'review summary' : 'comment';
  const more = (c.replies || []).length;
  const side = c.sent ? `<span class="rv-who">Sent in request ${c.sent}</span>`
    : `<button type="button" class="small" data-rv="fix" data-id="${esc(c.id)}"${rvStopped(t) && !rvSending ? '' : ` disabled title="${rvPaused(t) ? 'The project is paused' : 'When the work in this thread has stopped'}"`}>Fix this</button>`;
  const link = /^https?:/.test(c.url || '') ? `<a href="${esc(c.url)}" target="_blank" rel="noopener">Open on ${esc(host)}</a>` : '';
  const replies = more ? `<div class="rv-who">${more === 1 ? '1 reply' : more + ' replies'}${rvOpen.has(c.id) ? '' : ': click the text to read'}</div>${rvOpen.has(c.id) ? c.replies.map((r) => `<div class="rv-reply"><span class="rv-who">${esc(r.author)}</span> ${esc(r.body)}</div>`).join('') : ''}` : '';
  return `<div class="rv"><div class="rv-main"><div class="rv-who">${esc(c.author)} · ${where}${c.outdated ? ' · line has changed since' : ''}</div>
    <button type="button" class="rv-text${rvOpen.has(c.id) ? ' open' : ''}" data-rv="open" data-id="${esc(c.id)}" aria-expanded="${rvOpen.has(c.id)}">${esc(c.body)}</button>${replies}</div>
    <div class="rv-side">${side}${link}</div></div>`;
}

// commentsCard is the card under a thread's work, or null when there is nothing to show.
function commentsCard(t) {
  const d = rv.task === t.id && rv.data;
  if (!d || !d.pr || !(d.error || (d.comments || []).length)) return null;
  const all = d.comments || [];
  const open = all.filter((c) => !c.resolved), done = all.filter((c) => c.resolved);
  const unsent = open.filter((c) => !c.sent).slice(0, 20);
  const fixAll = unsent.length > 1 && rvStopped(t) ? `<button type="button" class="small" data-rv="all"${rvSending ? ' disabled' : ''}>Fix all ${unsent.length}</button>` : '';
  const resolved = done.length ? `<details class="rv-foot"${rvOpen.has('resolved') ? ' open' : ''}><summary class="hint">${done.length} resolved</summary>${done.map((c) => rvRow(t, c, d.host)).join('')}</details>` : '';
  const html = `<div class="card-msg"><div class="rv-head"><div class="card-head">Review comments on #${d.pr}</div>${fixAll}<button type="button" class="small" data-rv="refresh">Refresh</button></div>
    ${d.error ? `<p class="hint">They could not be read: ${esc(d.error)}</p>` : ''}${open.map((c) => rvRow(t, c, d.host)).join('')}${resolved}
    ${d.more ? '<p class="hint">There may be more than are listed here.</p>' : ''}
    ${all.length ? '<p class="hint">Written by other people. Fix this asks for a plan that you approve; nothing starts by itself.</p>' : ''}</div>`;
  return { key: 'review-comments', cls: 'card-row', html };
}

// quotedRequest is a message that Fix made: the app's line, then what the others wrote, marked as theirs.
function quotedRequest(m) {
  const quotes = m.quotes.map((q) => `<span class="rv-q"><span class="bubble-tag">${esc(q.author)} wrote on ${esc(q.host)}${q.path ? ' · ' + esc(q.path) + (q.line ? ':' + q.line : '') : ''}. Not your words.</span>${esc(q.body)}</span>`).join('');
  return `<span class="bubble-tag">You clicked Fix</span>${esc(m.own)}${quotes}`;
}

async function fixComments(ids) {
  const id = rv.task;
  if (rvSending || !id || !ids.length) return;
  rvSending = true;
  pollTask();
  try {
    await post(`/api/tasks/${id}/comments/fix`, { ids });
  } catch (e) { toast(e.message, 5000); }
  rvSending = false;
  rv.key = '';
  pollTask();
}

// Coming back to a thread reads its comments again.
window.addEventListener('hashchange', () => { rv.key = ''; });
document.addEventListener('toggle', (e) => {
  if (e.target.classList && e.target.classList.contains('rv-foot')) e.target.open ? rvOpen.add('resolved') : rvOpen.delete('resolved');
}, true);
document.addEventListener('click', (e) => {
  const el = e.target.closest('[data-rv]');
  if (!el || el.disabled || !rv.data) return;
  const act = el.dataset.rv;
  if (act === 'open') {
    if (!rvOpen.delete(el.dataset.id)) rvOpen.add(el.dataset.id);
    pollTask();
  } else if (act === 'refresh') {
    rv.key = '';
    pollTask();
  } else if (act === 'fix') fixComments([el.dataset.id]);
  else if (act === 'all') fixComments((rv.data.comments || []).filter((c) => !c.resolved && !c.sent).slice(0, 20).map((c) => c.id));
});
