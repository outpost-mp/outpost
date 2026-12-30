'use strict';
// Going from one project thread to the next in the order of the Threads list, and pinning a thread to its top.

// A pinned thread is listed under Pinned, except while it needs the person: Needs you has everything that waits.
function pjListGroup(c) {
  const g = pjThreadGroup(c);
  return c.pinned && g !== 'waiting' && g !== 'resolved' ? 'pinned' : g;
}
async function pjPin(c, on) {
  const r = await post(`/api/chats/${encodeURIComponent(c.id)}/meta`, { pinned: on });
  c.pinned = on; if (on) c.resolved = false;
  return r;
}
const pjOpenThread = () => (page !== 'project' ? '' : paneChatSide && paneChatSide !== 'new' ? paneChatSide : !paneTask && pjThreadShown() ? chatCur.id : '');
// The threads in the order of the list. Resolved ones are left out, unless the open one is resolved.
function pjStepList() {
  const p = projectById(pageArg); if (!p) return [];
  const g = pjGroups(p), at = pjOpenThread();
  const ids = (rows) => rows.filter((r) => r.c).map((r) => r.c.id);
  const open = ids([...g.pinned, ...g.waiting, ...g.paused, ...g.working, ...g.idle]);
  return at && !open.includes(at) ? [...open, ...ids(g.resolved)] : open;
}
function pjStep(d) {
  if (EMBED) { embedTell({ step: d }); return; }
  const list = pjStepList(), i = list.indexOf(pjOpenThread()), id = i < 0 ? '' : list[i + d];
  if (!id) { if (i >= 0) toast(d > 0 ? 'This is the last thread' : 'This is the first thread'); return; }
  location.hash = `#/projects/${pageArg}/${paneChatSide ? 'pane' : 'chats'}/${id}`;
}
// The menu of a thread offers the two only while that thread is the open one.
const pjStepsFor = (id) => page === 'project' && (EMBED ? !!chatCur && chatCur.id === id : pjOpenThread() === id && pjStepList().length > 1);
function pjStepButtons() {
  const on = !!paneChatSide && paneChatSide !== 'new', list = on ? pjStepList() : [], i = list.indexOf(paneChatSide);
  $('pj-step').classList.toggle('hidden', list.length < 2 || i < 0);
  $('pj-step').querySelectorAll('button').forEach((b) => { b.disabled = !list[i + +b.dataset.step]; });
}
$('pj-step').onclick = (e) => { const b = e.target.closest('[data-step]'); if (b) pjStep(+b.dataset.step); };
// Alt+↑ and Alt+↓. In a box with text they keep the system's own meaning (on a Mac: move by paragraph).
document.addEventListener('keydown', (e) => {
  if (!e.altKey || e.ctrlKey || e.metaKey || e.shiftKey || e.key !== 'ArrowUp' && e.key !== 'ArrowDown' || e.defaultPrevented || page !== 'project') return;
  if (/^(INPUT|TEXTAREA|SELECT)$/.test(e.target.tagName) && e.target.value) return;
  if (!EMBED && !pjOpenThread() || document.querySelector('.overlay:not(.hidden), .menu[open], .ctx-menu:not(.hidden)')) return;
  e.preventDefault(); pjStep(e.key === 'ArrowDown' ? 1 : -1);
});
