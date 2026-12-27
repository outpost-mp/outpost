'use strict';
// Memory (memory.go): Settings → Memory lists the facts every chat and project
// conversation starts with; a suggestion under an answer ("Remember …?") can be
// remembered, edited first or dismissed. Setting offers (setting_offers.go) are
// the other card under an answer: a setting that blocked it, with one button to
// turn it on and answer again. Plain script, shares globals with app.js.

let memData = { memories: [], tokens: 0 };
let memWas = null; // the fact as it was when Edit was pressed
let memEditing = null; // id of the fact being edited in Settings

function memScopeName(project) {
  if (!project) return 'Everywhere';
  const p = projectById(project);
  return `Project ${p ? p.name : '(deleted)'} only`;
}
function memScopeOptions(sel, keep) { // keep: a project that is gone stays in the list, or the fact would turn into one for everywhere
  return `<option value="">Everywhere</option>${keep && sel && !projectById(sel) ? `<option value="${esc(sel)}" selected>${esc(memScopeName(sel))}</option>` : ''}${(projects || []).map((p) => `<option value="${esc(p.id)}" ${sel === p.id ? 'selected' : ''}>Project ${esc(p.name)} only</option>`).join('')}`;
}

async function loadMemory() {
  // Opened by its address, this page is here before the projects are: without them each fact of one says "(deleted)".
  const need = projects.length ? null : api('/api/projects').then(setProjects).catch(() => {});
  try { memData = await api('/api/memory'); } catch (e) { return; }
  await need;
  if (settings) {
    $('set-mem-on').checked = settings.memory_on !== false;
    $('set-mem-suggest').checked = settings.memory_suggest !== false;
    $('set-mem-suggest').disabled = settings.memory_on === false;
    if (typeof markDefaults === 'function') markDefaults();
  }
  api('/api/me').then((x) => { $('pref-recall').checked = !!(x.prefs && x.prefs.chat_recall); }).catch(() => {});
  if (document.activeElement !== $('mem-new-scope')) setHTML('mem-new-scope', memScopeOptions($('mem-new-scope').value));
  $('mem-style').textContent = memData.house_style || 'Turned off by an admin: only your own Style: notes apply.';
  renderMemory();
}

function renderMemory() {
  const list = memData.memories || [];
  // The list is drawn again when a fact is added or forgotten: what is typed in the open edit row goes along.
  const box = $('mem-edit-text'), typed = box && box.dataset.id === memEditing ? { text: box.value, scope: $('mem-edit-scope').value } : null;
  setHTML('mem-list', list.length ? list.map((m) => {
    if (memEditing === m.id) {
      return `<div class="mem-row editing"><div class="mem-edit"><input id="mem-edit-text" data-id="${esc(m.id)}" maxlength="300" value="${esc(typed ? typed.text : m.text)}" aria-label="Fact"><select id="mem-edit-scope" aria-label="Where it applies">${memScopeOptions(typed ? typed.scope : m.project || '', true)}</select></div>
        <div class="mem-acts"><button class="small primary" data-mem-save="${esc(m.id)}">Save</button><button class="small" data-mem-cancel>Cancel</button></div></div>`;
    }
    const isStyle = /^style:/i.test(m.text.trim());
    return `<div class="mem-row"><div class="mem-t"><div>${isStyle ? pill('style', 'House style') + ' ' : ''}${esc(m.text)}</div><div class="muted">${esc(memScopeName(m.project))}${m.source ? ' · ' + esc(m.source) : ''} · ${ago(m.created)}</div></div>
      <div class="mem-acts"><button class="small" data-mem-edit="${esc(m.id)}">Edit</button><button class="small danger" data-mem-forget="${esc(m.id)}">Forget</button></div></div>`;
  }).join('') : '<p class="hint mem-empty">Nothing remembered yet.</p>');
  $('mem-count').textContent = list.length ? `${list.length} ${list.length === 1 ? 'memory' : 'memories'} · about ${memData.tokens} tokens per message` : '';
}

const memEditDirty = () => !!$('mem-edit-text') && !!memWas && memWas.id === memEditing && ($('mem-edit-text').value !== memWas.text || $('mem-edit-scope').value !== (memWas.project || ''));
async function memAdd() {
  const was = $('mem-new').value, text = was.trim();
  if (!text) { $('mem-new').focus(); return; }
  try {
    await post('/api/memory', { text, project: $('mem-new-scope').value });
    if ($('mem-new').value === was) $('mem-new').value = ''; // not what was typed since
    toast('Remembered'); loadMemory();
  } catch (e) { toast(e.message); }
}
$('mem-add').onclick = memAdd;
$('mem-new').addEventListener('keydown', (e) => { if (e.key === 'Enter' && !composing(e)) { e.preventDefault(); memAdd(); } });
$('set-mem-on').onchange = (e) => saveSettings({ memory_on: e.target.checked }, e.target.checked ? 'Memory on' : 'Memory off: chats start without it');
$('pref-recall').onchange = async (e) => {
  const on = e.target.checked;
  try { await post('/api/me/prefs', { chat_recall: on }); toast(on ? 'Chats can look up your past chats and memory' : 'Chats no longer look up past chats'); }
  catch (err) { e.target.checked = !on; toast(err.message); }
};
$('set-mem-suggest').onchange = (e) => saveSettings({ memory_suggest: e.target.checked }, e.target.checked ? 'Suggestions on' : 'Suggestions off');

// A suggestion card under an answer. where is {chat: id} or {project: id}.
// A suggestion that came from a 👎 note is a rule about how to answer, so it can go to instructions as
// well as memory: in a project, instructions (the planner of its tasks reads them too) come first; in a
// plain chat, memory (every chat reads it) does.
function memRuleButtons(m, where) {
  const keep = '<button class="small primary" data-mem-keep>Remember</button>';
  if (!m.suggest_rule) return keep + '<button class="small" data-mem-editfirst>Edit first</button>';
  const instr = `<button class="small" data-mem-instr title="${where.project ? 'Added to the project instructions' : 'Added to this chat\'s instructions'}">Add to ${where.project ? 'project' : 'chat'} instructions</button>`;
  return (where.project ? instr.replace('class="small"', 'class="small primary"') + keep.replace(' primary', '') : keep + instr) + '<button class="small" data-mem-editfirst>Edit first</button>';
}
function memSuggestCard(m, where) {
  if (!m.suggest) return '';
  const key = where.chat ? `chat:${where.chat}` : `project:${where.project}`;
  const label = where.project ? 'Remember for this project' : 'Remember';
  return `<div class="mem-sug" data-mem-where="${esc(key)}" data-mem-msg="${esc(m.id)}"><div class="mem-sug-t"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-bulb"/></svg> ${label}: <b>“<span class="mem-sug-text">${esc(m.suggest)}</span>”</b></div>
    <div class="mem-sug-acts">${memRuleButtons(m, where)}<button class="small" data-mem-dismiss>Not this</button></div></div>`;
}

async function memAnswer(card, text, target) {
  const [kind, id] = card.dataset.memWhere.split(':');
  const body = { msg: card.dataset.memMsg, text: text || '' };
  body[kind] = id;
  if (target) body.target = target;
  const acts = [...card.querySelectorAll('button')];
  acts.forEach((b) => { b.disabled = true; });
  try {
    await post('/api/memory/suggestion', body);
    card.remove();
    const m = chatCur && chatCur.messages.find((x) => x.id === body.msg);
    if (m) delete m.suggest; // or the card is back when the answer is drawn again
    toast(target ? 'Added to the instructions' : text ? 'Remembered. Settings → Memory lists everything.' : 'Not remembered');
    if (page === 'settings') loadMemory();
  } catch (e) { toast(e.message); acts.forEach((b) => { b.disabled = false; }); }
}

document.addEventListener('click', async (e) => {
  const t = e.target.closest('button');
  if (!t) return;
  const card = t.closest('.mem-sug');
  if (card) {
    if (t.hasAttribute('data-mem-keep')) { memAnswer(card, card.querySelector('.mem-sug-text').textContent); return; }
    if (t.hasAttribute('data-mem-instr')) { memAnswer(card, card.querySelector('.mem-sug-text').textContent, 'instructions'); return; }
    if (t.hasAttribute('data-mem-dismiss')) { memAnswer(card, ''); return; }
    if (t.hasAttribute('data-mem-editfirst')) {
      const cur = card.querySelector('.mem-sug-text').textContent;
      setHTML(card, `<div class="mem-sug-t"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-bulb"/></svg> Remember:</div><div class="mem-edit"><input class="mem-sug-input" maxlength="300" value="${esc(cur)}" aria-label="Fact to remember"></div><div class="mem-sug-acts"><button class="small primary" data-mem-keepedit>Remember</button><button class="small" data-mem-dismiss>Not this</button></div>`);
      card.querySelector('input').focus();
      return;
    }
    if (t.hasAttribute('data-mem-keepedit')) { const v = card.querySelector('input').value.trim(); if (v) memAnswer(card, v); return; }
  }
  if (t.dataset.memEdit) {
    if (memEditDirty() && !await askConfirm(`Drop your changes to “${memWas.text}”?`, { ok: 'Drop them', danger: true })) return;
    memEditing = t.dataset.memEdit; memWas = (memData.memories || []).find((x) => x.id === memEditing); renderMemory(); $('mem-edit-text').focus(); return;
  }
  if (t.hasAttribute('data-mem-cancel')) { memEditing = null; renderMemory(); return; }
  if (t.dataset.memSave) {
    try {
      const was = memWas && memWas.id === t.dataset.memSave ? { was: memWas.text } : {}, scope = $('mem-edit-scope').value;
      if (!memWas || memWas.id !== t.dataset.memSave || scope !== (memWas.project || '')) was.project = scope; // sent only when changed: the controller refuses a project that is gone
      if (!await saveText('/api/memory/' + encodeURIComponent(t.dataset.memSave), { text: $('mem-edit-text').value, ...was }, 'was')) return;
      memEditing = null; toast('Saved'); loadMemory();
    } catch (err) { toast(err.message); }
    return;
  }
  if (t.dataset.memForget) {
    const m = (memData.memories || []).find((x) => x.id === t.dataset.memForget);
    if (!m || !await askConfirm(`Forget “${m.text}”?`)) return;
    try { await api('/api/memory/' + encodeURIComponent(m.id), { method: 'DELETE' }); toast('Forgotten'); loadMemory(); } catch (err) { toast(err.message); }
  }
});

// ---------- setting offers ----------
// offerStrip hides an [[offer: …]] line while an answer is still streaming in.
function offerStrip(text) { return String(text || '').replace(/\[\[\s*offer\s*:\s*[a-z_]*\s*\]\]/gi, '').replace(/\[\[\s*o[a-z]*\s*:?[a-z_\s]*$/i, ''); }

function offerCard(m, where) {
  const o = m.offer;
  if (!o) return '';
  const key = where.chat ? `chat:${where.chat}` : `project:${where.project}`;
  const scope = o.admin ? 'Changes Settings for the whole cluster' : o.self ? 'Changes your own setting only' : 'Changes this chat only';
  const place = o.where ? (o.link ? `<a href="#" data-offer-link="${esc(o.link)}">${esc(o.where)}</a>` : esc(o.where)) : '';
  const hint = o.link_only ? [esc(o.hint || ''), place ? `It is in ${place}.` : ''].filter(Boolean).join(' ')
    : [esc(o.hint || ''), place ? `${esc(scope)}; change it back in ${place}.` : esc(scope) + '.'].filter(Boolean).join(' ');
  const main = o.link_only ? `<button class="small primary" data-offer-link="${esc(o.link)}">${esc(o.label)}</button>` : `<button class="small primary" data-offer-apply>${esc(o.label)} and try again</button>`;
  return `<div class="offer-card" data-offer-where="${esc(key)}" data-offer-msg="${esc(m.id)}" data-offer-key="${esc(o.key)}">
    <div class="offer-t">⚙️ ${esc(o.why)}</div><div class="offer-h">${hint}</div>
    <div class="mem-sug-acts">${main}<button class="small" data-offer-dismiss>Not now</button></div></div>`;
}

// offerOpenLink goes where a setting lives: "set-<section>#<element>" on the Settings page, or a "#/…" page.
function offerOpenLink(link) {
  if (link.startsWith('#/')) { location.hash = link; return; }
  const [sec, el] = link.split('#');
  location.hash = '#/settings';
  setTimeout(() => {
    const a = document.querySelector(`#set-nav a[href="#${sec}"]`); if (a) a.click();
    const t = el && document.getElementById(el);
    if (t) { t.scrollIntoView({ block: 'center' }); if (t.focus) t.focus({ preventScroll: true }); }
  }, 150);
}

async function offerAnswer(card, act) {
  const [kind, id] = card.dataset.offerWhere.split(':');
  const body = { msg: card.dataset.offerMsg, key: card.dataset.offerKey, act };
  body[kind] = id;
  card.querySelectorAll('button').forEach((b) => { b.disabled = true; });
  try {
    const r = await post('/api/setting-offer', body);
    card.remove();
    if (act === 'apply') toast(r.retried ? 'Turned on. Answering again…' : 'Turned on');
    if (act === 'apply' && body.key === 'run_code' && typeof chatRunHint === 'function' && !execCount()) chatRunHint(); // no node allows commands: say so
    if (kind === 'chat' && typeof chatLoad === 'function' && typeof chatVisible === 'function' && chatVisible()) { await chatLoad(id); }
    if (kind === 'project' && typeof pjFetch === 'function' && page === 'project') pjFetch(true);
  } catch (e) { toast(e.message); card.querySelectorAll('button').forEach((b) => { b.disabled = false; }); }
}

document.addEventListener('click', (e) => {
  const lk = e.target.closest('.offer-card [data-offer-link]');
  if (lk) { e.preventDefault(); offerOpenLink(lk.dataset.offerLink); return; }
  const t = e.target.closest('button');
  const card = t && t.closest('.offer-card');
  if (!card) return;
  if (t.hasAttribute('data-offer-apply')) offerAnswer(card, 'apply');
  else if (t.hasAttribute('data-offer-dismiss')) offerAnswer(card, 'dismiss');
});
