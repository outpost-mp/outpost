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
  if (!EMBED) tabOwner(id);
}
// tabOwner notes who uses this browser now. The drafts it keeps are the last person's: they go when it is somebody else.
function tabOwner(id) {
  try {
    const was = localStorage.getItem(TAB_USER);
    if (was === id) return;
    if (was) Drafts.forget();
    localStorage.setItem(TAB_USER, id);
  } catch (e) { /* storage blocked */ }
}
// tabEmpty: the person whose page this is has left. Nothing is saved or asked any more on the way out, and what this tab kept is gone.
function tabEmpty() {
  Guard.off(); BoxKeep.drop(); Drafts.off();
  $('app').classList.add('hidden'); document.body.classList.add('signed-out');
  document.querySelectorAll('iframe').forEach((f) => f.remove()); // a thread in the pane saves its box when it goes: before the next line
  try { Object.keys(sessionStorage).filter((k) => k.startsWith('outpost.')).forEach((k) => sessionStorage.removeItem(k)); } catch (e) { /* storage blocked */ }
}
// tabLeave ends this person's time here: signed out (no id), or somebody else has signed in on this page. The page holds their
// chats, lists and boxes in many places, so it starts anew, on the first page: the address names something of theirs.
function tabLeave(id) {
  if (EMBED && id) { tabOwner(id); return; } // the page around it hears of it and loads again
  tabEmpty();
  if (id) tabOwner(id); else Drafts.forget();
  history.replaceState(null, '', '#/'); location.reload();
}
addEventListener('storage', (e) => {
  if (e.key !== TAB_USER || !e.newValue || !me.id || e.newValue === me.id) return;
  tabEmpty(); location.reload();
});
// Back can bring a page out of the browser's memory just as it was left (Safari does), and somebody else may have signed in
// since, which a page in there does not hear. It stays empty until the controller has said who is signed in.
addEventListener('pageshow', (e) => { if (e.persisted && me.id && loginFor === null) tabBack(); });
async function tabBack() {
  document.body.classList.add('signed-out');
  while (loginFor === null) {
    try {
      const now = await api('/api/me');
      if (now && now.id !== me.id) { tabLeave(now.id); return; }
      if (now && loginFor === null) { document.body.classList.remove('signed-out'); return; }
    } catch (e) { if (e.message === SIGNED_OUT) return; } // the sign-in page is there
    toast('The controller did not answer. Trying again.', 3000);
    await new Promise((r) => { setTimeout(r, 2000); });
  }
}

// ---------- what is typed in the chat box ----------
// Each chat has a draft of its own, kept in this tab: a reload, another page, or a phone that throws a tab away to save
// memory does not lose it, and it does not follow the person into another chat. Other tabs have their own drafts, so
// two tabs never fight over one. Attachments are not kept.
const BoxKeep = (() => {
  const KEY = 'outpost.chatBox' + (EMBED ? '.pane' : ''), MAX = 200000, KEEP = 20;
  let at = null, parked = null, off = false, timer = 0, whose = ''; // at: the chat whose text is in the box; null before one is open
  let all = (() => { try { return JSON.parse(sessionStorage.getItem(KEY) || 'null') || {}; } catch (e) { return {}; } })(); // {who, boxes: {chat: {v, send}}}
  if (!all.boxes) all = { boxes: {} };
  whose = all.who || '';
  const box = () => $('chat-text');
  const where = () => chatProject + '/' + chatWant;
  function write() {
    try { if (Object.keys(all.boxes).length) sessionStorage.setItem(KEY, JSON.stringify({ who: whose, boxes: all.boxes })); else sessionStorage.removeItem(KEY); } catch (e) { /* storage blocked or full */ }
  }
  function save() {
    clearTimeout(timer);
    const to = at === null ? parked : at;
    if (off || to === null) return;
    const v = box().value;
    delete all.boxes[to]; // and in again at the end: the oldest go first
    if (v.trim() && v.length <= MAX) all.boxes[to] = { v, send: box()._send || null };
    Object.keys(all.boxes).slice(0, -KEEP).forEach((k) => { delete all.boxes[k]; });
    write();
  }
  // open runs when a chat is opened (chatWant names it): the box changes over to that chat's draft.
  function open() {
    const to = where();
    if (at === to) return;
    const mine = at === null && (parked === null || parked === chatProject + '/?');
    const early = mine ? box().value : ''; // typed before the chat was open
    if (mine && parked !== null) delete all.boxes[parked]; else save(); // parked for another project: it stays with that one
    at = to; parked = null;
    let k = all.boxes[to];
    if (early.trim()) k = { v: k ? k.v.trimEnd() + '\n\n' + early : early, send: null };
    box().value = k ? k.v : ''; box()._send = k ? k.send : null;
    box().style.height = '';
    if (k) { box().style.height = 'auto'; box().style.height = Math.min(box().scrollHeight, innerHeight * 0.4) + 'px'; }
    if (early.trim()) save();
  }
  // take gives the text in the box and forgets it here, for a chat that is going away.
  function take() { const v = box().value.trim(); box().value = ''; save(); return v; }
  function move(to) { save(); if (at !== null && all.boxes[at]) { all.boxes[to] = all.boxes[at]; delete all.boxes[at]; } at = to; write(); }
  // park empties the box while it is not known yet which chat comes next; what is typed meanwhile goes to that chat.
  function park(project) {
    save(); at = null; parked = project + '/?';
    const k = all.boxes[parked]; // typed here before, and left again before the chat was known
    box().value = k ? k.v : ''; box()._send = null;
  }
  // sent: a message of a chat that is not open any more has gone out.
  function sent(chat, text) {
    const k = all.boxes[chat];
    if (!k || !k.v.startsWith(text)) return;
    k.v = k.v.slice(text.length).trimStart(); k.send = null;
    if (!k.v) delete all.boxes[chat];
    write();
  }
  function add(chat, text) { const k = all.boxes[chat]; all.boxes[chat] = { v: k ? k.v.trimEnd() + ' ' + text : text, send: null }; write(); } // to the draft of a chat that is not open
  function drop() { off = true; clearTimeout(timer); all = { boxes: {} }; box().value = ''; try { sessionStorage.removeItem(KEY); } catch (e) { /* nothing kept */ } }
  function owner(id) { if (whose && whose !== id) { all = { boxes: {} }; box().value = ''; } if (whose !== id) { whose = id; save(); } } // signed in as somebody else
  $('chat-text').addEventListener('input', () => { clearTimeout(timer); timer = setTimeout(save, 300); });
  addEventListener('pagehide', save);
  document.addEventListener('visibilitychange', () => { if (document.hidden) save(); });
  return { save, open, park, sent, add, take, move, drop, owner, on() { off = false; } };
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
  if (autosaves.size) { revWaits = true; return; } // autosaveCard calls again once the switch is sent
  revWaits = false;
  if (!SaveBar.saving()) loadSettings();
}
document.addEventListener('focusout', () => { if (revWaits) setTimeout(revLoad, 0); });
