'use strict';
// The file viewer: a file opened from a chat, a project or Artifacts is shown over the page,
// in the same Outpost window, instead of in a new browser tab. Pictures and video sit on a dark
// backdrop; sound gets a player; text, code, Markdown and logs are shown with line numbers;
// JSON is laid out (pretty-printed) when it parses; CSV and TSV become a table.
// ← and → (or the side buttons) step through the other viewable files on the same page, in
// page order. Esc, a click on the backdrop or ✕ closes it. Download and Open in new tab are
// in the top bar; Ctrl/⌘/Shift-click and middle-click still open the browser tab as before.
//
// What opens here, with one delegated click listener so new links need no wiring:
//  - a thumbnail: an <img> or <video> inside a same-origin <a target="_blank">;
//  - any same-origin link with data-view (data-view-name names the file when the URL does not,
//    data-view-src a URL to show when href is a download one, data-view-dl a separate download URL) whose file type can be shown here.
//    Types that cannot (PDF, Word, archives, models) keep the link's own behaviour.
// Add data-no-view to a link to opt out. Text is read up to FV_MAX bytes; the rest is
// left for Download. Nothing is rendered as HTML, so a file cannot run script in the page.

const FV_MAX = 2 * 1024 * 1024;
const FV_SKIP = /\.(pdf|docx?|xlsx?|xlsm|pptx?|pptm|odt|ods|odp|rtf|epub|zip|gz|tgz|tar|7z|rar|xz|bz2|zst|exe|msi|dll|so|dylib|bin|gguf|safetensors|stl|3mf|iso|img|dmg|woff2?|ttf|otf)$/i;
const fv = { list: [], i: 0, el: null, back: null, seq: 0 };

// The kind of viewer a file name needs: img, video, audio, csv, json or text.
function fvKind(name) {
  if (/\.(png|jpe?g|gif|webp|bmp|avif|ico|svg)$/i.test(name)) return 'img';
  if (/\.(mp4|m4v|webm|mov|ogv)$/i.test(name)) return 'video';
  if (/\.(mp3|wav|ogg|oga|m4a|flac|opus)$/i.test(name)) return 'audio';
  if (/\.(csv|tsv)$/i.test(name)) return 'csv';
  if (/\.(json|jsonl|ndjson|geojson)$/i.test(name)) return 'json';
  return 'text';
}

// The file's own name: data-view-name, the download attribute, the URL's name= or file=
// parameter, or the last part of its path.
function fvName(a) {
  const media = a.querySelector('img, video');
  if (a.dataset.viewName) return a.dataset.viewName;
  if (a.getAttribute('download')) return a.getAttribute('download');
  try {
    const u = new URL(a.href, location.href);
    const q = u.searchParams.get('name') || u.searchParams.get('file');
    if (q) return q.split('/').pop();
    const last = decodeURIComponent(u.pathname.split('/').pop() || '');
    if (/\.\w{1,6}$/.test(last)) return last;
  } catch (e) { /* fall through */ }
  return (media && media.getAttribute('alt')) || a.getAttribute('title') || 'file';
}

function fvLink(a) {
  if (!a || !a.href || a.hasAttribute('data-no-view')) return false;
  try { if (new URL(a.href, location.href).origin !== location.origin) return false; } catch (e) { return false; }
  if (a.target === '_blank' && a.querySelector('img, video')) return true;
  return a.hasAttribute('data-view') && !FV_SKIP.test(fvName(a));
}

// Each viewable link becomes an entry: what to fetch, what to call it, how to show it.
function fvEntry(a) {
  const media = a.querySelector('img, video'), file = fvName(a);
  const kind = media ? (media.tagName === 'VIDEO' ? 'video' : 'img') : fvKind(file);
  const name = /\.\w{1,6}$/.test(file) ? file : (a.getAttribute('title') || file);
  return { a, url: a.dataset.viewSrc || a.getAttribute('href'), dl: a.dataset.viewDl || a.getAttribute('href'), name, file, kind: a.dataset.viewKind || kind, path: a.dataset.viewPath || name };
}

function fvOpen(a) {
  const scope = a.closest('[data-view-scope]') || a.closest('main, .modal') || document;
  fv.list = [...scope.querySelectorAll('a[href]')].filter((x) => fvLink(x) && (x === a || x.offsetParent !== null)).map(fvEntry);
  fv.i = fv.list.findIndex((e) => e.a === a);
  if (fv.i < 0) { fv.list = [fvEntry(a)]; fv.i = 0; }
  if (fvBesideOpen(a)) return; // beside the thread it was opened from (filebeside.js)
  fvStart();
}

function fvStart() {
  fv.back = document.activeElement;
  if (!fv.el) {
    fv.el = document.createElement('div');
    fv.el.id = 'fileview';
    fv.el.className = 'fv';
    fv.el.setAttribute('role', 'dialog');
    fv.el.setAttribute('aria-modal', 'true');
    fv.el.setAttribute('aria-label', 'File viewer');
    fv.el.innerHTML = `<div class="fv-bar"><span class="fv-name" dir="auto"></span><span class="fv-n"></span><span class="spacer"></span>${FV_TOOLS}
      <a class="fv-btn fv-dl" download data-no-view>Download</a><a class="fv-btn fv-tab" target="_blank" rel="noopener" data-no-view>Open in new tab</a>
      <button class="fv-btn fv-x" type="button" aria-label="Close" title="Close (Esc)">✕</button></div>
      <button class="fv-nav fv-prev" type="button" aria-label="Previous file" title="Previous (←)">‹</button>
      <div class="fv-stage"></div>
      <button class="fv-nav fv-next" type="button" aria-label="Next file" title="Next (→)">›</button>`;
    fv.el.addEventListener('click', (e) => {
      if (e.target.closest('.fv-x') || e.target === fv.el || e.target.classList.contains('fv-stage')) fvClose();
      else if (e.target.closest('.fv-prev')) fvStep(-1);
      else if (e.target.closest('.fv-next')) fvStep(1);
    });
    document.body.appendChild(fv.el);
    fvBeside(fv.side || ''); // the side was chosen before there was an element
  }
  fvShow();
  fv.el.querySelector('.fv-x').focus();
}

// Reads a file's text, stopping at FV_MAX bytes so a huge log cannot freeze the page.
async function fvText(url) {
  const r = await send(url);
  if (!r.ok) {
    let m = await r.text();
    try { m = JSON.parse(m).error || m; } catch (e) { /* plain text */ }
    throw new Error(m || httpFail(r.status));
  }
  if (!r.body || !r.body.getReader) { const t = await r.text(); return { text: t.slice(0, FV_MAX), cut: t.length > FV_MAX }; }
  const rd = r.body.getReader(), parts = [];
  let n = 0, cut = false;
  for (;;) {
    const { done, value } = await rd.read();
    if (done) break;
    parts.push(value); n += value.length;
    if (n >= FV_MAX) { cut = true; rd.cancel().catch(() => {}); break; }
  }
  const all = new Uint8Array(Math.min(n, FV_MAX));
  let o = 0;
  for (const p of parts) { const take = Math.min(p.length, all.length - o); all.set(p.subarray(0, take), o); o += take; if (o >= all.length) break; }
  return { text: new TextDecoder('utf-8').decode(all), cut };
}

async function fvShow() {
  const e = fv.list[fv.i], seq = ++fv.seq;
  const stage = fv.el.querySelector('.fv-stage');
  fv.el.classList.toggle('fv-doc', !(e.kind === 'img' || e.kind === 'video'));
  fv.el.querySelector('.fv-name').textContent = e.name;
  fv.el.querySelector('.fv-n').textContent = fv.list.length > 1 ? `${fv.i + 1} of ${fv.list.length}` : '';
  const dl = fv.el.querySelector('.fv-dl');
  dl.href = e.dl; dl.setAttribute('download', e.file);
  fv.el.querySelector('.fv-tab').href = e.url;
  fv.el.querySelectorAll('.fv-nav').forEach((b) => { b.hidden = fv.list.length < 2; });
  stage.textContent = ''; stage._h = null; fvToolsReset();
  if (e.kind === 'img' || e.kind === 'video' || e.kind === 'audio') {
    const m = document.createElement(e.kind);
    m.src = e.url;
    if (e.kind === 'img') m.alt = e.name; else { m.controls = true; m.preload = 'metadata'; }
    stage.appendChild(m);
    return;
  }
  setHTML(stage, '<div class="fv-page"><p class="muted">Loading…</p></div>');
  let got;
  try { got = await fvText(e.url); } catch (err) {
    if (seq === fv.seq) setHTML(stage, `<div class="fv-page"><p class="bad">${esc(err.message)}</p></div>`);
    return;
  }
  if (seq !== fv.seq || !fv.el) return; // another file was picked meanwhile
  const { text, cut } = got; fv.text = text.includes('\u0000') ? '' : text;
  const more = cut ? `<p class="hint">Showing the first ${bytes(FV_MAX)}. Download the file for the rest.</p>` : '';
  if (text.includes('\u0000')) {
    setHTML(stage, '<div class="fv-page"><p class="muted">A binary file, so there is nothing to read here. Use Download to save it.</p></div>');
    return;
  }
  if (e.kind === 'csv') {
    const rows = fbParseCSV(text, /\.tsv$/i.test(e.file) ? '\t' : ',', 1001);
    const [h, ...body] = rows.slice(0, 1000);
    const capped = rows.length > 1000 ? '<p class="hint">Showing the first 1000 rows. Download the file for all of them.</p>' : '';
    setHTML(stage, `<div class="fv-page"><div class="fb-table fv-table"><table><thead><tr>${(h || []).map((c) => `<th>${esc(c)}</th>`).join('')}</tr></thead><tbody>${body.map((r) => `<tr>${r.map((c) => `<td title="${esc(c)}">${esc(c)}</td>`).join('')}</tr>`).join('')}</tbody></table></div>${capped}${more}</div>`);
    fvReadable(stage.querySelector('.fv-table'), e.name); fvToolsReady();
    return;
  }
  let shown = text, path = e.file;
  if (e.kind === 'json' && !cut) {
    try { shown = fvJSON(text); } catch (err) { /* JSON Lines or broken JSON: show as written */ }
    if (!/\.json$/i.test(path)) path += '.json';
  }
  setHTML(stage, `<div class="fv-page">${more}<pre class="out code fv-code">${numbered(shown, path)}</pre></div>`);
  fvReadable(stage.querySelector('.fv-code'), e.name); fvToolsReady();
}

// The part that scrolls takes the focus, so Page Down, End and the arrows move the text. Not when a button the person chose
// has it: ✕ has it from the start.
function fvReadable(el, name) {
  el.tabIndex = 0; el.setAttribute('role', 'region'); el.setAttribute('aria-label', name);
  const a = document.activeElement;
  if (!a || a === document.body || a.closest('.fv-x')) el.focus({ preventScroll: true });
}

// fvJSON lays JSON out over lines. It works on the text, not on the parsed values, so long numbers, 1.0 and repeated
// keys stay as they are in the file. Throws when the text is not JSON.
function fvJSON(text) {
  JSON.parse(text);
  const toks = text.match(/"(?:[^"\\]|\\.)*"|[{}[\],:]|[^\s{}[\],:"]+/g) || [];
  let out = '', deep = 0;
  const line = () => '\n' + '  '.repeat(deep);
  toks.forEach((t, i) => {
    if (t === '{' || t === '[') { out += t; if (toks[i + 1] !== '}' && toks[i + 1] !== ']') { deep++; out += line(); } }
    else if (t === '}' || t === ']') { if (toks[i - 1] !== '{' && toks[i - 1] !== '[') { deep--; out += line(); } out += t; }
    else if (t === ',') out += ',' + line();
    else if (t === ':') out += ': ';
    else out += t[0] === '"' ? JSON.stringify(JSON.parse(t)) : t;
  });
  return out;
}

function fvStep(d) {
  if (fv.list.length < 2) return;
  fv.i = (fv.i + d + fv.list.length) % fv.list.length;
  fvShow();
}

function fvClose() {
  if (!fv.el) return;
  fvToolsReset(); fvBeside('');
  fv.el.remove();
  fv.el = null;
  fv.list = [];
  fv.seq++;
  if (fv.back && document.contains(fv.back)) fv.back.focus();
}

// Capture phase, so page handlers that skip new-tab links, or that start a download, never see the click.
document.addEventListener('click', (e) => {
  if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
  const a = e.target.closest && e.target.closest('a');
  if (!fvLink(a) || (fv.el && fv.el.contains(a))) return;
  e.preventDefault();
  e.stopPropagation();
  fvOpen(a);
}, true);

document.addEventListener('keydown', (e) => {
  if (!fv.el || loginFor !== null) return; // under the sign-in page it takes no keys
  if (e.altKey || e.ctrlKey || e.metaKey) return; // the browser's own: Alt+← is Back
  if (composing(e)) return; // the Esc or arrow of an input method
  const out = fv.side && !fv.el.contains(e.target) && e.target !== document.body; // beside a thread the rest of the page keeps its keys
  if (out && e.key !== 'Escape' || e.target.classList.contains('fv-find') && e.key !== 'Escape' && e.key !== 'Tab') return;
  // Beside a thread, whatever is open over the page takes Esc first: a dialog, a menu, the / list, the help card.
  if (fv.side && !fv.el.contains(e.target) && (document.querySelector('.overlay:not(.hidden), .menu[open], .ctx-menu:not(.hidden), #chat-cmd-menu:not(.hidden), #chat-plus-menu:not(.hidden), #chat-ctx, #cn-pop')
    || e.target.id === 'chat-text' && $('chat-cmd').firstChild)) return;
  if (e.key === 'Escape') { e.preventDefault(); fvClose(); }
  else if (e.key === 'ArrowLeft' && !/^(VIDEO|AUDIO)$/.test(document.activeElement && document.activeElement.tagName)) fvStep(-1);
  else if (e.key === 'ArrowRight' && !/^(VIDEO|AUDIO)$/.test(document.activeElement && document.activeElement.tagName)) fvStep(1);
  else if (e.key === 'Tab' && fv.side) return; // the thread beside it can be reached
  else if (e.key === 'Tab') { // keep focus inside the viewer
    const f = [...fv.el.querySelectorAll('a, input:not([hidden]), button:not([hidden]), video, audio, [tabindex="0"]')];
    const k = f.indexOf(document.activeElement);
    const n = f[(k + (e.shiftKey ? -1 : 1) + f.length) % f.length];
    if (n) n.focus();
  } else return;
  e.preventDefault();
  e.stopPropagation();
}, true);

// Leaving the page (a route change) closes the viewer.
window.addEventListener('hashchange', fvClose);
