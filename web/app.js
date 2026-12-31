'use strict';
const $ = (id) => document.getElementById(id);
// Dialog helpers are openModal/closeModal so nothing shadows window.open; openTab is the one place that opens a browser tab.
const openTab = ((nativeOpen) => (href) => nativeOpen(href, '_blank', 'noopener'))(window.open.bind(window));
let state = null, models = null, tasks = [], projects = [], settings = null, taskDetail = null;
// The server still lists a virtual 'inbox' project (projects_inbox.go); the UI no longer shows it, so it is dropped here.
// Tasks without a project show in the sidebar list and open on their own page.
function setProjects(list) { projects = (list || []).filter((p) => !p.virtual); }
let tasksSeq = 0; // bumped by local task edits so an older poll result is dropped
let ctxTaskId = null, ctxReturn = null, renamingId = null; // sidebar task menu and inline rename
let stateTimer = null, jobTimer = null, taskTimer = null, openJobId = null, loadNodeId = null, runNodeId = null;

// ---------- helpers ----------
// cut shortens s to about n characters and an ellipsis. It never ends inside a letter with its accents or an emoji.
const letters = window.Intl && Intl.Segmenter ? new Intl.Segmenter() : null;
function cut(s, n, end = '…') {
  s = String(s ?? '');
  if (s.length <= n) return s;
  if (!letters) return Array.from(s.slice(0, n + 1)).slice(0, -1).join('') + end;
  let at = 0;
  for (const g of letters.segment(s.slice(0, n + 40))) { const to = g.index + g.segment.length; if (at && to > n) break; at = to; }
  return s.slice(0, at) + (at < s.length ? end : '');
}
// fold is text as the search boxes compare it: small letters, without accents, Hebrew points and Arabic vowel signs, and the
// same whichever way the letters are stored (a Mac stores é as two). foldText (textlang.go) is the controller's.
function fold(s) {
  s = String(s ?? '').toLowerCase();
  if (/^[\x00-\x7f]*$/.test(s)) return s;
  return s.normalize('NFKD').replace(/[\u0300-\u036f\u0591-\u05bd\u05bf\u05c1\u05c2\u05c4\u05c5\u05c7\u0610-\u061a\u064b-\u065f\u0670\u0640\u00ad\u200b-\u200f\u202a-\u202e\u2060-\u2069\ufeff\ufe00-\ufe0f]/g, '')
    .replace(/ı/g, 'i').replace(/ς/g, 'σ').normalize('NFKC');
}
// markWords is text as HTML with the folded words marked.
function markWords(text, words) {
  text = String(text ?? '').normalize('NFC');
  words = words.filter(Boolean);
  if (!words.length) return esc(text);
  let low = ''; const from = []; // from[i]: where in text the letter behind low[i] begins
  let i = 0;
  for (const c of text) { const f = fold(c); for (let k = 0; k < f.length; k++) from.push(i); low += f; i += c.length; }
  from.push(text.length);
  const on = new Uint8Array(low.length + 1);
  words.forEach((w) => { for (let at = low.indexOf(w); at >= 0; at = low.indexOf(w, at + w.length)) on.fill(1, at, at + w.length); });
  let out = '';
  for (let a = 0; a < low.length;) {
    let b = a; while (b < low.length && on[b] === on[a]) b++;
    const part = esc(text.slice(a ? from[a] : 0, from[b]));
    out += on[a] ? `<mark>${part}</mark>` : part;
    a = b;
  }
  return out || esc(text);
}
// errorBody shows a short, readable summary of an error and keeps the raw
// text (which can be kilobytes of escaped code) behind a Details disclosure.
function errorBody(text) {
  text = String(text || '');
  let summary = '';
  if (/failed to parse tool call|tool calls? (were|was) cut off/i.test(text)) {
    summary = "The model's output was cut off mid-file, so its file write could not be read. Outpost retried automatically; try again, or use a model with more output room.";
  } else if (text.length > 300 || text.includes('\n')) {
    summary = cut(text.split('\n')[0], 160, '').replace(/\s+\S*$/, '') + '…';
  }
  if (!summary) return `<p>${esc(text)}</p>`;
  return `<p>${esc(summary)}</p><details class="err-details"><summary>Details</summary><pre class="err-raw">${esc(text)}</pre></details>`;
}

// Words for a request that failed, in one place: every page shows e.message as it is.
const SIGNED_OUT = 'Your sign-in has ended. Sign in again to continue.';
const NO_ANSWER = 'The controller did not answer. Check that it is running and that this device is on its network, then try again.';
// httpFail is what to say when an answer carries no error text of its own (a proxy in front, an older controller, a crash).
function httpFail(status) {
  if (status === 401) return SIGNED_OUT;
  if (status === 403) return 'You are not allowed to do this. Ask an admin, or reload the page and try again.';
  if (status === 404 || status === 405) return 'The controller does not know this request. It may have been updated: reload the page and try again.';
  if (status === 413) return 'That is too large to send. If a proxy sits in front of Outpost, its upload limit may be the cause.';
  if (status === 429) return 'Too many requests. Wait a minute, then try again.';
  if (status === 502 || status === 503 || status === 504) return 'The controller is not answering behind its proxy. It may be restarting: try again in a minute.';
  if (status >= 500) return 'The controller had a problem with this request. Try again; its log (Settings → Storage and backup → Diagnostics) has the reason.';
  return `The controller gave an answer this page does not understand (HTTP ${status}). Reload the page and try again.`;
}
// failText is the words for an answer that is not ok; body is its JSON, or null.
const failText = (r, body) => (body && typeof (body.error || body.message) === 'string' && (body.error || body.message)) || httpFail(r.status);
// send is fetch with this browser's sign-in, and with plain words when there is no answer. A stopped request stays an AbortError.
async function send(path, opts = {}) {
  try { return await fetch(path, { credentials: 'same-origin', ...opts }); }
  catch (e) { if (e.name === 'AbortError') throw e; throw new Error(NO_ANSWER); }
}
async function api(path, opts = {}) {
  const at = signIns;
  const { had, ...rest } = opts; // had: { tag, body }, an earlier answer to the same question. It is returned when it still holds.
  const r = await send(path, { headers: { 'Content-Type': 'application/json', ...(had && had.tag ? { 'If-None-Match': had.tag } : {}) }, ...rest });
  noteClock(r);
  if (r.status === 304 && had) return had.body;
  // An answer whose text broke off is no answer: null would pass for one, and the page would fail on it.
  let body = null, cut = null;
  try {
    const t = await r.text();
    if (t.trim()) body = JSON.parse(t);
  } catch (e) { if (!(e instanceof SyntaxError) || /json/.test(r.headers.get('Content-Type') || '')) cut = e; }
  if (r.status === 401 && path !== '/api/login') { if (at === signIns) showLogin(); throw new Error(SIGNED_OUT); }
  if (!r.ok) throw Object.assign(new Error(failText(r, body)), { body, status: r.status });
  if (cut) throw cut.name === 'AbortError' ? cut : new Error(NO_ANSWER);
  if (had) { had.tag = body ? r.headers.get('ETag') : ''; had.body = body; }
  return body;
}
// Times in the state are the controller's. When this device's clock is off, "3m ago" is counted from the controller's now,
// which every answer carries in its Date header (whole seconds; under a minute apart counts as the same).
let clockOff = 0;
function noteClock(r) {
  const d = Date.parse(r.headers.get('Date') || ''), off = d - Date.now();
  if (d) clockOff = Math.abs(off) > 60000 ? off : 0;
}
const srvNow = () => Date.now() + clockOff;
const post = (path, body) => api(path, { method: 'POST', body: JSON.stringify(body || {}) });
// Screen readers hear a short line without the focus moving. Two lines within the same moment are read together.
let srLines = [], srTimer = 0;
function srSay(msg) {
  if (!msg) return;
  srLines.push(String(msg)); clearTimeout(srTimer); $('sr-status').textContent = '';
  srTimer = setTimeout(() => { $('sr-status').textContent = srLines.join('. '); srLines = []; }, 50);
}
// A toast stays for ms, or longer when its text takes longer to read. Error texts from the controller start in lower case;
// here they are a sentence of their own. A first word that is a name (llama.cpp, vLLM, a file) is left alone.
let toastSeq = 0; // counts the messages shown
function toast(msg, ms = 2600) {
  toastSeq++;
  msg = String(msg ?? '').replace(/^[a-z]+(?=[ ,])/, (w) => w[0].toUpperCase() + w.slice(1));
  ms = Math.max(ms, Math.min(12000, msg.length * 60));
  const t = $('toast'); t.textContent = msg; t.classList.remove('hidden'); srSay(msg);
  clearTimeout(t._h); t._h = setTimeout(() => t.classList.add('hidden'), ms);
}
// A system by the name people use: sysName('darwin', 'arm64') and sysName('darwin-arm64') are "Mac (Apple Silicon)". The
// plain case (Linux and Windows on Intel or AMD) needs no processor; short leaves it out everywhere.
function sysName(os, arch, short) {
  if (os && !arch && os.includes('-')) [os, arch] = os.split('-');
  const n = { linux: 'Linux', windows: 'Windows', darwin: short ? 'macOS' : 'Mac' }[os] || os || 'unknown';
  if (short || !arch) return n;
  if (os === 'darwin') return n + (arch === 'arm64' ? ' (Apple Silicon)' : ' (Intel)');
  return n + (arch === 'arm64' ? ' (ARM)' : '');
}
const countOf = (n, word) => `${n} ${word}${n === 1 ? '' : 's'}`;
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
function bytes(n) {
  if (!n) return '0 B';
  const u = ['B', 'KB', 'MB', 'GB', 'TB']; let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return (n >= 100 || i === 0 ? n.toFixed(0) : n.toFixed(1)) + ' ' + u[i];
}
function usd(v) { v = v || 0; return '$' + (v >= 0.1 || v === 0 ? v.toFixed(2) : v.toFixed(3)); }
function ago(t) {
  if (!t) return '';
  const s = Math.max(0, (srvNow() - new Date(t)) / 1000);
  if (s < 60) return Math.floor(s) + 's ago';
  if (s < 3600) return Math.floor(s / 60) + 'm ago';
  if (s < 86400) return Math.floor(s / 3600) + 'h ago';
  return Math.floor(s / 86400) + 'd ago';
}
function clock(t) { return new Date(t).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false }); }
function bar(pct, cls = '') {
  const p = Math.max(0, Math.min(100, pct || 0));
  return `<div class="bar"><i class="${cls || (p > 85 ? 'hot' : '')} w${Math.round(p)}"></i></div>`;
}
const label = (s) => { const t = s === 'cancelled' ? 'stopped' : String(s || '').replace(/_/g, ' '); return t.charAt(0).toUpperCase() + t.slice(1); }; // a status word in sentence case: Succeeded, Failed, Stopped
const pill = (s, text) => `<span class="pill st-${esc(s)}">${esc(text || label(s))}</span>`;
// setHTML only touches the DOM when content changed, so typing and focus survive polling.
// Replace el's HTML only when it changed. While the owner has text selected inside el the
// replacement waits (timestamps like "19s ago" change on every refresh and would clear the
// selection); it is applied as soon as the selection goes away, or at once when they press
// a button, link or field.
let selForce = 0;
document.addEventListener('pointerdown', (e) => { if (e.target.closest && e.target.closest('button, a, summary, select, textarea, input, [data-act]')) selForce = Date.now(); }, true);
document.addEventListener('keydown', () => { selForce = Date.now(); }, true);
let selNone = false; // nothing is selected, as far as the last look went; selectionchange says when to look again
function selectionIn(el) {
  // Asking the browser what is selected makes it lay the page out first. Every setHTML asks, so one redraw of a page
  // did that many times over, which was most of the wait for a page on a slow device.
  if (selNone) return false;
  const s = window.getSelection && getSelection();
  if (!s || s.isCollapsed || !s.rangeCount) { selNone = true; return false; }
  return el.contains(s.anchorNode) || el.contains(s.focusNode);
}
const selWaiting = new Set();
document.addEventListener('selectionchange', () => {
  selNone = false;
  if (!selWaiting.size) return;
  for (const el of [...selWaiting]) if (!selectionIn(el)) { selWaiting.delete(el); if (el._pend !== undefined && el._h !== el._pend) { swapHTML(el, el._pend); el._h = el._pend; } el._pend = undefined; }
});
// The Enter that picks a word while typing Japanese, Chinese or Korean must not send. Safari ends the composition
// before that key arrives, and only the old key code 229 still tells.
const composing = (e) => e.isComposing || e.keyCode === 229;
// A redraw between pressing a control and letting go replaces the control, and the browser then sends no click at
// all: on lines that change several times a second (an answer being written, a node's load) many clicks were lost.
// So what holds the pressed control waits for the click, at most a second (a native list can swallow the release).
let pressedOn = null, pressedAt = 0;
const pressWaiting = new Set();
function pressEnd() {
  pressedOn = null;
  const a = composeBox; composeBox = null;
  const box = a && a.id && a.matches(FOCUS_TEXT) && a.isConnected ? [a.value, a.selectionStart, a.selectionEnd, document.activeElement === a] : null;
  for (const el of [...pressWaiting]) { pressWaiting.delete(el); const h = el._late; el._late = undefined; if (h !== undefined && el.isConnected) setHTML(el, h); }
  const now = box && !a.isConnected && $(a.id);
  if (!now) return;
  now.value = box[0]; // what waited was made before the word was finished
  if (!box[3]) return;
  now.focus({ preventScroll: true });
  try { now.setSelectionRange(box[1], box[2]); } catch (e) { /* a kind of box without a caret to set */ }
}
// An open native list closes when its select is redrawn, and the page cannot ask whether one is open. So a select
// that was just clicked or keyed holds its panel until a choice, Esc or leaving it, or 15 seconds.
let listOn = null, listAt = 0;
const LIST_HOLD = 15000;
function listStart(el) { listOn = el; listAt = Date.now(); setTimeout(() => { if (listOn && Date.now() - listAt >= LIST_HOLD) listEnd(); }, LIST_HOLD + 50); }
function listEnd() { if (listOn) { listOn = null; setTimeout(pressEnd, 0); } }
document.addEventListener('keydown', (e) => {
  if (e.target.tagName !== 'SELECT') return;
  if ([' ', 'Enter', 'ArrowDown', 'ArrowUp', 'F4'].includes(e.key)) listStart(e.target); else if (e.key === 'Escape' || e.key === 'Tab') listEnd();
}, true);
document.addEventListener('change', listEnd, true);
const typedIn = (el) => { const a = document.activeElement; return !!a && a.matches('[data-storage-limit]') && el.contains(a); }; // a box in a panel that redraws: the panel waits, the rest of the page goes on
document.addEventListener('focusout', (e) => { if (e.target === listOn) listEnd(); else if (e.target.matches('[data-storage-limit]')) setTimeout(pressEnd, 0); }, true);
// A box drawn again while a word is being made with an input method (Japanese, Chinese, Korean) loses that word. So what
// holds the box waits until the word is done, and the box then keeps its text, the focus and the caret.
let composeOn = null, composeBox = null; // composeBox: the box a word was just finished in, until what waited for it is drawn
document.addEventListener('compositionstart', (e) => { composeOn = e.target; }, true);
document.addEventListener('compositionend', (e) => {
  composeOn = null; composeBox = e.target;
  // When a click elsewhere ended the word, the pressed button must still be there when it is let go: that draws it then.
  setTimeout(() => { if (!composeOn && !(pressedOn && Date.now() - pressedAt < 1000)) pressEnd(); }, 0);
}, true);
const pressHolds = (el) => typedIn(el) || (!!composeOn && el.contains(composeOn)) || (!!pressedOn && Date.now() - pressedAt < 1000 && el.contains(pressedOn)) || (!!listOn && Date.now() - listAt < LIST_HOLD && el.contains(listOn));
document.addEventListener('pointerdown', (e) => {
  if (e.button === 0 && e.target.tagName === 'SELECT') listStart(e.target); else listEnd();
  pressedOn = e.button === 0 && e.target.closest ? e.target.closest('button, a, summary, label, [data-act], [role=button]') : null;
  pressedAt = Date.now();
  if (pressedOn) setTimeout(() => { if (Date.now() - pressedAt >= 1000) pressEnd(); }, 1050);
}, true);
document.addEventListener('click', () => { pressedOn = null; setTimeout(pressEnd, 0); }, true); // its own handlers may redraw
document.addEventListener('pointerup', () => setTimeout(pressEnd, 80), true);
document.addEventListener('pointercancel', pressEnd, true);
function setHTML(el, html, parts) { // parts: the same HTML in pieces, for a long list of which little changes (drawParts)
  if (typeof el === 'string') el = $(el);
  if (el._h === html) { el._pend = el._late = undefined; return; }
  if (pressHolds(el)) { el._late = html; pressWaiting.add(el); return; }
  el._late = undefined;
  if (Date.now() - selForce > 1500 && selectionIn(el)) { el._pend = html; selWaiting.add(el); return; }
  swapHTML(el, html, parts); el._h = html; el._pend = undefined; selWaiting.delete(el);
}
// drawParts puts a list in el and draws again only the pieces that are different from the last time. A chat of a hundred
// answers was drawn whole each time a message was sent or an answer ended, a third of a second on a slow laptop.
function drawParts(el, parts) {
  let was = el._parts || [];
  const there = was.flatMap((p) => p.nodes);
  if (!there.length || there.length !== el.childNodes.length || there.some((n, i) => n !== el.childNodes[i])) { el.textContent = ''; was = []; } // drawn by something else
  let a = 0, b = 0;
  const least = Math.min(was.length, parts.length);
  while (a < least && was[a].h === parts[a]) a++;
  while (b < least - a && was[was.length - 1 - b].h === parts[parts.length - 1 - b]) b++;
  const shift = was.length - parts.length, same = !shift; // the ones after the change have moved by this much
  const kept = new Set();
  const now = parts.map((h, i) => {
    const p = i < a ? was[i] : i >= parts.length - b ? was[i + shift] : same && was[i].h === h ? was[i] : null;
    if (p) { kept.add(p); return p; }
    const t = document.createElement('template'); t.innerHTML = h;
    return { h, nodes: [...t.content.childNodes] };
  });
  was.forEach((p) => { if (!kept.has(p)) p.nodes.forEach((n) => n.remove()); });
  let next = null;
  for (let i = now.length - 1; i >= 0; i--) {
    for (let k = now[i].nodes.length - 1; k >= 0; k--) {
      const n = now[i].nodes[k];
      if (n.parentNode !== el || n.nextSibling !== next) el.insertBefore(n, next);
      next = n;
    }
  }
  el._parts = now;
}
// Redraws keep what the user was doing in a table: its sideways scroll and any menu or list opened in it
// (a details with data-keep). Polling redraws a table whenever a row changes, such as a download's progress.
// The control that had the keyboard focus gets it back too, or a list that redraws every few seconds (the nodes'
// load bars) would send a keyboard user back to the top of the page each time. Text boxes are left out: what was
// typed in one is the caller's to keep, and callers already leave a box alone while it has the focus.
const FOCUS_TEXT = 'textarea, input:not([type=checkbox]):not([type=radio]):not([type=range]):not([type=button])';
function focusKey(e, root) {
  const own = [e.tagName, ...['id', 'href', 'name', 'value'].map((a) => e.getAttribute(a) || ''), JSON.stringify(e.dataset)];
  const up = (p) => (!p || p === root ? '' : Object.keys(p.dataset).length ? JSON.stringify(p.dataset) : up(p.parentElement));
  return own.join('|') + '^' + up(e.parentElement);
}
function focusMark(root) {
  const a = document.activeElement;
  if (!a || a === root || !root.contains(a) || a.matches(FOCUS_TEXT)) return null;
  const key = focusKey(a, root);
  return { key, tag: a.tagName, n: [...root.querySelectorAll(a.tagName)].filter((x) => focusKey(x, root) === key).indexOf(a) };
}
function focusFind(root, m) { // the control that stands where the marked one stood
  const same = m ? [...root.querySelectorAll(m.tag)].filter((x) => focusKey(x, root) === m.key) : [];
  return same[m && m.n] || same[0] || null;
}
function focusBack(root, m) {
  if (!m || (document.activeElement && document.activeElement !== document.body)) return;
  const x = focusFind(root, m);
  if (x) x.focus({ preventScroll: true });
}
function swapHTML(el, html, parts) {
  const mark = focusMark(el);
  const wraps = el.querySelectorAll('.table-wrap'), scroll = [...wraps].map((w) => w.scrollLeft);
  const open = [...el.querySelectorAll('details[open][data-keep]')].map((d) => d.dataset.keep);
  if (parts) drawParts(el, parts); else { el.innerHTML = html; el._parts = null; }
  initColResize(el);
  if (scroll.some((x) => x)) el.querySelectorAll('.table-wrap').forEach((w, i) => { if (scroll[i]) w.scrollLeft = scroll[i]; });
  if (open.length) el.querySelectorAll('details[data-keep]').forEach((d) => { if (open.includes(d.dataset.keep)) d.open = true; });
  focusBack(el, mark);
  if (el._after) el._after(); // what a caller sets on the new elements, also when the drawing was held back until now
}
// Resizable columns: a table with data-resize="<name>" gets a grip on each header's right edge. Widths are kept per
// browser (localStorage outpost.cols.<name>); double-click a grip to go back to automatic widths.
function colWidthsKey(t) { return 'outpost.cols.' + t.dataset.resize; }
function applyColWidths(t) {
  let w = null; try { w = JSON.parse(localStorage.getItem(colWidthsKey(t)) || 'null'); } catch (e) { w = null; }
  const ths = [...t.querySelectorAll('thead th')];
  if (!Array.isArray(w) || w.length !== ths.length) { t.style.tableLayout = t.style.width = ''; ths.forEach((th) => { th.style.width = ''; }); return; }
  ths.forEach((th, i) => { th.style.width = w[i] + 'px'; });
  t.style.tableLayout = 'fixed'; t.style.width = w.reduce((a, b) => a + b, 0) + 'px';
}
function initColResize(root) {
  root.querySelectorAll('table[data-resize]').forEach((t) => {
    t.querySelectorAll('thead th').forEach((th, i, all) => {
      if (i === all.length - 1 || th.querySelector('.col-grip')) return;
      const g = document.createElement('span'); g.className = 'col-grip'; g.title = 'Drag to resize. Double-click for automatic widths.';
      g.setAttribute('aria-hidden', 'true'); th.appendChild(g);
    });
    applyColWidths(t);
  });
}
document.addEventListener('pointerdown', (e) => {
  const g = e.target.closest && e.target.closest('.col-grip'); if (!g) return;
  e.preventDefault();
  const t = g.closest('table'), ths = [...t.querySelectorAll('thead th')], i = ths.indexOf(g.parentElement);
  const w = ths.map((th) => th.getBoundingClientRect().width), x0 = e.clientX, w0 = w[i];
  const set = () => { try { localStorage.setItem(colWidthsKey(t), JSON.stringify(w.map(Math.round))); } catch (err) { /* private mode: widths last until the next redraw */ } applyColWidths(t); };
  const move = (ev) => { w[i] = Math.max(48, w0 + ev.clientX - x0); set(); };
  const up = () => { removeEventListener('pointermove', move); removeEventListener('pointerup', up); document.body.classList.remove('col-resizing'); };
  document.body.classList.add('col-resizing');
  addEventListener('pointermove', move); addEventListener('pointerup', up);
});
document.addEventListener('dblclick', (e) => {
  const g = e.target.closest && e.target.closest('.col-grip'); if (!g) return;
  const t = g.closest('table'); try { localStorage.removeItem(colWidthsKey(t)); } catch (err) { /* nothing kept */ }
  applyColWidths(t);
});
// A menu in a table that scrolls sideways: placed with position: fixed under its button, so it is not clipped and
// the table keeps its scroll. Scrolling anything else closes it, because a fixed menu would no longer sit under the button.
function placeTableMenu(d) {
  const wrap = d.closest('.table-wrap'), list = d.querySelector(':scope > .menu-list, :scope > .holders-list, :scope > .rate-list');
  if (!wrap || !list) return;
  wrap.classList.toggle('hscroll', wrap.scrollWidth > wrap.clientWidth + 1);
  if (!wrap.classList.contains('hscroll')) { list.style.top = list.style.left = list.style.right = ''; return; }
  const r = d.querySelector('summary').getBoundingClientRect();
  list.style.right = 'auto';
  list.style.left = Math.max(8, Math.min(list.classList.contains('rate-list') ? r.left : r.right - list.offsetWidth, innerWidth - list.offsetWidth - 8)) + 'px';
  const below = r.bottom + 4, h = list.offsetHeight;
  list.style.top = (below + h > innerHeight - 8 && r.top - h - 4 > 8 ? r.top - h - 4 : below) + 'px';
}
// A rating's list is wide and opens under its mark: one that would pass the right edge of the window moves left.
function keepInWindow(d) {
  const list = d.querySelector(':scope > .rate-list');
  if (!list || d.closest('.table-wrap.hscroll')) return;
  list.style.left = '';
  const r = list.getBoundingClientRect(), over = r.right - (document.documentElement.clientWidth - 8);
  if (over > 0) list.style.left = `${list.offsetLeft - Math.min(over, Math.max(0, r.left - 8))}px`;
}
document.addEventListener('toggle', (e) => {
  const d = e.target;
  if (!d.open || !d.closest) return;
  if (d.closest('.table-wrap')) placeTableMenu(d);
  if (d.classList.contains('rate-pop')) keepInWindow(d);
}, true);
document.addEventListener('scroll', (e) => {
  document.querySelectorAll('.table-wrap.hscroll details[open]').forEach((d) => { if (!(e.target instanceof Node) || !d.contains(e.target)) d.open = false; });
}, true);
addEventListener('resize', () => document.querySelectorAll('.table-wrap.hscroll details[open]').forEach((d) => { d.open = false; }));
const nodeName = (n) => n.name || (n.hello && n.hello.hostname) || n.id;
const nodeById = (id) => state && state.nodes.find((n) => n.id === id);

// ---------- auth + routing ----------
// signIns counts how often the app was shown. What was asked before a sign-in may be answered after it: that late "not
// signed in" must not put the sign-in page back over the app.
let signIns = 0;
let loginFor = null; // null while the app is on screen, else the sign-in page is: '' or the token of an invite link
function showLogin() {
  const inv = location.hash.match(/^#\/invite\/(\w+)/), what = inv ? inv[1] : '';
  if (loginFor === what) return; // it is there: a late poll of the page under it must not move the focus out of the box being typed in
  loginFor = what;
  clearInterval(stateTimer); stateTimer = null; stopStateStream();
  // An open dialog, preview or the setup wizard sits outside #app. style.css hides them with this class instead of closing
  // them, so the same person finds what they typed there when they sign in again.
  $('app').classList.add('hidden'); document.body.classList.add('signed-out'); document.title = pageTitle('');
  if (inv) { showInvite(what); return; }
  loginDraw(signIns, true);
}
// Before any password exists the same page offers first-run setup instead of sign-in.
function loginDraw(at, focus) {
  fetch('/api/setup', { credentials: 'same-origin' }).then((r) => r.json()).catch(() => null).then((st) => {
    if (at !== signIns || loginFor !== '') return;
    if (!st || typeof st.needed !== 'boolean') { // no answer: whether a name is asked for is not known, so the page stays as it was and asks again
      if (focus) { $('invite').classList.add('hidden'); if ($('setup').classList.contains('hidden')) $('login').classList.remove('hidden'); $('pw').focus(); }
      setTimeout(() => loginDraw(at, false), 3000); return;
    }
    $('login-name-row').classList.toggle('hidden', !st.multi); // the name is asked only once there is more than one user
    $('invite').classList.add('hidden');
    $('setup').classList.toggle('hidden', !st.needed); $('login').classList.toggle('hidden', !!st.needed);
    $('setup-blocked').classList.toggle('hidden', st.allowed !== false);
    if (focus || st.needed) $(st.needed ? 'su-new' : 'pw').focus();
  });
}
// signedIn runs after a sign-in on this page. When the page still holds what another person had open, it is loaded again
// before anything of it can be seen; the same person goes on where they were.
async function signedIn() {
  let now = null;
  for (let i = 0; i < 4 && !now; i++) { // a short failure must not cost the same person what is typed in an open dialog
    if (i) await new Promise((r) => setTimeout(r, 1000));
    try { now = await api('/api/me'); } catch (e) { if (!me.id) break; }
  }
  if (me.id && !now) { Guard.off(); location.reload(); return; } // an empty page finds out; drafts are kept per person
  if (me.id && now.id !== me.id) { tabLeave(now.id); return; }
  if (now) tabOwner(now.id);
  showApp();
}
function outerSignedIn() { if (loginFor === '') signedIn(); } // the page around this one has signed in
function showApp(first) { // first: the state, when it was just read
  signIns++; BoxKeep.on(); loginFor = null; document.body.classList.remove('signed-out');
  if (/^#\/invite\//.test(location.hash)) history.replaceState(null, '', '#/');
  loadMe();
  $('login').classList.add('hidden'); $('setup').classList.add('hidden'); $('invite').classList.add('hidden'); $('app').classList.remove('hidden'); route();
  refresh(first); startStateStream();
  if (openJobId) { clearTimeout(jobTimer); pollJob(); } // a dialog left open under the sign-in page goes on
  if (!$('modal-check').classList.contains('hidden')) { pollCheck(); pollLinks(); }
  if (cmpId && !$('modal-compare').classList.contains('hidden')) { $('cmp-err').classList.add('hidden'); cmpPoll(); }
  for (const f of document.querySelectorAll('iframe:not([sandbox])')) try { if (f.contentWindow.outerSignedIn) f.contentWindow.outerSignedIn(); } catch (e) { /* another origin */ } // a thread in the pane
  if (typeof wizMaybe === 'function') wizMaybe(); // the first-run setup wizard, once (wizard.js)
}
// The controller pushes state over one stream (state_stream.go); polling every 2 s
// is the fallback when the stream does not work (a buffering proxy, an old controller).
// A page whose stream worked before, or only failed because the controller was away, opens it again once the controller
// answers: at once the first time, then after 1, 2, 4... up to 10 minutes. Polling goes on until the stream has sent
// something. Where a stream opens but nothing ever came through, polling is what works, and it stays.
let stateES = null, stateFails = 0, statePushed = 0, stateHeard = 0;
let stateWorked = false, stateAgain = false, stateNext = 0, stateGap = 0; // stateWorked: a stream of this page has sent something
function startStateStream() {
  if (stateES || stateTimer) return;
  if (!window.EventSource) { stateTimer = setInterval(statePoll, 2000); return; }
  stateOpen(); tabShown();
}
function statePolling(again) { // again: a stream may work later
  if (stateES) { stateES.close(); stateES = null; }
  stateAgain = again;
  if (!stateTimer) stateTimer = setInterval(statePoll, 2000);
}
function stateRetry() { // the controller has just answered a poll
  if (!stateTimer || stateES || !stateAgain || Date.now() < stateNext) return;
  stateGap = Math.min(stateGap * 2 || 60000, 600000); stateNext = Date.now() + stateGap;
  statePushed = 0; stateFails = 2; // one error ends this try
  stateOpen();
}
function stateOpen() {
  stateHeard = Date.now();
  stateBase = null;
  const es = stateES = new EventSource('/api/state/events?patch=1' + (tabQuiet ? '&quiet=1' : ''));
  // A stream that opened but stays silent (buffered by a proxy) also falls back.
  setTimeout(() => { if (stateES === es && !statePushed) statePolling(stateWorked); }, 8000);
  stateES.addEventListener('ping', () => { stateHeard = Date.now(); });
  stateES.addEventListener('state', (e) => {
    stateFails = 0; statePushed = stateHeard = Date.now(); stateSilent = 0; $('offline-banner').classList.add('hidden');
    stateWorked = true; stateGap = 0; clearInterval(stateTimer); stateTimer = null;
    let d; try { d = JSON.parse(e.data); } catch (x) { d = {}; }
    stateBase = d.state || statePatch(stateBase, d.patch);
    if (!stateBase) { stateES.close(); stateOpen(); return; } // a change to something this page does not have: start over
    applyPushed({ ...d, state: stateBase });
  });
  stateES.onerror = () => {
    if (es.readyState !== 2 && ++stateFails < 3) return; // EventSource retries on its own first, but not after an HTTP error
    statePolling(true);
  };
}
// A cut network ends nothing: the stream only goes quiet, for many minutes. It says something at least every 20 s, so
// after 30 s a new one is opened, and again until one answers; the page says that what it shows is old.
let stateSilent = 0; // streams opened in vain
setInterval(() => {
  if (!stateES || !statePushed || Date.now() - stateHeard < 30000) return;
  if (stateSilent++) $('offline-banner').classList.remove('hidden');
  stateES.close(); stateOpen(); stateHeard += Math.min(stateSilent * 10000, 60000) - 30000; // the next one has 10 s to answer, then 20, 30...
}, 2000);
// What the stream last said, kept apart from "state", which refresh() replaces at any time. After the first payload the
// stream sends only what changed: whole parts of the state by name, and of the nodes only the records that are different.
let stateBase = null;
function statePatch(base, patch) {
  if (!base || !patch) return null;
  const { nodes, node_ids, ...parts } = patch, out = { ...base, ...parts };
  if (nodes || node_ids) {
    const by = new Map(base.nodes.map((n) => [n.id, n]));
    (nodes || []).forEach((n) => by.set(n.id, n));
    out.nodes = (node_ids || base.nodes.map((n) => n.id)).map((id) => by.get(id));
    if (out.nodes.includes(undefined)) return null;
  }
  return out;
}
// In a tab in the background nobody is looking: after a few seconds there it asks for a slower stream (state_stream.go),
// draws nothing and leaves its own polls. Back in front it draws what it has and gets everything as it is now at once.
let tabQuiet = false, tabTimer = 0, pollSkip = 0;
const tabWaits = new Set();
function tabShown() {
  clearTimeout(tabTimer);
  if (document.hidden) { tabTimer = setTimeout(() => tabSetQuiet(true), 5000); return; }
  tabSetQuiet(false);
}
function tabSetQuiet(on) {
  if (tabQuiet === on) return;
  tabQuiet = on;
  if (stateES) { stateES.close(); stateOpen(); } else if (!on && stateTimer) refresh();
  if (on) return;
  if (state && (stateES || stateTimer)) renderAll(); // not over the sign-in page
  const waits = [...tabWaits]; tabWaits.clear(); waits.forEach((f) => f());
}
document.addEventListener('visibilitychange', tabShown);
window.addEventListener('pageshow', tabShown); window.addEventListener('focus', tabShown); // should a browser leave that one out
function statePoll() { if (!tabQuiet || ++pollSkip % 5 === 0) refresh(); }
// pollLater is setTimeout for asking again for something that is only drawn here: in the background it waits for the tab to come back.
function pollLater(f, ms) { return setTimeout(() => { if (tabQuiet) tabWaits.add(f); else f(); }, ms); }
function stopStateStream() { if (stateES) { stateES.close(); stateES = null; } statePushed = 0; stateFails = 0; }
$('login-form').onsubmit = async (e) => {
  e.preventDefault(); $('login-err').classList.add('hidden');
  try { await post('/api/login', { name: $('login-name').value, password: $('pw').value }); $('pw').value = ''; await signedIn(); }
  catch (err) { $('login-err').textContent = err.message; $('login-err').classList.remove('hidden'); }
};
$('setup-form').onsubmit = async (e) => {
  e.preventDefault(); const err = $('setup-err'); err.classList.add('hidden');
  if ($('su-new').value !== $('su-new2').value) { err.textContent = 'The passwords do not match.'; err.classList.remove('hidden'); return; }
  try { await post('/api/setup', { password: $('su-new').value }); $('su-new').value = $('su-new2').value = ''; await signedIn(); }
  catch (x) { err.textContent = x.message; err.classList.remove('hidden'); }
};
// The signed-in user: shown in the sidebar, and admin-only links appear only for admins.
let me = { name: '', role: 'admin' };
// The instance name and accent (Settings → Name and colour): the name replaces "Outpost" in the sidebar, the top bar
// and the tab title; the accent is a preset id that style.css maps to colours. Blank keeps the defaults.
let brandName = '';
function applyBrand(b) {
  b = b || {}; brandName = b.name || '';
  document.querySelectorAll('.brand').forEach((e) => { e.textContent = brandName || 'Outpost'; });
  if (b.accent) document.documentElement.setAttribute('data-accent', b.accent); else document.documentElement.removeAttribute('data-accent');
  if (typeof pageTitle === 'function' && window.curPageTitle !== undefined) document.title = pageTitle(window.curPageTitle);
}
// "Chat · Home lab" when a name is set; the plain "Outpost · Chat" otherwise. An empty page gives just the name.
function pageTitle(page) {
  window.curPageTitle = page;
  if (brandName) return page ? page + ' · ' + brandName : brandName;
  return page ? 'Outpost · ' + page : 'Outpost';
}
async function loadMe() {
  let now;
  try { now = await api('/api/me'); } catch (e) { return; }
  if (me.id && now.id !== me.id) { tabLeave(now.id); return; } // the sign-in of this browser changed to somebody else's
  me = now;
  tabUser(me.id);
  applyBrand(me.brand);
  // The Run code switch of a chat not started yet shows the person's default, which arrives with this answer.
  try { if (typeof chatButtons === 'function' && chatVisible() && !chatCur) chatButtons(); } catch (e) { /* the chat page is not drawn yet */ }
  $('nav-users').classList.toggle('hidden', me.role !== 'admin');
  renderAccount();
  if (page === 'settings' && me.role === 'admin') { cnLoadAdmin(); ssLoad(); haLoad(); } // opened at Settings: only now is it known that these lists may be asked for
  document.body.classList.toggle('is-user', me.role !== 'admin');
  if (me.role !== 'admin') { const a = document.querySelector('#set-nav a.active[data-admin]'); if (a) document.querySelector('#set-nav a:not([data-admin])').click(); }
}
// An invite link (#/invite/<token>) lets a new user choose their own password.
let inviteTok = '';
async function showInvite(tok) {
  inviteTok = tok; $('invite-form').classList.remove('hidden'); $('invite-err').classList.add('hidden'); // a bad link opened before this one hid the form
  $('login').classList.add('hidden'); $('setup').classList.add('hidden'); $('invite').classList.remove('hidden');
  try { const r = await api('/api/invite/' + tok); if (tok !== inviteTok) return; $('invite-hello').textContent = `Hello ${r.name}. Choose a password to finish setting up your account.`; $('iv-new').focus(); }
  catch (e) { if (tok !== inviteTok) return; $('invite-hello').textContent = e.message.replace(/^[a-z]/, (x) => x.toUpperCase()).replace(/[^.!?]$/, '$&.'); $('invite-form').classList.add('hidden'); }
}
$('invite-form').onsubmit = async (e) => {
  e.preventDefault(); const err = $('invite-err'); err.classList.add('hidden');
  if ($('iv-new').value !== $('iv-new2').value) { err.textContent = 'The passwords do not match.'; err.classList.remove('hidden'); return; }
  try { await post('/api/invite/' + inviteTok, { password: $('iv-new').value }); $('iv-new').value = $('iv-new2').value = ''; history.replaceState(null, '', '#/'); await signedIn(); }
  catch (x) { err.textContent = x.message; err.classList.remove('hidden'); }
};
window.addEventListener('hashchange', () => { if (/^#\/invite\//.test(location.hash) && $('app').classList.contains('hidden')) showLogin(); });
$('btn-logout').onclick = async () => {
  try { await post('/api/logout'); }
  catch (e) { if (e.message !== SIGNED_OUT) { toast('You are still signed in. ' + e.message, 6000); return; } }
  tabLeave();
};

// Browsers (Android Firefox, notably) remember a page's icon against the URL it
// was loaded with. This app changes route with the hash and never reloads, so the
// icon would only be stored for the first URL. Re-adding the icon links on every
// route change makes the browser record them for the current page too.
let iconGen = 0;
function refreshIcons() {
  // A clone with the same href is ignored (the browser sees no change), so each
  // route gets a distinct query string; the file server ignores it.
  iconGen++;
  document.querySelectorAll('link[rel="icon"], link[rel="apple-touch-icon"]').forEach((l) => {
    const c = l.cloneNode();
    c.setAttribute('href', l.getAttribute('href').split('?')[0] + '?r=' + iconGen);
    l.replaceWith(c);
  });
}
const PAGES = ['image', 'cad', 'task', 'chat', 'scheduled', 'projects', 'project', 'stash', 'skills', 'nodes', 'models', 'spending', 'settings', 'users'];
let page = 'chat', pageArg = null;
// EMBED: this page is a project thread shown in a frame in the project page's side pane (project.js pjFrame).
// It shows only that conversation; any other address it would open goes to the page around it.
const EMBED = (() => { try { return window.top !== window && new URLSearchParams(location.search).has('embed'); } catch (e) { return false; } })();
const EMBED_PARENT = EMBED ? new URLSearchParams(location.search).get('parent') || '' : ''; // a new thread's project chat
document.documentElement.classList.toggle('embed', EMBED);
let embedHash = location.hash;
const embedTell = (msg) => { try { window.parent.postMessage(Object.assign({ outpost: true }, msg), location.origin); } catch (e) { /* the frame was closed */ } };
// Esc typed inside a pane frame never reaches the page around it (the message box takes the focus when the thread
// loads), so tell the parent, unless the Esc closed something in the thread (those handlers are on document, so they
// run first and prevent the default); it goes back to the Threads list, as for an Esc typed outside the frame.
if (EMBED) window.addEventListener('keydown', (e) => {
  if (e.key === 'Escape' && !composing(e) && !e.defaultPrevented && !document.querySelector('.overlay:not(.hidden), .menu[open], .ctx-menu:not(.hidden)')) embedTell({ esc: true });
});
if (EMBED) document.addEventListener('click', (e) => { // a link out of the thread opens in the page around it
  const a = e.target.closest && e.target.closest('a[href^="#/"]');
  if (!a || a.target === '_blank' || e.metaKey || e.ctrlKey || e.shiftKey || /^#\/projects\/[\w-]+\/chats\/[\w-]+/.test(a.getAttribute('href'))) return;
  e.preventDefault(); e.stopPropagation(); embedTell({ go: a.getAttribute('href') });
}, true);
// paneTask is a task shown inside the project's Threads pane (#/projects/<id>/tasks/<task>,
// wide screens only). The task view code asks onTask() and curTask() instead of page/pageArg.
let paneTask = null;
// paneChat is the conversation chosen in the address of a project page (#/projects/<id>/chats/<chat>; 'new' is an empty one).
let paneChat = null;
// paneChatSide is a thread shown in the Threads pane (#/projects/<id>/pane/<chat>, wide screens only; 'new' is a new one): it is shown in a frame (project.js pjFrame) and the main view keeps the project chat.
let paneChatSide = null;
// paneRes is the research shown in the right pane: a plain chat's (#/chat/<chat>/research or .../research/<message>; 'latest' when no message is named) or the project chat's (#/projects/<id>/research[/<message>]), wide screens only.
let paneRes = null;
// A plain chat shows its task in a pane beside it too (#/chat/<chat>/tasks/<task>).
const onTask = () => page === 'task' || ((page === 'project' || page === 'chat') && !!paneTask);
const curTask = () => (page === 'task' ? pageArg : page === 'project' || page === 'chat' ? paneTask : null);
// taskToProject sends #/tasks/<id> to the task's project page (its own page when it has none); the address is replaced, so Back works.
async function taskToProject(id) {
  let t = taskById(id);
  if (!t) { try { t = await api('/api/tasks/' + encodeURIComponent(id)); } catch (e) { t = null; } }
  if (!/^#\/tasks\//.test(location.hash)) return; // the person moved on meanwhile
  location.replace(t && t.chat_id && !t.project_id ? `#/chat/${t.chat_id}/tasks/${id}` : t && t.project_id ? `#/projects/${t.project_id}/tasks/${id}` : `#/tasks/${id}/full`); // a task a plain chat started opens beside that chat
}
function route() {
  if (EMBED && !/^#\/projects\/[\w-]+\/chats\/[\w-]+/.test(location.hash)) { const h = location.hash; history.replaceState(null, '', embedHash); embedTell({ go: h }); return; } // the page around it opens other places
  if (EMBED) embedHash = location.hash;
  tmDraft.flush();
  const m = location.hash.match(/^#\/(\w+)(?:\/([\w-]+))?/) || [];
  if (m[1] === 'new') { location.replace('#/chat'); setTimeout(() => openTaskForm({ project: m[2] || '' }), 0); return; } // the New task page is gone: Task mode in Chat (#/new/<project> opens it in that project)
  if (m[1] === 'inbox' || (m[1] === 'projects' && m[2] === 'inbox')) { location.replace('#/chat'); return; } // the Inbox is gone: Chat and Projects remain
  if (m[1] === 'stash') history.replaceState(null, '', '#/artifacts' + (m[2] ? '/' + m[2] : '')); // the old name of Artifacts: links made before the change keep working
  if (m[1] === 'artifacts') m[1] = 'stash'; // the page's name inside the code, as in its routes and saved data
  if (m[1] === 'updates') { updPanel = true; history.replaceState(null, '', '#/nodes'); m[1] = 'nodes'; } // the Updates tab moved into Nodes
  // #/tasks/<id> is a task in its project's page (#/projects/<project>/tasks/<id>); #/tasks/<id>/full keeps the task's own page
  if (m[1] === 'tasks' && m[2] && !/^#\/tasks\/[\w-]+\/full/.test(location.hash) && matchMedia('(min-width: 900px)').matches) { taskToProject(m[2]); return; }
  const from = page === 'project' ? pageArg : page === 'task' && taskDetail && taskDetail.id === pageArg ? taskDetail.project_id || '' : null; // where a New task opened from here should file its task
  page = m[1] === 'tasks' && m[2] ? 'task' : m[1] === 'projects' && m[2] ? 'project' : m[1] === 'project' ? 'projects' : PAGES.includes(m[1]) ? m[1] : 'chat'; // the root address (and any unknown one) opens Chat
  pageArg = page === 'task' || page === 'chat' || page === 'project' || page === 'stash' || page === 'skills' ? m[2] || null : null;
  const pm = page === 'project' && location.hash.match(/^#\/projects\/[\w-]+\/tasks\/([\w-]+)/);
  if (pm && !matchMedia('(min-width: 900px)').matches) { location.replace('#/tasks/' + pm[1] + '/full'); return; } // too narrow for a pane: the task's own page
  const cm = page === 'chat' && location.hash.match(/^#\/chat\/[\w-]+\/tasks\/([\w-]+)/);
  if (cm && !matchMedia('(min-width: 900px)').matches) { location.replace('#/tasks/' + cm[1] + '/full'); return; }
  const rm = page === 'chat' && location.hash.match(/^#\/chat\/[\w-]+\/research(?:\/([\w-]+))?/);
  if (rm && !matchMedia('(min-width: 900px)').matches) { location.replace('#/chat/' + pageArg); return; } // too narrow for a pane: the research stays in the chat
  const prm = page === 'project' && location.hash.match(/^#\/projects\/[\w-]+\/research(?:\/([\w-]+))?/); // research of the project chat, in the project's pane
  if (prm && !matchMedia('(min-width: 900px)').matches) { location.replace('#/projects/' + pageArg); return; }
  paneRes = rm ? rm[1] || 'latest' : prm ? prm[1] || 'latest' : null;
  paneTask = pm ? pm[1] : cm ? cm[1] : null;
  const pc = page === 'project' && location.hash.match(/^#\/projects\/[\w-]+\/chats\/([\w-]+)/);
  const ps = page === 'project' && location.hash.match(/^#\/projects\/[\w-]+\/pane\/([\w-]+)/);
  if (ps && !matchMedia('(min-width: 900px)').matches) { location.replace(`#/projects/${pageArg}/chats/${ps[1]}`); return; } // too narrow for a pane: the conversation in the main view
  paneChatSide = ps ? ps[1] : null;
  paneChat = pc ? pc[1] : null;
  document.querySelectorAll('[data-page]').forEach((el) => el.classList.toggle('hidden', el.dataset.page !== page));
  // A link in the page that just went away had the focus: put it at the start of the new one. Safari's Tab key stops
  // working altogether when the focused element is hidden.
  if (document.activeElement && document.activeElement.closest('[data-page].hidden')) focusContent();
  if (typeof pjPlaceTask === 'function') pjPlaceTask();
  if (typeof pjPlaceChat === 'function') pjPlaceChat();
  document.querySelectorAll('.side-nav a, .side-projects').forEach((a) => {
    const on = a.dataset.tab === (page === 'project' ? 'projects' : page);
    a.classList.toggle('active', on); if (on) a.setAttribute('aria-current', 'page'); else a.removeAttribute('aria-current');
  });
  document.querySelector('.page-plain').classList.toggle('hidden', !['scheduled', 'projects', 'stash', 'skills', 'nodes', 'models', 'spending', 'settings', 'users'].includes(page));
  document.title = pageTitle(page === 'task' ? '' : ({ new: 'New task', image: 'New image', cad: 'New 3D model', spending: 'Usage', stash: 'Artifacts' }[page] || page[0].toUpperCase() + page.slice(1)));
  refreshIcons();
  clampHints();
  document.body.classList.toggle('on-task', page === 'task' || page === 'project' || (page === 'chat' && !!paneTask));
  closeSide();
  clearTimeout(taskTimer);
  liveClose();
  if (onTask()) { taskDetail = null; threadReset(); tmDraft.restore('task:' + curTask()); autoGrow($('tm-text')); liveOpen(curTask()); pollTask(); }
  nodeSettingsRoute(); // #/nodes/<id>/settings opens a node's All settings window (nodesettings.js); any other address closes it
  if (page === 'settings') loadSettings();
  if (page === 'spending') loadSpending();
  if (page === 'users') loadUsers();
  if (page === 'chat' && !(chatCur && chatWant === pageArg && !chatProject && pageArg)) chatOpen(pageArg); // moving between a chat's tasks does not reload the chat
  else if (page === 'chat') chatStream(chatCur.id); // but liveClose above ended its live stream
  if (page === 'stash') stashRoute();
  if (page === 'skills') skillsRoute();
  if (page === 'project') projectRoute();
  if (typeof imgRoute === 'function') imgRoute(page);
  if (typeof cadRoute === 'function') cadRoute(page);
  renderSideTasks();
  renderSidePins(); // the pinned project now open is marked at once, not after the next answer from the controller
  if (state) refresh();
}
Guard.stamp();
window.addEventListener('hashchange', Guard.onHashChange);

// Sidebar on small screens
// The open drawer has its own history entry (same address, side: 1 in history.state, next to the guard's oi), so a
// phone's Back button or swipe closes the drawer instead of leaving the page. Closing it any other way takes that
// entry back off; picking a page in it leaves the entry behind the new page, and Back skips it on the way back.
function sideIsOpen() { return $('side').classList.contains('open'); }
// The closed drawer is only moved off the screen, so it is made inert: Tab and screen readers skip it.
const sideNarrow = matchMedia('(max-width: 860px)');
function sideInert() { $('side').inert = sideNarrow.matches && !sideIsOpen(); }
sideNarrow.addEventListener('change', sideInert);
function openSide() {
  $('side').classList.add('open'); $('scrim').classList.remove('hidden'); $('side-open').setAttribute('aria-expanded', 'true'); sideInert();
  if (!(history.state && history.state.side)) history.pushState(Object.assign({}, history.state, { side: 1 }), '');
}
function closeSide(fromBack) {
  const was = sideIsOpen();
  $('side').classList.remove('open'); $('scrim').classList.add('hidden'); $('side-open').setAttribute('aria-expanded', 'false'); sideInert();
  if (was && fromBack !== true && history.state && history.state.side) history.back();
}
// Which way a Back or Forward press went: the guard's index of the entry that was shown before it.
let sideStep = 0;
let sideFromOi = (history.state && history.state.oi) || 0;
window.addEventListener('hashchange', () => { const s = history.state; if (s && typeof s.oi === 'number') sideFromOi = s.oi; });
window.addEventListener('popstate', (e) => {
  const st = e.state || {};
  const back = typeof st.oi !== 'number' || st.oi < sideFromOi;
  if (typeof st.oi === 'number') sideFromOi = st.oi;
  if (sideIsOpen() && !st.side) { closeSide(true); return; } // Back with the drawer open
  // Back from a page that was picked in the drawer lands on the drawer's entry: step over it once the guard has run.
  // Forward steps over it the other way; with nothing in front of it, it goes back as well.
  const onSide = () => history.state && history.state.side && !sideIsOpen() && $('modal-leave').classList.contains('hidden');
  clearTimeout(sideStep); // a step still waiting from the press before would go one page too far
  if (st.side && !sideIsOpen()) sideStep = setTimeout(() => {
    if (!onSide()) return;
    if (back) { history.back(); return; }
    history.forward(); sideStep = setTimeout(() => { if (onSide()) history.back(); }, 150);
  }, 50);
});
if (history.state && history.state.side) { const st = Object.assign({}, history.state); delete st.side; history.replaceState(st, ''); } // a reload with the drawer open
$('side-open').onclick = openSide; $('task-menu').onclick = openSide; $('side-close').onclick = () => closeSide(); $('scrim').onclick = () => closeSide();
// Esc closes the phone drawer too, unless a menu or dialog is open on top of it (that one closes first).
window.addEventListener('keydown', (e) => {
  if (e.key !== 'Escape' || e.defaultPrevented || !$('side').classList.contains('open')) return;
  if (document.querySelector('.overlay:not(.hidden), details.menu[open], [role=menu]:not(.hidden), .ctx-menu:not(.hidden)')) return;
  closeSide(); $('side-open').focus();
});

// Damaged state files found when the controller started (recovered.go).
// ⋯ menus and "N nodes" lists (<details class="menu"> / <details class="holders">) close on a click anywhere else, on a menu item, or Esc.
document.addEventListener('click', (e) => {
  document.querySelectorAll('details.menu[open], details.holders[open], details.rate-pop[open]').forEach((d) => { if (!d.contains(e.target) || e.target.closest('.menu-list button, .menu-list a')) d.open = false; });
});
// Esc closes one layer: whoever closes something calls preventDefault, and the listeners that leave a pane, a drawer
// or a thread frame sit on window, after all of them, and stand down when it was called.
document.addEventListener('keydown', (e) => { if (e.key === 'Escape') document.querySelectorAll('details.menu[open], details.holders[open], details.rate-pop[open]').forEach((d) => { d.open = false; e.preventDefault(); }); });
// Long help text: .clamp shows two lines and a "More" link appears when the text is cut.
function clampHints() {
  // Help text that holds a link stays whole: a link on a folded-away line cannot be clicked (seen in Firefox, whose wider text put one there).
  document.querySelectorAll('[data-page=models] > p.hint, .set-main p.hint').forEach((p) => { if (!p.querySelector('a') && !p.hasAttribute('role') && !p.classList.contains('whole') && !p.closest('.ig-card')) p.classList.add('clamp'); }); // role: a line that changes (a result), shown whole
  document.querySelectorAll('.clamp:not([data-cl])').forEach((el) => {
    if (!el.offsetParent) return; // hidden page or section: measure when it shows
    el.dataset.cl = '1';
    if (el.scrollHeight > el.clientHeight + 2) el.insertAdjacentHTML('afterend', '<a href="#" class="more-link" data-act="more">More</a>');
  });
}
function renderDiskWarning() {
  const w = state && state.disk_warning;
  $('disk-banner').classList.toggle('hidden', !w);
  if (w) $('disk-banner').textContent = w;
  const k = state && state.clock_warning;
  $('clock-banner').classList.toggle('hidden', !k);
  if (k) $('clock-banner').textContent = k;
}
// Each note says by itself what happened: a damaged file, safe mode, a model file that failed its check, a moved controller
// (controller_move.go). One heading that is true for all of them.
function renderRecovered() {
  const notes = [...((state && state.recovered) || []), ...((state && state.notices) || [])];
  $('recovered-banner').classList.toggle('hidden', !notes.length);
  setHTML('recovered-banner', notes.length ? `<b>For you to check:</b>
    <ul class="recovered-list">${notes.map((n) => `<li>${esc(n)}</li>`).join('')}</ul>
    <button class="small" id="recovered-dismiss">Dismiss</button>` : '');
}
$('recovered-banner').addEventListener('click', async (e) => {
  if (e.target.id !== 'recovered-dismiss') return;
  try { await post('/api/recovered/dismiss'); } catch (x) { toast(x.message, 4000); return; }
  if (state) { state.recovered = []; state.notices = []; }
  renderRecovered(); renderDiskWarning();
});

// Chats that have only their second copy left (lost_chats.go). Each person is asked about their own.
let lostAll = false, lostBusy = false;
let lostLaterHere = ''; // for a browser where this tab's storage is blocked or full: renderAll() must not stop here
const lostLater = () => { try { return lostLaterHere || sessionStorage.getItem('lost-later') || ''; } catch (e) { return lostLaterHere; } };
function renderLost() {
  const all = (state && state.lost_chats) || [];
  const later = lostLater().split(' ');
  const list = all.some((l) => !later.includes(l.id)) ? all : []; // "Not now" holds until another one turns up
  $('lost-banner').classList.toggle('hidden', !list.length);
  if (!list.length) { setHTML('lost-banner', ''); return; }
  const n = list.length, back = list.filter((l) => l.restore).length, short = n <= 5 || lostAll;
  const off = lostBusy ? ' disabled' : '';
  const rows = list.map((l) => `<li><span class="lost-title">${esc(l.title || 'A chat that cannot be shown')}</span>
    <span class="lost-meta">${l.messages ? `${l.messages} message${l.messages === 1 ? '' : 's'} · ${ago(l.updated)}` : ''}</span>
    ${l.restore ? `<button class="small" data-lost="restore" data-id="${esc(l.id)}"${off}>Restore</button>` : ''}
    <button class="small" data-lost="delete" data-id="${esc(l.id)}"${off}>Delete</button></li>`).join('');
  const at = $('lost-banner').querySelector('.lost-list')?.scrollTop || 0; // the list scrolls, and a redraw must not start it over
  setHTML('lost-banner', `<div class="lost-head"><span><b>${n === 1 ? '1 chat is' : n + ' chats are'} missing ${n === 1 ? 'its file' : 'their files'}.</b>
      ${back ? `A second copy of ${n === 1 ? 'it' : 'each'} is still here. Delete what you had deleted, and restore the rest.` : 'Nothing can be restored from what is left.'}</span>
    <span class="lost-acts">${back > 1 ? `<button class="small" data-lost="restore"${off}>Restore all</button>` : ''}
      ${n > 1 ? `<button class="small" data-lost="delete"${off}>Delete all</button>` : ''}
      ${n > 5 ? `<button class="small" data-lost="show" aria-expanded="${lostAll}">${lostAll ? 'Hide list' : 'Show list'}</button>` : ''}
      <button class="small" data-lost="later">Not now</button></span></div>
    ${short ? `<ul class="lost-list">${rows}</ul>` : ''}`);
  if (at) { const ul = $('lost-banner').querySelector('.lost-list'); if (ul) ul.scrollTop = at; }
}
$('lost-banner').addEventListener('click', async (e) => {
  const b = e.target.closest('[data-lost]');
  if (!b || lostBusy) return;
  const action = b.dataset.lost, list = (state && state.lost_chats) || [];
  if (action === 'show') { lostAll = !lostAll; renderLost(); return; }
  if (action === 'later') {
    lostLaterHere = list.map((l) => l.id).join(' ');
    try { sessionStorage.setItem('lost-later', lostLaterHere); } catch (x) { /* kept for as long as the page is */ }
    renderLost(); return;
  }
  const ids = list.filter((l) => (b.dataset.id ? l.id === b.dataset.id : action === 'delete' || l.restore)).map((l) => l.id);
  if (!ids.length) return;
  if (action === 'delete') {
    const what = b.dataset.id ? `“${(list.find((l) => l.id === b.dataset.id) || {}).title || 'this chat'}”` : `${ids.length} chats`;
    if (!await askConfirm(`Delete ${what} for good? The messages and files go and cannot be brought back.`)) return;
  }
  lostBusy = true; renderLost();
  try {
    const r = await post('/api/lost-chats', { action, ids });
    toast(`${r.done === 1 ? '1 chat' : r.done + ' chats'} ${action === 'delete' ? 'deleted' : 'restored'}`);
  } catch (x) { toast(x.message, 5000); }
  await refresh();
  lostBusy = false; renderLost();
  refreshGroups(true);
});

// ---------- polling ----------
let failures = 0;
async function refresh(first) {
  // A reply cut off mid-body (Safari cancels fetches as the page reloads) parses as null; keep the last state.
  try { const s = first || await api('/api/state'); if (!s) throw new Error('empty reply'); state = s; stateRevs(s); failures = 0; $('offline-banner').classList.add('hidden'); notifyPushed = undefined; if (!stateES) groupsPushed = false; stateRetry(); } // polling: ask for notifications (and groups, off the stream) each time
  catch (e) {
    if (e.message === SIGNED_OUT) return;
    if (++failures >= 2) $('offline-banner').classList.remove('hidden');
    return;
  }
  const showsModels = ['nodes', 'models'].includes(page);
  if (showsModels || !models) modelsAt = Date.now(); // asked for now: a push that comes meanwhile need not
  const gotModels = showsModels || !models ? api('/api/models', { had: modelsHad }).then((m) => { models = m; modelsAt = Date.now(); }).catch(() => {}) : null;
  if (gotModels && !showsModels) gotModels.then(() => { if (models && state) renderAll(); }); // the page does not wait for a list it does not show
  if (tasksHad.seq !== tasksSeq) tasksHad = { seq: tasksSeq }; // an edit here changed the list that was kept
  await Promise.all([
    showsModels ? gotModels : null,
    (() => { const seq = tasksSeq, got = tasksGot; return api('/api/tasks', { had: tasksHad }).then((t) => { if (seq === tasksSeq && got === tasksGot) tasks = t; }).catch(() => {}); })(), // a list fetched before a rename or pin must not undo it, nor one that was pushed since
    (() => { const got = projectsGot; return api('/api/projects').then((p) => { if (got === projectsGot) setProjects(p); }).catch(() => {}); })(),
  ]);
  renderAll();
  refreshGroups();
}
const modelsHad = {}; // the last model list and its tag: megabytes in a big cluster, and the same for hours while nothing happens
let tasksHad = {}; // and the last task list, asked for again on every change of page
let tasksGot = 0, projectsGot = 0; // how often each list was pushed: an answer asked for before that is older, and nothing would correct it until the next change
let modelsAt = 0, pushSeq = 0, tasksPushSeq = 0, sidePushSeq = 0; // the edit counts (tasksSeq, sideSeq) at the last pushed list
// applyPushed takes one pushed payload: state, plus each list that changed.
// The model list is not pushed; on the pages that show it, it is fetched at most every 5 s.
async function applyPushed(d) {
  const mine = ++pushSeq;
  // A list (tasks, projects, groups, chats) is left out when it has not changed since the last payload.
  state = d.state; stateRevs(state); if ('projects' in d) { projectsGot++; setProjects(d.projects); }
  // The first list after an edit made here may have been put together before it, and would undo it on screen for a
  // moment: that one is read again instead.
  if ('tasks' in d) {
    tasksGot++;
    if (tasksPushSeq === tasksSeq) tasks = d.tasks;
    else { const seq = tasksPushSeq = tasksSeq; api('/api/tasks').then((t) => { if (seq === tasksSeq) { tasks = t; renderAll(); } }).catch(() => { tasksPushSeq = -1; }); }
  }
  if ('groups' in d || 'chats' in d) {
    if ('chats' in d) chatsGot++;
    if ('groups' in d) { groupsGot++; groupsPushed = true; }
    if (sidePushSeq === sideSeq) { if ('groups' in d) groups = d.groups; if ('chats' in d) sideChats = d.chats; }
    else { sidePushSeq = sideSeq; refreshGroups(true); }
  }
  if ('notify_last' in d) notifyPushed = d.notify_last;
  if (tabQuiet) { versionWatch(); pollNotifications(); return; }
  failures = 0; $('offline-banner').classList.add('hidden');
  if ((['nodes', 'models'].includes(page) || !models) && Date.now() - modelsAt > 5000) {
    modelsAt = Date.now();
    await api('/api/models', { had: modelsHad }).then((m) => { models = m; }).catch(() => {});
    if (mine !== pushSeq) return; // a newer payload already rendered
  }
  renderAll();
  if (!groupsPushed) refreshGroups(); // a controller that does not push them yet
}
// Screen readers hear a task's status change (Plan ready, Done, Failed) without visiting it.
let lastStatuses = null;
function announceTaskChanges() {
  const now = {};
  (tasks || []).forEach((t) => { now[t.id] = statusWord(t); });
  if (lastStatuses) {
    const msgs = (tasks || []).filter((t) => lastStatuses[t.id] && lastStatuses[t.id] !== now[t.id]).map((t) => `${t.title || 'Task'}: ${now[t.id]}`);
    if (msgs.length) srSay(msgs.slice(0, 3).join('. '));
  }
  lastStatuses = now;
}
// A page left open across an update keeps running the old interface: only the tab that pressed
// Update reloads itself. Every page knows the version its files came from and reloads once the
// controller reports another, as soon as nothing is being typed, unsaved or open in a dialog. Until
// then a bar says so: an old page lacks what the new version shows, and nothing else would tell.
// static.go writes the version into index.html. The first state read is no substitute: a browser that
// restores a tab from its cache runs old files and reads the new controller's version first.
let bootVersion = ((document.querySelector('meta[name="outpost-version"]') || {}).content || '').replace('OUTPOST_VERSION', '');
function versionWatch() {
  if (!state || !state.version) return;
  if (!bootVersion) bootVersion = state.version;
  const stale = state.version !== bootVersion;
  $('stale-banner').classList.toggle('hidden', !stale);
  // Its own key for the thread pane (tabs.js EMBED): a frame shares the tab's sessionStorage, and its reload must not
  // use up the page's one.
  const once = EMBED ? 'reloadedFor.pane' : 'reloadedFor';
  if (!stale) { try { sessionStorage.removeItem(once); } catch (_) {} return; }
  $('stale-banner').firstElementChild.textContent = `The controller now runs v${state.version}, and this page is from v${bootVersion}. Copy anything you have not sent, then reload.`;
  const el = document.activeElement;
  const typing = el && /^(TEXTAREA|INPUT)$/.test(el.tagName) && el.type !== 'checkbox' && el.value;
  // A picture prompt stays in its box when it was sent, and counts only while no picture of the list was made from it.
  const drawn = (t) => t.id === 'img-prompt' && imgGens.some((g) => (g.prompt || '').trim() === t.value.trim());
  // A message that was written but not sent, here or in a thread open in the pane (its own frame), would be lost.
  const unsent = (doc) => { try { return [...doc.querySelectorAll('#chat-text, #chat-edit-text, #tm-text, #nt-text, .mem-sug-input, #img-prompt, #cad-prompt, #cad-ask-text, #sh-paste-text, #np-goal')].some((t) => t.value && t.value.trim() && !drawn(t)) || !!doc.querySelector('#chat-imgs > *, #tm-imgs > *'); } catch (_) { return true; } };
  const frames = [...document.querySelectorAll('iframe:not([sandbox])')].some((f) => { try { return f.contentDocument && unsent(f.contentDocument); } catch (_) { return false; } });
  if (typing || unsent(document) || frames || Guard.pending() || document.querySelector('.overlay:not(.hidden)')) return;
  // Once per version: a reload that brought the old files again must not repeat for ever.
  try { if (sessionStorage.getItem(once) === state.version) return; sessionStorage.setItem(once, state.version); } catch (_) {}
  location.reload();
}
$('stale-banner').querySelector('button').onclick = () => location.reload();
function renderAll() {
  versionWatch();
  announceTaskChanges();
  $('hdr-meta').textContent = `v${state.version}`;
  renderRecovered(); renderLost(); renderDiskWarning();
  $('hdr-meta').title = state.advertise;
  $('src-link').href = `https://github.com/outpost-mp/outpost/tree/v${state.version}`; // AGPL section 13: source of the running version
  $('ctl-info').textContent = `Controller ${state.advertise} · ${state.platform} · certificate SHA-256 ${state.fingerprint}`;
  pollNotifications();
  renderBadges();
  renderSideTasks();
  renderSidePins();
  renderSideCluster();
  if (page === 'chat' && chatCur && typeof pjCardsSigFor === 'function') { const sig = pjCardsSigFor(); if (sig !== pjCardsSig) { pjCardsSig = sig; if (chatShows(chatCur.id)) chatRender(); } } // task cards under a plain chat's messages follow the tasks
  if ((page === 'chat' || page === 'project') && pjMode === 'task') renderTaskOpts();
  if (page === 'projects' || page === 'project') renderProjects();
  if (page === 'scheduled') renderScheduled();
  if (page === 'stash') stashTick();
  if (chatVisible() && document.activeElement !== $('chat-node')) fillChatNodes();
  if (page === 'nodes') { renderNodes(); renderUpdates(); renderJobs(); }
  if (page === 'models') renderModels();
  if (page === 'spending' && Date.now() - spendAt > 10000) loadSpending();
}

const ACTIVE = ['queued', 'planning', 'awaiting_answers', 'awaiting_approval', 'running', 'testing', 'building', 'fixing', 'paused_cap'];
const WORKING = ['planning', 'running', 'testing', 'building', 'fixing'];
function workerCount() { return state.nodes.filter((n) => n.online && n.heartbeat && n.heartbeat.inference_ready && !n.heartbeat.paused).length; }
function execCount() { return state.nodes.filter((n) => n.online && n.exec_enabled && !(n.heartbeat && n.heartbeat.paused)).length; }
// What an update would touch right now: online nodes that are not already updating, the controller, and offline nodes
// (which wait until they are back). The sidebar badge and the Updates button both use this.
function updateCounts() {
  const out = state.nodes.filter((n) => n.update_to);
  const nodes = out.filter((n) => n.online && !updBusy(n)).length;
  return { nodes, ctl: !!state.controller_update_to, offline: out.filter((n) => !n.online).length };
}
function updatesAvailable() { const u = updateCounts(); return u.nodes + (u.ctl ? 1 : 0); }

function renderBadges() {
  const offline = state.nodes.filter((n) => !n.online).length;
  const bn = $('badge-nodes'); bn.textContent = offline + ' off'; bn.className = 'badge warn' + (offline ? '' : ' hidden'); bn.title = `${offline} offline`;
  const up = updatesAvailable();
  const sc = (state.templates || []).filter((t) => t.schedule && !t.paused).length;
  const bs = $('badge-sched'); bs.textContent = state.schedules_paused ? '⏸' : sc; bs.className = 'badge side-badge' + (state.schedules_paused ? ' warn' : '') + (sc || state.schedules_paused ? '' : ' hidden');
  bs.title = state.schedules_paused ? 'All schedules are paused' : `${sc} active schedule${sc === 1 ? '' : 's'}`;
  const bu = $('badge-updates'); bu.textContent = '⬆ ' + up; bu.title = `${up} update${up === 1 ? '' : 's'} available`; bu.className = 'badge upd' + (up ? '' : ' hidden');
}

// What a task's status means to the person, in a few words.
const STATUS_WORDS = {
  queued: 'Waiting for project', planning: 'Planning', awaiting_answers: 'Has questions', awaiting_approval: 'Plan ready', running: 'Working',
  testing: 'Testing', building: 'Building', fixing: 'Fixing tests', paused_cap: 'Paused at cap', interrupted: 'Interrupted',
  done: 'Done', failed: 'Failed', cancelled: 'Stopped',
};
// A task interrupted by a controller restart that resumes on its own reads as
// working, not as waiting for the user.
const resuming = (t) => t.status === 'interrupted' && !!t.auto_resume;
// It reads its own pull request (projects_finish_review.go). A list has the flag, the task itself what to go back to.
const readingPull = (t) => t.status === 'fixing' && !!(t.reading_pull || t.ci_back && t.ci_back.review);
function statusWord(t) {
  if (resuming(t)) return 'Resuming';
  if (t.status === 'interrupted' && t.project_paused) return 'Paused';
  if (t.status === 'done' && (t.held || t.needs_you)) return 'Look at the result';
  if (t.status === 'done' && t.test_status === 'failing') return 'Done, tests fail';
  if (t.file_wait) return 'Waiting for another task';
  if (readingPull(t)) return 'Reviewing';
  if (t.status === 'paused_cap' && t.cap_kind === 'credit') return 'Paused: no credit';
  if (t.status === 'paused_cap' && t.cap_kind === 'down') return 'Paused: not answering';
  return STATUS_WORDS[t.status] || label(t.status);
}
function taskTone(t) {
  if (t.needs_you) return 'needs';
  if (WORKING.includes(t.status) || resuming(t)) return 'work';
  if (t.status === 'failed' || (t.status === 'done' && t.test_status === 'failing')) return 'bad';
  return 'idle';
}

// The status icon: its shape alone says the state (colour only backs it up). `key` is
// one of the symbols in the sprite at the top of index.html. See also statusRank().
const ICON_TONE = { needs: 'needs', work: 'work', failed: 'bad', testfail: 'bad', paused: 'needs', chat: 'chat', chatbusy: 'work' };
function taskIconKey(t) {
  if (t.resolved) return 'done';
  if (resuming(t)) return 'work';
  if (t.status === 'paused_cap' || t.status === 'interrupted') return 'paused';
  if (t.needs_you || t.status === 'awaiting_answers' || t.status === 'awaiting_approval') return 'needs';
  if (WORKING.includes(t.status)) return 'work';
  if (t.status === 'failed') return 'failed';
  if (t.status === 'cancelled') return 'stopped';
  if (t.status === 'done') return t.test_status === 'failing' ? 'testfail' : 'done';
  return 'queued';
}
function statusIcon(key, label) {
  const cls = 'sico s-' + (ICON_TONE[key] || 'idle') + (key === 'work' ? ' spin' : key === 'chatbusy' ? ' blink' : '');
  return `<svg class="${cls}" ${label ? `role="img" aria-label="${esc(label)}"` : 'aria-hidden="true"'} focusable="false"><use href="#i-${key}"/></svg>`;
}
// Sort order inside a sidebar group: waiting on you, working, queued, paused, failed,
// done with failing tests, stopped, then done and idle chats.
const ICON_RANK = { needs: 0, work: 1, chatbusy: 1, queued: 2, paused: 3, failed: 4, testfail: 5, stopped: 6, done: 7, chat: 7 };
const statusRank = (key) => ICON_RANK[key] ?? 7;

// sideMetaHTML: the second row is only drawn when there is a group or project name to show; status and time are in the row's title.
function sideMetaHTML(inner, needs) { return inner ? `<span class="side-task-meta ${needs ? 'needs' : ''}">${inner}</span>` : ''; }

// Rows whose neighbour has the same title get a short time on the right (sideDupWhen is filled by renderSideTasks, groups.js).
let sideDupWhen = new Map();
function sideWhenText(ms) {
  const d = new Date(ms), now = new Date(), days = (now - d) / 864e5;
  if (d.toDateString() === now.toDateString()) return d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
  return days < 6 ? d.toLocaleDateString([], { weekday: 'short' }) : d.toLocaleDateString([], { month: 'short', day: 'numeric' });
}
function sideTitleLine(id, titleSpan) {
  const w = sideDupWhen.get(id);
  return w ? `<span class="side-task-line">${titleSpan}<span class="side-when">${esc(w)}</span></span>` : titleSpan;
}
function sideTaskHTML(t, projectName, tagGroup, snip) {
  const cls = [curTask() === t.id ? 'active' : '', ctxTaskId === t.id ? 'menu-open' : ''].join(' ');
  const title = renamingId === t.id
    ? `<input class="side-rename" id="side-rename" value="${esc(t.title)}" maxlength="120" aria-label="New name for this task">`
    : `<span class="side-task-title" dir="auto">${t.pinned ? '<span class="pin-mark" aria-label="Pinned"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-pin"/></svg></span>' : ''}${esc(t.title)}</span>`;
  return `<div class="side-task ${cls}" draggable="true" data-task="${esc(t.id)}">
    <a href="#/tasks/${esc(t.id)}" class="side-task-link" draggable="false" title="${esc(t.title + '\n' + statusWord(t) + (t.round > 1 ? ' · request ' + t.round : '') + ' · ' + ago(t.updated))}" aria-keyshortcuts="Shift+F10 F2 Delete">
      ${statusIcon(taskIconKey(t))}
      <span class="side-task-text">${renamingId === t.id ? title : sideTitleLine(t.id, title)}
      ${sideMetaHTML(groupTag(tagGroup, !projectName) + (projectName ? esc(projectName) : ''), t.needs_you)}${snipHTML(snip)}</span></a>
    <button class="side-task-more" data-task-menu="${esc(t.id)}" aria-haspopup="menu" aria-expanded="${ctxTaskId === t.id}" aria-label="Actions for ${esc(t.title)}" title="Actions">⋯</button></div>`;
}
// renderSideTasks (the sidebar list, By status or By group) is in groups.js.

// ---------- task context menu (sidebar) ----------
// Right-click a task, press its ⋯ button, or press Shift+F10 / the menu key on a
// focused task. F2 renames and Delete deletes the focused task directly.
const taskById = (id) => (tasks || []).find((t) => t.id === id);
const canStop = (t) => ACTIVE.includes(t.status) || t.status === 'interrupted';
const canRetry = (t) => t.status === 'failed' || t.status === 'interrupted';

function openTaskMenu(id, x, y, from, head) {
  const t = taskById(id);
  if (!t) return;
  closeTaskMenu(false); closeProjMenu(false); closeGroupCtx(false);
  ctxTaskId = id; ctxReturn = from || null;
  const item = (act, text, extra = '') => `<button role="menuitem" tabindex="-1" data-ctx="${act}" ${extra}>${text}</button>`;
  const det = taskDetail && taskDetail.id === id ? taskDetail : null; // the open task's own record is fresher than the list
  const hasFiles = !!det && (det.files || []).length > 0, idle = !ACTIVE.includes(det ? det.status : t.status);
  const html = [
    head ? item('files', 'Files') + item('activity', 'Activity') + (hasFiles && idle ? item('download', 'Download .zip') : '') + (hasFiles && !t.project_id && idle ? item('start-project', 'Start a project from these files…') : '') + '<hr>' : '',
    item('open-tab', 'Open in new tab'),
    item('rename', 'Rename…<span class="kbd">F2</span>'),
    item('pin', t.pinned ? 'Unpin' : 'Pin to top'),
    item('group', 'Move to group<span class="hint-r">▸</span>', 'aria-haspopup="menu" aria-expanded="false"'),
    t.project_id && (canResolve(t) || t.resolved) ? item('resolve', t.resolved ? 'Reopen' : 'Mark resolved') : '',
    '<hr>',
    item('copy-prompt', 'Copy prompt'),
    item('copy-link', 'Copy link'),
    item('share', 'Share read-only link…'),
    item('duplicate', 'Duplicate as new task'),
    '<hr>',
    canStop(t) ? item('stop', 'Stop') : '',
    canRetry(t) ? item('retry', 'Try again') : '',
    item('delete', 'Delete…<span class="kbd">Del</span>', 'class="danger"'),
  ].join('');
  const m = $('task-ctx');
  m.innerHTML = html; m.setAttribute('aria-label', `Actions for ${t.title}`);
  m.classList.remove('hidden');
  const r = m.getBoundingClientRect(), pad = 6;
  m.style.left = Math.max(pad, Math.min(x, innerWidth - r.width - pad)) + 'px';
  m.style.top = Math.max(pad, Math.min(y, innerHeight - r.height - pad)) + 'px';
  renderSideTasks();
  m.querySelector('button').focus();
}
function closeTaskMenu(restoreFocus = true) {
  const m = $('task-ctx');
  if (!m || m.classList.contains('hidden')) return;
  closeGroupSub();
  m.classList.add('hidden'); m.innerHTML = '';
  ctxTaskId = null;
  $('tv-more').setAttribute('aria-expanded', 'false');
  renderSideTasks();
  if (restoreFocus && ctxReturn && document.body.contains(ctxReturn)) ctxReturn.focus();
  ctxReturn = null;
}

async function copyText(text) {
  try { await navigator.clipboard.writeText(text); return; } catch (e) {}
  // Plain http or an older browser: fall back to a hidden textarea.
  const ta = document.createElement('textarea');
  ta.value = text; ta.setAttribute('readonly', ''); ta.className = 'offscreen';
  document.body.appendChild(ta); ta.select();
  const ok = document.execCommand('copy');
  ta.remove();
  if (!ok) throw new Error('the browser blocked copying');
}
// typedExeNote: the program that typed commands start on a machine (u, from typed_command.go) is so old that it neither
// says so nor passes them on to the version that runs there. Updates here cannot replace it: only root may.
function typedExeNote(u, who) {
  if (!u) return '';
  const how = u.fetches ? `Paste this on that machine once. It downloads v${esc(u.want)}, checks it and installs it; nothing restarts.${u.want.includes('-') ? ' If it answers 404, that build is no longer on GitHub: update first.' : ''}`
    : `Put the file <code>${esc(u.file)}</code> of v${esc(u.want)} in your home folder on that machine, then paste this there once.`;
  return `<div class="note u15">Commands typed on ${who} machine (<code>outpost …</code>) still run v${esc(u.have)}. ${how}
    <div class="codebox u4"><span>${esc(u.cmd)}</span><button data-copy-cmd="${esc(u.cmd)}">Copy</button></div></div>`;
}
document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-copy-cmd]');
  if (!b) return;
  try { await copyText(b.dataset.copyCmd); toast('Copied'); } catch (x) { toast('Select the command and copy it'); }
});
const taskLink = (id) => location.origin + location.pathname + '#/tasks/' + id;

async function renameTask(id, title) {
  try {
    const s = await post(`/api/tasks/${id}/meta`, { title }), t = taskById(id);
    tasksSeq++; if (t) Object.assign(t, s);
    if (taskDetail && taskDetail.id === id) { taskDetail.title = s.title; setHTML('tv-title', esc(s.title)); }
  } catch (e) { toast('Rename failed: ' + e.message); }
}
async function renameAsk(id, was) {
  const name = ((await askText('New name for this task', was, { ok: 'Rename' })) || '').trim();
  if (name && name !== was) { await renameTask(id, name); renderSideTasks(); }
}
function startRename(id) {
  const t = taskById(id);
  if (!t) return;
  renamingId = id; renderSideTasks(true);
  const inp = $('side-rename');
  if (inp) { inp.focus(); inp.select(); }
  // The row is not in the list (a filter, a folded group) or the list is not on screen (a phone's closed drawer): ask instead.
  // A box that cannot take the focus would never be left either, and the list stands still while one is open.
  if (!inp || document.activeElement !== inp) { renamingId = null; renderSideTasks(true); renameAsk(id, t.title); return; }
  let done = false;
  const finish = async (save) => {
    if (done) return; done = true;
    const name = inp.value.trim();
    renamingId = null;
    if (save && name && name !== t.title) await renameTask(id, name);
    renderSideTasks();
    const link = document.querySelector(`.side-task[data-task="${CSS.escape(id)}"] .side-task-link`);
    if (link && (!document.activeElement || document.activeElement === document.body)) link.focus(); // not away from the box that was clicked meanwhile
  };
  inp.addEventListener('keydown', (e) => {
    if (composing(e)) return; // the Enter or Esc of an input method
    if (e.key === 'Enter') { e.preventDefault(); finish(true); }
    else if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); finish(false); }
  });
  inp.addEventListener('blur', () => finish(true));
  inp.addEventListener('click', (e) => { e.preventDefault(); e.stopPropagation(); });
}

// "Start a project from these files": a new project seeded with a copy of an unfiled task's files (the task stays where it is).
async function startProjectFromTask(id) {
  if (!await askConfirm('Make a new project from a copy of this task\'s files? The task stays where it is.', { ok: 'Make project' })) return;
  const r = await post(`/api/tasks/${encodeURIComponent(id)}/project`);
  refresh();
  toast(`Project "${r.name}" made from ${r.files} file${r.files === 1 ? '' : 's'}`, 5000);
  location.hash = '#/projects/' + r.id;
}

async function deleteTask(id) {
  if (!await askConfirm('Delete this task, its conversation and its files?')) return;
  try {
    await api(`/api/tasks/${id}`, { method: 'DELETE' }); Drafts.clear('task:' + id); Drafts.clearPrefix('ans:' + id + ':'); fbTaskGone(id);
    tasksSeq++; tasks = tasks.filter((t) => t.id !== id); renderSideTasks();
    if (page === 'task' && pageArg === id) location.hash = '#/chat';
    else if (paneTask === id && page === 'project') location.hash = '#/projects/' + pageArg;
    else if (paneTask === id && page === 'chat') location.hash = '#/chat/' + pageArg;
    toast('Task deleted'); refresh();
  } catch (e) { toast('Delete failed: ' + e.message); }
}

async function runTaskMenu(act, id) {
  const t = taskById(id);
  closeTaskMenu(act !== 'rename');
  if (!t) return;
  try {
    switch (act) {
      case 'open-tab': openTab('#/tasks/' + id); break;
      case 'rename': startRename(id); break;
      case 'resolve': { const resolved = !t.resolved; Object.assign(t, await post(`/api/tasks/${id}/meta`, { resolved }), { resolved }); } tasksSeq++; renderSideTasks(); if (page === 'project') renderProjectPage(); toast(t.resolved ? 'Resolved' : 'Moved back to Idle'); break;
      case 'pin': { const pinned = !t.pinned; Object.assign(t, await post(`/api/tasks/${id}/meta`, { pinned }), { pinned }); } tasksSeq++; renderSideTasks(); toast(t.pinned ? 'Pinned' : 'Unpinned'); break;
      case 'copy-prompt': { const d = await api(`/api/tasks/${id}`); await copyText(d.prompt || ''); toast('Prompt copied'); break; }
      case 'copy-link': await copyText(taskLink(id)); toast('Link copied'); break;
      case 'share': openShareDialog(id); break;
      case 'duplicate': {
        const d = await api(`/api/tasks/${id}`);
        // The same request with the same options; attachments and pasted images are not copied.
        const q = { prompt: d.prompt, planner: d.planner, claude_model: d.claude_model, cap_usd: d.cap_usd, review: d.review, mockup: d.mockup,
          test_first: d.test_first, fix_rounds: d.max_fix_rounds, test_minutes: d.test_minutes, project: d.project_id, node_label: d.node_label };
        const done = (missed) => {
          const extra = (d.attachments || []).length ? ' (attachments are not copied)' : '';
          toast(missed.length ? `Copied; the ${missed.join(' and ')} no longer exist${missed.length === 1 ? 's' : ''}, so the current choice is used` : 'Copied with its options' + extra + '; press Plan it to start');
        };
        openTaskForm(q, done);
        break;
      }
      case 'stop':
        if (!await askConfirm('Stop this task? Files written so far are kept, and you can send a message later to continue.')) return;
        await post(`/api/tasks/${id}/cancel`); toast('Stopped'); refresh(); break;
      case 'retry': await post(`/api/tasks/${id}/resume`); toast('Trying again'); refresh(); break;
      case 'delete': await deleteTask(id); break;
      case 'files': case 'activity': taskAction('task-' + act, null); break;
      case 'download': location.href = `/api/tasks/${encodeURIComponent(id)}/download`; break;
      case 'start-project': await startProjectFromTask(id); break;
    }
  } catch (e) { toast(e.message); }
}

// Skip to content: the first Tab stop, so the sidebar need not be walked on every page. The page body takes the
// focus only for this; it is not left focusable, or a click on empty space would move the focus there.
function focusContent() {
  const c = $('content');
  c.setAttribute('tabindex', '-1'); c.focus({ preventScroll: true });
  c.addEventListener('blur', () => c.removeAttribute('tabindex'), { once: true });
}
$('skip-link').onclick = focusContent;
// tabKeys lets the arrow keys, Home and End move along a row of tabs; pick(tab) opens the one moved to.
function tabKeys(list, pick) {
  list.addEventListener('keydown', (e) => {
    const tabs = [...list.querySelectorAll('[role=tab]')], i = tabs.indexOf(e.target.closest('[role=tab]'));
    const n = { ArrowRight: i + 1, ArrowLeft: i - 1, Home: 0, End: tabs.length - 1 }[e.key];
    if (i < 0 || n === undefined) return;
    e.preventDefault(); const t = tabs[(n + tabs.length) % tabs.length];
    pick(t); if (t.isConnected) t.focus();
  });
}
// menuKeys gives a context menu arrow-key, Home/End, Escape and Tab handling.
function menuKeys(m, closeMenu) {
  m.addEventListener('keydown', (e) => {
    const items = [...m.querySelectorAll('button:not(:disabled), a[href]')].filter((x) => x.offsetParent !== null || getComputedStyle(x).position === 'fixed');
    if (!items.length || e.target.matches('input, textarea, select')) return;
    const i = items.indexOf(document.activeElement);
    const go = (n) => { e.preventDefault(); items[(n + items.length) % items.length].focus(); };
    if (e.key === 'ArrowDown') go(i + 1);
    else if (e.key === 'ArrowUp') go(i - 1);
    else if (e.key === 'Home') go(0);
    else if (e.key === 'End') go(items.length - 1);
    else if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); closeMenu(); }
    else if (e.key === 'Tab') closeMenu(false);
  });
}
// Shift+F10 and the menu key open our menus on the items that list them in
// aria-keyshortcuts. Browsers differ: Chromium turns those keys into a
// contextmenu event, Firefox does not always, and macOS sends nothing for
// Shift+F10. So the key itself sends a contextmenu event with no pointer
// position (the handlers place the menu by the item), and a browser's own
// keyboard contextmenu right after it is swallowed so the menu opens once.
let kbMenuUntil = 0;
document.addEventListener('keydown', (e) => {
  if (!((e.key === 'F10' && e.shiftKey && !e.ctrlKey && !e.altKey && !e.metaKey) || e.key === 'ContextMenu')) return;
  const el = e.target.closest && e.target.closest('[aria-keyshortcuts~="Shift+F10"]');
  if (!el) return;
  e.preventDefault();
  kbMenuUntil = Date.now() + 600;
  const ev = new MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: 0, clientY: 0 });
  ev.opKeyboard = true;
  el.dispatchEvent(ev);
});
document.addEventListener('contextmenu', (e) => {
  // A right-click (button 2) is never swallowed: only a keyboard menu event, which has button 0.
  if (!e.opKeyboard && e.button !== 2 && Date.now() < kbMenuUntil) { e.preventDefault(); e.stopImmediatePropagation(); }
}, true);
// longPress opens a context menu when a finger rests on an item for half a
// second (phones have no right-click; iOS Safari sends no contextmenu event).
// The tap that ends the press does not follow the link, and Android's own
// contextmenu event right after it is swallowed.
let lpUntil = 0;
function longPress(root, sel, cb) {
  let timer = 0, x0 = 0, y0 = 0, fired = false;
  const cancel = () => { clearTimeout(timer); timer = 0; };
  // A press that opened the menu swallows the click and contextmenu that follow
  // its release, however long the finger stayed down.
  const release = () => { cancel(); if (fired) { fired = false; lpUntil = Date.now() + 600; } };
  root.addEventListener('pointerdown', (e) => {
    if (e.pointerType !== 'touch') return;
    const el = e.target.closest(sel);
    if (!el || e.target.closest('input, textarea, select, button')) return;
    x0 = e.clientX; y0 = e.clientY;
    cancel();
    timer = setTimeout(() => { timer = 0; fired = true; lpUntil = Infinity; if (navigator.vibrate) try { navigator.vibrate(10); } catch (x) {} cb(el, x0, y0); }, 500);
  });
  root.addEventListener('pointermove', (e) => { if (timer && Math.hypot(e.clientX - x0, e.clientY - y0) > 8) cancel(); });
  ['pointerup', 'pointercancel'].forEach((t) => document.addEventListener(t, release, true));
  root.addEventListener('scroll', cancel, true);
  root.addEventListener('click', (e) => { if (Date.now() < lpUntil && e.target.closest(sel)) { e.preventDefault(); e.stopPropagation(); } }, true);
  root.addEventListener('contextmenu', (e) => { if (Date.now() < lpUntil && e.target.closest(sel)) { e.preventDefault(); e.stopImmediatePropagation(); } }, true);
}

(function wireTaskMenu() {
  const side = $('side-tasks'), m = $('task-ctx');
  side.addEventListener('contextmenu', (e) => {
    const row = e.target.closest('.side-task');
    if (!row || !row.dataset.task || renamingId) return;
    e.preventDefault();
    const link = row.querySelector('.side-task-link');
    // A keyboard-opened menu (menu key, Shift+F10) has no pointer position.
    if (e.clientX || e.clientY) openTaskMenu(row.dataset.task, e.clientX, e.clientY, link);
    else { const r = row.getBoundingClientRect(); openTaskMenu(row.dataset.task, r.right - 24, r.top + 28, link); }
  });
  side.addEventListener('click', (e) => {
    const b = e.target.closest('[data-task-menu]');
    if (!b) return;
    e.preventDefault(); e.stopPropagation();
    if (ctxTaskId === b.dataset.taskMenu) { closeTaskMenu(); return; }
    const r = b.getBoundingClientRect();
    openTaskMenu(b.dataset.taskMenu, r.left, r.bottom + 4, b);
  });
  side.addEventListener('keydown', (e) => {
    if (renamingId || e.target.tagName === 'INPUT') return;
    const row = e.target.closest('.side-task');
    if (!row || !row.dataset.task) return;
    if (e.key === 'F2') { e.preventDefault(); startRename(row.dataset.task); }
    else if (e.key === 'Delete' && e.target.classList.contains('side-task-link')) { e.preventDefault(); deleteTask(row.dataset.task); }
  });
  m.addEventListener('click', (e) => {
    const b = e.target.closest('[data-ctx]');
    if (!b) return;
    if (b.dataset.ctx === 'group') { openGroupSub('task', ctxTaskId, m, true); return; }
    runTaskMenu(b.dataset.ctx, ctxTaskId);
  });
  menuKeys(m, closeTaskMenu);
  longPress(side, '.side-task:not(.side-chat)', (row, x, y) => openTaskMenu(row.dataset.task, x, y, row.querySelector('.side-task-link')));
  document.addEventListener('pointerdown', (e) => { if (ctxTaskId && !m.contains(e.target) && !$('group-sub').contains(e.target) && !e.target.closest('[data-task-menu], #tv-more')) closeTaskMenu(false); });
  side.addEventListener('scroll', () => closeTaskMenu(false));
  window.addEventListener('resize', () => closeTaskMenu(false));
  window.addEventListener('hashchange', () => closeTaskMenu(false));
})();

// ---------- the ＋ New menu (sidebar and phone top bar) ----------
(function wireNewMenu() {
  const m = $('new-menu'), btns = [$('new-btn'), $('new-btn-top')];
  let from = null;
  const close = (restore = true) => {
    if (m.classList.contains('hidden')) return;
    m.classList.add('hidden');
    btns.forEach((b) => b.setAttribute('aria-expanded', 'false'));
    if (restore && from && document.body.contains(from)) from.focus();
    from = null;
  };
  const openAt = (b) => {
    closeTaskMenu(false); closeProjMenu(false); closeGroupCtx(false);
    from = b;
    m.classList.remove('hidden');
    btns.forEach((x) => x.setAttribute('aria-expanded', String(x === b)));
    const r = b.getBoundingClientRect(), w = m.getBoundingClientRect();
    m.style.left = Math.max(6, Math.min(r.left, innerWidth - w.width - 6)) + 'px';
    m.style.top = Math.min(r.bottom + 4, Math.max(6, innerHeight - w.height - 6)) + 'px';
    m.querySelector('button').focus();
  };
  btns.forEach((b) => b.addEventListener('click', (e) => { e.preventDefault(); if (m.classList.contains('hidden')) openAt(b); else close(); }));
  m.addEventListener('click', (e) => {
    const b = e.target.closest('[data-new]');
    if (!b) return;
    close(false);
    closeSide(b.dataset.new === 'chat' && location.hash !== '#/chat'); // a page change follows: leave the drawer's history entry for Back to step over
    switch (b.dataset.new) {
      case 'chat': location.hash = '#/chat'; break;
      case 'task': openTaskForm({}); break;
      case 'project': npGit(false); openModal('modal-newproj'); break;
    }
  });
  menuKeys(m, close);
  document.addEventListener('pointerdown', (e) => { if (!m.classList.contains('hidden') && !m.contains(e.target) && !e.target.closest('#new-btn, #new-btn-top')) close(false); });
  window.addEventListener('resize', () => close(false));
  window.addEventListener('hashchange', () => close(false));
})();

function renderSideCluster() {
  const n = state.nodes, on = n.filter((x) => x.online).length, w = workerCount();
  setHTML('side-cluster', `<a href="#/nodes" class="cluster-link"><span class="tdot ${w ? 'work' : on ? 'needs' : 'idle'}"></span>${on} of ${n.length} node${n.length === 1 ? '' : 's'} online · ${w} model${w === 1 ? '' : 's'} ready</a>`);
  renderAccount();
}

// The account row at the bottom of the sidebar: initial, signed-in name, node count (amber dot if any are offline).
// Everything else that used to sit in the sidebar footer lives in the menu it opens.
function renderAccount() {
  if (typeof appsSide === 'function') appsSide(); // apps.js
  const name = (me && me.name) || 'admin';
  $('acct-av').textContent = cut(name.trim(), 1, '').toUpperCase();
  $('acct-name').textContent = name;
  const n = (typeof state !== 'undefined' && state && state.nodes) || [], off = n.filter((x) => !x.online).length;
  setHTML('acct-sub', `${off ? '<span class="tdot needs"></span>' : ''}${off ? `${n.length - off} of ${n.length} nodes online` : `${n.length} node${n.length === 1 ? '' : 's'} online`}${state && state.local_only ? ' · Local only' : ''}`);
  $('acct-sub').title = off ? `${off} of ${n.length} nodes offline` : 'All nodes online';
}
(function () {
  const btn = $('acct-btn'), menu = $('acct-menu');
  const close = (focus) => { menu.classList.add('hidden'); btn.setAttribute('aria-expanded', 'false'); if (focus) btn.focus(); };
  const open = () => { menu.classList.remove('hidden'); btn.setAttribute('aria-expanded', 'true'); const f = menu.querySelector('.side-nav a'); if (f) f.focus({ preventScroll: true }); };
  menuKeys(menu, () => close(true));
  btn.addEventListener('click', () => (menu.classList.contains('hidden') ? open() : close(false)));
  document.addEventListener('pointerdown', (e) => { if (!menu.classList.contains('hidden') && !menu.contains(e.target) && !btn.contains(e.target)) close(false); });
  document.addEventListener('keydown', (e) => { if (e.key === 'Escape' && !menu.classList.contains('hidden')) { e.stopPropagation(); close(true); } }, true);
  menu.addEventListener('click', (e) => { if (e.target.closest('a, button')) close(false); });
  window.addEventListener('hashchange', () => close(false));
})();

// Recent jobs on the Nodes page: a few rows, filtered by node and status, "Show more" adds more.
const JOBS_STEP = 8;
let jobsLimit = JOBS_STEP, jobsNode = '', jobsStatus = '';
const JOB_STATUS = { running: ['dispatched', 'running'], failed: ['failed', 'timed_out', 'lost'], succeeded: ['succeeded'] };
function renderJobs() {
  const sel = $('jobs-node'), nodes = state.nodes || [];
  const key = nodes.map((n) => n.id + nodeName(n)).join('|');
  if (sel._k !== key) {
    sel._k = key;
    sel.innerHTML = '<option value="">All nodes</option>' + nodes.map((n) => `<option value="${esc(n.id)}">${esc(nodeName(n))}</option>`).join('');
    if (jobsNode && !nodes.some((n) => n.id === jobsNode)) jobsNode = '';
    sel.value = jobsNode;
  }
  sel.classList.toggle('hidden', nodes.length < 2);
  // Housekeeping calls (chat titles, memory notes, benchmarks, update checks) stay out of the list unless they failed or Background is ticked.
  const bg = (j) => /^(Chat|Project chat): (title|memory|summary)$|^Benchmark$|^Update check$|^llama\.cpp trial check$/.test(j.command || '');
  const showBg = $('jobs-bg') && $('jobs-bg').checked;
  const all = state.jobs.filter((j) => (showBg || !bg(j) || JOB_STATUS.failed.includes(j.status)) && (!jobsNode || j.node_id === jobsNode) && (!jobsStatus || JOB_STATUS[jobsStatus].includes(j.status)));
  const jobs = all.slice(0, jobsLimit);
  setHTML('jobs', !jobs.length ? `<div class="empty">${state.jobs.length ? 'No jobs match.' : 'No jobs yet.'}</div>` :
    `<div class="table-wrap"><table><thead><tr><th>Status</th><th>Node</th><th>What</th><th>Started</th></tr></thead><tbody>${
      jobs.map((j) => `<tr class="click" data-act="open-job" data-id="${j.id}"><td>${pill(j.status)}</td><td>${esc(j.node_name)}</td><td class="cmd"><button type="button" class="row-btn">${esc(j.command)}</button></td><td>${ago(j.created)}</td></tr>`).join('')
    }</tbody></table></div>${all.length > jobs.length ? `<div class="jobs-more"><button class="small" data-act="jobs-more">Show ${jobsMoreN(all.length - jobs.length)} more</button>${jobsMoreN(all.length - jobs.length) < all.length - jobs.length ? ` <span class="sub">${all.length - jobs.length} not shown</span>` : ''}</div>` : ''}`);
}
// A step at a time, and the rest at once when it is little more than a step.
const jobsMoreN = (left) => (left <= JOBS_STEP * 4 ? left : JOBS_STEP * 3);
$('jobs-node').addEventListener('change', () => { jobsNode = $('jobs-node').value; jobsLimit = JOBS_STEP; renderJobs(); });
$('jobs-status').addEventListener('change', () => { jobsStatus = $('jobs-status').value; jobsLimit = JOBS_STEP; renderJobs(); });
$('jobs-bg').addEventListener('change', () => { jobsLimit = JOBS_STEP; renderJobs(); });

// sideResizer puts a drag handle on the left edge of a right-hand side panel
// (the project's Threads panel, the chats list). Dragging, or the arrow keys on
// the focused handle, set the panel width; it is clamped to [min, max] and so the
// main column keeps at least keepMain pixels, and remembered per browser under
// key. Double-click or Enter resets to def. The width is the CSS variable cssVar
// on wrap, so the narrow-screen layouts in style.css (overlay, sheet) ignore it.
function sideResizer(opts) {
  const { wrap, panel, cssVar, keepMain = 420, label, key, def, min, max, frac } = opts; // frac: with nothing saved, the panel takes this share of the wrap (a task or thread gets most of the room); def is the fallback while the wrap is hidden
  const h = document.createElement('div');
  h.className = 'side-resize';
  h.tabIndex = 0;
  h.setAttribute('role', 'separator');
  h.setAttribute('aria-orientation', 'vertical');
  h.setAttribute('aria-label', label || 'Resize the panel');
  h.title = 'Drag to resize · double-click to reset';
  panel.prepend(h);
  const dflt = () => { const w = wrap.getBoundingClientRect().width; return frac && w ? Math.round(w * frac) : def; };
  let auto = true; // nothing saved: the width follows dflt() as the window changes
  let dragging = false; // the pointer has the width: a redraw or a window resize must not put the old one back
  const follow = () => { if (!dragging) apply(auto ? dflt() : width, false); };
  const load = () => { let v = 0; try { const n = parseInt(localStorage.getItem(key), 10); if (n > 0) v = n; } catch (e) { /* storage optional */ } auto = !v; return v || dflt(); };
  const hi = () => Math.max(min, Math.min(max, wrap.getBoundingClientRect().width - keepMain));
  const clamp = (w) => Math.round(Math.max(min, Math.min(hi(), w)));
  let width = load();
  const apply = (w, save) => {
    width = w;
    const shown = wrap.getBoundingClientRect().width ? clamp(w) : w;
    wrap.style.setProperty(cssVar, shown + 'px');
    h.setAttribute('aria-valuemin', String(min)); h.setAttribute('aria-valuemax', String(Math.round(hi())));
    h.setAttribute('aria-valuenow', String(shown));
    if (save) { auto = w === dflt(); try { if (auto) localStorage.removeItem(key); else localStorage.setItem(key, String(w)); } catch (e) { /* only for this visit */ } }
  };
  apply(width, false);
  h.addEventListener('pointerdown', (e) => {
    if (e.button !== 0) return;
    e.preventDefault();
    h.setPointerCapture(e.pointerId);
    dragging = true;
    document.body.classList.add('side-resizing');
    const right = wrap.getBoundingClientRect().right;
    const move = (ev) => apply(clamp(right - ev.clientX), false);
    const up = () => {
      h.removeEventListener('pointermove', move); h.removeEventListener('pointerup', up); h.removeEventListener('pointercancel', up);
      document.body.classList.remove('side-resizing');
      dragging = false;
      apply(width, true);
    };
    h.addEventListener('pointermove', move); h.addEventListener('pointerup', up); h.addEventListener('pointercancel', up);
  });
  h.addEventListener('dblclick', () => apply(dflt(), true));
  h.addEventListener('keydown', (e) => {
    const step = e.shiftKey ? 64 : 16, cur = clamp(width);
    let w = null;
    if (e.key === 'ArrowLeft') w = cur + step; // the panel is on the right: left widens it
    else if (e.key === 'ArrowRight') w = cur - step;
    else if (e.key === 'Home') w = min;
    else if (e.key === 'End') w = hi();
    else if (e.key === 'Enter') w = dflt();
    if (w === null) return;
    e.preventDefault();
    apply(e.key === 'Enter' ? dflt() : clamp(w), true);
  });
  window.addEventListener('resize', follow);
  return { reset: () => apply(dflt(), true), refresh: follow };
}
