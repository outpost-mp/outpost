'use strict';
// Image attachments, Check cluster, node logs, diagnostics, storage. Plain script, no modules: shares globals with app.js and loads after it (see index.html).


// ---------- image attachments (row 19) ----------
// Images become data URIs in memory and go with the message; the controller
// keeps them with the task. Big photos are scaled down first (Claude takes 5 MB per image).
const IMG_MAX = 5, IMG_TYPES = ['image/png', 'image/jpeg', 'image/webp', 'image/gif', 'image/bmp', 'image/tiff'];
function readImage(file) {
  return new Promise((resolve, reject) => {
    const fr = new FileReader();
    fr.onerror = () => reject(new Error(file.name + ': could not read'));
    fr.onload = () => {
      if (file.size <= 4 * 1024 * 1024 || file.type === 'image/gif') return resolve({ name: file.name || 'image', data: fr.result });
      const img = new Image();
      img.onerror = () => resolve({ name: file.name, data: fr.result });
      img.onload = () => {
        const k = Math.min(1, 2048 / Math.max(img.width, img.height)), c = document.createElement('canvas');
        c.width = Math.round(img.width * k); c.height = Math.round(img.height * k);
        const g = c.getContext('2d');
        g.fillStyle = '#fff'; g.fillRect(0, 0, c.width, c.height); // JPEG has no transparency: without this it turns black
        g.drawImage(img, 0, 0, c.width, c.height);
        resolve({ name: (file.name || 'image').replace(/\.\w+$/, '') + '.jpg', data: c.toDataURL('image/jpeg', 0.85) });
      };
      img.src = fr.result;
    };
    fr.readAsDataURL(file);
  });
}
// visionProblem says why a planner cannot read images, or '' if it can (or we cannot tell here; the controller checks again).
// 'chat:auto' (the Chat page's Auto) asks whether any ready node has a vision model loaded.
function visionProblem(planner) {
  if (planner === 'chat:auto') {
    if (!state || !models) return '';
    const ok = state.nodes.some((n) => n.heartbeat && n.heartbeat.loaded_model && (models.models.find((m) => m.name === n.heartbeat.loaded_model) || {}).vision);
    return ok ? '' : 'No node has a Vision model loaded, so nothing can read this image. Load Qwen3.6 or Gemma 4 from the Models page, or pick a node that has one.';
  }
  if (planner === 'chat:cloud') return ''; // Claude reads them; for an OpenRouter model the controller checks
  if (!planner || !planner.startsWith('node:')) return '';
  const n = state && state.nodes.find((x) => 'node:' + x.id === planner), hb = n && n.heartbeat;
  const name = hb && hb.loaded_model;
  if (!name) return 'The local planner has no model loaded, so it cannot read images.';
  const m = models && models.models.find((x) => x.name === name);
  if (m && m.vision) return '';
  if (!models) return '';
  return `${name} cannot read images. Load a Vision model (Qwen3.6 or Gemma 4 from the Models page) on that node, or plan with Claude or OpenRouter.`;
}
// Documents (chat only): read into text by the controller (docextract.go).
const DOC_MAX = 5, DOC_EXT = /(\.(pdf|doc|dot|xls|xlt|ppt|pps|pot|docx|docm|dotx|dotm|xlsx|xlsm|xltx|xltm|xlsb|numbers|pages|key|pptx|pptm|potx|ppsx|odt|ods|odp|rtf|epub|zip|tar|tgz|tbz2|gz|csv|tsv|msg|mbox|txt|md|markdown|json|jsonl|ndjson|ya?ml|toml|ini|cfg|conf|env|properties|xml|html?|css|svg|log|sql|sh|bash|zsh|ps1|bat|py|m?js|cjs|tsx?|jsx|go|rs|c|h|cc|cpp|hpp|java|kt|swift|rb|php|cs|lua|pl|r|scala|dart|vue|svelte|tex|rst|diff|patch|gradle|tf|proto|graphql|scad|ics|ical|vcf|srt|vtt|eml|ipynb|geojson|gpx|kml|plist|org|adoc|asciidoc|mdx|hcl|tfvars|nix|cmake|groovy|zig|jl|exs?|erl|hs|ml|clj|fs|vb|sol|asm|xaml|csproj)|(^|\/)(dockerfile|makefile))$/i;
function readDoc(file) {
  return new Promise((resolve, reject) => {
    const fr = new FileReader();
    fr.onerror = () => reject(new Error(file.name + ': could not read'));
    fr.onload = () => resolve({ name: file.name, size: file.size, data: fr.result });
    fr.readAsDataURL(file);
  });
}
// Long pastes become a text attachment instead of filling the box (chat only).
const PASTE_CHARS = 4000, PASTE_LINES = 60;
function pasteName(t, n) {
  let ext = 'txt';
  const h = t.trimStart();
  if (/^[\[{]/.test(h)) { try { JSON.parse(t); ext = 'json'; } catch (e) {} }
  if (ext === 'txt') {
    if (/^#!.*\b(ba|z)?sh\b/.test(h)) ext = 'sh';
    else if (/^package \w+/m.test(t) && /^func /m.test(t)) ext = 'go';
    else if (/^\s*(def |class |import \w+|from \w+ import )/m.test(t) && !/[;{]\s*$/m.test(t)) ext = 'py';
    else if (/^\s*(const |let |function |import .* from )/m.test(t)) ext = 'js';
    else if (/^<\?xml|^<[a-z!][^>]*>/i.test(h)) ext = 'xml';
    else if (/^[\w.-]+:\s*\S?.*\n(\s+[\w-]+:|- )/.test(h)) ext = 'yaml';
    else if (/^# .+\n/.test(h) || /^\s*[-*] .+\n.*^\s*[-*] /m.test(t)) ext = 'md';
  }
  return `pasted${n > 1 ? '-' + n : ''}.${ext}`;
}
function textDataURL(t) {
  const b = new TextEncoder().encode(t); let bin = '';
  for (let i = 0; i < b.length; i += 0x8000) bin += String.fromCharCode.apply(null, b.subarray(i, i + 0x8000));
  return 'data:text/plain;base64,' + btoa(bin);
}
function imageAttach(pre, getPlanner, warnEl, withDocs) {
  let items = [], docs = [], gen = 0; // gen: clear() raises it, so files still waiting to be read are dropped with the rest
  const strip = $(pre + '-imgs'), file = $(pre + '-file'), box = $(pre + '-text');
  function refresh() {
    setHTML(strip, items.map((it, i) => it.busy ? `<span class="doc-chip busy"><span class="doc-n" dir="auto">${esc(it.name)}</span> <span class="muted">${esc(it.busy)}</span><button type="button" data-i="${i}" aria-label="Stop and remove ${esc(it.name)}">×</button></span>` : `<span class="img-chip"><img src="${it.data}" alt=""><button type="button" data-i="${i}" aria-label="Remove image">×</button></span>`).join('') +
      docs.map((d, i) => `<span class="doc-chip${d.text != null ? ' pasted' : ''}${d.busy ? ' busy' : ''}"${d.text != null ? ` data-p="${i}" tabindex="0" role="button" title="Preview or edit"` : ''}><span aria-hidden="true"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-doc"/></svg></span> <span class="doc-n" dir="auto">${esc(d.name)}</span> <span class="muted">${d.busy ? esc(d.busy) : (d.text != null ? d.text.split('\n').length + ' lines · ' : '') + bytes(d.size)}</span>${d.busy && d.progress != null ? `<progress max="100" value="${Math.round((d.progress || 0) * 100)}" aria-label="Transcribing"></progress>` : ''}<button type="button" data-d="${i}" aria-label="${d.busy ? 'Stop and remove' : 'Remove'} ${esc(d.name)}">×</button></span>`).join(''));
    const w = items.length ? visionProblem(getPlanner()) : '';
    warnEl.textContent = w; warnEl.classList.toggle('hidden', !w);
    if (withDocs && chatCur && chatCur.busy) chatButtons(); // a file alone can be queued
  }
  // hold keeps the place of something being read or fetched, so busy() knows of it and a message does not leave without it.
  // Its chip shows only when it takes a while. When it was removed or cleared meanwhile, what was read is dropped.
  async function hold(list, d, read) {
    list().push(d);
    const slow = setTimeout(refresh, 250);
    let got = null;
    try { got = await read(); } catch (e) { if (list().includes(d)) toast(e.message, 5000); }
    clearTimeout(slow);
    const i = list().indexOf(d);
    if (i >= 0) list().splice(i, 1, ...(got ? [got] : []));
  }
  const allItems = () => items, allDocs = () => docs;
  async function add(files) {
    const at = gen;
    for (const f of files) {
      if (at !== gen) return;
      if (withDocs && typeof speechIsAudio === 'function' && speechIsAudio(f)) { speechAttach(f, { docs: () => docs, refresh }); continue; } // transcript document (speech.js)
      if (withDocs && DOC_EXT.test(f.name || '')) {
        if (docs.length >= DOC_MAX) { toast(`At most ${DOC_MAX} documents per message`, 4000); continue; }
        if (f.size > 25 * 1024 * 1024) { toast(`${f.name} is over 25 MB`, 4000); continue; }
        await hold(allDocs, { name: f.name, size: f.size, busy: 'Reading…' }, () => readDoc(f));
        continue;
      }
      if (/^image\/hei[cf]/.test(f.type) || /\.hei[cf]$/i.test(f.name || '')) { toast(`${f.name || 'That photo'} is a HEIC photo (the iPhone camera format), which is not read. Save or share it as JPEG and send that`, 5000); continue; }
      if (!IMG_TYPES.includes(f.type)) { toast(`${f.name || 'That file'} is not ${withDocs ? 'an image, a document (PDF, Word, Excel, CSV) or a text or code file such as JSON' : 'a PNG, JPEG, WebP, GIF, BMP or TIFF image'}`, 4000); continue; }
      if (items.length >= IMG_MAX) { toast(`At most ${IMG_MAX} images per message`, 4000); continue; } // documents after it still go
      await hold(allItems, { name: f.name || 'Image', busy: 'Reading…' }, () => readImage(f));
    }
    refresh();
  }
  $(pre + '-attach').onclick = () => file.click();
  file.onchange = () => { add([...file.files]); file.value = ''; };
  function addPasted(t) {
    if (docs.length >= DOC_MAX) return false;
    const n = docs.filter((d) => d.text != null).length + 1;
    docs.push({ name: pasteName(t, n), size: new Blob([t]).size, data: textDataURL(t), text: t });
    refresh(); return true;
  }
  let lastPaste = null;
  box.addEventListener('paste', (e) => {
    if (!withDocs || !e.clipboardData || [...e.clipboardData.files].length) return;
    const t = e.clipboardData.getData('text/plain');
    if (t.length <= PASTE_CHARS && t.split('\n').length <= PASTE_LINES) return;
    if (new Blob([t]).size > 5 * 1024 * 1024) return; // huge: leave it to the browser
    if (addPasted(t)) { e.preventDefault(); lastPaste = { text: t, doc: docs[docs.length - 1], at: Date.now(), val: box.value }; }
  });
  // Ctrl+Z straight after a paste puts the text back inline.
  box.addEventListener('keydown', (e) => {
    if (!lastPaste || !(e.ctrlKey || e.metaKey) || e.shiftKey || e.key.toLowerCase() !== 'z') return;
    const lp = lastPaste; lastPaste = null;
    const i = docs.indexOf(lp.doc);
    if (i < 0 || Date.now() - lp.at > 15000 || box.value !== lp.val) return;
    e.preventDefault(); docs.splice(i, 1); refresh();
    box.focus(); document.execCommand('insertText', false, lp.text);
  });
  box.addEventListener('input', () => { lastPaste = null; });
  let editing = null; // the document itself: its place in the row changes when one before it goes away
  function openPaste(i) {
    editing = docs[i]; $('paste-name').textContent = docs[i].name; $('paste-text').value = docs[i].text; openModal('modal-paste'); $('paste-text').focus();
  }
  if (withDocs) {
  $('paste-save').onclick = () => {
    const d = editing, i = docs.indexOf(d); if (i < 0) return closeModal('modal-paste');
    const t = $('paste-text').value;
    if (!t.trim()) docs.splice(i, 1); else { d.text = t; d.size = new Blob([t]).size; d.data = textDataURL(t); }
    closeModal('modal-paste'); refresh();
  };
  $('paste-inline').onclick = () => {
    const i = docs.indexOf(editing); if (i < 0) return closeModal('modal-paste');
    docs.splice(i, 1); closeModal('modal-paste'); refresh();
    box.focus(); document.execCommand('insertText', false, $('paste-text').value);
  };
  $('paste-remove').onclick = () => { docs = docs.filter((d) => d !== editing); closeModal('modal-paste'); refresh(); };
  }
  strip.addEventListener('click', (e) => { if (e.target.closest('button')) return; const c = e.target.closest('.doc-chip[data-p]'); if (c) openPaste(+c.dataset.p); });
  strip.addEventListener('keydown', (e) => { if (e.key !== 'Enter' && e.key !== ' ') return; const c = e.target.closest('.doc-chip[data-p]'); if (c && e.target === c) { e.preventDefault(); openPaste(+c.dataset.p); } });
  strip.onclick = (e) => {
    const b = e.target.closest('button[data-i]'); if (b) { items.splice(+b.dataset.i, 1); refresh(); return; }
    const d = e.target.closest('button[data-d]'); if (d) { docs.splice(+d.dataset.d, 1); refresh(); }
  };
  const wanted = (f) => f.type.startsWith('image/') || (withDocs && (DOC_EXT.test(f.name || '') || (typeof speechIsAudio === 'function' && speechIsAudio(f))));
  box.addEventListener('paste', (e) => { const fs = [...(e.clipboardData ? e.clipboardData.files : [])].filter(wanted); if (fs.length) { e.preventDefault(); add(fs); } });
  // Chat: the whole chat window takes drops, not just the composer.
  const comp = (withDocs && box.closest('.chat-main')) || box.closest('.composer, .chat-compose');
  comp.addEventListener('dragover', (e) => { if ([...(e.dataTransfer.types || [])].includes('Files')) { e.preventDefault(); e.dataTransfer.dropEffect = 'copy'; comp.classList.add('drop-on'); } });
  comp.addEventListener('dragleave', (e) => { if (!comp.contains(e.relatedTarget)) comp.classList.remove('drop-on'); });
  comp.addEventListener('drop', (e) => { comp.classList.remove('drop-on'); const fs = [...e.dataTransfer.files]; if (fs.length) { e.preventDefault(); add(fs); } }); // add() says why a file is not taken
  async function addLink(url) {
    if (docs.length >= DOC_MAX) { toast(`At most ${DOC_MAX} documents per message`, 4000); return; }
    await hold(allDocs, { name: url, size: 0, busy: 'Fetching…' }, () => post('/api/chats/doc-url', { url }));
    refresh();
  }
  // put gives back files of a message that was not sent after all.
  function put(im, dc) {
    items = items.concat(im); docs = docs.concat(dc.map((d) => ({ ...d, size: atob(d.data.slice(d.data.indexOf(',') + 1)).length })));
    refresh();
  }
  return { put, addLink, payload: () => items.filter((i) => !i.busy).map((i) => ({ name: i.name, data: i.data })), busy: () => docs.concat(items).some((d) => d.busy), docs: () => docs.filter((d) => !d.busy).map((d) => ({ name: d.name, data: d.data, web: d.web || undefined })), clear: () => { gen++; items = []; docs = []; refresh(); }, refresh,
    // mark: what a message takes along; drop removes just that once it was accepted. swap puts other images in the box and gives back those it held.
    mark: () => items.concat(docs).filter((d) => !d.busy), drop: (m) => { items = items.filter((x) => !m.includes(x)); docs = docs.filter((x) => !m.includes(x)); refresh(); }, swap: (l) => { const was = items.filter((x) => !x.busy); gen++; items = l || []; refresh(); return was; } };
}
const tmImg = imageAttach('tm', () => taskDetail && taskDetail.planner, $('tm-img-warn'));
const chatImg = imageAttach('chat', () => { const v = $('chat-node').value || 'auto'; if (v === 'planner') { const p = pickDefault().planner; return p.startsWith('node:') ? p : p === 'auto' ? 'chat:auto' : 'chat:cloud'; } return v === 'auto' ? 'chat:auto' : v.startsWith('cloud:') ? 'chat:cloud' : 'node:' + v; }, $('chat-img-warn'), true);
const tmDraft = Drafts.bind($('tm-text'), $('tm-draft'));

const copySay = (text) => copyText(text).then(() => toast('Copied'), (e) => toast('Not copied: ' + e.message));

// ---- Check cluster (clustercheck.go) ----
let checkTimer = null;
const CHECK_COLS = [['model', 'Model call'], ['command', 'Command'], ['port', 'File port'], ['disk', 'Disk'], ['clock', 'Clock'], ['version', 'Version']];
const CHECK_ICON = { ok: '✓', warn: '!', fail: '✗', skip: '–', pending: '·', running: '…' };
function renderCheck(ck) {
  const rows = ck.rows || [];
  if (!rows.length) { setHTML('check-body', '<p class="muted">No nodes yet.</p>'); setHTML('check-notes', ''); return; }
  const cell = (st) => {
    if (!st) return '<td></td>';
    const cls = { ok: 'done', warn: 'warn', fail: 'failed', skip: 'pending', pending: 'pending', running: 'running' }[st.state] || 'pending';
    return `<td class="ck-cell st-${cls}"><span class="ck-icon" aria-hidden="true">${CHECK_ICON[st.state] || ''}</span> ${esc(st.text || (st.state === 'running' ? 'checking' : st.state === 'pending' ? 'waiting' : ''))}<span class="sr-only"> (${esc(st.state)})</span></td>`;
  };
  setHTML('check-body', `<div class="ck-wrap"><table class="ck-table"><thead><tr><th>Node</th>${CHECK_COLS.map(([, l]) => `<th>${l}</th>`).join('')}</tr></thead><tbody>${rows.map((r) =>
    r.online ? `<tr><td><b>${esc(r.name)}</b></td>${CHECK_COLS.map(([k]) => cell(r.steps[k])).join('')}</tr>`
      : `<tr class="muted"><td><b>${esc(r.name)}</b></td><td colspan="${CHECK_COLS.length}">${esc(r.offline || 'offline')}: not checked</td></tr>`).join('')}</tbody></table></div>`);
  const notes = rows.flatMap((r) => r.notes || []);
  setHTML('check-notes', notes.length ? notes.map((n) => `<div class="note ${n.level === 'bad' ? 'bad' : 'warn'} u6">${esc(n.text)}${n.fix ? `<div class="codebox u4"><span>${esc(n.fix)}</span><button data-copytext="${esc(n.fix)}">Copy</button></div>` : ''}</div>`).join('')
    : (ck.running ? '' : '<div class="note good u6">Everything checked is working.</div>'));
  $('check-when').textContent = ck.running ? 'Checking…' : ck.ended ? `Checked ${ago(ck.ended)}` : '';
  $('check-again').disabled = !!ck.running;
}
async function pollCheck(again) {
  clearTimeout(checkTimer);
  if ($('modal-check').classList.contains('hidden')) return;
  try { const ck = await api('/api/cluster/check'); renderCheck(ck); if (ck.running) checkTimer = setTimeout(pollCheck, 1000); }
  catch (e) {
    if (again !== true) toast(e.message);
    if ($('check-again').disabled && e.message !== SIGNED_OUT) checkTimer = setTimeout(() => pollCheck(true), 3000); // a check is running: ask again, or the button stays dead
  }
}
async function startCheck() {
  try { renderCheck(await post('/api/cluster/check')); } catch (e) { toast(e.message); }
  pollCheck();
}
$('btn-check').onclick = async () => {
  openModal('modal-check');
  let ck = null;
  try { ck = await api('/api/cluster/check'); } catch (e) {}
  // Show the last run if it is recent or still going; otherwise start a new one.
  if (ck && (ck.running || (ck.ended && srvNow() - new Date(ck.ended) < 5 * 60e3))) { renderCheck(ck); pollCheck(); } else startCheck();
};
$('check-again').onclick = startCheck;
$('modal-check').addEventListener('click', (e) => { const b = e.target.closest('[data-copytext]'); if (b) copySay(b.dataset.copytext); });

// ---- Links between nodes (controller_links.go) ----
// A link under 1 Gbit/s or over 2 ms is slow for pooling: every generated word crosses it.
const linkSlow = (l) => !l.error && (l.mbps < 1000 || l.rtt_ms > 2);
const linkSpeed = (mbps) => (mbps >= 1000 ? (mbps / 1000).toFixed(1) + ' Gbit/s' : Math.round(mbps) + ' Mbit/s');
let linkTimer = null;
function renderLinks(r) {
  $('check-links-box').classList.toggle('hidden', !!state && state.nodes.filter((n) => n.online).length < 2); // a link needs two nodes
  $('check-links-test').classList.toggle('hidden', $('check-links-box').classList.contains('hidden'));
  const rows = r.links || [];
  setHTML('check-links', rows.length ? `<table class="mini"><thead><tr><th>From → to</th><th>Speed</th><th>Delay</th><th>Measured</th></tr></thead><tbody>${rows.map((l) => l.error
    ? `<tr><td>${esc(l.from_name)} → ${esc(l.to_name)}</td><td colspan="2" class="muted">${esc(l.error)}</td><td>${ago(l.at)}</td></tr>`
    : `<tr><td>${esc(l.from_name)} → ${esc(l.to_name)}</td><td>${linkSpeed(l.mbps)}${linkSlow(l) ? ' <span class="hint warn-text">slow</span>' : ''}</td><td>${l.rtt_ms.toFixed(1)} ms</td><td>${ago(l.at)}</td></tr>`).join('')}</tbody></table>`
    : '<p class="muted">Not tested yet.</p>');
  $('check-links-test').disabled = !!r.running;
}
async function pollLinks() {
  clearTimeout(linkTimer);
  if ($('modal-check').classList.contains('hidden')) return;
  try { const r = await api('/api/links'); renderLinks(r); if (r.running) linkTimer = setTimeout(pollLinks, 1500); } catch (e) { // the table stays as it was
    if ($('check-links-test').disabled && e.message !== SIGNED_OUT) linkTimer = setTimeout(pollLinks, 3000); // a test is running
  }
}
$('check-links-test').onclick = async () => {
  try { await post('/api/links/test', {}); toast('Testing links…'); } catch (e) { toast(e.message); }
  pollLinks();
};
$('btn-check').addEventListener('click', pollLinks);

// ---- Node logs (node_ask.go) ----
let logsTimer = null, logsNodeId = null, logsSeq = 0; // logsSeq: the newest request; the answer of an older one is of another source or length
function openLogs(id) {
  logsNodeId = id;
  $('logs-node').textContent = nodeName(nodeById(id));
  $('logs-out').textContent = 'Loading…';
  openModal('modal-logs'); fetchLogs(true);
}
async function fetchLogs(scrollEnd) {
  clearTimeout(logsTimer);
  const id = logsNodeId, seq = ++logsSeq;
  if (!id) return;
  const out = $('logs-out'), atBottom = scrollEnd || out.scrollTop + out.clientHeight >= out.scrollHeight - 20;
  try {
    const r = await api(`/api/nodes/${id}/logs?source=${$('logs-src').value}&lines=${$('logs-lines').value}`);
    if (id !== logsNodeId || seq !== logsSeq) return;
    $('logs-note').textContent = r.note || ''; $('logs-note').classList.toggle('hidden', !r.note);
    if (out.textContent !== (r.text || '')) { out.textContent = r.text || ''; if (atBottom) out.scrollTop = out.scrollHeight; }
  } catch (e) {
    if (id !== logsNodeId || seq !== logsSeq) return;
    $('logs-note').textContent = e.message; $('logs-note').classList.remove('hidden');
  }
  if ($('logs-follow').checked && logsNodeId === id) logsTimer = pollLater(() => fetchLogs(false), 2000);
}
$('logs-src').onchange = () => fetchLogs(true);
$('logs-lines').onchange = () => fetchLogs(true);
$('logs-follow').onchange = () => fetchLogs(false);
$('logs-copy').onclick = () => copySay($('logs-out').textContent);

// ---- Diagnostics (diagnostics.go) ----
$('dg-download').onclick = async () => {
  const b = $('dg-download'); b.disabled = true; toast('Collecting diagnostics…', 8000);
  try {
    const r = await send('/api/diagnostics', { method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ node_logs: $('dg-node').checked, tray_logs: $('dg-tray').checked, prompts: $('dg-prompts').checked }) });
    if (!r.ok) throw new Error(failText(r, await r.json().catch(() => null)));
    const a = document.createElement('a'); a.href = URL.createObjectURL(await r.blob());
    a.download = (r.headers.get('Content-Disposition') || '').split('filename=')[1]?.replace(/"/g, '') || 'outpost-diagnostics.zip'; a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 10e3);
    toast('Diagnostics downloaded');
  } catch (e) { toast(e.message); } finally { b.disabled = false; }
};

// ---- Storage (storage.go) ----
const ST_PARTS = [['tasks', 'Tasks'], ['chats', 'Chats'], ['chat_images', 'Chat images'], ['chat_docs', 'Chat documents'], ['chat_runs', 'Chat code files'], ['models', 'Models'], ['releases', 'Releases and updates'], ['runtime', 'llama.cpp builds'], ['projects', 'Projects'], ['stash', 'Artifacts'], ['other', 'Settings, logs and keys']];
// Hover, keyboard focus or tap on a bar segment shows a tooltip (native title is slow and absent on touch).
(function () {
  const bar = $('st-bar'), host = bar.parentElement; host.classList.add('st-host');
  const tip = document.createElement('div'); tip.className = 'st-tip hidden'; host.appendChild(tip);
  const show = (e) => {
    const sp = e.target.closest && e.target.closest('#st-bar > span'); if (!sp) return;
    tip.textContent = sp.dataset.tip; tip.classList.remove('hidden');
    const h = host.getBoundingClientRect(), r = sp.getBoundingClientRect(), w = tip.offsetWidth;
    tip.style.left = Math.max(0, Math.min(h.width - w, r.left - h.left + r.width / 2 - w / 2)) + 'px';
    tip.style.top = (bar.offsetTop - tip.offsetHeight - 6) + 'px';
  };
  const hide = () => tip.classList.add('hidden');
  bar.addEventListener('mouseover', show); bar.addEventListener('focusin', show); bar.addEventListener('click', show);
  bar.addEventListener('mouseleave', hide); bar.addEventListener('focusout', hide);
  document.addEventListener('click', (e) => { if (!bar.contains(e.target)) hide(); });
})();
function renderStorage(s) {
  const used = s.total ? s.total - s.free : 0, ours = Object.values(s.parts || {}).reduce((a, b) => a + b, 0);
  const others = Math.max(0, used - ours);
  const segs = ST_PARTS.map(([k, l], i) => [l, (s.parts || {})[k] || 0, `st-c${i}`]).concat([['Other files on this disk', others, 'st-cx'], ['Free', s.free, 'st-free']]);
  const pct = (b) => s.total ? (100 * b / s.total) : 0;
  setHTML('st-bar', segs.filter(([, b]) => b > 0).map(([l, b, c]) => `<span class="${c} w${Math.max(1, Math.round(pct(b)))}" tabindex="0" data-tip="${esc(l)}: ${bytes(b)} (${pct(b) < 1 ? '<1' : pct(b).toFixed(0)}% of disk)"></span>`).join(''));
  setHTML('st-legend', `<span class="${s.low ? 'st-failed' : ''}"><b>${bytes(s.free)}</b> free of ${bytes(s.total)} (${pct(s.free).toFixed(0)}%)</span>` +
    segs.slice(0, -1).filter(([, b]) => b > 0).map(([l, b, c]) => `<span><i class="st-dot ${c}"></i>${esc(l)} ${bytes(b)}</span>`).join(''));
  $('st-on').checked = s.cleanup_days > 0; $('st-days').value = s.cleanup_days || 30; $('st-builds').checked = !!s.cleanup_builds;
  const parts = [];
  if (s.cleanup_days > 0) parts.push(s.reclaimable ? `${bytes(s.reclaimable)} can be freed now.` : 'Nothing to clean up right now.');
  if (s.last_cleanup) parts.push(`Last clean-up ${ago(s.last_cleanup)}: freed ${bytes(s.last_freed)} from ${s.last_tasks} task(s).`);
  $('st-status').textContent = parts.join(' ');
  $('st-run').disabled = !(s.cleanup_days > 0);
}
async function loadStorage() { try { const s = await api('/api/storage'), unsaved = SaveBar.unsaved(); renderStorage(s); SaveBar.putBack(unsaved); } catch (e) {} }
async function saveStorage(run) {
  const days = $('st-on').checked ? parseInt($('st-days').value, 10) || 0 : 0;
  if (run && days < 1) { toast('Turn clean-up on and choose the days first'); return; } // this also saves the form, and nothing would be cleaned
  if (days < 1 && $('st-on').checked) { toast('Choose the number of days first, or turn clean-up off.', 4000); return; } // 0 would switch it off
  if (run && !await askConfirm(`Remove old round copies${$('st-builds').checked ? ', build outputs' : ''} and screenshots of tasks finished more than ${days} days ago?`)) return;
  try { const s = await post('/api/storage', { cleanup_days: days, cleanup_builds: $('st-builds').checked, run }); renderStorage(s); toast(run ? `Freed ${bytes(s.last_freed)}` : 'Saved'); return true; }
  catch (e) { toast(e.message); }
}
$('st-save').onclick = () => saveStorage(false);
$('st-run').onclick = async () => { if (await saveStorage(true)) SaveBar.saved($('st-run')); }; // it saves the form too

// Chats by size: what each chat takes, with clearing of the files its code made, or deleting it.
async function loadStorageChats() {
  const el = $('st-chats');
  try {
    const r = await api('/api/storage/chats');
    setHTML('st-chats', ((r.chats || []).length ? r.chats.map((c) => `<div class="st-chat-row">
      <a class="st-chat-t" href="#/chat/${esc(c.id)}">${esc(c.title || 'Chat')}</a>
      <span class="sub st-chat-s">${bytes(c.total)}${c.images ? ` · images ${bytes(c.images)}` : ''}${c.docs ? ` · documents ${bytes(c.docs)}` : ''}${c.runs ? ` · code files ${bytes(c.runs)}` : ''} · ${ago(c.updated)}</span>
      <span class="st-chat-b">${c.runs ? `<button class="small" data-st-clear="${esc(c.id)}">Clear code files</button>` : ''}<button class="small danger" data-st-del="${esc(c.id)}" data-st-title="${esc(c.title || 'Chat')}">Delete</button></span></div>`).join('') : '<p class="hint">No chats.</p>')
      + (r.chats_total > (r.chats || []).length ? `<p class="hint">The ${r.chats.length} largest of ${r.chats_total} chats.</p>` : ''));
  } catch (e) { setHTML(el, `<p class="hint">${esc(e.message)}</p>`); }
}
$('st-chats-btn').onclick = () => {
  const el = $('st-chats'), show = el.classList.contains('hidden');
  el.classList.toggle('hidden', !show); $('st-chats-btn').setAttribute('aria-expanded', String(show));
  if (show) loadStorageChats();
};
$('st-chats').addEventListener('click', async (e) => {
  const clr = e.target.closest('[data-st-clear]'), del = e.target.closest('[data-st-del]');
  try {
    if (clr) {
      const r = await post('/api/storage/chats/clear-runs', { id: clr.dataset.stClear });
      toast(r.busy ? 'That chat is answering; try again when it is done' : `Freed ${bytes(r.freed)}`);
    } else if (del) {
      if (!await askConfirm(`Delete the chat “${del.dataset.stTitle}” with its images, documents and files? This cannot be undone.`)) return;
      await api('/api/chats/' + del.dataset.stDel, { method: 'DELETE' }); toast('Chat deleted');
    } else return;
    loadStorageChats(); loadStorage();
  } catch (err) { toast(err.message); }
});
$('st-runs-old').onclick = async () => {
  const days = parseInt($('st-runs-days').value, 10) || 0;
  if (days < 1) { toast('Choose the number of days first'); return; }
  if (!await askConfirm(`Remove the files made by code in chats not used for ${days} days? The conversations, code and output text stay; only the downloadable files go.`)) return;
  try {
    const r = await post('/api/storage/chats/clear-runs', { older_than_days: days });
    toast(r.chats ? `Freed ${bytes(r.freed)} from ${r.chats} chat${r.chats === 1 ? '' : 's'}` : 'Nothing to clear');
    loadStorage(); if (!$('st-chats').classList.contains('hidden')) loadStorageChats();
  } catch (e) { toast(e.message); }
};
