'use strict';
// A file opened from a project thread stays beside it (fileview.js draws the file): the thread keeps its place and its
// message box, the file takes the rest of the window. From a thread in the right pane the file covers what is left of the
// pane; from a conversation in the middle it takes the right side. On a narrow window it covers the page, as elsewhere.
// Here too: finding words in the file, copying it, and quoting a selected part in the message box.

const FV_CHAT_W = 420, FV_MIN_W = 480; // the conversation beside a file, and the least room worth giving the file
const FV_QUOTE = 4000; // characters of a quoted part
const FV_TOOLS = `<button class="fv-btn fv-quote" type="button" hidden></button><input class="fv-find" type="search" placeholder="Find" aria-label="Find in this file" autocomplete="off" spellcheck="false" hidden><span class="fv-found" role="status"></span><button class="fv-btn fv-copy" type="button" hidden>Copy</button>`;

// fvBesideOpen decides where a file opened from link a goes: true when it is being shown beside its thread. fv.to says
// where a quote goes: the thread in the pane, or this page's own message box.
function fvBesideOpen(a) {
  const inMsgs = !!a.closest('#chat-msgs');
  if (EMBED && inMsgs) {
    const list = fv.list.map(({ url, dl, name, file, kind, path }) => ({ url, dl, name, file, kind, path }));
    embedTell({ view: list, at: fv.i });
    return true;
  }
  fv.to = inMsgs ? 'chat' : '';
  fvBeside(inMsgs && page === 'project' && pjWide() ? 'right' : '');
  return false;
}
// side '' covers the page. The widths are set here: the sidebar can be dragged.
function fvBeside(side) {
  if (side === 'right') {
    const left = Math.max(0, $('pj-wrap').getBoundingClientRect().left), w = innerWidth - left - FV_CHAT_W;
    if (w < FV_MIN_W) side = ''; else document.documentElement.style.setProperty('--fv-w', w + 'px');
  }
  fv.side = side;
  document.documentElement.classList.toggle('fv-left', side === 'left');
  document.documentElement.classList.toggle('fv-right', side === 'right');
  if (fv.el) { fv.el.classList.toggle('beside', !!side); fv.el.toggleAttribute('aria-modal', !side); if (!side) fv.el.setAttribute('aria-modal', 'true'); }
}
window.addEventListener('resize', () => { if (fv.el && fv.side) fvBeside(pjWide() ? fv.side : ''); });

const FV_KINDS = ['img', 'video', 'audio', 'csv', 'json', 'text'];
// What the frame of a thread asks of the page around it. True when it was one of these.
function threadViewMessage(d) {
  if (d.step === 1 || d.step === -1) { pjStep(d.step); return true; }
  if (d.esc && fv.el) { fvClose(); return true; }
  if (!Array.isArray(d.view)) return false;
  const ours = (u) => { try { return new URL(u, location.href).origin === location.origin; } catch (e) { return false; } };
  const on = d.view[d.at], list = d.view.filter((e) => e && ours(e.url) && ours(e.dl) && FV_KINDS.includes(e.kind));
  if (!list.includes(on)) return true;
  if (fv.el) fvClose();
  fv.list = list; fv.i = list.indexOf(on); fv.to = 'frame';
  fvStart(); fvBeside('left');
  return true;
}

// ---------- find, copy, quote ----------
const fvStage = () => fv.el && fv.el.querySelector('.fv-stage');
const fvTextEl = () => fv.el && fv.el.querySelector('.fv-code, .fv-table');
let fvHits = [], fvHit = -1;
function fvToolsReset() {
  fv.text = ''; fvHits = []; fvHit = -1; fvMark();
  if (!fv.el) return;
  fv.el.querySelectorAll('.fv-find, .fv-copy, .fv-quote').forEach((x) => { x.hidden = true; });
  fv.el.querySelector('.fv-find').value = ''; fv.el.querySelector('.fv-found').textContent = '';
  fv.el.classList.toggle('beside', !!fv.side);
}
function fvToolsReady() { // the text is on the page
  fv.el.querySelector('.fv-find').hidden = false; fv.el.querySelector('.fv-copy').hidden = false;
}
// The found places are drawn with the browser's own highlights, so the text on the page is not taken apart; a browser
// without them selects the current one.
function fvMark() {
  if (typeof Highlight !== 'function' || !CSS.highlights) return;
  CSS.highlights.delete('fv-find'); CSS.highlights.delete('fv-cur');
  if (!fvHits.length) return;
  CSS.highlights.set('fv-find', new Highlight(...fvHits));
  if (fvHit >= 0) { const h = new Highlight(fvHits[fvHit]); h.priority = 1; CSS.highlights.set('fv-cur', h); }
}
const FV_HITS = 2000;
function fvFind(q) {
  const box = fvTextEl(); fvHits = []; fvHit = -1;
  if (box && q) {
    const walk = document.createTreeWalker(box, NodeFilter.SHOW_TEXT, { acceptNode: (n) => (n.parentElement.closest('.ln') ? NodeFilter.FILTER_REJECT : NodeFilter.FILTER_ACCEPT) });
    const nodes = [], at = []; let all = '';
    for (let n = walk.nextNode(); n; n = walk.nextNode()) { nodes.push(n); at.push(all.length); all += n.data; if (box.matches('.fv-table')) all += '\n'; }
    // Same length as the text, so the places fit: a letter whose small form is longer stays as it is.
    const small = (s) => { const l = s.toLowerCase(); return l.length === s.length ? l : [...s].map((c) => (c.toLowerCase().length === c.length ? c.toLowerCase() : c)).join(''); };
    const text = small(all), want = small(q);
    let k = 0;
    const place = (o) => { while (k + 1 < at.length && at[k + 1] <= o) k++; return [nodes[k], o - at[k]]; };
    for (let i = text.indexOf(want); i >= 0 && fvHits.length < FV_HITS; i = text.indexOf(want, i + want.length)) {
      const r = document.createRange(), [a, b] = place(i), [c, d] = place(i + want.length - 1);
      r.setStart(a, b); r.setEnd(c, d + 1); fvHits.push(r);
    }
  }
  fvGo(fvHits.length ? 0 : -1, q);
}
function fvGo(i, q = 'x') {
  fvHit = i; fvMark();
  const n = fvHits.length;
  fv.el.querySelector('.fv-found').textContent = !q ? '' : !n ? 'Nothing found' : `${i + 1} of ${n === FV_HITS ? n + '+' : n}`;
  if (i < 0) return;
  const box = fvTextEl(), r = fvHits[i].getBoundingClientRect(), b = box.getBoundingClientRect();
  if (r.top < b.top + 30 || r.bottom > b.bottom - 30) box.scrollTop += r.top - b.top - b.height / 3;
  if (r.left < b.left + 60 || r.right > b.right - 30) box.scrollLeft += r.left - b.left - b.width / 3;
  if (typeof Highlight !== 'function' || !CSS.highlights) { const s = getSelection(); s.removeAllRanges(); s.addRange(fvHits[i]); }
}
let fvFindT = 0;
document.addEventListener('input', (e) => {
  if (!e.target.classList.contains('fv-find')) return;
  clearTimeout(fvFindT); const q = e.target.value; fvFindT = setTimeout(() => { if (fv.el) fvFind(q); }, 150);
});
document.addEventListener('keydown', (e) => {
  if (e.key !== 'Enter' || !e.target.classList.contains('fv-find') || e.isComposing) return;
  e.preventDefault();
  if (fvHits.length) fvGo((fvHit + (e.shiftKey ? -1 : 1) + fvHits.length) % fvHits.length);
});

// The selected part of the file as a quote with its lines, or null.
function fvSelected() {
  const box = fvTextEl(), s = getSelection();
  if (!box || !fv.to || !s.rangeCount || s.isCollapsed) return null;
  const r = s.getRangeAt(0);
  if (!box.contains(r.commonAncestorContainer)) return null;
  return r;
}
function fvQuoteText(r) {
  const box = fvTextEl(), e = fv.list[fv.i];
  const part = document.createElement('div'); part.append(r.cloneContents());
  part.querySelectorAll('.ln').forEach((x) => x.remove());
  let where = '`' + e.path.replace(/`/g, "'") + '`', text;
  if (box.matches('.fv-table')) text = [...part.querySelectorAll('tr')].map((tr) => [...tr.children].map((c) => c.textContent).join(', ')).join('\n') || part.textContent;
  else {
    text = part.textContent.replace(/\n$/, '');
    const lines = [...box.querySelectorAll('.ln')].filter((x) => r.comparePoint(x, 0) < 0).length, n = text.split('\n').length;
    const from = Math.max(1, lines);
    if (e.kind !== 'json') where += n > 1 ? `, lines ${from} to ${from + n - 1}` : `, line ${from}`; // JSON is laid out anew, so its lines are not the file's
  }
  if (text.length > FV_QUOTE) text = text.slice(0, FV_QUOTE) + '\n…';
  return `${where}:\n${text.split('\n').map((l) => '> ' + l).join('\n')}\n\n`;
}
document.addEventListener('selectionchange', () => {
  const b = fv.el && fv.el.querySelector('.fv-quote'); if (!b) return;
  b.hidden = !fvSelected(); b.textContent = chatProject || fv.to === 'frame' ? 'Quote in thread' : 'Quote in chat';
  if (fv.to === 'chat' && chatProject && !chatIsThread()) b.textContent = 'Quote in project chat';
});
document.addEventListener('mousedown', (e) => { if (e.target.closest && e.target.closest('.fv-quote')) e.preventDefault(); }); // the selection stays
document.addEventListener('click', async (e) => {
  const b = e.target.closest && e.target.closest('.fv-copy, .fv-quote'); if (!b || !fv.el) return;
  if (b.matches('.fv-copy')) { try { await copyText(fv.text); toast('Copied'); } catch (x) { toast('Select the text and copy it'); } return; }
  const r = fvSelected(); if (!r) return;
  const text = fvQuoteText(r); getSelection().removeAllRanges();
  if (fv.to === 'frame') { const w = $('pj-frame').contentWindow; w.focus(); w.postMessage({ outpost: true, quote: text }, location.origin); return; }
  if (!fv.side) fvClose();
  fvQuoteIn(text);
});
function fvQuoteIn(text) { chatBoxAdd(text); const b = $('chat-text'); b.focus(); b.setSelectionRange(b.value.length, b.value.length); b.scrollTop = b.scrollHeight; }
if (EMBED) window.addEventListener('message', (e) => {
  if (e.origin === location.origin && e.source === window.parent && e.data && e.data.outpost && typeof e.data.quote === 'string') fvQuoteIn(e.data.quote);
});

// The files a thread's task wrote, under its line: each opens beside the thread.
function pjFileChips(t, f) {
  const files = (f && f.files) || [];
  if (!files.length || WORKING.includes(t.status)) return '';
  const chip = (p) => {
    const u = `/api/tasks/${encodeURIComponent(t.id)}/file?path=${encodeURIComponent(p)}`, name = p.split('/').pop();
    return `<a class="pj-file" href="${esc(u)}&amp;view=1" target="_blank" rel="noopener" data-view data-view-name="${esc(name)}" data-view-path="${esc(p)}" data-view-dl="${esc(u)}&amp;download=1" ${/\.svg$/i.test(p) ? 'data-view-kind="text"' : ''} title="${esc(p)}"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-doc"/></svg><span dir="auto">${esc(name)}</span></a>`;
  };
  const rest = (f.files_n || files.length) - files.length;
  return `<div class="pj-files-row">${files.map(chip).join('')}${rest > 0 ? `<a class="pj-file more" href="${pjTaskHref(t)}">and ${rest} more</a>` : ''}</div>`;
}
