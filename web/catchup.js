'use strict';
// Being away from a project chat (project_catchup.go). The page tells the controller that a conversation is looked at:
// only while it is on screen and the person did something in the last minute, so a tab left open does not count. On
// their return the controller puts one catch-up over what came meanwhile, and the posts it sums up are folded under it.
const SEEN_EVERY = 60000;
// Opening the page is a sign of the person; a reload may be the update's own.
let seenActed = ((performance.getEntriesByType('navigation')[0] || {}).type === 'reload') ? 0 : Date.now();
const seenSent = {}; // chat -> { at, upd }: when it was last told, and how new the chat was
async function seenTell(id, updated) {
  const now = Date.now(), was = seenSent[id];
  if (was && now - was.at < SEEN_EVERY && was.upd === updated) return;
  seenSent[id] = { at: now, upd: updated };
  try {
    const r = await post(`/api/chats/${id}/seen`, {});
    if (r.catch && chatCur && chatCur.id === id) chatLoad(id);
  } catch (e) { delete seenSent[id]; /* told again with the next move */ }
}
function seenNow() {
  if (document.visibilityState !== 'visible' || !chatCur || !chatProject || !chatShows(chatCur.id) || Date.now() - seenActed > SEEN_EVERY) return;
  seenTell(chatCur.id, chatCur.updated);
  if (EMBED && chatCur.parent_id) seenTell(chatCur.parent_id, ''); // the pane stands beside the project chat
}
for (const ev of ['pointermove', 'pointerdown', 'keydown', 'wheel', 'touchstart']) {
  addEventListener(ev, () => {
    const now = Date.now();
    if (now - seenActed < 2000) return;
    seenActed = now; seenNow();
  }, { passive: true, capture: true });
}
document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'visible') { seenActed = Date.now(); seenNow(); } });

const catchOpen = new Set(); // catch-ups whose posts are shown
// The messages of the open chat that a closed catch-up stands for.
function catchHidden() {
  const out = new Set();
  if (chatProject) for (const m of chatCur.messages) if (m.catch && !catchOpen.has(m.id)) (m.catch.fold || []).forEach((id) => out.add(id));
  return out;
}
function catchBlock(m) {
  const c = m.catch; if (!c || !chatProject) return '';
  const n = (c.fold || []).length, open = catchOpen.has(m.id);
  const more = c.post.more ? `<p class="muted pj-catch-more">And ${c.post.more} more in the Threads list.</p>` : '';
  const all = n ? `<button type="button" class="link-btn" data-catch="${esc(m.id)}" aria-expanded="${open}">${open ? 'Hide the posts it sums up' : 'Show the posts it sums up'}</button>` : '';
  return `<div class="pj-catch"><div class="chat-day pj-new"><span>While you were away</span></div><div class="pj-status">${pjStatusList({ status: c.post })}${more}</div>${all}</div>`;
}
$('chat-msgs').addEventListener('click', (e) => {
  const b = e.target.closest('[data-catch]'); if (!b) return;
  const id = b.dataset.catch;
  if (catchOpen.has(id)) catchOpen.delete(id); else catchOpen.add(id);
  chatRender();
});
