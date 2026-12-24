'use strict';
// The same page open in several tabs, on several devices, or by several people (docs/roadmap/many-tabs.md). Plain script:
// shares globals with app.js and loads after it. What is here keeps the open pages from losing, doubling or overwriting
// each other's work.

// ---------- sending something once ----------
// When the answer to a request is lost, the page cannot know whether the message arrived. So each message gets an id of
// its own, and the controller does a repeated one only once (once.go). That makes trying again safe.
function onceId() { return [...crypto.getRandomValues(new Uint8Array(12))].map((b) => b.toString(16).padStart(2, '0')).join(''); }
async function postOnce(path, body, id) {
  const opts = { method: 'POST', body: JSON.stringify(body || {}), headers: { 'Content-Type': 'application/json', 'Idempotency-Key': id || onceId() } };
  for (const wait of [1000, 3000, 0]) {
    try { return await api(path, opts); } catch (e) { if (e.message !== NO_ANSWER || !wait || navigator.onLine === false) throw e; }
    await new Promise((r) => { setTimeout(r, wait); });
  }
}
// sendId is the id of the message that is in a box now. It stays the same while the message does, so pressing Send again
// after an error sends the same one; what is typed next is a new message. more: what else goes along (the attachments).
function sendId(box, more = '') {
  const sig = box.value.trim() + '\n' + more;
  if (!box._send || box._send.sig !== sig) box._send = { sig, id: onceId() };
  return box._send.id;
}
function sendIdDone(box) { box._send = null; }
document.addEventListener('input', (e) => { if (e.target._send && e.target._send.sig.split('\n').slice(0, -1).join('\n') !== e.target.value.trim()) e.target._send = null; }, true);

// ---------- not saving over somebody else's text ----------
// saveText posts a changed text together with the one it was made from (field was). When the saved text is another one by
// now, the controller refuses, and the person decides. Answers null when they rather look first.
async function saveText(path, body, was) {
  for (;;) {
    try { return await post(path, body); }
    catch (e) {
      if (!e.body || !e.body.text_changed) throw e;
      const now = e.body.now || '', cut = now.length > 400 ? now.slice(0, 400) + '…' : now;
      if (!await askShow({ title: 'Replace the newer text?', body: `This text was changed after you opened it, in another tab or by somebody else. It now ${now ? `says: “${cut}”` : 'is empty.'}`, yes: 'Replace with mine', no: 'Keep editing' })) return null;
      body = { ...body, [was]: now };
    }
  }
}

// ---------- another account in the same browser ----------
// Tabs of one browser share the sign-in. When somebody signs in with another account in one of them, the others would
// show the first person's pages and act as the second one: they load again.
const TAB_USER = 'outpost.user';
function tabUser(id) { // app.js loadMe tells who is signed in here
  if (!id) return;
  BoxKeep.owner(id);
  if (EMBED) return;
  try { if (localStorage.getItem(TAB_USER) !== id) localStorage.setItem(TAB_USER, id); } catch (e) { /* storage blocked */ }
}
addEventListener('storage', (e) => {
  if (e.key !== TAB_USER || !e.newValue || !me.id || e.newValue === me.id) return;
  BoxKeep.drop(); location.reload();
});

// ---------- what is typed in the chat box ----------
// Kept in this tab, so that a reload, or a phone that throws a tab away to save memory, does not lose it. The other tabs
// have their own box. Attachments are not kept.
const BoxKeep = (() => {
  const KEY = 'outpost.chatBox' + (EMBED ? '.pane' : ''), MAX = 200000;
  let read = false, off = false, timer = 0, whose = ''; // whose: the account that typed what is in the box
  const box = () => $('chat-text');
  const where = () => chatProject + '/' + chatWant;
  function save() {
    clearTimeout(timer);
    if (off || !read) return; // before the first chat is open the box is empty because nothing was put back yet
    try {
      const v = box().value;
      if (!v.trim()) sessionStorage.removeItem(KEY);
      else if (v.length <= MAX) sessionStorage.setItem(KEY, JSON.stringify({ v, at: where(), who: me.id, send: box()._send || null }));
    } catch (e) { /* storage blocked or full */ }
  }
  // restore runs when a chat opens; only the first one after the page was loaded gets the text back.
  function restore() {
    if (read) return;
    read = true;
    try {
      const k = JSON.parse(sessionStorage.getItem(KEY) || 'null');
      if (!k || k.at !== where() || box().value) return;
      box().value = k.v; box()._send = k.send; whose = k.who || '';
      box().style.height = 'auto'; box().style.height = Math.min(box().scrollHeight, innerHeight * 0.4) + 'px';
    } catch (e) { /* nothing kept */ }
  }
  function drop() { off = true; clearTimeout(timer); try { sessionStorage.removeItem(KEY); } catch (e) { /* nothing kept */ } }
  function owner(id) { if (whose && whose !== id) { box().value = ''; save(); } whose = id; } // signed in as somebody else
  $('chat-text').addEventListener('input', () => { clearTimeout(timer); timer = setTimeout(save, 300); });
  addEventListener('pagehide', save);
  document.addEventListener('visibilitychange', () => { if (document.hidden) save(); });
  return { save, restore, drop, owner, on() { off = false; } };
})();

// ---------- settings changed elsewhere ----------
// The pushed state carries a fingerprint of the cluster's settings and of the person's own defaults. When one moves,
// they are read again. Fields with a change that is not saved yet keep it (SaveBar), and a box being typed in is waited for.
let revSettings, revPrefs, revWaits = false;
function stateRevs(s) {
  const cluster = revSettings !== undefined && s.settings_rev !== revSettings, own = revPrefs !== undefined && s.prefs_rev !== revPrefs;
  revSettings = s.settings_rev; revPrefs = s.prefs_rev;
  if (own) loadMe();
  if (cluster || own) revLoad();
}
function revLoad() {
  if (page !== 'settings') return; // the page reads everything when it is opened
  const at = document.activeElement;
  if (at && at.matches('input:not([type=checkbox]):not([type=radio]), textarea, select') && at.closest('section[data-page="settings"]')) { revWaits = true; return; }
  revWaits = false;
  if (!SaveBar.saving()) loadSettings();
}
document.addEventListener('focusout', () => { if (revWaits) setTimeout(revLoad, 0); });
