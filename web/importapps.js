'use strict';
// Settings → Import from other apps (import_apps.go): add the export of another AI app or its settings folder, see what
// is in it, pick, import. Plain script, shares globals with app.js. What the files hold is outside text: it is only
// ever drawn escaped.

let ia = { view: null, chats: 0 }; // view: the import that is open, as the controller tells it
let iaPick = null;                 // what is selected: {instr: [{on, to, text}], mem, proj, skill, chat: Set}
let iaBusy = '';                   // what is being sent, as text
let iaPct = null;
let iaErr = '';
let iaSent = null;                 // the upload, so that it can be stopped
let iaShow = {};                   // rows shown by list, when more were asked for
let iaQ = '';
let iaTimer = 0;
const IA_ROWS = 20;

// Where each app keeps its export. Checked against the apps' own help pages on January 1, 2027.
const IA_APPS = [
  ['Claude', 'In Claude on the web or in Claude Desktop: Settings → Privacy → Export data. A link comes by email. If there is more than one zip, add them all.', 'Chats, memory, projects with their instructions and documents. Files you attached and your profile preferences are not in Claude\'s export.'],
  ['ChatGPT', 'In ChatGPT: Settings → Data controls → Export data. A link comes by email; add the zip.', 'Chats, custom instructions, and memories it saved during those chats. Projects, GPTs and the full memory list are not in ChatGPT\'s export.'],
  ['Gemini', 'At takeout.google.com select only My Activity, then only Gemini Apps, and set the format to JSON.', 'Chats. Gems and saved info do not come over.'],
  ['Microsoft Copilot', 'In the Microsoft privacy dashboard: Copilot → Copilot app activity history → Export all activity history. Add the CSV file.', 'Chats. Memory and settings are not in the export.'],
  ['Grok', 'In Grok: Settings → Data controls → Download account data. Add the zip.', 'Chats and projects.'],
  ['DeepSeek', 'In DeepSeek: Settings → Data → Export data. Add the zip.', 'Chats.'],
  ['Mistral', 'At admin.mistral.ai: Export → Export your data. Add the file as you got it.', 'Chats.'],
  ['Perplexity', 'In Perplexity: Account → Export my data. A link comes by email; add the file.', 'Chats, as far as they can be read: Perplexity does not say how the file is built.'],
  ['Open WebUI', 'In Open WebUI: Settings → Data controls → Export chats. Add the JSON file.', 'Chats.'],
  ['LM Studio', 'Add the folder <code>.lmstudio</code> from your home folder.', 'Chats, system prompts of presets, and connectors to set up.'],
  ['Claude Code, Codex, Gemini CLI, Cursor', 'Add the folder <code>.claude</code>, <code>.codex</code>, <code>.gemini</code> or <code>.cursor</code> from your home folder, or single files such as <code>CLAUDE.md</code>, <code>.claude.json</code> and Claude Desktop\'s <code>claude_desktop_config.json</code>.', 'Instructions, skills, and connectors to set up. Sign-ins, hooks and session logs stay behind.'],
];

// Of a folder only files that can be imported leave this computer. A settings folder also holds sign-ins and logs.
const IA_SECRET = /(^|\/)(\.credentials\.json|credentials[^/]*|auth\.json|oauth[^/]*|\.env[^/]*|id_[a-z0-9]+|[^/]*\.(key|pem|p12|pfx))$/i;
const IA_SKIP = /(^|\/)(node_modules|\.git|plugins|cache|shell-snapshots|file-history|todos|sessions|logs?)\//i;
const IA_WANT = /(^|\/)(claude\.md|agents(\.override)?\.md|gemini\.md|\.cursorrules|[^/]*\.mdc|\.?(claude|cursor)\/rules\/.*\.md|\.?mcp(_config)?\.json|settings(\.local)?\.json|config\.toml|\.claude\.json|claude_desktop_config\.json|[^/]*\.(preset|conversation)\.json|conversations[^/]*\.json|(conversations|projects|memories)\/[^/]*\.json|(projects|memories|user|user_settings|custom_instructions)\.json|chat-[^/]*\.json|my ?activity\.(json|html)|prod-grok-backend\.json|copilot[^/]*\.csv|[^/]*\.zip)$/i;
function iaFilter(files) {
  const path = (f) => f.webkitRelativePath || f.name;
  const skills = files.map(path).filter((p) => /(^|\/)SKILL\.md$/.test(p)).map((p) => p.slice(0, -8));
  return files.filter((f) => {
    const p = path(f);
    if (IA_SECRET.test(p)) return false;
    return !p.includes('/') || (!IA_SKIP.test(p) && (IA_WANT.test(p) || skills.some((s) => p.startsWith(s))));
  });
}

const iaN = (n, one, many) => `${n.toLocaleString()} ${n === 1 ? one : many || one + 's'}`;

async function iaLoad() {
  if (iaBusy) return;
  let got;
  try { got = await api('/api/import'); } catch (e) { return; }
  if (!iaBusy) iaTake(got);
}

function iaTake(got) {
  const was = ia.view;
  ia = { view: got.import || null, chats: got.imported_chats };
  if (!ia.view || ia.view.state) iaPick = null;
  else if (!iaPick || !was || was.id !== ia.view.id) iaDefaults(ia.view);
  iaDraw();
  clearTimeout(iaTimer);
  if (ia.view && ia.view.state === 'importing') iaTimer = setTimeout(iaLoad, 700);
  else if (was && was.state === 'importing') { // other pages show what came over
    if (typeof refreshGroups === 'function') refreshGroups(true);
    api('/api/projects').then(setProjects).catch(() => {});
    loadPrefs(); loadMemory();
  }
}

// Selected at first: everything that is new and fits.
function iaDefaults(v) {
  iaShow = {}; iaQ = '';
  const left = { chat: v.room.chat, task: v.room.task };
  const coding = /^(Claude Code|Codex|Gemini CLI|Cursor|Windsurf|VS Code|another app)$/;
  const instr = v.instructions.map((x) => {
    const to = coding.test(x.source) && v.has_account ? 'task' : 'chat', n = [...x.text].length + 2, on = n <= left[to];
    if (on) left[to] -= n;
    return { on, to, text: x.text };
  });
  const have = new Set(v.projects.map((p) => p.key));
  iaPick = {
    instr, replace: false,
    proj: new Set(v.projects.filter((p) => !p.have).map((p) => p.key)),
    mem: new Set(v.memories.map((m, i) => (!m.project || have.has(m.project) ? i : -1)).filter((i) => i >= 0).slice(0, v.room.memories)),
    skill: new Set(v.skills.map((s, i) => (s.have || s.error ? -1 : i)).filter((i) => i >= 0)),
    chat: new Set(v.chats.filter((c) => !c.have).map((c) => c.key)),
  };
}

function iaStart() {
  const chats = ia.chats ? `<p class="ia-had">${iaN(ia.chats, 'chat')} came from other apps. They are under <b>Archived chats</b> in the sidebar's filter, and search finds them. <button type="button" class="link-btn" data-ia="chats-del">Remove them…</button></p>` : '';
  return `${iaErr ? `<div class="cp-box warn" role="alert">${esc(iaErr)}</div>` : ''}
    <div class="np-drop ia-drop" id="ia-drop"><div>Drop an export or a settings folder here</div>
      <div class="btns ia-btns"><button type="button" class="primary" data-ia="file">Choose files…</button><button type="button" data-ia="folder">Choose a folder…</button></div>
      <p class="hint">The .zip as you got it, single files, or a folder such as <code>.claude</code>. Sign-ins and logs in a folder are not sent.</p></div>
    <input type="file" id="ia-file" multiple class="hidden" aria-label="Files to import"><input type="file" id="ia-folder" webkitdirectory class="hidden" aria-label="Folder to import">
    ${chats}
    <h3 class="ia-h">Where to get the file</h3>
    <div class="ia-apps">${IA_APPS.map(([n, how, what]) => `<details><summary>${n}</summary><p>${how}</p><p class="muted"><b>Comes over:</b> ${what}</p></details>`).join('')}</div>
    <ul class="ia-notes muted"><li>Another app? If it exports chats as JSON, try that file.</li><li>Meta AI is missing because Meta does not publish how its export is built.</li><li>No memory in the export? Ask the other app to list everything it remembers about you, and add that under Memory.</li></ul>`;
}

// One list of the review. rows are the drawn rows; all: the button for all or none.
function iaSec(key, title, count, sub, rows, tools = '') {
  const max = iaShow[key] || IA_ROWS, more = rows.length - max;
  return `<section class="ia-sec" data-ia-sec="${key}"><div class="section-head"><h2>${title}</h2><span class="sub" id="ia-n-${key}">${count}</span><span class="spacer"></span>${tools}</div>
    ${sub ? `<p class="hint">${sub}</p>` : ''}<div data-ia-rows="${key}"><div class="mem-list">${rows.slice(0, max).join('') || '<p class="hint mem-empty">Nothing matches.</p>'}</div>
    ${more > 0 ? `<button type="button" class="link-btn" data-ia="more" data-k="${key}">Show ${iaN(Math.min(more, 100), 'more', 'more')} of ${more.toLocaleString()}</button>` : ''}</div></section>`;
}
const iaAll = (k) => `<button type="button" class="small" data-ia="all" data-k="${k}">Select all</button><button type="button" class="small" data-ia="none" data-k="${k}">Select none</button>`;
const iaRow = (k, id, on, main, sub, off, extra = '') => `<div class="mem-row ia-row"><label class="check"><input type="checkbox" data-ia-pick="${k}" value="${esc(id)}"${on ? ' checked' : ''}${off ? ' disabled' : ''}> <span class="mem-t"><span>${main}</span>${sub ? `<span class="muted ia-sub">${sub}</span>` : ''}</span></label>${extra}</div>`;
const iaFold = (label, text) => (text ? `<details class="ia-text"><summary>${label}</summary><pre class="out">${esc(text)}</pre></details>` : '');

function iaShownChats() {
  const q = iaQ.trim().toLowerCase();
  return q ? ia.view.chats.filter((c) => c.title.toLowerCase().includes(q)) : ia.view.chats;
}

function iaCounts() {
  const v = ia.view, p = iaPick;
  return { instr: p.instr.filter((x) => x.on && x.text.trim()).length, mem: [...p.mem].filter((i) => iaMemOK(v.memories[i])).length, proj: p.proj.size, skill: p.skill.size, chat: p.chat.size };
}
// A fact of a project comes over only with its project.
function iaMemOK(m) {
  if (!m.project) return true;
  const p = ia.view.projects.find((x) => x.key === m.project);
  return !!p && (p.have || iaPick.proj.has(p.key));
}
// How many characters the chosen instructions add to each place.
function iaInstrSize(to) { return iaPick.instr.filter((x) => x.on && x.to === to && x.text.trim()).reduce((n, x) => n + [...x.text.trim()].length + 2, 0); }

function iaServers(v) {
  if (!v.servers.length) return '';
  const admin = me.role === 'admin';
  const rows = v.servers.map((s, i) => `<div class="mem-row"><div class="mem-t"><div>${esc(s.name)} <span class="muted">· ${s.url ? 'web address' : 'program'}</span></div><code class="ia-cmd">${esc(s.url || s.command)}</code>${(s.needs || []).length ? `<div class="muted">Needs: ${esc(s.needs.join(', '))}</div>` : ''}</div>
      ${admin ? `<div class="mem-acts"><button type="button" class="small" data-ia="server" data-i="${i}">Set up…</button></div>` : ''}</div>`);
  return iaSec('servers', 'Connectors', iaN(v.servers.length, 'found', 'found'), `Not imported: a connector reaches other systems, so each one is set up by hand. ${admin ? '<b>Set up…</b> opens the form with its address or program filled in.' : 'An admin can set them up under Settings → Connections.'} Keys in the file were left out; enter them again.`, rows);
}

function iaReview(v) {
  const p = iaPick, n = iaCounts(), out = [];
  const from = v.sources.join(', ');
  out.push(`<div class="ia-top"><b>Found in your files:</b> ${esc(from)}</div>`);
  if (v.notes.length) out.push(`<div class="cp-box"><b>Left out</b><ul class="ia-notes">${v.notes.map((x) => `<li>${esc(x)}</li>`).join('')}</ul></div>`);
  if (v.instructions.length) {
    const rows = v.instructions.map((x, i) => iaRow('instr', i, p.instr[i].on, `${esc(x.source)} <span class="muted">· ${esc(x.label)}</span>`, '', false,
      `<div class="ia-instr"><textarea rows="3" data-ia-text="${i}" aria-label="Instructions from ${esc(x.source)}, ${esc(x.label)}">${esc(p.instr[i].text)}</textarea>
       <label>Use for <select data-ia-to="${i}"><option value="chat"${p.instr[i].to === 'chat' ? ' selected' : ''}>every chat</option>${v.has_account ? `<option value="task"${p.instr[i].to === 'task' ? ' selected' : ''}>every task</option>` : ''}</select></label></div>`));
    out.push(iaSec('instr', 'Instructions', '', 'Added below your own under Settings → Defaults. Read them first: they steer every answer. You can change the text here.', rows,
      `<label class="check ia-rep"><input type="checkbox" data-ia-replace${p.replace ? ' checked' : ''}> Replace mine</label>`) + '<p class="hint" id="ia-room" role="status"></p>');
  }
  if (v.memories.length) {
    const name = (k) => { const x = v.projects.find((y) => y.key === k); return x ? `for the project ${esc(x.name)}` : 'for a project that is not in the file'; };
    out.push(iaSec('mem', 'Memory', '', `Outpost has room for ${iaN(v.room.memories, 'more fact')}. Each is added to every chat, so fewer is better.`,
      v.memories.map((m, i) => iaRow('mem', i, p.mem.has(i) && iaMemOK(m), esc(m.text), m.project ? name(m.project) : '', !iaMemOK(m))), iaAll('mem')));
  }
  if (v.projects.length) {
    out.push(iaSec('proj', 'Projects', '', 'Each becomes a project here, with its instructions, and its documents in Artifacts.',
      v.projects.map((x) => iaRow('proj', x.key, p.proj.has(x.key), esc(x.name), `${esc(x.source)} · ${iaN(x.docs.length, 'document')}${x.have ? ' · already here' : ''}`, x.have, iaFold('Instructions', x.instructions) + iaFold('Documents', x.docs.join('\n')))), iaAll('proj')));
  }
  if (v.skills.length) {
    out.push(iaSec('skill', 'Skills', '', 'They arrive switched off. Read each one, then switch it on under <a href="#/skills">Skills</a>.',
      v.skills.map((x, i) => iaRow('skill', i, p.skill.has(i), esc(x.name), `${x.error ? 'Cannot be used here: ' + esc(x.error) : esc(x.description)}${x.have ? ' · you have a skill with this name' : ''} · ${iaN(x.files, 'file')}`, x.have || !!x.error, iaFold('Read it', x.text))), iaAll('skill')));
  }
  if (v.chats.length) {
    const had = v.chats.filter((c) => c.have).length, many = v.sources.length > 1;
    out.push(iaSec('chat', 'Chats', '', `They go under <b>Archived chats</b>, so they do not fill your sidebar. Search finds them, and writing in one brings it back.${had ? ` ${iaN(had, 'chat is', 'chats are')} already here.` : ''}`,
      iaShownChats().map((c) => iaRow('chat', c.key, p.chat.has(c.key), esc(c.title), `${many ? esc(c.source) + ' · ' : ''}${c.updated.startsWith('0001') ? '' : new Date(c.updated).toLocaleDateString([], { year: 'numeric', month: 'short', day: 'numeric' }) + ' · '}${iaN(c.messages, 'message')}${c.have ? ' · already here' : ''}`, c.have)),
      `<input type="search" id="ia-q" placeholder="Filter chats" aria-label="Filter chats" value="${esc(iaQ)}"><button type="button" class="small" data-ia="year">Last 12 months</button>${iaAll('chat')}`));
  }
  out.push(iaServers(v));
  out.push(`<div class="ia-foot"><span id="ia-sum" class="muted" role="status"></span><span class="spacer"></span><button type="button" data-ia="drop">Cancel</button><button type="button" class="primary" data-ia="go"${Object.values(n).some(Boolean) ? '' : ' disabled'}>Import</button></div>`);
  return (iaErr ? `<div class="cp-box warn" role="alert">${esc(iaErr)}</div>` : '') + out.join('');
}

// The numbers, without drawing the lists again: a box that is being typed in stays.
function iaTally() {
  if (!iaPick || !ia.view || !$('ia-sum')) return;
  const v = ia.view, n = iaCounts(), all = { instr: v.instructions.length, mem: v.memories.length, proj: v.projects.length, skill: v.skills.length, chat: v.chats.length };
  for (const k in all) if ($('ia-n-' + k)) $('ia-n-' + k).textContent = `${n[k].toLocaleString()} of ${all[k].toLocaleString()} selected`;
  const over = [];
  for (const [to, name] of [['chat', 'chats'], ['task', 'tasks']]) {
    const size = iaInstrSize(to), room = iaPick.replace ? v.room[to + '_max'] : v.room[to];
    if (size > room + 2) over.push(`The instructions for ${name} are ${(size - room).toLocaleString()} characters too long. Shorten them or leave some out.`);
  }
  if (n.mem > v.room.memories) over.push(`${(n.mem - v.room.memories).toLocaleString()} more facts are selected than Outpost has room for.`);
  if ($('ia-room')) { $('ia-room').textContent = over.filter((x) => x.startsWith('The inst')).join(' '); $('ia-room').classList.toggle('warn-text', over.length > 0); }
  const parts = [[n.instr, 'instruction text'], [n.mem, 'memory', 'memories'], [n.proj, 'project'], [n.skill, 'skill'], [n.chat, 'chat']].filter((x) => x[0]).map((x) => iaN(...x));
  $('ia-sum').textContent = over.length ? over.join(' ') : parts.join(', ') || 'Nothing is selected';
  document.querySelector('[data-ia=go]').disabled = !parts.length || over.length > 0;
}

function iaDone(v) {
  const r = v.result, line = (n, one, many, where) => (n ? `<li>${iaN(n, one, many)} ${where}</li>` : '');
  const list = line(r.instructions, 'instruction text', '', 'under Settings → Defaults') + line(r.memories, 'memory', 'memories', 'under Settings → Memory') + line(r.projects, 'project', '', 'under <a href="#/projects">Projects</a>')
    + line(r.skills, 'skill', '', 'under <a href="#/skills">Skills</a>, switched off until you switch them on') + line(r.chats, 'chat', '', 'under Archived chats in the sidebar\'s filter');
  return `<div class="ia-top" role="status"><b>${list ? 'Imported' : 'Nothing was imported'}</b></div>${list ? `<ul class="ia-notes">${list}</ul>` : ''}
    ${(r.problems || []).length ? `<div class="cp-box warn"><b>Not everything came over</b><ul class="ia-notes">${r.problems.map((x) => `<li>${esc(x)}</li>`).join('')}</ul></div>` : ''}
    ${iaServers(v)}<div class="modal-foot"><button type="button" class="primary" data-ia="drop">Done</button></div>`;
}

function iaDraw() {
  const host = $('ia-body');
  if (!host) return;
  const v = ia.view;
  if (iaBusy) { setHTML(host, `<div class="ia-busy" role="status"><span>${esc(iaBusy)}</span>${bar(iaPct === null ? 100 : iaPct, 'good')}<div class="btns"><button type="button" data-ia="stop">Cancel</button></div></div>`); return; }
  if (!v) { setHTML(host, iaStart()); return; }
  if (v.state === 'importing') {
    setHTML(host, `<div class="ia-busy" role="status"><span>Importing${v.step ? ' ' + esc(v.step) : ''}… ${v.done.toLocaleString()} of ${v.total.toLocaleString()}</span>${bar(v.total ? 100 * v.done / v.total : 0, 'good')}<p class="hint">You can leave this page; it goes on.</p></div>`);
    return;
  }
  setHTML(host, v.state === 'done' ? iaDone(v) : iaReview(v));
  iaTally();
}

// Draws the rows of one list again, so that the rest keeps its focus, scroll place and what is folded open.
function iaDrawRows(k) {
  const t = document.createElement('template'), sel = `[data-ia-rows=${k}]`, old = document.querySelector(sel);
  t.innerHTML = iaReview(ia.view);
  const now = t.content.querySelector(sel);
  if (old && now) old.replaceWith(now);
  iaTally();
}

async function iaSend(list) {
  if (iaBusy) return;
  const all = [...list], files = iaFilter(all);
  iaErr = '';
  if (!files.length) { iaErr = all.length ? 'Nothing in there that Outpost can import.' : 'That folder is empty.'; iaDraw(); return; }
  if (files.length > 3000) { iaErr = `${files.length.toLocaleString()} files are too many at once. Make a zip of the folder and add that.`; iaDraw(); return; }
  const fd = new FormData();
  files.forEach((f) => fd.append(f.webkitRelativePath || f.name, f));
  iaBusy = 'Uploading…'; iaPct = 0; iaDraw();
  try {
    const got = await new Promise((resolve, reject) => {
      const x = iaSent = new XMLHttpRequest();
      x.open('POST', '/api/import');
      x.withCredentials = true;
      x.upload.onprogress = (e) => { if (e.lengthComputable) { iaPct = 100 * e.loaded / e.total; iaBusy = `Uploading… ${Math.round(iaPct)}%`; iaDraw(); } };
      x.upload.onload = () => { iaBusy = 'Reading the files… A large export can take a minute.'; iaPct = null; iaDraw(); };
      x.onerror = () => reject(new Error(NO_ANSWER));
      x.onabort = () => reject(new Error(''));
      x.onload = () => {
        let body = {}; try { body = JSON.parse(x.responseText); } catch (e) { /* not JSON */ }
        x.status >= 200 && x.status < 300 ? resolve(body) : reject(new Error(failText(x, body)));
      };
      x.send(fd);
    });
    iaBusy = ''; iaPick = null;
    iaTake(got);
  } catch (e) { iaBusy = ''; iaErr = e.message; iaLoad(); iaDraw(); }
  iaSent = null;
}

function iaSetUp(s) {
  document.querySelector('#set-nav a[data-sec=conn]').click();
  $('cn-addbox').open = true;
  if (s.url) {
    cpTab('web'); $('cn-name').value = s.name; $('cn-url').value = s.url;
    $('cn-hname').value = (s.needs || []).find((x) => !x.startsWith('a key')) || '';
  } else if (cpOn) {
    cp = { step: 'paste', text: s.setup || s.command }; cpTab('program');
  } else toast('This one is a program. Switch on “Allow programs as connectors” first, then select Set up… again.', 7000);
  $('cn-addbox').scrollIntoView({ block: 'center' });
}

(function iaWire() {
  const host = $('ia-body');
  if (!host) return;
  const set = (k) => iaPick[k];
  host.addEventListener('click', async (e) => {
    const b = e.target.closest('[data-ia]');
    if (!b) return;
    const k = b.dataset.k;
    switch (b.dataset.ia) {
      case 'file': $('ia-file').click(); break;
      case 'folder': $('ia-folder').click(); break;
      case 'stop': if (iaSent) iaSent.abort(); break;
      case 'more': iaShow[k] = (iaShow[k] || IA_ROWS) + 100; iaDrawRows(k); break;
      case 'all': case 'none': case 'year': {
        const on = b.dataset.ia !== 'none', v = ia.view;
        if (k === 'mem') { iaPick.mem = new Set(on ? v.memories.map((m, i) => i).filter((i) => iaMemOK(v.memories[i])) : []); }
        else if (k === 'proj') iaPick.proj = new Set(on ? v.projects.filter((x) => !x.have).map((x) => x.key) : []);
        else if (k === 'skill') iaPick.skill = new Set(on ? v.skills.map((x, i) => i).filter((i) => !v.skills[i].have && !v.skills[i].error) : []);
        else if (b.dataset.ia === 'year') { const from = Date.now() - 365 * 864e5; iaPick.chat = new Set(v.chats.filter((c) => !c.have && Date.parse(c.updated) >= from).map((c) => c.key)); }
        else iaShownChats().forEach((c) => { if (!c.have) { if (on) iaPick.chat.add(c.key); else iaPick.chat.delete(c.key); } }); // with a filter: only what it shows
        iaDrawRows(k || 'chat'); if (k === 'proj') iaDrawRows('mem');
        break;
      }
      case 'server': iaSetUp(ia.view.servers[+b.dataset.i]); break;
      case 'drop':
        b.disabled = true;
        try { await api('/api/import', { method: 'DELETE' }); iaErr = ''; } catch (x) { toast(x.message); }
        iaLoad(); break;
      case 'chats-del':
        if (!await askConfirm(`Remove the ${iaN(ia.chats, 'chat')} that came from other apps? Chats you have written in since, or brought back from the archive, stay.`, { ok: 'Remove', danger: true })) return;
        b.disabled = true; b.textContent = 'Removing…';
        try { const r = await api('/api/import/chats', { method: 'DELETE' }); toast(`Removed ${iaN(r.removed, 'chat')}${r.kept ? `, kept ${r.kept}` : ''}`); } catch (x) { toast(x.message); }
        iaLoad(); if (typeof refreshGroups === 'function') refreshGroups(true); break;
      case 'go': {
        const p = iaPick, v = ia.view;
        b.disabled = true; iaErr = '';
        try {
          iaTake(await post('/api/import/apply', { id: v.id, replace: p.replace, instructions: p.instr.filter((x) => x.on && x.text.trim()).map((x) => ({ text: x.text, to: x.to })),
            memories: [...p.mem].filter((i) => iaMemOK(v.memories[i])), projects: [...p.proj], skills: [...p.skill], chats: [...p.chat] }));
          $('set-import').scrollIntoView({ block: 'start' });
        } catch (x) { b.disabled = false; toast(x.message, 6000); if (x.status === 409) iaLoad(); }
        break;
      }
    }
  });
  host.addEventListener('change', (e) => {
    const t = e.target;
    if (t.id === 'ia-file' || t.id === 'ia-folder') { const fs = [...t.files]; t.value = ''; if (fs.length) iaSend(fs); return; }
    if (!iaPick) return;
    if (t.dataset.iaPick) {
      const k = t.dataset.iaPick, id = k === 'proj' || k === 'chat' ? t.value : +t.value;
      if (k === 'instr') iaPick.instr[id].on = t.checked;
      else if (t.checked) set(k).add(id); else set(k).delete(id);
      if (k === 'proj') iaDrawRows('mem'); else iaTally(); // the facts of a project follow it
    } else if (t.dataset.iaTo) { iaPick.instr[+t.dataset.iaTo].to = t.value; iaTally(); }
    else if ('iaReplace' in t.dataset) { iaPick.replace = t.checked; iaTally(); }
  });
  host.addEventListener('input', (e) => {
    if (e.target.dataset.iaText && iaPick) { iaPick.instr[+e.target.dataset.iaText].text = e.target.value; iaTally(); }
    if (e.target.id === 'ia-q') { iaQ = e.target.value; delete iaShow.chat; iaDrawRows('chat'); }
  });
  const hasFiles = (e) => [...((e.dataTransfer && e.dataTransfer.types) || [])].includes('Files');
  const drop = () => $('ia-drop');
  host.addEventListener('dragover', (e) => { if (hasFiles(e) && drop()) { e.preventDefault(); e.dataTransfer.dropEffect = 'copy'; drop().classList.add('drop-on'); } });
  host.addEventListener('dragleave', () => { if (drop()) drop().classList.remove('drop-on'); });
  host.addEventListener('drop', async (e) => {
    if (!hasFiles(e) || !drop()) return;
    e.preventDefault(); drop().classList.remove('drop-on');
    try { iaSend(await dropFiles(e.dataTransfer)); } catch (x) { toast(x.message, 5000); }
  });
})();
