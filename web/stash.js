'use strict';
// Stash page (#/artifacts and #/artifacts/<id>): collections of resources (documents) that chats and tasks can search.
// The controller keeps the files; nodes only embed text in memory. Plain script, shares globals with app.js.

let shList = null, shDetail = null, shAt = 0, shBusyLoad = false, shBuilt = null, shHits = null, shFindSeq = 0, shAll = false, shUploading = '', shUploadTo = ''; // shUploadTo: the folder the upload goes to

const SH_STATUS = { empty: ['cancelled', 'Empty'], indexing: ['running', 'Indexing'], needs_reindex: ['skipped', 'Needs re-index'], ready: ['ready', 'Ready'] };
function shPill(v) {
  const [cls, text] = SH_STATUS[v.status] || ['cancelled', v.status];
  return pill(cls, v.status === 'indexing' && v.progress ? `${text} ${v.progress}%` : text);
}
const shModelLabel = (m) => String(m || '').replace(/-q\d.*$/, '').replace(/-/g, ' ');

let shSeq = 0; // the newest load; the answer of an older one is dropped (the address may have changed since)
async function shLoad(force) {
  if (page !== 'stash') return; // an upload or a change ended after the person left: pageArg is another page's now
  if (shBusyLoad && !force) return;
  shBusyLoad = true;
  const seq = ++shSeq, arg = pageArg;
  try {
    const d = await api(arg ? '/api/stash/' + encodeURIComponent(arg) : '/api/stash');
    if (seq !== shSeq) return;
    if (page !== 'stash') { shBusyLoad = false; return; }
    if (arg) shDetail = d; else shList = d;
    for (const s of arg ? [d.stash] : d.stashes) shNames[s.id] = s.name; // the chat's chips follow a new name
    shAt = Date.now();
  } catch (e) {
    if (seq !== shSeq) return;
    if (page !== 'stash') { shBusyLoad = false; return; }
    if (arg && e.status === 404) { location.hash = '#/artifacts'; }
    else if (arg ? !shDetail : !shList) setHTML('sh-root', `<div class="error-msg">${esc(e.message)}</div>`);
    shBusyLoad = false;
    return;
  }
  shBusyLoad = false;
  shRender();
}

function stashRoute() {
  shDetail = null; shBuilt = null; shHits = null; shFindSeq++; shAll = false;
  $('sh-root')._h = null;
  shAt = 0;
  shLoad(true);
}

// Called with every state poll: refresh quickly while something is indexing, slowly otherwise.
function stashTick() {
  const working = pageArg ? shDetail && shDetail.stash.status === 'indexing' : shList && shList.stashes.some((s) => s.status === 'indexing');
  if (Date.now() - shAt > (working ? 1500 : 10000)) shLoad();
}

function shRender() {
  if (page !== 'stash') return;
  if (pageArg) { if (shDetail) shRenderDetail(); return; }
  shBuilt = null;
  if (shList) shRenderList();
}

function shBanner(ready) {
  if (ready) return '';
  return `<div class="sh-banner"><span><b>No embedding model yet.</b> Searching Artifacts needs a small one (Nomic Embed Text, about 150 MB). It runs on a node's CPU and stays out of your chat model's way.${me.role === 'admin' ? '' : ' An admin has to add it.'}</span>${me.role === 'admin' ? '<span class="spacer"></span><button class="small primary" data-sh="add-embed">Add Nomic Embed Text</button>' : ''}</div>`;
}

// Files that an older version cut into passages: they still work, and are found better once cut again.
function shOldCut(s) {
  if (!s.old_cut || s.status !== 'ready') return '';
  return `<div class="sh-banner"><span><b>Search has improved since ${s.old_cut === s.resources ? 'these files were' : s.old_cut === 1 ? 'one of these files was' : s.old_cut + ' of these files were'} added.</b> Re-index to use headings, table columns and file names. Search keeps working meanwhile.</span><span class="spacer"></span><button class="small primary" data-sh="reindex" data-id="${esc(s.id)}">Re-index</button></div>`;
}

function shRenderList() {
  const d = shList;
  const rows = d.stashes.map((s) => {
    const stale = s.status === 'needs_reindex';
    const sub = s.status === 'indexing' ? `Indexing · ${s.resources} file${s.resources === 1 ? '' : 's'}`
      : stale ? 'Indexed with another embedding model than the one in use now. Search works again after re-indexing.'
        : [s.description, s.model ? shModelLabel(s.model) : ''].filter(Boolean).join(' · ');
    const prog = s.status === 'indexing' ? `<div class="sh-prog">${bar(s.progress)}</div>` : '';
    return `<div class="sh-row"><div><div class="sh-name">${esc(s.name)} ${shPill(s)}${s.failed ? ` <span class="pill st-failed">${s.failed} failed</span>` : ''}</div>
      <div class="sh-sub${stale ? ' warn' : ''}">${esc(sub)}</div>${prog}</div>
      <div class="sh-nums"><b>${s.resources} file${s.resources === 1 ? '' : 's'}</b>${s.passages} passage${s.passages === 1 ? '' : 's'} · ${bytes(s.bytes)}</div>
      <div class="btns">${stale ? `<button class="small primary" data-sh="reindex" data-id="${esc(s.id)}">Re-index</button>` : ''}<button class="small${stale ? '' : ' primary'}" data-sh="open" data-id="${esc(s.id)}">Open</button></div></div>`;
  }).join('');
  const body = rows ? `<div class="card sh-list">${rows}</div>`
    : `<div class="card sh-empty"><p><b>Drop files anywhere on this page to start</b></p><p class="sub wrap">PDF, Word, Excel, text, Markdown, CSV and code files go into a new folder, or <a href="#" data-sh="choose-first">choose files</a>. Select the folder in a chat to have answers drawn from it. Projects keep theirs with the project.</p><input type="file" id="sh-file-first" multiple hidden></div>`;
  setHTML('sh-root', `<div class="sh-top"><h1>Artifacts</h1><span class="spacer"></span><button class="primary" data-sh="new">＋ New folder</button></div>
    <p class="sh-lead">Documents your chats and tasks can search before they answer. Kept on the controller only: nodes keep none of it and nothing is sent to the cloud.</p>
    ${shBanner(d.embed_ready)}${body}`);
}

function shRenderDetail() {
  const { stash: s, resources: rs } = shDetail;
  if (shBuilt !== s.id) {
    shBuilt = s.id;
    $('sh-root')._h = null;
    $('sh-root').innerHTML = `<div class="sh-top"><a class="sh-back" id="sh-back" href="#/artifacts">‹ Artifacts</a></div>
      <div id="sh-d-head"></div><div id="sh-d-banner"></div>
      <div class="sh-grid">
        <div class="card"><h3>Files</h3>
          <div class="sh-drop" id="sh-drop"><b>Drop files here</b> or <a href="#" data-sh="choose">choose files</a><br><span class="sub wrap">PDF, Word, Excel, text, Markdown, CSV and code files · up to 50 MB each</span>
            <input type="file" id="sh-file" multiple hidden></div>
          <details class="sh-paste" id="sh-paste"><summary>Paste text instead</summary>
            <input id="sh-paste-name" placeholder="Name, for example Meeting notes" aria-label="Name for the pasted text" maxlength="80">
            <textarea id="sh-paste-text" placeholder="Paste or type the text" aria-label="Text to add"></textarea>
            <button class="small primary" data-sh="paste">Add text</button></details>
          <div id="sh-d-docs"></div>
          <details class="sh-adv" id="sh-adv"><summary>Advanced</summary><div id="sh-d-adv"></div></details>
        </div>
        <div class="card"><h3>Try a search</h3>
          <p class="sub wrap">See what a chat would find. Matches by meaning and by exact words together.</p>
          <form class="sh-q" id="sh-q"><input id="sh-q-in" placeholder="Ask something your documents answer" aria-label="Search this folder" autocomplete="off"><button class="small primary" type="submit">Search</button></form>
          <div id="sh-d-hits"></div></div>
      </div>`;
    shWire();
  }
  const back = $('sh-back');
  back.href = s.project_id ? '#/projects/' + s.project_id : '#/artifacts';
  back.textContent = s.project_id ? '‹ Project' : '‹ Artifacts';
  const resLine = `${s.resources} file${s.resources === 1 ? '' : 's'} · ${s.passages} passage${s.passages === 1 ? '' : 's'}${s.model ? ' · indexed with ' + shModelLabel(s.model) : ''}`;
  setHTML('sh-d-head', `<div class="sh-top"><h1>${esc(s.name)}</h1>${shPill(s)}<span class="spacer"></span>
      ${s.status === 'needs_reindex' || s.failed ? '<button class="small primary" data-sh="reindex" data-id="' + esc(s.id) + '">Re-index</button>' : ''}
      <button class="small" data-sh="rename">Rename</button><button class="small danger" data-sh="delete">Delete</button></div>
    <p class="sh-lead">${esc(s.description ? s.description + '. ' : '')}${resLine}.</p>`);
  setHTML('sh-d-banner', shBanner(shDetail.embed_ready) || shOldCut(s));
  const shown = shAll ? rs : rs.slice(0, 8);
  const rows = shown.map((r) => {
    let state;
    if (r.status === 'ready') state = `${r.passages} passage${r.passages === 1 ? '' : 's'}`;
    else if (r.status === 'failed') state = `<span title="${esc(r.error)}">${esc(r.error || 'failed')}</span>`;
    else state = r.status === 'indexing' && r.total ? `Indexing ${Math.round(100 * (r.done || 0) / r.total)}%` : 'Waiting';
    return `<tr><td><a href="/api/stash/${esc(s.id)}/resources/${esc(r.id)}/file" download="${esc(r.name)}" data-view title="${esc(r.name)}"><b>${esc(r.name)}</b></a>${r.warning ? `<div class="sub wrap">${esc(r.warning)}</div>` : ''}</td>
      <td class="n">${bytes(r.bytes)}</td><td class="${r.status === 'failed' ? 'bad' : 'n'}">${state}</td><td class="n"><a href="#" data-sh="remove" data-id="${esc(r.id)}" data-name="${esc(r.name)}">Remove</a></td></tr>`;
  }).join('');
  const more = rs.length > shown.length ? `<tr><td class="n" colspan="4"><a href="#" data-sh="all">Show ${rs.length - shown.length} more</a></td></tr>` : '';
  setHTML('sh-d-docs', (shUploading && shUploadTo === s.id ? `<p class="sub wrap" role="status">${esc(shUploading)}</p>` : '') + (rs.length ? `<table class="sh-docs">${rows}${more}</table>` : '<p class="sub">No files yet.</p>'));
  const sizes = [400, 800, 1200, 1600], overs = [0, 60, 120, 200];
  if (!sizes.includes(s.chunk_chars)) sizes.push(s.chunk_chars);
  if (!overs.includes(s.overlap)) overs.push(s.overlap);
  const opt = (arr, cur, unit) => arr.sort((a, b) => a - b).map((n) => `<option value="${n}"${n === cur ? ' selected' : ''}>${n} characters${n === cur && unit ? ' (current)' : ''}</option>`).join('');
  const adv = $('sh-d-adv');
  if (!adv.contains(document.activeElement)) {
    setHTML(adv, `<div class="opts"><label>Passage size<br><select class="small" id="sh-size">${opt(sizes, s.chunk_chars, true)}</select></label><label>Overlap<br><select class="small" id="sh-over">${opt(overs, s.overlap, true)}</select></label></div>
      <p class="sub wrap">Changing these re-indexes the folder. The defaults (800 and 120) suit most documents.</p>`);
  }
  shRenderHits();
}

// The words to mark. Text without spaces between words (Chinese, Japanese, Thai) is marked by pieces, as the controller searches it.
function shTerms(q) {
  const out = new Set();
  for (const w of fold(q).split(/[^\p{L}\p{M}\p{N}]+/u)) {
    for (const run of w.match(/[\u3040-\u30ff\u31f0-\u31ff\u3400-\u9fff\uac00-\ud7a3\u3005]+|[\u0e00-\u0eff\u1000-\u109f\u1780-\u17ff]+|[^\u3040-\u30ff\u31f0-\u31ff\u3400-\u9fff\uac00-\ud7a3\u3005\u0e00-\u0eff\u1000-\u109f\u1780-\u17ff]+/g) || []) {
      const n = /^[\u0e00-\u17ff]/.test(run) && !/^[\u1100-\u11ff]/.test(run) ? 3 : /^[\u3005-\ud7a3]/.test(run) ? 2 : 0;
      if (!n) { if (run.length >= 3) out.add(run); } else if (run.length <= n) out.add(run);
      else for (let i = 0; i + n <= run.length; i++) out.add(run.slice(i, i + n));
    }
  }
  return [...out].slice(0, 40);
}
const shMark = (text, q) => markWords(text, shTerms(q));
// shHits is the newest search: { q } while it runs, then { q, hits, note } or { q, error }.
function shRenderHits() {
  if (!shHits) { setHTML('sh-d-hits', '<p class="sub">Results show up here.</p>'); return; }
  if (shHits.error) { setHTML('sh-d-hits', `<div class="error-msg">${esc(shHits.error)}</div>`); return; }
  if (!shHits.hits) { setHTML('sh-d-hits', '<p class="sub" role="status">Searching…</p>'); return; }
  const list = shHits.hits.length ? shHits.hits.map((h) => `<button class="sh-hit" data-sh="passage" data-stash="${esc(h.stash)}" data-index="${h.index}"><div class="h"><b>${esc(h.resource)}</b> · ${h.p ? 'page ' + h.p : 'passage ' + h.n}<span class="sh-score" title="Relevance"><i class="${'w' + Math.round(100 * Math.min(1, Math.max(0.04, h.score)))}"></i></span></div>${shMark(cut(h.t, 360), shHits.q)}</button>`).join('')
    : '<p class="sub">Nothing matched. Try other words.</p>';
  setHTML('sh-d-hits', (shHits.note ? `<p class="sub wrap">${esc(shHits.note)}</p>` : '') + list);
}

// Results name a passage by its place in the folder: once passages went away or are cut again, a click would open another one.
function shHitsDrop() { shHits = null; shFindSeq++; }

async function shUpload(files, id = pageArg) {
  let i = 0, failed = 0;
  for (const f of files) {
    i++;
    shUploading = `Uploading ${i} of ${files.length}: ${f.name}`; shUploadTo = id;
    shRender();
    try {
      const at = signIns;
      const r = await send(`/api/stash/${encodeURIComponent(id)}/resources?name=${encodeURIComponent(f.name)}`, { method: 'POST', body: f });
      if (r.status === 401) { if (at === signIns) showLogin(); failed += files.length - i + 1; break; }
      if (!r.ok) { let b = null; try { b = await r.json(); } catch (e) {} failed++; toast(`${f.name}: ${failText(r, b)}`, 5000); }
    } catch (e) { failed++; toast(`${f.name}: ${e.message}`, 5000); }
  }
  shUploading = '';
  if (files.length - failed > 0) toast(`Added ${files.length - failed} file${files.length - failed === 1 ? '' : 's'}. Indexing starts now.`);
  shAt = 0;
  await shLoad(true);
  return files.length - failed;
}

function shWire() {
  const drop = $('sh-drop'), input = $('sh-file');
  const hasFiles = (e) => [...((e.dataTransfer && e.dataTransfer.types) || [])].includes('Files');
  drop.addEventListener('dragover', (e) => { if (hasFiles(e)) { e.preventDefault(); drop.classList.add('on'); } });
  drop.addEventListener('dragleave', () => drop.classList.remove('on'));
  drop.addEventListener('drop', () => drop.classList.remove('on')); // the window takes the files (below), here and beside the box
  input.addEventListener('change', () => { const fs = [...input.files]; input.value = ''; if (fs.length) shUpload(fs); });
  $('sh-q').addEventListener('submit', async (e) => {
    e.preventDefault();
    const q = $('sh-q-in').value.trim();
    if (!q || !shDetail) return; // another folder is loading: the box belongs to the one that goes away
    const seq = ++shFindSeq; // a newer search or another folder drops this answer
    shHits = { q }; shRenderHits();
    let got;
    try {
      const r = await post(`/api/stash/${encodeURIComponent(pageArg)}/search`, { q, k: 8 });
      got = { q, hits: r.hits || [], note: r.note || '' };
    } catch (err) { got = { q, error: err.message }; }
    if (seq !== shFindSeq) return;
    shHits = got; shRenderHits();
  });
  const adv = $('sh-d-adv');
  adv.addEventListener('change', async (e) => {
    if ((e.target.id !== 'sh-size' && e.target.id !== 'sh-over') || !shDetail) return;
    const size = +$('sh-size').value, over = +$('sh-over').value;
    const s = shDetail.stash;
    if (size === s.chunk_chars && over === s.overlap) return;
    // The lists are not drawn again while one of them has the focus, so what was not taken is put back by hand.
    const back = () => { const now = shDetail && shDetail.stash.id === s.id ? shDetail.stash : null; if (now && $('sh-size')) { $('sh-size').value = now.chunk_chars; $('sh-over').value = now.overlap; } };
    if (s.resources && !(await askConfirm(`Re-index ${s.resources} file${s.resources === 1 ? '' : 's'}? The passages are cut again at ${size} characters with ${over} overlap, then embedded again. Search works again when it finishes.`, { ok: 'Re-index' }))) { back(); return; }
    try { await post('/api/stash/' + encodeURIComponent(s.id), { chunk_chars: size, overlap: over }); shHitsDrop(); } catch (err) { toast(err.message, 5000); back(); }
    adv._h = null; shAt = 0; shLoad(true);
  });
}

let shPassSeq = 0; // the passage pressed last is the one that opens
async function shOpenPassage(stash, index) {
  const seq = ++shPassSeq, at = location.hash;
  try {
    const p = await api(`/api/stash/${encodeURIComponent(stash)}/passages/${index}`);
    if (seq !== shPassSeq || at !== location.hash) return;
    $('sh-pass-title').textContent = p.resource;
    $('sh-pass-sub').textContent = `${p.stash}${p.passage.p ? ' · page ' + p.passage.p : ''}${p.passage.h ? ' · ' + p.passage.h : ''}`;
    const q = page === 'stash' && shHits ? shHits.q : '';
    $('sh-pass-body').innerHTML = (p.before ? `<span class="ctx">${esc(p.before)}</span>\n\n` : '') + `<b>${q ? shMark(p.passage.t, q) : esc(p.passage.t)}</b>` + (p.after ? `\n\n<span class="ctx">${esc(p.after)}</span>` : '');
    openModal('modal-passage');
  } catch (e) { if (seq === shPassSeq) toast(e.message, 4000); }
}

document.addEventListener('click', async (e) => {
  const el = e.target.closest('[data-sh]');
  if (!el) return;
  const act = el.dataset.sh;
  e.preventDefault();
  if (!shDetail && ['choose', 'rename', 'delete', 'remove', 'paste'].includes(act)) return; // another folder is loading: the button belongs to the one that goes away
  try {
    if (act === 'choose') $('sh-file').click();
    else if (act === 'choose-first') { const i = $('sh-file-first'); i.onchange = () => { const fs = [...i.files]; i.value = ''; if (fs.length) shDropFirst(fs); }; i.click(); }
    else if (act === 'open') location.hash = '#/artifacts/' + el.dataset.id;
    else if (act === 'all') { shAll = true; shRender(); }
    else if (act === 'passage') shOpenPassage(el.dataset.stash, el.dataset.index);
    else if (act === 'add-embed') {
      await post('/api/models', { catalog_id: 'nomic-embed-text-v1.5-q8', storage: 'direct' });
      toast('Added to the library. Nodes download it the first time it is used.'); shAt = 0; shLoad(true);
    } else if (act === 'new') {
      const name = await askText('Name for the new folder', '', { ok: 'Create' });
      if (!name || !name.trim()) return;
      const s = await post('/api/stash', { name: name.trim() });
      location.hash = '#/artifacts/' + s.id;
    } else if (act === 'rename') {
      const s = shDetail.stash;
      const name = await askText('Rename the folder', s.name);
      if (!name || !name.trim() || name.trim() === s.name) return;
      await post('/api/stash/' + encodeURIComponent(s.id), { name: name.trim() });
      shAt = 0; shLoad(true);
    } else if (act === 'delete') {
      const s = shDetail.stash;
      if (!(await askConfirm(`Delete the folder "${s.name}"? Its ${s.resources} file${s.resources === 1 ? '' : 's'} and the index are removed from the controller. Chats that used it keep their answers.`, { ok: 'Delete', danger: true }))) return;
      await api('/api/stash/' + encodeURIComponent(s.id), { method: 'DELETE' });
      if (page === 'stash' && pageArg === s.id) location.hash = '#/artifacts';
    } else if (act === 'remove') {
      if (!(await askConfirm(`Remove "${el.dataset.name}" from this folder? Its passages are deleted from the index.`, { ok: 'Remove', danger: true }))) return;
      await api(`/api/stash/${encodeURIComponent(pageArg)}/resources/${encodeURIComponent(el.dataset.id)}`, { method: 'DELETE' });
      shHitsDrop();
      shAt = 0; shLoad(true);
    } else if (act === 'reindex') {
      await post(`/api/stash/${encodeURIComponent(el.dataset.id)}/reindex`);
      shHitsDrop();
      toast('Re-indexing started.'); shAt = 0; shLoad(true);
    } else if (act === 'paste') {
      const nameBox = $('sh-paste-name'), box = $('sh-paste-text'), name = nameBox.value.trim() || 'Pasted text', text = box.value;
      if (!text.trim()) { toast('Paste some text first.'); return; }
      const f = new File([text], /\.(txt|md)$/i.test(name) ? name : name + '.txt', { type: 'text/plain' });
      el.disabled = true; // a second press would add it twice
      try {
        if (await shUpload([f]) && box.value === text) { box.value = ''; nameBox.value = ''; box.closest('details').open = false; } // refused, or typed on meanwhile: the text stays
      } finally { el.disabled = false; }
    }
  } catch (err) { toast(err.message, 5000); }
});

// ---- Chats: choosing stashes to search, and showing what an answer drew on ----
let shNames = {}, shPickList = null;
// What a chat uses (its folders here, its connectors in connectors.js) while a change is being saved: '<chat> <kind>' -> { ids }.
// The new list counts at once, so a second tick before the answer adds to the first one; one request runs at a time.
const chatSets = {};
const chatSetIds = (kind) => (chatSets[chatCur.id + ' ' + kind] || {}).ids || chatCur[kind];
async function chatSetSave(kind, path, ids, draw) {
  const id = chatCur.id, key = id + ' ' + kind;
  if (chatSets[key]) { chatSets[key].ids = ids; draw(); return; } // sent when the request under way is answered
  const s = chatSets[key] = { ids };
  draw();
  let got = null;
  try { for (let sent; sent !== s.ids;) { sent = s.ids; got = (await post(`/api/chats/${id}/${path}`, { ids: sent }))[kind] || []; } } catch (e) { toast(e.message); }
  delete chatSets[key];
  if (got && chatCur && chatCur.id === id) chatCur[kind] = got;
  draw(); // after a refusal the boxes go back to what the chat has
}
const shChatIds = () => (typeof chatCur !== 'undefined' && chatCur ? chatSetIds('stashes') : chatPendingStash) || [];
function shChatSet(ids) {
  const draw = () => { chatButtons(); shPickRender(); };
  if (chatCur) return chatSetSave('stashes', 'stash', ids, draw);
  chatPendingStash = ids.slice();
  draw();
}
function shChatChips() {
  const ids = shChatIds();
  if (ids.length && ids.some((id) => !shNames[id]) && !shNamesBusy) shNamesLoad();
  return ids.map((id) => `<button type="button" class="chat-pill on" data-sk-chip="stash" data-id="${esc(id)}" title="Stop searching this folder" aria-label="Searching ${esc(shNames[id] || '')}. Remove">▦ ${esc(shNames[id] || 'Folder')} ✕</button>`).join('');
}
// One load at a time, and a folder the list does not name (deleted since, or someone else's) gets a name
// too: without both, drawing the chips asked for the list again on every draw, without end.
let shNamesBusy = false;
async function shNamesLoad() {
  shNamesBusy = true;
  const ids = shChatIds();
  try {
    const l = await api('/api/stash?all=1');
    for (const s of l.stashes) shNames[s.id] = s.name;
    for (const id of ids) if (!shNames[id]) shNames[id] = 'Removed folder';
    shNamesBusy = false;
    skillRender();
  } catch (e) { setTimeout(() => { shNamesBusy = false; }, 5000); }
}
async function shPickOpen() {
  let pop = $('sh-pop');
  if (pop) { pop.remove(); return; }
  pop = document.createElement('div');
  pop.id = 'sh-pop'; pop.className = 'sh-pop'; pop.setAttribute('role', 'dialog'); pop.setAttribute('aria-label', 'Artifacts to search');
  document.querySelector('.plus-wrap').appendChild(pop);
  pop.innerHTML = '<p class="sub">Loading…</p>';
  try {
    shPickList = await api('/api/stash?all=1');
    for (const s of shPickList.stashes) shNames[s.id] = s.name;
  } catch (e) { pop.innerHTML = `<div class="error-msg">${esc(e.message)}</div>`; return; }
  shPickRender();
}
function shPickRender() {
  const pop = $('sh-pop');
  if (!pop || !shPickList) return;
  const on = new Set(shChatIds());
  const items = shPickList.stashes.map((s) => `<label class="sh-opt"><input type="checkbox" data-sh-pick="${esc(s.id)}"${on.has(s.id) ? ' checked' : ''}${s.status === 'empty' ? ' disabled' : ''}><span><b>${esc(s.name)}</b><span class="sub">${s.passages} passage${s.passages === 1 ? '' : 's'}${s.status === 'indexing' ? ' · indexing' : s.status === 'needs_reindex' ? ' · words only until re-indexed' : s.status === 'empty' ? ' · empty' : ''}</span></span></label>`).join('');
  const html = `<b>Search artifacts before answering</b>${items || '<p class="sub wrap">No artifact folders yet.</p>'}<p class="sub wrap"><a href="#/artifacts">Manage Artifacts</a></p>`;
  if (pop._h !== html) { swapHTML(pop, html); pop._h = html; }
}
document.addEventListener('change', (e) => {
  const cb = e.target.closest('[data-sh-pick]');
  if (!cb) return;
  const id = cb.dataset.shPick, ids = shChatIds().filter((x) => x !== id);
  if (cb.checked) ids.push(id);
  shChatSet(ids);
});
document.addEventListener('click', (e) => { const p = $('sh-pop'); if (p && !e.target.closest('#sh-pop') && !e.target.closest('[data-sk-menu="stash"]')) p.remove(); });
document.addEventListener('keydown', (e) => { if (e.key === 'Escape') { const p = $('sh-pop'); if (p) { e.preventDefault(); p.remove(); } } });

// The "Searched …" fold above an answer and the source chips below it.
function shSearched(m) {
  if (!m.searched) return '';
  return `<details class="sh-fold"><summary>${m.sources && m.sources.length ? `Searched artifacts · ${m.sources.length} passage${m.sources.length === 1 ? '' : 's'} used` : 'Searched artifacts · nothing close enough'}</summary><div>${esc(m.searched)}</div></details>`;
}
function shSources(m) {
  if (!m.sources || !m.sources.length) return '';
  return `<div class="sh-src"><span>Sources</span>${m.sources.map((s) => `<button type="button" data-sh="passage" data-stash="${esc(s.stash)}" data-index="${s.index}" title="${esc(s.snippet)}">[${s.n}] ${esc(s.resource)}${s.page ? ' · p. ' + s.page : ''}</button>`).join('')}</div>`;
}

// Project page: the project's own stash, made the first time.
async function openPjStash() {
  try { const r = await post(`/api/projects/${encodeURIComponent(pageArg)}/stash`); location.hash = '#/artifacts/' + r.id; } catch (e) { toast(e.message, 5000); }
}

// The whole window takes files while Artifacts is showing: an open folder gets them; with no folder yet
// they start one called Documents; with folders but none open, nothing is guessed (a toast says to open one).
async function shDropFirst(files) {
  try {
    const s = await post('/api/stash', { name: 'Documents' });
    location.hash = '#/artifacts/' + s.id;
    await shUpload(files, s.id);
  } catch (e) { toast(e.message, 5000); }
}
(() => {
  const hasFiles = (e) => [...(e.dataTransfer?.types || [])].includes('Files');
  const ov = $('drop-overlay-sh');
  let depth = 0;
  const hide = () => { depth = 0; ov.classList.add('hidden'); };
  const on = () => page === 'stash' && !(typeof shList !== 'undefined' && shList && !pageArg && shList.stashes.length) ;
  window.addEventListener('dragenter', (e) => { if (page !== 'stash' || !hasFiles(e)) return; e.preventDefault(); depth++; if (on()) ov.classList.remove('hidden'); });
  window.addEventListener('dragover', (e) => { if (page !== 'stash' || !hasFiles(e)) return; e.preventDefault(); e.dataTransfer.dropEffect = 'copy'; });
  window.addEventListener('dragleave', (e) => { if (page !== 'stash' || !hasFiles(e)) return; if (--depth <= 0) hide(); });
  window.addEventListener('drop', (e) => {
    if (page !== 'stash' || !hasFiles(e)) return;
    e.preventDefault(); // never let the browser navigate to a dropped file
    const fs = [...e.dataTransfer.files], listed = !pageArg;
    hide();
    if (!fs.length) return;
    if (!listed) { shUpload(fs); return; }
    if (shList && shList.stashes.length) { toast('Open a folder first, then drop the files on it.', 4000); return; }
    shDropFirst(fs);
  });
})();
