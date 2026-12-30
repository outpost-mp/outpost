'use strict';
// Chat skills: the ＋ menu (attach, run code, make an image, make a 3D model), the chip for a chosen skill,
// the "looks like a picture request" suggestion, and the confirm card that sits above the composer.
// The card prefills the same requests the Images and 3D pages send, so nothing new is needed on the controller.
// Loaded after chat.js, images.js and cad.js. No inline styles (the CSP forbids them).
let chatSkill = null, skillCardState = null, skillDismissed = '', skillPending = null;
// Skills from the Skills page (skills.js): userSkills is the list from /api/skills (null until loaded); chatUserSkill is
// a person's own or shared skill picked for the next message, sent as "skill" so its text goes with that message.
// The image and 3D built-ins keep their own card here (image, cad); the other built-ins are picked like any skill.
let userSkills = null, chatUserSkill = null;
const BUILTIN_SKILL_KIND = { 'image-generation': 'image', '3d-modeling': 'cad' };
const skillIcon = (s) => (s.builtin ? ({ image: '✦', cad: '◇' }[BUILTIN_SKILL_KIND[s.name]] || '▣') : s.mine ? '✎' : '▤');
async function userSkillsLoad() {
  try { userSkills = (await api('/api/skills')).skills || []; } catch (e) { return; } // still null when there is no list yet: it is asked for again the next time
  if (chatUserSkill && !userSkills.some((x) => x.id === chatUserSkill.id && x.enabled)) chatUserSkill = null;
  // Each enabled skill is also a slash command (/release-notes text), unless a command already has that name.
  for (let i = CHAT_COMMANDS.length - 1; i >= 0; i--) if (CHAT_COMMANDS[i].skill) CHAT_COMMANDS.splice(i, 1);
  for (const sk of userSkills.filter((x) => x.enabled)) {
    if (CHAT_COMMANDS.some((c) => c.name === sk.name)) continue;
    chatCommand(sk.name, 'Skill: ' + (cut(sk.description, 70)), (arg) => skillSlash(sk, arg), { args: '<request>', when: () => !BUILTIN_SKILL_KIND[sk.name] || !chatProject });
    CHAT_COMMANDS[CHAT_COMMANDS.length - 1].skill = true;
  }
  if (typeof skillRender === 'function') skillRender();
}
// A card that goes away for another one, or for a skill, gives its text back to the box, as ✕ does.
function skillCardDrop() {
  const c = skillCardState; skillCardState = null;
  if (c && c.typed && !c.done && c.prompt.trim()) chatBoxAdd(c.prompt);
}
function chatUserSkillSet(sk, sent) { // sent: its message went out, which can be long after the person went on to type somewhere else
  chatUserSkill = sk ? { id: sk.id, name: sk.name, builtin: false, mine: sk.mine } : null;
  if (sk) { chatSkill = null; skillCardDrop(); }
  skillRender();
  const at = document.activeElement;
  if (!sent || !at || at === document.body || at === $('chat-send')) $('chat-text').focus();
}
// /name text: a built-in opens its card with the text; another skill is picked and the text is sent with it.
function skillSlash(sk, arg) {
  const kind = sk.builtin && BUILTIN_SKILL_KIND[sk.name];
  $('chat-text').value = '';
  if (kind) skillSet(kind); else chatUserSkillSet(sk);
  const kept = $('chat-text').value; // the text of a card that was open
  if (kind) { $('chat-text').value = arg; if (kept) chatBoxAdd(kept); return; }
  if (arg) { $('chat-text').value = arg; setTimeout(() => { chatSend(); if (kept) chatBoxAdd(kept); }, 0); } // the send that ran this command ends first
}
// The Skills part of the ＋ menu: the image and 3D cards (not in project conversations, which have no such card),
// then the person's own and shared skills, then Manage skills…. The other built-ins (15 of them) would make the menu
// too long; they are in the / list and on the Skills page.
function skillMenuSkills() {
  const list = userSkills === null ? [{ builtin: true, name: 'image-generation', enabled: true }, { builtin: true, name: '3d-modeling', enabled: true }] : userSkills.filter((x) => x.enabled);
  const rows = list.filter((x) => (x.builtin ? BUILTIN_SKILL_KIND[x.name] && !chatProject : true)).map((x) => {
    const kind = x.builtin && BUILTIN_SKILL_KIND[x.name];
    return `<button type="button" role="${kind ? 'menuitem' : 'menuitemcheckbox'}" data-sk-menu="${kind || 'u:' + esc(x.id)}"${kind ? '' : ` aria-checked="${!!(chatUserSkill && chatUserSkill.id === x.id)}"`}><span aria-hidden="true">${skillIcon(x)}</span> ${kind ? SKILLS[kind].title : esc(x.name)}</button>`;
  });
  return `<hr><div class="menu-h">Skills</div>${rows.join('')}<button type="button" role="menuitem" data-sk-menu="manage"><span aria-hidden="true">⚙</span> <span class="muted">Manage skills…</span></button>`;
}
const SKILLS = {
  image: { icon: '✦', name: 'Image', title: 'Make an image', hint: 'Describe the picture…', route: '#/image', page: 'image' },
  cad: { icon: '◇', name: '3D model', title: 'Make a 3D model', hint: 'Describe the part (shape and sizes in mm)…', route: '#/cad', page: 'cad' },
};
// What the suggestion looks for: a make-verb with a picture noun, or a 3D cue.
const SKILL_PICTURE = /^\s*(please\s+)?(can you\s+|could you\s+)?(draw|paint|sketch|render|illustrate|generate|create|make|produce)\b[^.\n]{0,24}\b(image|picture|photo|photograph|illustration|drawing|painting|logo|wallpaper|portrait|poster|icon)s?\b/i;
// 3D requests (cad.go). A cue says the message is about a printable part; a clear request also has a
// make or change verb and is not phrased as a question. Code (```, std::, C++) is never a 3D request,
// so "the STL vector" stays in chat.
const CAD_SITES = /https?:\/\/(www\.)?(makerworld\.com|printables\.com|thingiverse\.com|cults3d\.com|thangs\.com|myminifactory\.com)\/\S*|https?:\/\/\S+\.(stl|3mf|obj)\b/i;
const SKILL_CAD_CUE = /\b(3d[ -]?(models?|print(s|ed|er|able|ing)?|parts?|designs?)|openscad|stl|3mf|\.scad|rack[ -]?mount(ed|s)?)\b/i;
const SKILL_CAD_VERB = /\b(make|design|create|generate|build|model|modify|remix|adapt|resize|rescale|scale|change|alter|convert|turn|draw up|print me|i need|i want)\b/i;
const SKILL_POLITE = /^\s*((please|pls|hey|hi)[\s,]+)?(can|could|would|will) you\b/i;
const SKILL_QWORD = /^\s*(what|how|why|which|where|when|who|whose|should|is|are|was|were|does|do|did|can|could|would|will|am|any|tips?)\b/i;
const SKILL_CODE = /```|std::|c\+\+/i;
// cadIntent: 'clear' (Send opens the 3D card), 'hint' (chat answers, with Make this in 3D), or null.
function cadIntent(t) {
  t = t || '';
  if (SKILL_CODE.test(t) || !(SKILL_CAD_CUE.test(t) || CAD_SITES.test(t))) return null;
  const q = !SKILL_POLITE.test(t) && (SKILL_QWORD.test(t) || /\?\s*$/.test(t));
  return !q && SKILL_CAD_VERB.test(t) ? 'clear' : 'hint';
}
const skillGuess = (t) => (cadIntent(t) ? 'cad' : SKILL_PICTURE.test(t) ? 'image' : null);
// A named device or part number (GL-AR750, RPi4, ESP32), so the card offers a web look-up of its size.
const cadDevice = (t) => (t.replace(/https?:\/\/\S+/g, '').match(/\b[A-Za-z0-9][A-Za-z0-9.-]{2,}\b/g) || [])
  .some((w) => /\d/.test(w) && /[A-Za-z]{2}/.test(w) && !/^\d+(\.\d+)?(mm|cm|in|inch|u|m)$/i.test(w) && !/^3d/i.test(w));
// Chats where "Answer in chat instead" was chosen: Send no longer opens the 3D card there.
const cadChatOnly = new Set((() => { try { return JSON.parse(localStorage.getItem('outpost.cadChatOnly') || '[]'); } catch (e) { return []; } })());
let cadChatOnlyNew = false;
function cadChatOnlyAdd(id) {
  cadChatOnly.add(id);
  try { localStorage.setItem('outpost.cadChatOnly', JSON.stringify([...cadChatOnly].slice(-200))); } catch (e) { /* only for this visit */ }
}

function skillSet(k) {
  chatSkill = k; skillCardDrop(); if (k) chatUserSkill = null; skillRender();
  const t = $('chat-text'); if (k) t.placeholder = SKILLS[k].hint; else if (typeof chatPlaceholder === 'function') chatPlaceholder();
  t.focus();
}
// Add from link: the controller fetches the page or PDF and it joins the message like an attached document.
async function chatAddLink() {
  const url = await askText('Add a document from a link', '', { body: 'A web page, PDF, Word, Excel or text file. The controller downloads it; it is read like an attached file.', ok: 'Add' });
  if (url && url.trim()) { toast('Fetching…', 1500); await chatImg.addLink(url.trim()); }
}
function skillMenuClose() { $('chat-plus-menu').classList.add('hidden'); $('chat-plus').setAttribute('aria-expanded', 'false'); }
function skillMenuRender() {
  const run = $('chat-run').classList.contains('on'), net = $('chat-net').classList.contains('on');
  // In a project the message box has no switch: the project chat decides what a message needs, and here it can be said outright.
  const how = chatProject ? `<button type="button" role="menuitem" data-sk-menu="mode-task" title="Run this message as a task${chatIsThread() ? '' : ' in a thread of its own'}: planned, built on nodes and tested">${statusIcon('done')} Start as a task</button>
    <button type="button" role="menuitem" data-sk-menu="mode-research" title="Splits the question, searches the web on several nodes and writes a report with sources"><span aria-hidden="true"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-search"/></svg></span> Research</button><hr>` : '';
  setHTML('chat-plus-menu', `${how}<button type="button" role="menuitem" data-sk-menu="attach"><span aria-hidden="true"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-clip"/></svg></span> Attach images or documents</button>
    <button type="button" role="menuitem" data-sk-menu="link"><span aria-hidden="true"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-link"/></svg></span> Add from link</button>
    <button type="button" role="menuitemcheckbox" data-sk-menu="run" aria-checked="${run}"><span aria-hidden="true">▶</span> Run code${run ? ' <span class="muted">· on</span>' : ''}</button>
    ${$('chat-net').dataset.avail ? `<button type="button" role="menuitemcheckbox" data-sk-menu="net" aria-checked="${net}" title="Lets programs the model runs in this chat use the internet. Web search, connectors and tasks work without it."><span aria-hidden="true">⛨</span> Internet for code${net ? ' <span class="muted">· on</span>' : ' <span class="muted">· off</span>'}</button>` : ''}
    <button type="button" role="menuitem" data-sk-menu="stash"><span aria-hidden="true">▦</span> Search artifacts${shChatIds().length ? ` <span class="muted">· ${shChatIds().length} on</span>` : ''}</button>
    ${typeof cnMenuItem === 'function' ? cnMenuItem() : ''}
    ${skillMenuSkills()}`);
}
$('chat-plus').onclick = (e) => {
  e.stopPropagation();
  const open = $('chat-plus-menu').classList.contains('hidden');
  if (open) { skillMenuRender(); $('chat-plus-menu').classList.remove('hidden'); if (userSkills === null) userSkillsLoad().then(() => { if (!$('chat-plus-menu').classList.contains('hidden')) skillMenuRender(); }); } else skillMenuClose();
  $('chat-plus').setAttribute('aria-expanded', String(open));
  if (open) $('chat-plus-menu').querySelector('button').focus({ preventScroll: true });
};
menuKeys($('chat-plus-menu'), (back) => { skillMenuClose(); if (back !== false) $('chat-plus').focus(); });
$('chat-plus-menu').addEventListener('click', (e) => {
  const b = e.target.closest('[data-sk-menu]'); if (!b) return;
  skillMenuClose(); $('chat-plus').focus({ preventScroll: true });
  const k = b.dataset.skMenu;
  if (k === 'attach') { if (typeof pjMode !== 'undefined' && pjMode === 'task') $('nt-files').click(); else $('chat-attach').click(); } // Task mode attaches files to the task
  else if (k.startsWith('mode-')) { pjModeSet(k.slice(5)); chatButtons(); }
  else if (k === 'link') chatAddLink();
  else if (k === 'run') $('chat-run').click();
  else if (k === 'net') $('chat-net').click();
  else if (k === 'stash') shPickOpen();
  else if (k === 'connectors') cnPickOpen();
  else if (k === 'manage') location.hash = '#/skills';
  else if (k.startsWith('u:')) chatUserSkillSet((userSkills || []).find((x) => x.id === k.slice(2)) || null);
  else skillSet(k);
});
document.addEventListener('click', (e) => { if (!e.target.closest('.plus-wrap')) skillMenuClose(); });
document.addEventListener('keydown', (e) => { if (e.key === 'Escape' && !$('chat-plus-menu').classList.contains('hidden')) { e.preventDefault(); skillMenuClose(); } });

// Chips next to ＋: the chosen skill and Run code when it is on. Also the suggestion under the text.
function skillRender() {
  const run = $('chat-run').classList.contains('on');
  setHTML('chat-chips', (chatProject && pjMode !== 'ask' ? `<button type="button" class="chat-pill on" data-sk-chip="mode" title="Remove" aria-label="${pjMode === 'task' ? 'Task' : 'Research'} on. Remove">${pjMode === 'task' ? 'Task' : 'Research'} ✕</button>` : '') + (chatUserSkill ? `<button type="button" class="chat-pill on" data-sk-chip="uskill" title="Remove" aria-label="Skill ${esc(chatUserSkill.name)} on. Remove">${skillIcon(chatUserSkill)} ${esc(chatUserSkill.name)} ✕</button>` : '') + (chatSkill ? `<button type="button" class="chat-pill on" data-sk-chip="skill" title="Remove" aria-label="${SKILLS[chatSkill].name} skill on. Remove">${SKILLS[chatSkill].icon} ${SKILLS[chatSkill].name} ✕</button>` : '')
    + (run ? '<button type="button" class="chat-pill on" data-sk-chip="run" title="Turn off" aria-label="Run code on. Turn off">▶<span class="hide-ph"> Run code</span> ✕</button>' : '')
    + ($('chat-net').dataset.avail && $('chat-net').classList.contains('on') ? '<button type="button" class="chat-pill on hide-ph" data-sk-chip="net" title="Block again" aria-label="Internet for code on. Block again">⛨<span class="hide-ph"> Internet for code</span> ✕</button>' : '')
    + shChatChips() + (typeof cnChips === 'function' ? cnChips() : ''));
  const g = !chatSkill && !skillCardState ? skillGuess($('chat-text').value) : null;
  const show = g && skillDismissed !== $('chat-text').value;
  $('chat-suggest').classList.toggle('hidden', !show);
  if (show) setHTML('chat-suggest', `<span>${SKILLS[g].icon} Sounds like a ${g === 'cad' ? '3D model' : 'picture'} request.</span> <button type="button" class="small" data-sk-sug="${g}">${SKILLS[g].title}</button> <button type="button" class="link-btn" data-sk-sug="no" aria-label="Dismiss">Not now</button>`);
  // The card.
  const c = skillCardState;
  if (!c) { setHTML('chat-skill', ''); return; }
  const k = SKILLS[c.kind];
  if (c.done) { setHTML('chat-skill', `<div class="skill-card"><div class="rowline"><b>${k.icon} ${c.done}</b><span class="spacer"></span><button type="button" class="link-btn" data-sk="cancel" aria-label="Close">✕</button></div><div class="sub">${c.doneNote}</div></div>`); return; }
  let opts = '', note = '', can = true, top = '', foot = '';
  if (c.kind === 'image') {
    const ms = (imgModels || []).filter((m) => m.kind === 'image' && m.input !== 'required');
    const ready = (m) => m.accepted && m.nodes.some((n) => n.online && n.can_run);
    if (!c.model) { const m = ms.find(ready); c.model = m ? m.id : ''; }
    can = !!c.model;
    opts = `<select id="sk-model" class="chip-select" aria-label="Image model">${ms.map((m) => `<option value="${esc(m.id)}" ${m.id === c.model ? 'selected' : ''}>${esc(m.label)}${ready(m) ? '' : ' · not ready'}</option>`).join('')}</select>
      <select id="sk-size" class="chip-select" aria-label="Size">${imgSizes.image.map((s) => `<option value="${s[0]}" ${s[0] === (c.size || '768x768') ? 'selected' : ''}>${s[1]}</option>`).join('')}</select>
      <select id="sk-count" class="chip-select" aria-label="How many">${imgCounts.image.map((s) => `<option value="${s[0]}" ${+s[0] === (c.count || 1) ? 'selected' : ''}>${s[1]}</option>`).join('')}</select>`;
    note = can ? '' : '<div class="sub warn-text">No node can draw yet. Open More settings to download a model.</div>';
  } else {
    const nodes = (cadInfo && cadInfo.model_nodes) || [];
    const render = (cadInfo && cadInfo.render_nodes) || [];
    const norender = cadInfo && !render.length;
    can = !cadInfo || (nodes.length > 0 && !norender);
    if (c.routed) top = `<div class="sub">This reads like a 3D modeling request, so it came here instead of the chat. <button type="button" class="link-btn" data-sk="chat">Answer in chat instead</button></div>`;
    if (c.mesh) top += `<div class="sk-note"><b>The link is an existing model (STL or 3MF).</b> Outpost can't edit a mesh. It will design a new part in OpenSCAD that you can resize, using the page and the measurements it finds.</div>`;
    opts = (c.links ? `<label class="check"><input type="checkbox" id="sk-links"${c.readLinks ? ' checked' : ''}> Read the linked page to see what the original part is</label>` : '')
      + `<label class="check"><input type="checkbox" id="sk-lookup"${c.lookup ? ' checked' : ''}> Look up the measurements of the devices named here on the web</label>`
      + `<span class="sub">Add your own measurements in mm if you have them; they win over web numbers.</span>`;
    foot = `<span class="sub">Written by the strongest free node, rendered with OpenSCAD${render.length ? ' on ' + esc(render.join(', ')) : ''}.</span>`;
    if (norender) note = cadInstallNote(c);
    else if (cadInfo && !nodes.length) note = `<div class="sk-note">No node has a model loaded, so nothing can write the file yet.</div>`;
  }
  const box = document.activeElement && document.activeElement.id === 'sk-prompt' ? document.activeElement : null, caret = box && [box.selectionStart, box.selectionEnd];
  setHTML('chat-skill', `<div class="skill-card" role="group" aria-label="${k.title}"><div class="rowline"><b>${k.icon} ${k.title}</b><span class="spacer"></span><button type="button" class="link-btn" data-sk="cancel" aria-label="Cancel">✕</button></div>
${top}
    <textarea id="sk-prompt" rows="2" aria-label="Prompt">${esc(c.prompt)}</textarea>
    <div class="sk-opts">${opts}</div>${note}
    <div class="card-actions"><button type="button" class="primary" data-sk="go" ${can ? '' : 'disabled'}>Make it</button><button type="button" data-sk="more">More settings…</button>${foot}</div></div>`);
  if (box && !box.isConnected && $('sk-prompt')) { $('sk-prompt').focus({ preventScroll: true }); $('sk-prompt').setSelectionRange(...caret); } // drawn again while typing
  cadWatch();
}
// No node renders: offer the same one-click OpenSCAD install as the Nodes page (controller_toolinstall.go).
function cadInstallNote(c) {
  const ops = Object.values((state && state.ops) || {});
  const op = ops.find((o) => o && o.op === 'toolchain' && o.target === 'openscad');
  const running = op && !['done', 'ready', 'failed'].includes(op.state);
  if (running || (c.installing && !(op && op.state === 'failed'))) return `<div class="sk-note">Installing OpenSCAD${c.installing ? ' on ' + esc(c.installing) : ''}… <span class="muted">Make it turns on when it's ready.</span></div>`;
  const failed = op && op.state === 'failed' ? `<div class="sub warn-text">The last install failed: ${esc(op.error || 'unknown error')}</div>` : '';
  const rec = ((state && state.tool_recs) || []).find((r) => r.tool === 'openscad');
  if (rec && rec.nodes && rec.nodes.length) {
    return `<div class="sk-note"><b>No node can render 3D yet.</b> OpenSCAD is needed, ${esc(rec.size)}.${failed}
      <div class="sk-opts"><select id="sk-inst-node" class="chip-select" aria-label="Node to install OpenSCAD on">${rec.nodes.map((n, i) => `<option value="${esc(n.id)}"${n.id === c.instNode ? ' selected' : ''}>${esc(n.name)}${i ? '' : ' (recommended)'}</option>`).join('')}</select>
      <button type="button" class="small primary" data-sk="install">Install OpenSCAD</button></div></div>`;
  }
  if (rec) return `<div class="sk-note"><b>No node can render 3D yet.</b> ${esc(rec.reason || '')}${failed}</div>`;
  return `<div class="sk-note"><b>No node can render 3D yet.</b> Turn on Allow commands for a node on the <a href="#/nodes">Nodes page</a>, then install OpenSCAD there from this card.${failed}</div>`;
}
// While the 3D card waits for a renderer or a model, check again every few seconds so Make it turns on by itself.
let cadWatchTimer = null;
function cadWatch() {
  clearTimeout(cadWatchTimer);
  const c = skillCardState;
  if (!c || c.done || c.kind !== 'cad' || !cadInfo || ((cadInfo.render_nodes || []).length && (cadInfo.model_nodes || []).length)) return;
  cadWatchTimer = setTimeout(async () => {
    if (skillCardState !== c) return;
    try { cadInfo = await api('/api/cad'); } catch (e) { /* try again next time */ }
    if ((cadInfo.render_nodes || []).length) c.installing = '';
    if (skillCardState === c) skillRender();
  }, 4000);
}
async function skillOpenCard(kind, prompt, routed, typed) { // typed: the person's own words, taken from the box
  skillCardDrop();
  const c = skillCardState = { kind, prompt, typed };
  if (kind === 'cad') {
    const links = /https?:\/\//i.test(prompt);
    Object.assign(skillCardState, { routed: !!routed, links, readLinks: links, mesh: CAD_SITES.test(prompt), lookup: links || cadDevice(prompt) });
  }
  chatSkill = null; $('chat-text').placeholder = ''; if (typeof chatPlaceholder === 'function') chatPlaceholder();
  skillRender();
  const t = $('sk-prompt'); if (t) { t.focus(); t.setSelectionRange(t.value.length, t.value.length); }
  try { // read each time: a model may have been loaded since
    if (kind === 'image') imgModels = (await api('/api/images/models')).models;
    else cadInfo = await api('/api/cad');
  } catch (e) { /* the card still opens; More settings has the details */ }
  if (skillCardState === c) skillRender();
}
function skillTake() { // the text goes to the card; the composer is left empty
  const text = $('chat-text').value.trim();
  $('chat-text').value = ''; $('chat-text').style.height = '';
  return text;
}
// Send with a skill chosen opens the card instead of sending a chat message.
function skillIntercept(e) {
  if (chatProject) return; // skills open their own pages; a project conversation keeps its message
  if (!chatSkill) { cadSendRoute(e); return; }
  e.preventDefault(); e.stopImmediatePropagation();
  const text = skillTake();
  if (!text) { $('chat-text').focus(); return; }
  skillOpenCard(chatSkill, text, false, true);
}
// A clear 3D request opens the 3D card instead of going to the chat model. Nothing runs until Make it.
// Not with images or documents attached (the 3D tool can't use them), and not in a chat where
// "Answer in chat instead" was chosen.
function cadSendRoute(e) {
  const text = $('chat-text').value.trim();
  if (!text || cadIntent(text) !== 'clear' || pjMode !== 'ask' || chatCommandParse(text)) return;
  if (chatCur ? cadChatOnly.has(chatCur.id) : cadChatOnlyNew) return;
  if (chatImg.payload().length || chatImg.docs().length) return;
  e.preventDefault(); e.stopImmediatePropagation();
  skillOpenCard('cad', skillTake(), true, true);
}
$('chat-send').addEventListener('click', skillIntercept, true);
$('chat-text').addEventListener('keydown', (e) => {
  if (e.key !== 'Enter' || composing(e) || e.shiftKey || (typeof chatTouch === 'function' && chatTouch())) return;
  if (typeof chatCtrlSend === 'function' && chatCtrlSend() && !(e.ctrlKey || e.metaKey)) return;
  skillIntercept(e);
}, true);
$('chat-text').addEventListener('input', skillRender);
// Typing "/" lists skills too: load them the first time.
$('chat-text').addEventListener('input', () => { if (userSkills === null && $('chat-text').value.startsWith('/')) userSkillsLoad().then(() => { if (typeof cmdMenuRender === 'function') cmdMenuRender(); }); });
$('chat-text').closest('.chat-compose').addEventListener('click', (e) => {
  const chip = e.target.closest('[data-sk-chip]');
  if (chip) { if (chip.dataset.skChip === 'mode') { pjModeSet('ask'); chatButtons(); } else if (chip.dataset.skChip === 'run') $('chat-run').click(); else if (chip.dataset.skChip === 'net') $('chat-net').click(); else if (chip.dataset.skChip === 'stash') shChatSet(shChatIds().filter((x) => x !== chip.dataset.id)); else if (chip.dataset.skChip === 'connector') cnSet(cnChatIds().filter((x) => x !== chip.dataset.id)); else if (chip.dataset.skChip === 'uskill') chatUserSkillSet(null); else skillSet(null); return; }
  const sug = e.target.closest('[data-sk-sug]');
  if (sug) {
    if (sug.dataset.skSug === 'no') { skillDismissed = $('chat-text').value; skillRender(); return; }
    skillOpenCard(sug.dataset.skSug, skillTake(), false, true);
  }
});
$('chat-skill').addEventListener('click', async (e) => {
  const b = e.target.closest('[data-sk]'); if (!b) return;
  const c = skillCardState; if (!c) return;
  const a = b.dataset.sk;
  if (a === 'cancel') { const back = c.typed && !c.done && c.prompt.trim(); skillCardDrop(); skillRender(); if (back) $('chat-text').focus(); return; }
  if (a === 'chat') { // put the text back and send it to the chat as normal
    const text = (($('sk-prompt') || {}).value || c.prompt).trim();
    if (chatCur) cadChatOnlyAdd(chatCur.id); else cadChatOnlyNew = true;
    skillCardState = null; skillRender();
    const box = $('chat-text'), kept = box.value;
    box.value = text;
    chatSend();
    if (kept.trim()) { box.value = box.value ? box.value + '\n\n' + kept : kept; box.dispatchEvent(new Event('input')); } // typed since the card opened: it stays when the text above it has gone out
    return;
  }
  if (a === 'install') {
    const sel = $('sk-inst-node'); if (!sel || !sel.value) return;
    b.disabled = true;
    try {
      await post(`/api/nodes/${sel.value}/toolchain`, { tool: 'openscad' });
      c.installing = sel.options[sel.selectedIndex].text.replace(' (recommended)', '');
    } catch (x) { toast(x.message); b.disabled = false; } // the same HTML is not drawn again
    skillRender();
    return;
  }
  const prompt = ($('sk-prompt') || {}).value ? $('sk-prompt').value.trim() : c.prompt;
  if (a === 'more') { skillPending = { kind: c.kind, prompt }; skillCardState = null; skillRender(); if (location.hash === SKILLS[c.kind].route) skillFill(); else location.hash = SKILLS[c.kind].route; return; }
  if (a !== 'go' || !prompt) return;
  b.disabled = true;
  try {
    if (c.kind === 'image') {
      const [w, h] = $('sk-size').value.split('x').map(Number);
      await post('/api/images', { model: $('sk-model').value, prompt, width: w, height: h, count: +$('sk-count').value });
      if (skillCardState === c) skillCardState = { kind: 'image', done: 'Queued', doneNote: 'It draws in the background. <a href="#/image">Open the images</a> to watch it and download the results.' };
    } else {
      const r = await post('/api/cad', { prompt, node: 'auto', rounds: 4, check: true, read_links: !!(c.links && c.readLinks), lookup: !!c.lookup });
      cadSel = r.model.id; cadDetail = null;
      if (skillCardState === c) skillCardState = { kind: 'cad', done: 'Started', doneNote: 'The model writes the file and a node renders it. <a href="#/cad">Open the 3D page</a> to watch and download it.' };
    }
  } catch (x) { toast(x.message); c.prompt = prompt; b.disabled = false; }
  skillRender();
});
$('chat-skill').addEventListener('change', (e) => {
  const c = skillCardState; if (!c) return;
  if (e.target.id === 'sk-model') c.model = e.target.value;
  if (e.target.id === 'sk-size') c.size = e.target.value;
  if (e.target.id === 'sk-count') c.count = +e.target.value;
  if (e.target.id === 'sk-links') c.readLinks = e.target.checked;
  if (e.target.id === 'sk-inst-node') c.instNode = e.target.value;
  if (e.target.id === 'sk-lookup') c.lookup = e.target.checked;
});
// Keep the typed prompt when the card draws again (the install check redraws it).
$('chat-skill').addEventListener('input', (e) => { if (e.target.id === 'sk-prompt' && skillCardState) { skillCardState.prompt = e.target.value; skillCardState.typed = true; } });

// "Make this in 3D" under an answer to a message about 3D printing that went to the chat.
function skillAnswerAct(msgs, i) {
  for (let j = i - 1; j >= 0; j--) {
    if (msgs[j].role !== 'user') continue;
    return cadIntent(msgs[j].text) ? `<button data-sk-make="${j}" title="Open the 3D model card with your message filled in">◇ Make this in 3D</button>` : '';
  }
  return '';
}
$('chat-msgs').addEventListener('click', (e) => {
  const b = e.target.closest('[data-sk-make]'); if (!b || !chatCur) return;
  const m = chatCur.messages[Number(b.dataset.skMake)];
  if (m) skillOpenCard('cad', m.text);
});
// A new chat whose first message went to chat from the 3D card keeps going to chat (chatSendNow calls this with its id).
function cadChatOnlyMade(id) { if (cadChatOnlyNew) { cadChatOnlyAdd(id); cadChatOnlyNew = false; } }
window.addEventListener('hashchange', () => { if (/^#\/chat\/[\w-]+/.test(location.hash)) cadChatOnlyNew = false; }); // another chat was opened instead
// "More settings…": land on the full page with the prompt filled in.
function skillFill() {
  const p = skillPending; if (!p) return;
  const el = $(p.kind === 'image' ? 'img-prompt' : 'cad-prompt');
  if (el && page === SKILLS[p.kind].page) { el.value = p.prompt; skillPending = null; el.focus(); }
}
window.addEventListener('hashchange', () => setTimeout(skillFill, 0));
// Keep the chips in step with chatButtons (Run code can change from elsewhere).
(function () { const orig = chatButtons; chatButtons = function () { orig(); skillRender(); }; })();
skillRender();
