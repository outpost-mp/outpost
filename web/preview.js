'use strict';
// Live preview: HTML pages, SVG images, Mermaid diagrams and long Markdown
// documents in answers show as a card; Open shows them in a side panel with
// Preview and Code, versions, Download and Save to project. The preview runs in
// a sandboxed iframe (/preview/frame, preview.go): scripts run, but with no
// network, no cookies and no access to Outpost.

const PV_LABEL = { html: 'HTML', svg: 'SVG', mermaid: 'Mermaid', md: 'Markdown' };
let pvItems = [];      // previewable things on the page now; data-pv indexes this
let pvCur = null;      // { list: [items of the same name], i }
let pvTab = 'preview';
let pvSeq = 0;

function pvSlug(s, fallback) {
  const t = String(s || '').toLowerCase().replace(/[^\p{L}\p{M}\p{N}]+/gu, '-').replace(/^-+|-+$/g, ''), v = cut(t, 40, '');
  return v || fallback;
}

// pvBlocks returns the closed code blocks in a text as { lang, code }, by the rule that draws the answer (markdown.js): a
// block ends at a line with only its own marks, at least as many as it began with. So the card has all that the answer shows.
function pvBlocks(text) {
  if (!/```|~~~/.test(text || '')) return [];
  const out = [], lines = String(text).replace(/\r\n?/g, '\n').split('\n');
  for (let i = 0; i < lines.length; i++) {
    const at = /^(?:\s|>|[-*+]\s|\d{1,9}[.)]\s)*/.exec(lines[i])[0], f = mdFence(lines[i].slice(at.length)); // in a list or a quote too
    if (!f) continue;
    const quoted = at.includes('>'), pad = at.replace(/\t/g, '    ').replace(/^.*> ?/, '').length, body = [];
    let j = i + 1;
    for (; j < lines.length; j++) {
      const l = quoted ? lines[j].replace(/^\s*> ?/, '') : lines[j], n = mdIndent(l.replace(/\t/g, '    ')), c = /^\s*(`{3,}|~{3,})\s*$/.exec(l);
      if (c && c[1][0] === f[1][0] && c[1].length >= f[1].length && n <= pad + 3) break;
      body.push(mdCut(l, Math.min(pad, n)));
    }
    if (j === lines.length) break; // still being written
    out.push({ lang: /^[\w+-]*/.exec(f[2])[0].toLowerCase(), code: body.join('\n') + '\n' });
    i = j;
  }
  return out;
}
// pvFind returns the previewable code blocks in one answer.
function pvFind(text) {
  const out = [];
  for (const { lang, code } of pvBlocks(text)) {
    const t = code.trim();
    let kind = '';
    if (lang === 'mermaid') kind = 'mermaid';
    else if (lang === 'svg' || (['', 'xml', 'html'].includes(lang) && /^(<\?xml[^>]*>\s*)?<svg[\s>]/i.test(t))) kind = 'svg';
    else if ((lang === 'html' || lang === 'htm' || lang === '') && /<!doctype html|<html[\s>]|<body[\s>]/i.test(t)) kind = 'html';
    else if ((lang === 'md' || lang === 'markdown') && t.length > 400) kind = 'md';
    if (!kind) continue;
    let name;
    if (kind === 'html') { const ti = /<title[^>]*>([^<]*)<\/title>/i.exec(t); name = pvSlug(ti && ti[1], 'page') + '.html'; }
    else if (kind === 'md') { const h = /^#\s+(.+)$/m.exec(t); name = pvSlug(h && h[1], 'document') + '.md'; }
    else if (kind === 'svg') name = 'image.svg';
    else name = 'diagram.mmd';
    out.push({ kind, name, text: code });
  }
  return out;
}

// pvReset starts a new page render; pvCollect adds an answer's items with their
// version numbers (items with the same name in one conversation are versions).
function pvReset() { pvItems = []; }
function pvCollect(text) {
  return pvFind(text).map((it) => {
    const prev = pvItems.filter((x) => x.name === it.name);
    it.ver = prev.length + 1;
    it.idx = pvItems.length;
    pvItems.push(it);
    return it;
  });
}
function pvCards(items) {
  if (!items.length) return '';
  return `<div class="pv-cards">${items.map((it) => {
    const total = pvItems.filter((x) => x.name === it.name).length;
    const size = new Blob([it.text]).size;
    return `<div class="pv-card"><span class="pv-ic" aria-hidden="true">${it.kind === 'mermaid' ? '◇' : it.kind === 'md' ? '¶' : '▣'}</span><div class="pv-card-t"><b class="mono">${esc(it.name)}</b><span class="muted">${PV_LABEL[it.kind]} · ${bytes(size)}${total > 1 || it.ver > 1 ? ` · version ${it.ver}` : ''}</span></div><button class="small primary" data-pv="${it.idx}">Open</button></div>`;
  }).join('')}</div>`;
}

// pvFile opens a task or project file (.html, .svg, .md, .mmd) in the panel.
function pvKindOf(path) {
  const ext = String(path).split('.').pop().toLowerCase();
  return { html: 'html', htm: 'html', svg: 'svg', md: 'md', markdown: 'md', mmd: 'mermaid', mermaid: 'mermaid' }[ext] || '';
}
function pvFile(path, text) {
  const kind = pvKindOf(path);
  if (!kind) return;
  pvShow([{ kind, name: path.split('/').pop(), text, ver: 1 }], 0);
}

// pvPlaces names what is open on the page: its item, and the conversation or task in it.
const pvPlaces = () => [page + '/' + (pageArg || ''), ...[paneTask && 'task/' + paneTask, paneChat && 'chat/' + paneChat].filter(Boolean)];
function pvShow(list, i) {
  pvCur = { list, i, at: pvPlaces() };
  pvTab = 'preview';
  $('pv-panel').classList.remove('hidden');
  document.body.classList.add('pv-open');
  pvDraw();
}
function pvClose() { // does nothing when the panel is not open
  if (!pvCur) return;
  pvCur = null; pvSend = null;
  closeModal('modal-pv-save');
  $('pv-panel').classList.add('hidden');
  document.body.classList.remove('pv-open');
  $('pv-frame').src = 'about:blank';
}

function pvDraw() {
  const it = pvCur.list[pvCur.i];
  $('pv-name').textContent = it.name;
  const sel = $('pv-ver');
  sel.classList.toggle('hidden', pvCur.list.length < 2);
  setHTML('pv-ver', pvCur.list.map((x, j) => `<option value="${j}" ${j === pvCur.i ? 'selected' : ''}>Version ${j + 1} of ${pvCur.list.length}</option>`).join(''));
  $('pv-tab-preview').classList.toggle('on', pvTab === 'preview');
  $('pv-tab-code').classList.toggle('on', pvTab === 'code');
  $('pv-tab-preview').setAttribute('aria-pressed', String(pvTab === 'preview'));
  $('pv-tab-code').setAttribute('aria-pressed', String(pvTab === 'code'));
  $('pv-code').classList.toggle('hidden', pvTab !== 'code');
  $('pv-frame').classList.toggle('hidden', pvTab !== 'preview');
  $('pv-save').classList.toggle('hidden', !pvProjects().length);
  if (pvTab === 'code') { setHTML('pv-code', numbered(it.text, it.name)); return; }
  pvLoad(it);
}

function pvDark() { return document.documentElement.dataset.theme === 'dark' || (!document.documentElement.dataset.theme && matchMedia('(prefers-color-scheme: dark)').matches); }

// pvMsg is what the frame gets: Mermaid source, a whole HTML page, or (SVG and
// Markdown) a body plus a small stylesheet that the frame wraps into a page.
function pvMsg(it) {
  const dark = pvDark();
  if (it.kind === 'mermaid') return { kind: 'mermaid', code: it.text, dark };
  if (it.kind === 'html') return { kind: 'html', html: it.text };
  let css = `html{color-scheme:${dark ? 'dark' : 'light'}}body{margin:0;font:15px/1.6 system-ui,sans-serif;background:${dark ? '#1b1c20' : '#fff'};color:${dark ? '#e6e6e6' : '#1d1d1f'}}`;
  if (it.kind === 'svg') return { kind: 'page', css: css + 'body{display:grid;place-items:center;min-height:100vh}svg{max-width:100%;height:auto}', body: it.text };
  css += `main{max-width:760px;margin:0 auto;padding:20px 24px}pre{background:${dark ? '#26272c' : '#f4f4f5'};padding:10px;border-radius:6px;overflow:auto}code{font-family:ui-monospace,monospace;font-size:.92em}table{border-collapse:collapse}td,th{border:1px solid #8884;padding:4px 8px}img{max-width:100%}a{color:#3b82f6}`;
  return { kind: 'page', css, body: `<main>${md(it.text)}</main>` };
}

// The frame says when it is ready. It says so for every document it opens: when the panel changes quickly, the one that was
// just replaced may still say it, and the one that comes next must get its text too.
let pvSend = null;
window.addEventListener('message', (e) => {
  const w = $('pv-frame').contentWindow;
  if (pvSend && e.source === w && e.data && e.data.outpostPreview === 'ready') w.postMessage(pvSend, '*'); // the frame's origin is opaque, so '*'
});
function pvLoad(it) {
  pvSend = pvMsg(it);
  // A fresh frame for every show: the text of the one before, written while its frame was already leaving, stopped the
  // frame from going on in Firefox, and the older version stayed on screen. It also leaves nothing for Back to step through.
  const old = $('pv-frame'), f = old.cloneNode(false);
  f.src = '/preview/frame?n=' + ++pvSeq;
  old.replaceWith(f);
}

function pvDownload() {
  const it = pvCur.list[pvCur.i];
  const a = document.createElement('a');
  a.href = URL.createObjectURL(new Blob([it.text], { type: 'text/plain' }));
  a.download = it.name;
  document.body.appendChild(a); a.click(); a.remove();
  setTimeout(() => URL.revokeObjectURL(a.href), 2000);
}

const pvProjects = () => (projects || []).filter(pjCanEdit); // one shared for use only takes no files
function pvSaveOpen() {
  const it = pvCur.list[pvCur.i];
  setHTML('pv-save-proj', pvProjects().map((p) => `<option value="${esc(p.id)}" ${page === 'project' && pageArg === p.id ? 'selected' : ''}>${esc(p.name)}</option>`).join(''));
  if (page === 'project' && pvProjects().some((p) => p.id === pageArg)) $('pv-save-proj').value = pageArg; // the same list is not drawn again, and would keep the last choice
  $('pv-save-path').value = it.name;
  openModal('modal-pv-save');
  $('pv-save-path').focus();
}
async function pvSave() {
  const it = pvCur.list[pvCur.i], id = $('pv-save-proj').value, path = $('pv-save-path').value.trim();
  if (!path) { toast('Write a file name first'); $('pv-save-path').focus(); return; }
  if (!id) return;
  try {
    const r = await post(`/api/projects/${encodeURIComponent(id)}/file`, { path, content: it.text });
    closeModal('modal-pv-save');
    toast(`${r.replaced ? 'Replaced' : 'Saved'} ${r.path} in ${(projectById(id) || {}).name || 'the project'}`);
  } catch (e) { toast(e.message); }
}

document.addEventListener('click', (e) => {
  const b = e.target.closest('[data-pv]');
  if (!b) return;
  e.preventDefault();
  const it = pvItems[+b.dataset.pv];
  if (!it) return;
  const list = pvItems.filter((x) => x.name === it.name);
  pvShow(list, list.indexOf(it));
});
$('pv-x').onclick = pvClose;
// Another page: what the panel shows belongs to the one before. It stays while the same chat, task or project is open. A
// moment later, so that the page has changed (route in app.js, after the question about unsaved changes).
window.addEventListener('hashchange', () => setTimeout(() => { if (pvCur && !pvPlaces().some((x) => pvCur.at.includes(x))) pvClose(); }, 0));
$('pv-tab-preview').onclick = () => { pvTab = 'preview'; pvDraw(); };
$('pv-tab-code').onclick = () => { pvTab = 'code'; pvDraw(); };
$('pv-ver').onchange = () => { pvCur.i = +$('pv-ver').value; pvDraw(); };
$('pv-dl').onclick = pvDownload;
$('pv-save').onclick = pvSaveOpen;
$('pv-save-go').onclick = pvSave;
document.addEventListener('keydown', (e) => { if (e.key === 'Escape' && !e.defaultPrevented && pvCur && loginFor === null && !document.querySelector('.overlay:not(.hidden)')) { e.preventDefault(); pvClose(); } });
