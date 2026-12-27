'use strict';
// Skills page (#/skills and #/skills/<id>): skills are folders of instructions (SKILL.md plus text files) that chats
// load when they fit (cmd/outpost/skills*.go). Built-in skills are read-only; a person's own can be edited, and each
// save is a new version. Plain script, shares globals with app.js; userSkills and skillIcon come from chatskills.js.

let skState = { list: null, sel: null, detail: null, tab: 'overview', file: 'SKILL.md', view: 'preview', ver: 0, edit: null, q: '', newDraft: false };

const SK_TEMPLATE = `---
name: my-skill
description: Use when … (say when a chat should use this skill)
---

# My skill

What to do, step by step:

1. …
2. …

## Example

…
`;

async function skillsRoute() {
  skState = { ...skState, sel: pageArg || null, detail: null, edit: null, newDraft: false, ver: 0, tab: 'overview', file: 'SKILL.md' };
  const st = skState;
  $('sk-root')._h = null;
  const ok = await skLoadList();
  if (st !== skState || (!ok && !st.list)) return; // the error is on screen, or another skill was opened meanwhile, and draws the page itself
  if (!skState.sel && skState.list && skState.list.length && matchMedia('(min-width: 761px)').matches) skState.sel = skState.list[0].id; // a phone shows the list first
  if (skState.sel) await skLoadDetail();
  if (st === skState) skRender();
}

async function skLoadList() {
  try {
    const r = await api('/api/skills');
    skState.list = r.skills || []; skState.on = r.on; skState.limits = r.limits || {};
    userSkills = skState.list;
    if (typeof userSkillsLoad === 'function') userSkillsLoad(); // the chat's ＋ menu and slash list follow
    return true;
  } catch (e) { if (skState.list) toast(e.message); else setHTML('sk-root', `<div class="error-msg">${esc(e.message)}</div>`); }
}

async function skLoadDetail() {
  const st = skState; // another skill may be opened before the answer is there: it goes to the one that was asked for
  try {
    st.detail = await api('/api/skills/' + encodeURIComponent(st.sel) + (st.ver ? '?v=' + st.ver : ''));
    if (st.detail.files[st.file] === undefined) st.file = 'SKILL.md';
  } catch (e) {
    st.detail = null;
    if (st !== skState) return;
    if (/no such skill/.test(e.message)) { st.sel = null; history.replaceState(null, '', '#/skills'); } else toast(e.message);
  }
}

function skGo(id) { location.hash = '#/skills/' + id; }

function skListHTML() {
  const q = skState.q.toLowerCase();
  const list = (skState.list || []).filter((s) => !q || s.name.includes(q) || s.description.toLowerCase().includes(q));
  const group = (title, items) => (items.length ? `<div class="sk-h">${title}</div>` + items.map((s) => `<a class="sk-item${s.id === skState.sel && !skState.newDraft ? ' on' : ''}" href="#/skills/${esc(s.id)}">
      <span class="sk-ico" aria-hidden="true">${skillIcon(s)}</span><span class="sk-it"><b>${esc(s.name)}${s.enabled ? '' : '<span class="sk-off">Off</span>'}</b><span class="muted">${esc(s.description)}</span></span></a>`).join('') : '');
  const lim = skState.limits || {};
  const own = (skState.list || []).filter((s) => s.mine).length;
  return `<input id="sk-q" type="search" placeholder="Search skills" aria-label="Search skills" value="${esc(skState.q)}">
    <details class="menu sk-new"><summary class="primary small">New skill ▾</summary><div class="menu-list">
      <button type="button" data-sk-new="write">Write it</button><button type="button" data-sk-new="chat">Make it in chat</button><button type="button" data-sk-new="upload">Upload a .zip or SKILL.md</button></div></details>
    <input type="file" id="sk-file" accept=".zip,.md,.skill" class="hidden">
    ${group('Yours', list.filter((s) => s.mine))}${group('Shared', list.filter((s) => !s.builtin && !s.mine))}${group('Built in', list.filter((s) => s.builtin))}
    ${list.length ? '' : '<p class="muted">No skill matches.</p>'}
    <p class="hint">${own} of ${lim.skills || 50} skills of your own.${skState.on === false ? ' Skills in chat are off in Settings → Chat.' : ''}</p>`;
}

function skSafety(s, files) {
  const scripts = Object.keys(files || {}).some((p) => /\.(py|sh|js|ts|go|rb|ps1|bat)$/i.test(p));
  const parts = ['Adds instructions to a chat when it is used'];
  if ((s.tools || []).includes('make_image')) parts.push('can start an image (asks first)');
  if ((s.tools || []).includes('make_3d_model')) parts.push('can start a 3D model (asks first)');
  if (scripts) parts.push('includes scripts, which run only if a chat passes them to Run code');
  return parts.join('; ');
}

function skMenuHTML(s) {
  const b = (k, label, cls) => `<button type="button" data-sk-act="${k}"${cls ? ` class="${cls}"` : ''}>${label}</button>`;
  const items = [];
  if (s.mine) items.push(b('editchat', 'Edit in chat'), b('rename', 'Rename'));
  items.push(b('dup', 'Duplicate'), `<a href="/api/skills/${esc(s.id)}/download" download>Download</a>`);
  if (s.mine) items.push(b('upver', 'Upload new version'));
  if (s.mine && me.role === 'admin') items.push(b('share', s.shared ? 'Stop sharing' : 'Share with everyone'));
  items.push('<hr>', b('toggle', s.enabled ? 'Turn off' : 'Turn on'));
  if (s.mine) items.push('<hr>', b('delete', 'Delete', 'danger'));
  return `<details class="menu"><summary class="small" aria-label="More actions">⋯</summary><div class="menu-list">${items.join('')}</div></details>`;
}

function skTreeHTML(files, editing) {
  const order = Object.keys(files).sort((a, b) => (a === 'SKILL.md' ? -1 : b === 'SKILL.md' ? 1 : a.localeCompare(b)));
  return order.map((p) => `<button type="button" class="sk-tf${p === skState.file ? ' on' : ''}" data-sk-file="${esc(p)}">${'<span class="sk-ind"></span>'.repeat(p.split('/').length - 1)}${esc(p)}</button>`).join('')
    + (editing ? '<button type="button" class="link-btn sk-add" data-sk-act="addfile">+ Add file</button>' : '');
}

function skDetailHTML() {
  const d = skState.detail;
  if (skState.newDraft) return skEditorHTML({ name: 'New skill', mine: true }, null);
  if (!d) return `<div class="sk-empty muted">Pick a skill on the left, or make one with <b>New skill</b>.</div>`;
  const s = d.skill, cur = s.versions[s.versions.length - 1] || {}, v = d.version || {};
  const by = s.builtin ? 'Built in · Outpost' : s.mine ? `By you${s.shared ? ' · shared with everyone' : ''}` : `Shared by ${esc(s.by)}`;
  const head = `<div class="sk-head"><span class="sk-ico big" aria-hidden="true">${skillIcon(s)}</span><div class="sk-ht"><h2>${esc(s.name)}</h2><div class="muted">${by}</div></div><span class="spacer"></span>
    <button type="button" class="pill-btn${s.enabled ? ' on' : ''}" data-sk-act="toggle" title="${s.enabled ? 'Chats can use it. Click to turn it off for you.' : 'Turned off for you. Click to turn it on.'}">${s.enabled ? '✓ On' : 'Off'}</button>${skMenuHTML(s)}</div>`;
  const tabs = `<div class="sk-tabs" role="tablist"><button type="button" role="tab" data-sk-tab="overview" aria-selected="${skState.tab === 'overview'}" class="${skState.tab === 'overview' ? 'on' : ''}">Overview</button><button type="button" role="tab" data-sk-tab="files" aria-selected="${skState.tab === 'files'}" class="${skState.tab === 'files' ? 'on' : ''}">Files · ${Object.keys(d.files).length}</button></div>`;
  if (skState.edit) return head + tabs + skEditorHTML(s, d);
  if (skState.tab === 'overview') {
    return head + tabs + `<p>${esc(s.description)}</p>
      <div class="sk-try"><b>Try it</b><br><button type="button" class="small" data-sk-act="try">Try in chat</button></div>
      ${cur.outside ? '<div class="warn-text sk-warn">This version came from outside (an upload, or a chat that read the web or a link). Chats that use it ask before every action, whatever Always allow says. Read it, then save it from the editor to mark it as your own.</div>' : ''}
      ${(d.warnings || []).length ? `<div class="warn-text sk-warn">${d.warnings.map(esc).join('<br>')}</div>` : ''}
      <div class="sk-kv">
        <div><div class="k">Tools it can use</div><div>${(s.tools || []).length ? s.tools.map((t) => `<code class="sk-tool">${esc(t)}</code>`).join(' ') + ' <span class="muted">asks before it runs</span>' : '<span class="muted">None: instructions only</span>'}</div></div>
        <div><div class="k">Version</div><div>${s.builtin ? 'Comes with Outpost' : `${cur.n} · ${esc(ago(cur.created))}`}</div></div>
        <div><div class="k">Safety and access</div><div>${esc(skSafety(s, d.files))}</div></div>
        <div><div class="k">${s.builtin ? 'Where it came from' : 'Latest change'}</div><div>${esc(cur.source || '')}</div></div>
      </div>`;
  }
  const vers = s.versions.slice().reverse();
  const old = v.n && v.n !== cur.n;
  const bar = `<div class="sk-bar">${vers.length > 1 ? `<select id="sk-ver" aria-label="Version">${vers.map((x) => `<option value="${x.n}"${x.n === v.n ? ' selected' : ''}>v${x.n}${x.n === cur.n ? ' · current' : ''}</option>`).join('')}</select>` : `<span class="muted">v${cur.n || 1}${s.builtin ? '' : ' · current'}</span>`}
    <span class="muted">${v.created && !s.builtin ? esc(ago(v.created)) : ''}</span><span class="spacer"></span>
    <a class="btn small" href="/api/skills/${esc(s.id)}/download${old ? '?v=' + v.n : ''}" download>⤓ Download</a>
    ${s.mine ? (old ? '<button type="button" class="small" data-sk-act="restore">Restore this version</button>' : '<button type="button" class="small" data-sk-act="edit">Edit</button>') : ''}</div>`;
  return head + tabs + bar + skFilesHTML(d.files, false);
}

function skFilesHTML(files, editing) {
  const body = files[skState.file] ?? '';
  const isMd = /\.md$/i.test(skState.file);
  const view = editing ? `<textarea id="sk-text" data-gen="${skState.gen}" data-file="${esc(skState.file)}" class="mono sk-code" spellcheck="false" aria-label="${esc(skState.file)}">${esc(body)}</textarea>`
    : skState.view === 'preview' && isMd ? `<div class="sk-md chat-text md">${md(body.replace(/^---\n[\s\S]*?\n---\n?/, ''))}</div>` : `<pre class="sk-code">${esc(body)}</pre>`;
  return `<div class="sk-files"><div class="sk-tree">${skTreeHTML(files, editing)}</div><div class="sk-view"><div class="sk-vbar"><span class="mono">/${esc(skState.file)}</span><span class="spacer"></span>
    ${!editing && isMd ? `<span class="seg2 sk-seg" role="group" aria-label="View"><button type="button" class="${skState.view === 'preview' ? 'on' : ''}" data-sk-view="preview">Preview</button><button type="button" class="${skState.view === 'code' ? 'on' : ''}" data-sk-view="code">Code</button></span>` : ''}
    ${editing && skState.file !== 'SKILL.md' ? '<button type="button" class="link-btn" data-sk-act="delfile" title="Delete this file" aria-label="Delete this file">Delete file</button>' : ''}</div>${view}</div></div>`;
}

function skEditorHTML(s) {
  const lim = skState.limits || {};
  return `<div class="sk-bar"><b>${skState.newDraft ? 'New skill' : 'Editing'}</b><span class="spacer"></span><button type="button" class="small" data-sk-act="cancel">Cancel</button><button type="button" class="small primary" data-sk-act="save">${skState.newDraft ? 'Save skill' : 'Save version'}</button></div>`
    + skFilesHTML(skState.edit, true)
    + `<p class="hint">${skState.newDraft ? 'SKILL.md needs a name and a description in its front matter.' : `Saving makes the next version; the last ${lim.versions || 10} are kept and any can be restored.`} Text files only: SKILL.md up to ${lim.skill_md_kb || 32} KB, ${lim.files || 20} more files up to ${lim.file_kb || 100} KB each.</p>`;
}

function skRender() {
  skKeepText();
  setHTML('sk-root', `<div class="sk-page"><div class="section-head page-head"><h2 aria-level="1">Skills</h2><span class="muted">Instructions a chat loads when it needs them</span></div>
    <div class="sk-grid${skState.sel || skState.newDraft ? ' has-sel' : ''}"><div class="sk-list">${skListHTML()}</div><div class="sk-detail"><a class="sk-back" href="#/skills" data-sk-act="back">‹ All skills</a>${skDetailHTML()}</div></div></div>`);
}

// Unsaved edits (guard.js asks before leaving the page or opening another skill).
function skDirty() { skKeepText(); return !!skState.edit && JSON.stringify(skState.edit) !== skState.orig; }
function skDropEdit() { skState.edit = null; skState.newDraft = false; if (page === 'skills') skRender(); } // the link clicked may be the skill already open: nothing else takes the editor away
async function skDropOK() { return !skDirty() || askConfirm('Drop your unsaved changes to this skill?', { ok: 'Drop them', danger: true }); }

function skKeepText() { // the textarea's text back into the draft it was drawn from, before anything re-renders
  const t = $('sk-text');
  if (t && skState.edit && t.dataset.gen === String(skState.gen) && t.dataset.file in skState.edit) skState.edit[t.dataset.file] = t.value;
}
function skStartEdit(files) { skState.edit = files; skState.orig = JSON.stringify(files); skState.gen = (skState.gen || 0) + 1; }

async function skToChat(text, sk) {
  if (page === 'skills') { if (!(await skDropOK())) return; skState.edit = null; skState.newDraft = false; } // Stay means that nothing goes to the chat either
  location.hash = '#/chat';
  setTimeout(() => {
    if (sk) { const kind = sk.builtin && BUILTIN_SKILL_KIND[sk.name]; if (kind) skillSet(kind); else chatUserSkillSet(sk); }
    const t = $('chat-text'); // a message being written there stays, below the text
    if (!t.value.trim()) t.value = text; else if (text && !t.value.startsWith(text)) t.value = text + '\n\n' + t.value;
    const at = text ? text.length : t.value.length; t.focus(); t.setSelectionRange(at, at);
    if (typeof autoGrow === 'function') autoGrow(t);
  }, 60);
}

let skSaving = false;
async function skAct(k) {
  if (skSaving) return; // a second press on Save would make a second version
  const d = skState.detail, s = d && d.skill;
  if (!s && !skState.newDraft && k !== 'back') return; // another skill is loading: the button belongs to the one that went away
  if (s && !s.enabled && (k === 'try' || k === 'editchat')) { toast(`${s.name} is off, so no chat can use it. Turn it on first.`, 4000); return; }
  try {
    switch (k) {
      case 'back': skState.newDraft = false; return;
      case 'toggle': await post(`/api/skills/${s.id}/enabled`, { on: !s.enabled }); await skLoadList(); await skLoadDetail(); break;
      case 'try': skToChat('', s); return;
      case 'editchat': skToChat(`Help me improve my skill ${s.name}: `, s); return;
      case 'dup': { const r = await post(`/api/skills/${s.id}/duplicate`); await skLoadList(); toast('Copied as ' + r.skill.name); skGo(r.skill.id); return; }
      case 'rename': { const n = await askText('Rename skill', s.name, { body: 'Lower-case letters, digits and dashes.', ok: 'Rename' }); if (!n || n === s.name) return; await post(`/api/skills/${s.id}`, { rename: n }); await skLoadList(); await skLoadDetail(); break; }
      case 'share': await post(`/api/skills/${s.id}`, { shared: !s.shared }); await skLoadList(); await skLoadDetail(); toast(s.shared ? 'No longer shared' : 'Shared: everyone can use it'); break;
      case 'delete': if (!(await askConfirm(`Delete ${s.name}? Its versions go too. Chats that used it keep their answers.`, { ok: 'Delete', danger: true }))) return; await api(`/api/skills/${s.id}`, { method: 'DELETE' }); skState.sel = null; await skLoadList(); location.hash = '#/skills'; return;
      case 'upver': skState.replace = s.id; $('sk-file').click(); return;
      case 'restore': await post(`/api/skills/${s.id}`, { restore: d.version.n }); skState.ver = 0; await skLoadList(); await skLoadDetail(); toast('Restored as a new version'); break;
      case 'edit': skStartEdit({ ...d.files }); skState.file = skState.file || 'SKILL.md'; break;
      case 'cancel': if (!(await skDropOK())) return; skState.edit = null; if (skState.newDraft) { skState.newDraft = false; skState.sel = skState.sel || null; } break;
      case 'save': {
        skKeepText();
        skSaving = true; $('sk-text').readOnly = true; // what is typed now would be in no version
        const r = skState.newDraft ? await post('/api/skills', { files: skState.edit }) : await post(`/api/skills/${s.id}`, { files: skState.edit });
        if ((r.warnings || []).length) toast(r.warnings.join(' '), 6000); else toast('Saved');
        skState.edit = null; skState.newDraft = false; skState.ver = 0;
        await skLoadList();
        if (r.skill.id !== skState.sel) { skGo(r.skill.id); return; }
        await skLoadDetail(); break;
      }
      case 'addfile': {
        skKeepText();
        const p = await askText('Add a file', 'examples/example.md', { body: 'A path inside the skill, for example references/notes.md or scripts/check.py.', ok: 'Add' });
        if (!p) return;
        if (skState.edit[p] !== undefined) { toast('That file exists'); return; }
        skState.edit[p] = ''; skState.file = p; break;
      }
      case 'delfile': if (!(await askConfirm(`Delete ${skState.file} from this version?`, { ok: 'Delete', danger: true }))) return; delete skState.edit[skState.file]; skState.file = 'SKILL.md'; break;
    }
  } catch (e) { toast(e.message, 5000); } finally { if (k === 'save') { skSaving = false; if ($('sk-text')) $('sk-text').readOnly = false; } }
  skRender();
}

async function skUpload(file) {
  if (!file) return;
  const rep = skState.replace; skState.replace = null;
  try {
    const r = await send('/api/skills/upload' + (rep ? '?replace=' + encodeURIComponent(rep) : ''), { method: 'POST', body: file });
    const b = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(failText(r, b));
    toast(`Added ${b.skills.map((x) => x.name).join(', ')}${(b.warnings || []).length ? '. ' + b.warnings.join('; ') : ''}`, 6000);
    await skLoadList();
    const id = b.skills[0].id;
    if (id !== skState.sel) { skGo(id); return; }
    // A new version of the skill that is open: the address stays the same, so it is read again here.
    if (!(await skDropOK()) || id !== skState.sel) return;
    const st = skState; st.edit = null; st.newDraft = false; st.ver = 0;
    await skLoadDetail();
    if (st === skState) skRender();
  } catch (e) { toast(e.message, 6000); }
}

$('sk-root').addEventListener('click', (e) => {
  const a = e.target.closest('[data-sk-act]');
  if (a) { e.preventDefault(); a.closest('details.menu')?.removeAttribute('open'); if (a.dataset.skAct === 'back') { skDropOK().then((ok) => { if (!ok) return; skDropEdit(); skState.sel = null; skState.detail = null; history.replaceState(null, '', '#/skills'); skRender(); }); return; } skAct(a.dataset.skAct); return; }
  const it = e.target.closest('.sk-item'); // the skill that is open: the address stays the same, so nothing else takes a still empty editor away
  if (it && it.getAttribute('href') === location.hash && skState.edit && !skDirty()) { skDropEdit(); return; }
  const n = e.target.closest('[data-sk-new]');
  if (n) {
    n.closest('details.menu')?.removeAttribute('open');
    if (n.dataset.skNew === 'write') { skDropOK().then((ok) => { if (!ok) return; skState.newDraft = true; skStartEdit({ 'SKILL.md': SK_TEMPLATE }); skState.file = 'SKILL.md'; skRender(); }); }
    else if (n.dataset.skNew === 'chat') skToChat('Make me a skill that ');
    else { skState.replace = null; $('sk-file').click(); }
    return;
  }
  const t = e.target.closest('[data-sk-tab]');
  if (t) { skState.tab = t.dataset.skTab; skRender(); return; }
  const f = e.target.closest('[data-sk-file]');
  if (f) { skKeepText(); skState.file = f.dataset.skFile; skRender(); return; }
  const v = e.target.closest('[data-sk-view]');
  if (v) { skState.view = v.dataset.skView; skRender(); }
});
function skSearch(e) {
  if (e.target.id !== 'sk-q') return;
  skState.q = e.target.value;
  if (e.isComposing) return; // a new box would end the input method's word; drawn when the word is done
  const pos = e.target.selectionStart; skRender(); const q = $('sk-q'); q.focus(); q.setSelectionRange(pos, pos);
}
['input', 'compositionend'].forEach((t) => $('sk-root').addEventListener(t, skSearch));
$('sk-root').addEventListener('change', async (e) => {
  if (e.target.id === 'sk-ver') { skState.ver = Number(e.target.value); await skLoadDetail(); skRender(); }
  if (e.target.id === 'sk-file') { const f = e.target.files[0]; e.target.value = ''; skUpload(f); }
});
