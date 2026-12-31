'use strict';
// Add node, run and job dialogs, command palette, modals and delegated click handlers. Plain script, no modules: shares globals with app.js and loads after it (see index.html).

// ---------- add node ----------
let addToken = null;
let addJoined = ''; // the node that used the last code, for the button beside the note about it
let addFetching = false; // the controller is downloading the other systems' programs
function renderAddCmds() {
  if (!addToken) return;
  const target = $('ssh-target').value.trim();
  const install = `sudo chmod +x ~/outpost-linux-amd64 && sudo ~/outpost-linux-amd64 install node --join ${addToken.token}`;
  $('cmd-linux').textContent = target ? `ssh -t ${target} '${install}'` : install;
}
$('ssh-target').addEventListener('input', () => {
  try { localStorage.setItem('outpost.sshTarget', $('ssh-target').value.trim()); } catch (e) {}
  renderAddCmds();
});
// The code stays the same until a node uses it (or it nearly expires); then a
// fresh one replaces it, even while the dialog is open.
async function freshAddToken() {
  if (addToken && addToken.id) {
    try {
      const st = await api(`/api/tokens/${addToken.id}`);
      const left = st.expires ? new Date(st.expires) - srvNow() : 0;
      if (st.status === 'valid' && left > 5 * 60 * 1000) return null;
      if (st.status === 'used') {
        addToken = await post('/api/tokens');
        addJoined = st.node || '';
        return `✓ ${st.node || 'A node'} joined. The code below is a new one, for the next machine.`;
      }
    } catch (e) { if (e.message === SIGNED_OUT) throw e; }
  }
  addToken = await post('/api/tokens');
  return null;
}
// The new machine's OS: start on the one this browser runs on; a tab switches. Only that platform's missing binaries are named.
let addOs = /Windows/i.test(navigator.userAgent) ? 'win' : 'unix';
function addOsRender() {
  document.querySelectorAll('[data-addos]').forEach((b) => b.classList.toggle('on', b.dataset.addos === addOs));
  $('add-unix').classList.toggle('hidden', addOs !== 'unix');
  $('add-win').classList.toggle('hidden', addOs !== 'win');
  const have = (addToken && addToken.platforms) || [];
  const want = addOs === 'win' ? ['windows-amd64'] : ['linux-amd64', 'linux-arm64', 'darwin-amd64', 'darwin-arm64'];
  const missing = want.filter((p) => !have.includes(p)), np = $('add-noplat');
  const newer = (addToken && addToken.newer) || {}, late = addFetching ? [] : missing.filter((p) => newer[p]), none = missing.filter((p) => !late.includes(p));
  const notes = [];
  if (none.length) notes.push(`The one-paste command needs each system's program on this controller. Missing: ${none.map((p) => sysName(p)).join(', ')}. ${addFetching ? 'The controller is downloading them; this updates by itself.' : 'Upload them in the Details panel of the Nodes page.'}`);
  // A stored program newer than the controller is never handed out (controller_addnode.go).
  if (late.length) notes.push(`This controller runs ${addToken.version}, but its programs for ${late.map((p) => `${sysName(p)} (${newer[p]})`).join(', ')} are newer, and a new node must not be newer than its controller. Update the controller on the Nodes page first.`);
  np.textContent = notes.join(' ');
  np.classList.toggle('hidden', !missing.length);
  // Download links for "Other ways": the controller serves each program to a holder of the join code.
  const tok = (addToken && addToken.token) || '';
  document.querySelectorAll('.dl-bin').forEach((a) => {
    const p = a.dataset.plat;
    a.href = `/install/bin/${p}?t=${encodeURIComponent(tok)}`;
    a.classList.toggle('hidden', !tok || !have.includes(p));
  });
}
document.querySelectorAll('[data-addos]').forEach((b) => { b.onclick = () => { addOs = b.dataset.addos; addOsRender(); }; });
function showAddToken(note) {
  if (addToken.fetching !== undefined) addFetching = !!addToken.fetching;
  renderAddCmds();
  $('cmd-win').textContent = '.\\' + addToken.windows.replace(/^outpost\.exe/, 'outpost-windows-amd64.exe');
  $('cmd-mac').textContent = 'chmod +x ./outpost-darwin-arm64 && sudo ./outpost-darwin-arm64 ' + addToken.macos.replace(/^outpost /, '');
  $('cmd-curl').textContent = addToken.curl_unix || '';
  $('cmd-curlwin').textContent = addToken.curl_win || '';
  addOsRender();
  const n = $('add-note');
  n.textContent = note || ''; n.classList.toggle('hidden', !note);
  const nd = note && addJoined && state && state.nodes.find((x) => x.id === addJoined || nodeName(x) === addJoined);
  if (nd) {
    const b = document.createElement('button');
    b.type = 'button'; b.className = 'small'; b.id = 'add-open'; b.textContent = 'Load a model on it…';
    b.onclick = () => { closeModal('modal-add'); location.hash = '#/nodes'; openNodeDrawer(nd.id); };
    n.append(' ', b);
  }
  addJoined = '';
}
let addTimer = null;
async function pollAddToken() {
  clearTimeout(addTimer);
  if ($('modal-add').classList.contains('hidden')) return;
  if (loginFor !== null) { addTimer = setTimeout(pollAddToken, 3000); return; } // signed out: it goes on after the next sign-in
  try {
    const before = addToken && addToken.id;
    const note = await freshAddToken();
    if (addToken.id !== before) showAddToken(note);
    // The controller may be downloading the other systems' programs; show them as they arrive.
    const st = await api(`/api/tokens/${addToken.id}`);
    const was = addFetching;
    addFetching = !!st.fetching;
    const offer = (t) => JSON.stringify([t.platforms || [], t.newer || {}]);
    if (st.platforms && offer(st) !== offer(addToken)) { addToken.platforms = st.platforms; addToken.newer = st.newer; addOsRender(); }
    else if (addFetching !== was) addOsRender();
  } catch (e) {}
  addTimer = setTimeout(pollAddToken, 3000);
}
$('add-regen').onclick = async () => {
  try {
    addToken = await post('/api/tokens', { replace: addToken && addToken.id });
    showAddToken('New code made. The previous code no longer works.');
  } catch (e) { toast(e.message); }
};
$('btn-add').onclick = async () => {
  try {
    await freshAddToken();
    try { $('ssh-target').value = localStorage.getItem('outpost.sshTarget') || ''; } catch (e) {}
    showAddToken(null);
    $('add-url').textContent = state ? state.advertise : '';
    openModal('modal-add');
    addTimer = setTimeout(pollAddToken, 3000);
  } catch (e) { toast(e.message); }
};

// ---------- run + job modals ----------
function openRun(id) {
  runNodeId = id; runOpened++;
  $('run-node').textContent = nodeName(nodeById(id));
  $('run-err').classList.add('hidden');
  openModal('modal-run'); $('run-cmd').focus();
}
$('run-cmd').addEventListener('keydown', (e) => { if (e.key === 'Enter' && !composing(e)) $('run-go').click(); });
let runOpened = 0; // counts the openings, so a late answer knows its dialog
$('run-go').onclick = async () => {
  const mine = runOpened, here = () => runOpened === mine && dialogOpen('modal-run');
  $('run-err').classList.add('hidden');
  const body = { command: $('run-cmd').value, input_name: $('run-in-name').value, input_text: $('run-in-text').value,
    collect: $('run-collect').value, timeout_s: parseInt($('run-timeout').value, 10) || 600 };
  $('run-go').disabled = true; // a second Enter would run it twice
  try { const r = await post(`/api/nodes/${runNodeId}/jobs`, body); if (here()) { closeModal('modal-run'); openJob(r.job_id); } else toast('The command was started; it is under Recent jobs'); refresh(); }
  catch (e) { if (!here()) toast(e.message, 5000); $('run-err').textContent = e.message; $('run-err').classList.toggle('hidden', !here()); }
  $('run-go').disabled = false;
};
let jobCopied = 0; // when the open job's files were last seen on their way
function openJob(id) {
  clearTimeout(jobTimer); openJobId = id; jobCopied = 0;
  ['job-title', 'job-status', 'job-kv', 'job-out', 'job-files'].forEach((x) => { $(x).innerHTML = ''; }); $('job-out')._h = $('job-files')._h = null; // nothing of the job shown before
  $('job-status').className = 'pill hidden'; ['job-err', 'job-cleaned', 'job-cancel'].forEach((x) => $(x).classList.add('hidden'));
  openModal('modal-job'); pollJob();
}
async function pollJob() {
  if (!openJobId) return;
  const id = openJobId;
  let j;
  try { j = await api(`/api/jobs/${id}`); } catch (e) {
    if (id !== openJobId || e.message === SIGNED_OUT) return;
    if (e.status === 404) { $('job-title').textContent = 'Job not found'; $('job-err').textContent = 'The controller no longer has this job. It keeps only the newest ones.'; $('job-err').classList.remove('hidden'); $('job-cancel').classList.add('hidden'); return; }
    clearTimeout(jobTimer); jobTimer = setTimeout(pollJob, 1500); return;
  }
  if (id !== openJobId) return;
  $('job-title').textContent = j.command;
  $('job-status').className = `pill st-${j.status}`; $('job-status').textContent = label(j.status);
  const dur = j.ended ? ((new Date(j.ended) - new Date(j.created)) / 1000).toFixed(1) + ' s' : 'running…';
  const inf = j.inference && (j.inference.model || j.inference.prompt_tokens || j.inference.output_tokens) ? j.inference : null;
  $('job-kv').innerHTML = `<span>${j.kind === 'inference' ? 'model call' : 'command'} on <b>${esc(j.node_name)}</b></span><span>time <b>${dur}</b></span>${
    j.exec_output ? `<span>exit code <b>${j.exec_output.exit_code}</b></span>` : ''}${
    inf ? `<span>model <b>${esc(inf.model)}</b></span><span>tokens <b>${inf.prompt_tokens} in / ${inf.output_tokens} out</b></span>${inf.tokens_per_s ? `<span>speed <b>${inf.tokens_per_s} tok/s</b></span>` : ''}` : ''}`;
  const out = $('job-out'), atBottom = out.scrollTop + out.clientHeight >= out.scrollHeight - 20;
  let html = (j.chunks || []).filter((c) => c.stream !== 'progress').map((c) => c.stream === 'stderr' ? `<span class="err">${esc(c.data)}</span>` : esc(c.data)).join('');
  if (!html && j.exec_output) html = esc(j.exec_output.stdout_tail) + (j.exec_output.stderr_tail ? `<span class="err">${esc(j.exec_output.stderr_tail)}</span>` : '');
  if (!html && inf) html = esc(inf.text);
  if (j.truncated) html += '\n<span class="err">[output truncated in the UI after 1 MB]</span>';
  setHTML(out, html || '<span class="u27">(no output yet)</span>');
  if (atBottom) out.scrollTop = out.scrollHeight;
  const err = j.result && j.result.error;
  $('job-err').classList.toggle('hidden', !err);
  if (err) $('job-err').textContent = `${err.code}: ${err.message}`;
  const files = (j.result && j.result.files) || [];
  // A file over 1 MB is not in the answer: the controller copies it from the node when the command ends and keeps it for a day.
  const away = { fetching: 'being copied from the node', gone: 'not available' }[j.files_state] || 'not kept';
  setHTML($('job-files'), files.length ? 'Collected: ' + files.map((f) => f.blob && j.files_state !== 'here' ? `<span>${esc(f.path)} (${bytes(f.bytes)}, ${away})</span>`
    : `<a download="${esc(f.path.split('/').pop())}" href="/api/jobs/${esc(id)}/file?path=${encodeURIComponent(f.path)}"${f.blob ? ' data-ask title="Kept on the controller for a day"' : ''}>${esc(f.path)} (${bytes(f.bytes)})</a>`).join(' ')
    + (j.files_note ? `<div>${esc(j.files_note)}</div>` : '') : '');
  $('job-cleaned').classList.toggle('hidden', !j.cleaned);
  if (j.cleaned) $('job-cleaned').textContent = `✓ Workspace deleted on the node (${bytes(j.cleaned.bytes_freed)} freed).`;
  const live = j.status === 'running' || j.status === 'dispatched';
  $('job-cancel').classList.toggle('hidden', !live);
  $('job-cancel').onclick = () => post(`/api/jobs/${id}/cancel`).then(() => toast('Cancel sent')).catch((e) => toast(e.message));
  if (j.files_state === 'fetching') jobCopied = Date.now(); // the node deletes the folder a moment after the copy
  const recent = (j.ended && (srvNow() - new Date(j.ended)) < 15000) || Date.now() - jobCopied < 15000;
  if (live || j.files_state === 'fetching' || (j.kind === 'exec' && !j.cleaned && recent)) jobTimer = setTimeout(pollJob, live ? 500 : 1500);
}

$('job-files').addEventListener('click', async (e) => { // a browser gives no reason when a download fails, so ask before it starts
  const a = e.target.closest('a[data-ask]');
  if (!a || a._ok) { if (a) a._ok = false; return; }
  e.preventDefault();
  try { await api(a.getAttribute('href') + '&check=1'); } catch (err) { if (err.message !== SIGNED_OUT) toast(err.message, 8000); return; }
  a._ok = true; a.click();
});

// ---------- command palette (Ctrl+K) ----------
let palItems = [], palSel = 0;
function palSource() {
  const admin = me.role === 'admin'; // the others have no page behind the admin entries
  const go = (h) => () => { location.hash = h; };
  const sec = (href) => () => { location.hash = '#/settings'; setTimeout(() => { const a = document.querySelector(`#set-nav a[href="${href}"]`); if (a) a.click(); }, 150); };
  const items = [
    { t: 'New chat', k: 'action', run: () => { location.hash = '#/chat'; setTimeout(() => $('chat-new').click(), 0); } },
    { t: 'New task', k: 'action', run: () => openTaskForm({}) }, { t: 'New image', k: 'page', run: go('#/image') }, { t: 'New 3D model', k: 'page', run: go('#/cad') },
    { t: 'Chat', k: 'page', run: go('#/chat') }, { t: 'Projects', k: 'page', run: go('#/projects') }, { t: 'Artifacts', k: 'page', run: go('#/artifacts') },
    { t: 'Skills', k: 'page', run: go('#/skills') }, { t: 'Scheduled', k: 'page', run: go('#/scheduled') }, { t: 'Nodes', k: 'page', run: go('#/nodes') },
    { t: 'Models', k: 'page', run: go('#/models') }, { t: 'Usage', k: 'page', run: go('#/spending') },
    ...(!$('nav-users').classList.contains('hidden') ? [{ t: 'Users', k: 'page', run: go('#/users') }] : []),
    { t: 'Settings', k: 'page', run: go('#/settings') },
    ...[...document.querySelectorAll(admin ? '#set-nav a' : '#set-nav a:not([data-admin])')].map((a) => ({ t: 'Settings: ' + a.textContent, k: 'page', run: sec(a.getAttribute('href')) })),
    ...(admin ? [{ t: 'Check cluster', k: 'action', run: () => { location.hash = '#/nodes'; setTimeout(() => $('btn-check').click(), 150); } },
    { t: 'Add node', k: 'action', run: () => { location.hash = '#/nodes'; setTimeout(() => $('btn-add').click(), 150); } }] : []),
    { t: 'Theme: light', k: 'action', run: () => { $('set-theme').value = 'light'; $('set-theme').dispatchEvent(new Event('change')); } },
    { t: 'Theme: dark', k: 'action', run: () => { $('set-theme').value = 'dark'; $('set-theme').dispatchEvent(new Event('change')); } },
    { t: 'Theme: same as the system', k: 'action', run: () => { $('set-theme').value = ''; $('set-theme').dispatchEvent(new Event('change')); } },
  ];
  (state ? state.nodes : []).forEach((n) => items.push({ t: nodeName(n), k: 'node', sub: n.online ? (n.heartbeat && n.heartbeat.loaded_model) || 'online' : 'offline', run: () => { nodeView = 'list'; nodeDrawer = n.id; location.hash = '#/nodes'; renderNodes(); } }));
  (tasks || []).forEach((t) => items.push({ t: t.title || 'Task', k: 'task', sub: statusWord(t), run: go('#/tasks/' + t.id) }));
  (projects || []).forEach((p) => items.push({ t: p.name, k: 'project', run: go('#/projects/' + p.id) }));
  sideChats.forEach((c) => items.push({ t: c.title || 'Chat', k: 'chat', run: go(chatHref(c)) }));
  (state && state.templates || []).forEach((tp) => items.push({ t: 'Run saved task: ' + tp.name, k: 'action', run: () => templateAction('tpl-run', tp.id).catch((e) => toast(e.message)) }));
  return items;
}
function palRender() {
  const q = fold($('pal-q').value.trim()), words = q.split(/\s+/).filter(Boolean);
  const all = palSource();
  palItems = (words.length ? all.filter((i) => { const h = fold(i.t + ' ' + i.k + ' ' + (i.sub || '')); return words.every((w) => h.includes(w)); })
    : all.filter((i) => i.k === 'page' && !i.t.startsWith('Settings:') || i.k === 'task' || i.k === 'chat').slice(0, 20)).slice(0, 40);
  if (q.length > 1) palItems.push({ t: `Search task and chat text for “${$('pal-q').value.trim()}”`, k: 'search', run: () => sideSearch($('pal-q').value.trim()) });
  palSel = Math.min(palSel, Math.max(0, palItems.length - 1));
  setHTML('pal-list', palItems.length ? palItems.map((i, n) => `<div class="pal-item${n === palSel ? ' on' : ''}" role="option" id="pal-${n}" aria-selected="${n === palSel}" data-pal="${n}"><span class="pal-k">${esc(i.k)}</span><span class="nv-grow nv-ell" dir="auto">${esc(i.t)}</span>${i.sub ? `<span class="sub">${esc(i.sub)}</span>` : ''}</div>`).join('') : '<div class="pal-empty muted">Nothing matches.</div>');
  $('pal-q').setAttribute('aria-activedescendant', palItems.length ? 'pal-' + palSel : '');
  const on = $('pal-list').querySelector('.on'); if (on) on.scrollIntoView({ block: 'nearest' });
}
function palOpen() { $('pal-q').value = ''; palSel = 0; palRender(); openModal('modal-palette'); $('pal-q').focus(); }
function palRun(n) { const i = palItems[n]; if (!i) return; closeModal('modal-palette'); i.run(); }
$('pal-open').addEventListener('click', palOpen);
$('pal-q').addEventListener('input', () => { palSel = 0; palRender(); });
$('pal-q').addEventListener('keydown', (e) => {
  if (composing(e)) return;
  if (e.key === 'ArrowDown') { e.preventDefault(); palSel = Math.min(palSel + 1, palItems.length - 1); palRender(); }
  else if (e.key === 'ArrowUp') { e.preventDefault(); palSel = Math.max(palSel - 1, 0); palRender(); }
  else if (e.key === 'Enter') { e.preventDefault(); palRun(palSel); }
});
$('pal-list').addEventListener('click', (e) => { const el = e.target.closest('[data-pal]'); if (el) palRun(+el.dataset.pal); });
document.addEventListener('keydown', (e) => {
  if ((e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === 'k' && !$('app').classList.contains('hidden') && !document.body.classList.contains('wiz-on')) { // the setup wizard covers the palette
    e.preventDefault();
    if ($('modal-palette').classList.contains('hidden')) palOpen(); else closeModal('modal-palette');
  }
});

// ---------- modals + delegated events ----------
// Dialogs: marked as modal for screen readers, focus moves in (first field) and
// returns to what opened it on close, and Tab stays inside while one is open.
const FOCUSABLE = 'a[href], button:not([disabled]), input:not([disabled]):not([type=hidden]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';
const modalReturn = {};
const dialogOpen = (id) => !$(id).classList.contains('hidden');
function openModal(id) {
  const ov = $(id), m = ov.querySelector('.modal') || ov;
  if (!m.hasAttribute('role') && !ov.hasAttribute('role')) { m.setAttribute('role', 'dialog'); m.setAttribute('aria-modal', 'true'); }
  const h = m.querySelector('h3, h2');
  if (h && !m.hasAttribute('aria-labelledby') && !ov.hasAttribute('aria-labelledby')) { if (!h.id) h.id = id + '-title'; m.setAttribute('aria-labelledby', h.id); }
  if (ov.classList.contains('hidden')) modalReturn[id] = { el: document.activeElement, mark: focusMark(document.body) };
  if (sideIsOpen()) closeSide(); // the phone drawer and its scrim sit above dialogs
  ov.classList.remove('hidden');
  if (!m.contains(document.activeElement)) {
    const f = [...m.querySelectorAll(FOCUSABLE)].find((x) => x.offsetParent !== null && !x.closest('.modal-foot'));
    if (!f && !m.hasAttribute('tabindex')) m.setAttribute('tabindex', '-1'); // no field: the dialog itself takes focus
    (f || m).focus({ preventScroll: true });
  }
}
document.addEventListener('keydown', (e) => {
  if (e.key !== 'Tab') return;
  const ov = [...document.querySelectorAll('.overlay:not(.hidden)')].pop();
  if (!ov) return;
  const items = [...ov.querySelectorAll(FOCUSABLE)].filter((x) => x.offsetParent !== null);
  if (!items.length) return;
  const first = items[0], last = items[items.length - 1];
  if (!ov.contains(document.activeElement)) { e.preventDefault(); first.focus(); }
  else if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
  else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
});
function closeModal(id) {
  // The leave prompt is waited on (guard.js): closing it by the backdrop or Esc is the same as Stay.
  if (id === 'modal-leave') { if (!$(id).classList.contains('hidden')) $('leave-stay').click(); return; }
  const wasOpen = !$(id).classList.contains('hidden');
  $(id).classList.add('hidden');
  const back = modalReturn[id]; delete modalReturn[id];
  if (wasOpen && back) { // the list that opened it may have redrawn meanwhile: then its new copy of the button gets the focus
    const el = back.el && back.el !== document.body && document.contains(back.el) ? back.el : focusFind(document.body, back.mark);
    if (el && el.focus) el.focus({ preventScroll: true });
    else if ($(id).contains(document.activeElement)) focusContent(); // never left inside the hidden dialog, where Safari's Tab stops working
  }
  if (id === 'modal-job') { clearTimeout(jobTimer); openJobId = null; }
  if (id === 'modal-logs') { clearTimeout(logsTimer); logsNodeId = null; }
  if (id === 'modal-nset' && wasOpen) nsetClosed();
  if (id === 'modal-check') clearTimeout(checkTimer);
}
document.querySelectorAll('.overlay').forEach((ov) => {
  ov.addEventListener('mousedown', (e) => { if (e.target === ov) closeModal(ov.id); });
  ov.querySelectorAll('[data-close]').forEach((b) => { b.onclick = () => closeModal(ov.id); });
});
document.addEventListener('keydown', (e) => {
  if (e.key !== 'Escape' || e.defaultPrevented || loginFor !== null) return; // under the sign-in page a dialog waits as it is
  const open = [...document.querySelectorAll('.overlay:not(.hidden)')], last = Object.keys(modalReturn).filter((id) => open.some((o) => o.id === id)).pop();
  if (open.length) { e.preventDefault(); closeModal(last || open[open.length - 1].id); } // the one opened last; the dialog under it stays
});
document.querySelectorAll('[data-copy]').forEach((b) => { b.onclick = async () => {
  try { await navigator.clipboard.writeText($(b.dataset.copy).textContent); toast('Copied'); }
  catch (e) { const r = document.createRange(); r.selectNodeContents($(b.dataset.copy)); getSelection().removeAllRanges(); getSelection().addRange(r); toast('Selected — press Ctrl+C'); }
}; });

document.addEventListener('change', async (e) => {
  const pm = e.target.closest('[data-pm]');
  if (pm) {
    if (pm.dataset.pm === 'on') pickModels.on = pm.checked;
    else if (pm.dataset.pm === 'restore') pickModels.keep = !pm.checked;
    else if (pm.dataset.pm === 'cap') { pickModels.cap = pm.value; return; } // nothing else shows it; Chromium sends this while the box is being redrawn
    if (taskDetail) renderTask(taskDetail);
    return;
  }
  const asm = e.target.closest('[data-asm]');
  if (asm) {
    const msg = ((taskDetail && taskDetail.messages) || []).find((x) => x.id === asm.dataset.msg);
    const a = msg && ((msg.plan || {}).assumptions || []).find((x) => x.topic === asm.dataset.asm);
    if (!a) return;
    if (asmEdit.msg !== msg.id) asmEdit = { msg: msg.id, ch: {} };
    let v = asm.value;
    if (v === '__other') {
      const was = asmEdit.ch[a.topic] !== undefined ? asmEdit.ch[a.topic] : a.choice, at = curTask();
      const typed = await askText(`Other: ${a.topic}`, '', { ok: 'Use this' });
      // Cancelled or left empty: the choice stays what it was. The card is not drawn again then, so the picker is put back here.
      v = typed && typed.trim() ? typed.trim() : was;
      if (v === was) asm.value = was;
      if (curTask() !== at || !taskDetail || asmEdit.msg !== msg.id) return; // another task or a newer plan is open by now
    }
    if (v === a.choice) delete asmEdit.ch[a.topic]; else asmEdit.ch[a.topic] = v;
    renderTask(taskDetail);
    return;
  }
  const diff = e.target.closest('[data-diff]');
  if (diff) {
    try { await post(`/api/tasks/${curTask()}/difficulty`, { subtask: diff.dataset.diff, difficulty: diff.value }); [...diff.options].forEach((o) => { o.defaultSelected = o.value === diff.value; }); } catch (err) { toast(err.message); const was = [...diff.options].find((o) => o.defaultSelected); if (was) diff.value = was.value; }
    return;
  }
  const tier = e.target.closest('[data-tier]');
  if (tier) {
    try { await post(`/api/models/${encodeURIComponent(tier.dataset.tier)}/tier`, { tier: tier.value }); const m = ((models && models.models) || []).find((x) => x.name === tier.dataset.tier); if (m) m.tier = tier.value; toast('Tier saved'); } catch (err) { toast(err.message); $('models-list')._h = null; renderModels(); }
    return;
  }
  const man = e.target.closest('[data-manual]');
  if (man) {
    try { const r = await post(`/api/models/${encodeURIComponent(man.dataset.manual)}/manual`, { manual: man.checked }); toast(r.note || (man.checked ? 'Only loaded manually' : 'Outpost may load it by itself')); models = await api('/api/models'); } catch (err) { toast(err.message); $('models-list')._h = null; }
    renderModels();
    return;
  }
  const kind = e.target.closest('[data-kind]');
  if (kind) {
    try { await post(`/api/models/${encodeURIComponent(kind.dataset.kind)}/kind`, { kind: kind.value }); toast('Type saved'); models = await api('/api/models'); } catch (err) { toast(err.message); $('models-list')._h = null; }
    renderModels();
    return;
  }
  const pz = e.target.closest('[data-pause]');
  if (pz) { const v = pz.value; pz.value = ''; if (v) pauseNode(pz.dataset.pause, v); return; } // back to Pause…, so the same choice works again after Cancel
  const sl = e.target.closest('[data-storage-limit]');
  if (sl) {
    const gb = sl.value.trim() ? nsetNum(sl.value) : 0;
    if (!(gb === 0 || gb >= 1)) { toast('Enter at least 1 GB, or leave it empty for no limit'); return; }
    setStorage(sl.dataset.storageLimit, { storage_limit_gb: gb }, gb ? `Storage limit ${gb} GB` : 'No storage limit');
    return;
  }
  const sf = e.target.closest('[data-storage-full]');
  if (sf) { setStorage(sf.dataset.storageFull, { storage_full: sf.value }, sf.value ? 'Over the limit: refuse' : 'Over the limit: remove old models'); return; }
  const sb = e.target.closest('[data-sandbox]');
  if (sb) { setSandbox(sb.dataset.sandbox, sb.value); return; }
  const oe = e.target.closest('[data-openexec]');
  if (oe) { setOpenExec(oe.dataset.openexec, oe.checked); return; }
  const cb = e.target.closest('[data-exec]');
  if (cb) setExec(cb.dataset.exec, cb.checked);
});
// A difficulty picker lives inside a <summary>; clicking it must not toggle the details.
document.addEventListener('click', (e) => { if (e.target.closest('select[data-diff]')) e.preventDefault(); });
// Starts something new each time: a double click would start it twice.
const ONCE_ACTS = ['tpl-run', 'task-replan-asm'], onceOn = new Set();
document.addEventListener('click', async (e) => {
  const row = e.target.closest('[data-href]');
  if (row && !e.target.closest('button, a')) { location.hash = row.dataset.href; return; }
  const el = e.target.closest('[data-act]');
  if (!el) return;
  const act = el.dataset.act, id = el.dataset.id;
  if (el.tagName === 'A') e.preventDefault();
  const once = ONCE_ACTS.includes(act) ? act + '/' + (id || '') : '';
  if (once && onceOn.has(once)) return;
  if (once) onceOn.add(once);
  try {
    switch (act) {
      case 'open-job': openJob(id); break;
      case 'load': openLoad(id); break;
      case 'best': openBest(id); break;
      case 'setup-add': $('btn-add').click(); break;
      case 'setup-dismiss': setupDismiss(id); break;
      case 'setup-local': await post('/api/settings', { local_node: true }); toast('Starting a node on this controller'); break;
      case 'load-rec': await loadOnNode(id, el.dataset.name, el.dataset.lib !== '1'); break;
      case 'pick-model': openPick(el.dataset.name, el.dataset.catalog === '1'); break;
      case 'benchmark': await post(`/api/nodes/${id}/benchmark`); toast('Benchmark started'); break;
      case 'unload': await post(`/api/nodes/${id}/unload`); toast('Unloading'); break;
      case 'rm-node-model': if (await askConfirm(`Delete ${el.dataset.name} from this node's disk?`)) { await api(`/api/nodes/${id}/models/${encodeURIComponent(el.dataset.name)}`, { method: 'DELETE' }); toast('Deleting'); } break;
      case 'clean': openClean(id); break;
      case 'storage-raise': { const i = document.querySelector(`[data-storage-limit="${id}"]`); if (i) { i.focus(); i.select(); } break; }
      case 'rename': renameNode(id); break;
      case 'logs': openLogs(id); break;
      case 'clear-pkg': if (await askConfirm(`Clear the package cache on ${nodeName(nodeById(id))}? The next tasks download their Go modules and npm packages again.`)) { await post(`/api/nodes/${id}/package-store/clear`); toast('Clearing the package cache'); } break;
      case 'node-hist-more': nkEvAll[id] = !nkEvAll[id]; renderNodes(); return;
      case 'node-resume': await pauseNode(id, 'resume'); break;
      case 'idle': setNodeIdle(id); break;
      case 'vllm-install': await vllmInstall(id, el.dataset.version); break;
      case 'vllm-check': await vllmCheck(); break;
      case 'vllm-remove': await vllmRemove(id); break;
      case 'engine-idle': await post(`/api/nodes/${id}/settings`, { engine_idle: el.dataset.on === '1' }); toast(el.dataset.on === '1' ? 'vLLM models on this node now unload when idle' : 'vLLM models on this node stay loaded'); break;
      case 'attach': openAttach(id); break;
      case 'detach': await detachEngine(id); break;
      case 'sleep-after': setNodeSleep(id); break;
      case 'keep-free': setKeepFree(id); break;
      case 'health-reset': resetHealth(id); break;
      case 'yield': toggleYield(id); break;
      case 'battery': toggleBattery(id); break;
      case 'gpu-recheck': gpuRecheck(id); break;
      case 'model-control': toggleModelControl(id); break;
      case 'task-models': toggleTaskModels(id); break;
      case 'chat-switch': toggleChatSwitch(id); break;
      case 'restart': {
        const n = nodeById(id);
        const jobs = n.running_jobs ? ` ${n.running_jobs} running job${n.running_jobs === 1 ? '' : 's'} will be cancelled.` : '';
        if (!await askConfirm(`Restart Outpost on ${nodeName(n)}?${jobs} Its model is loaded again afterwards.`)) return;
        await post(`/api/nodes/${id}/restart`); toast('Restarting'); break;
      }
      case 'remove': removeNode(id); break;
      case 'node-detail': openNodeDrawer(id); return; // List row or its Details button: the details panel
      case 'node-drawer-go': if (id) openNodeDrawer(id); return;
      case 'node-drawer-close': closeNodeDrawer(); return;
      case 'node-view': setNodeView(el.dataset.nodeView); return;
      case 'cat-filter': catFilter = el.dataset.catFilter; renderModels(); return;
      case 'cat-all': catAll = true; renderModels(); return;
      case 'goto': location.hash = el.dataset.to; return;
      case 'run': openRun(id); break;
      case 'catalog-add': await post('/api/models', { catalog_id: id, storage: el.dataset.storage }); toast(el.dataset.storage === 'direct' ? 'Added. Nodes download it when you load it.' : 'Downloading to the controller'); break;
      case 'rate-load': { el.closest('details').open = false; await loadOnNode(el.dataset.node, el.dataset.name, el.dataset.catalog === '1'); break; }
      case 'model-load-fit': {
        const fits = ((models.fits || {})[el.dataset.name] || []).filter((f) => f.fit === 'vram' && f.can_load);
        // Models that are in use there now would be gone: name them first.
        const swaps = fits.map((f) => [f, (nodeById(f.node_id) || {}).heartbeat]).filter(([, hb]) => hb && hb.loaded_model && hb.loaded_model !== el.dataset.name);
        if (swaps.length && !await askConfirm(`Load ${el.dataset.name} on ${fits.map((f) => f.name).join(', ')}? It takes the place of ${swaps.map(([f, hb]) => `${hb.loaded_model} on ${f.name}`).join(', ')}.`, { ok: 'Load' })) break;
        const res = await Promise.allSettled(fits.map((f) => post(`/api/nodes/${f.node_id}/load`, { name: el.dataset.name })));
        const bad = res.filter((r) => r.status === 'rejected').length;
        toast(bad ? `Started on ${countOf(fits.length - bad, 'node')}; ${bad} failed to start` : `Loading on ${fits.map((f) => f.name).join(', ')}; progress shows in each node's details`); break;
      }
      case 'hf-add': { const g = hfGroups[+el.dataset.i]; await post('/api/models', { repo: hfRepo, files: g.files, mmproj: ($('hf-mmproj') || {}).value || '', kind: ($('hf-kind') || {}).value || '', storage: el.dataset.storage }); toast(el.dataset.storage === 'direct' ? 'Added. Nodes download it when you load it.' : 'Downloading to the controller'); break; }
      case 'model-store-all': {
        const list = storeAllList(); if (!list.length) break;
        const total = list.reduce((a, m) => a + (m.bytes_total || 0), 0);
        const dl = models.download_share ? ((models.share_names || {})[models.download_share] || 'a network folder') : '';
        const room = dl ? `They go into the network folder ${dl}.` : `The controller has ${bytes(models.disk_free)} free.${total > models.disk_free ? ' That is not enough for all of them: the downloads that do not fit will fail.' : ''}`;
        if (!await askConfirm(`Download ${list.length} model${list.length > 1 ? 's' : ''} (${bytes(total)} in all) ${dl ? 'into ' + dl : 'to the controller'}, so nodes copy them over your network instead of from Hugging Face? ${room} Copies already on nodes stay.`)) break;
        let ok = 0, fail = '';
        for (const m of list) { try { await post(`/api/models/${encodeURIComponent(m.name)}/store`); ok++; } catch (err) { fail = fail || `${m.name}: ${err.message}`; } }
        toast(`Downloading ${ok} model${ok === 1 ? '' : 's'} ${dl ? 'to ' + dl : 'to the controller'}${fail ? `. Not started: ${fail}` : ''}`, fail ? 7000 : 3000); break;
      }
      case 'model-store': await post(`/api/models/${encodeURIComponent(el.dataset.name)}/store`); toast('Downloading to the controller'); break;
      case 'model-release': if (await askConfirm(`Copy ${el.dataset.name} to a node, then delete it from the controller? It stays in the library; other nodes copy it from that node (or download it from Hugging Face if that node is gone).`)) { const r = await post(`/api/models/${encodeURIComponent(el.dataset.name)}/release`); toast(r && r.pushed ? `Copying to ${r.node}; the controller copy is freed when it arrives` : `Freed controller space; ${r && r.node} already has it`); } break;
      case 'model-unstore': if (await askConfirm(`Delete ${el.dataset.name}'s files from the controller? It stays in the library; nodes that need it download it from Hugging Face. Copies already on nodes stay.`)) { await post(`/api/models/${encodeURIComponent(el.dataset.name)}/unstore`); toast('Freed controller space'); } break;
      case 'model-sampling': {
        const m = (models.models || []).find((x) => x.name === el.dataset.name) || {}, s = m.sampling || {};
        $('smp-model').textContent = m.label || m.name; $('smp-model').dataset.name = m.name;
        for (const [id, k] of [['temperature', 'temperature'], ['top-p', 'top_p'], ['top-k', 'top_k'], ['min-p', 'min_p']]) $('smp-' + id).value = s[k] ?? '';
        $('smp-err').classList.add('hidden'); openModal('modal-sampling'); break;
      }
      case 'model-pin': await post(`/api/models/${encodeURIComponent(el.dataset.name)}/pin`, { pinned: el.dataset.pinned === '1' }); toast(el.dataset.pinned === '1' ? 'Pinned: never removed to make room' : 'Unpinned'); break;
      case 'model-adopt': await post('/api/models/adopt', { where: el.dataset.where, node: el.dataset.node, share: el.dataset.share, dir: el.dataset.dir, name: el.dataset.name }); toast('Checking the files; it appears in the library when done'); break;
      case 'model-adopt-all': {
        const list = ((models && models.found) || []).filter((f) => f.where === 'share' && f.share === el.dataset.share);
        let n = 0;
        for (const f of list) { try { await post('/api/models/adopt', { where: 'share', share: f.share, dir: f.dir, name: f.name }); n++; } catch (e) { /* a name already taken: skipped */ } }
        toast(`Adding ${n} model${n === 1 ? '' : 's'}; each is checked in turn and appears in the library when done`); break;
      }
      case 'model-pause': await post(`/api/models/${encodeURIComponent(el.dataset.name)}/pause`); toast('Download paused; Resume continues from where it stopped'); break;
      case 'model-resume': await post(`/api/models/${encodeURIComponent(el.dataset.name)}/resume`); toast('Resuming download'); break;
      case 'node-fetch-pause': await post(`/api/nodes/${id}/pause-download`); toast('Download paused on the node; Resume continues from where it stopped'); break;
      case 'node-fetch-resume': await post(`/api/nodes/${id}/load`, { name: el.dataset.name }); toast('Resuming'); break;
      case 'model-retry': await post(`/api/models/${encodeURIComponent(el.dataset.name)}/retry`); toast(el.textContent === 'Check again' ? 'Checking the files again' : 'Resuming download'); break;
      case 'model-delete': if (await askConfirm(`Remove ${el.dataset.name} from the library (and its files from the controller, if stored there)? Copies already on nodes stay; delete those in the node's details.`)) await api(`/api/models/${encodeURIComponent(el.dataset.name)}`, { method: 'DELETE' }); break;
      case 'install-tool': { const t = el.dataset.tool; await post(`/api/nodes/${id}/toolchain`, { tool: t, libs: el.dataset.libs === '1' }); toast(el.dataset.libs === '1' ? 'Installing system libraries' : `Downloading ${toolName(t)} to the controller, then the node`); break; }
      case 'rec-install': { const t = el.dataset.tool, sel = document.querySelector(`[data-rec-node="${t}"]`); if (!sel || !sel.value) break; await post(`/api/nodes/${sel.value}/toolchain`, { tool: t }); toast(`Downloading ${toolName(t)} to the controller, then the node; progress shows in the node's details`); break; }
      case 'rec-dismiss': try { localStorage.setItem('outpost-rec-' + el.dataset.tool, '1'); } catch (e) { /* private window: hidden until reload */ } recHidden[el.dataset.tool] = true; renderNodes(); return;
      case 'remove-tool': if (await askConfirm(`Remove ${toolName(el.dataset.tool)} from ${nodeName(nodeById(id))}? Only the copy Outpost installed is deleted; you can install it again.`)) { await api(`/api/nodes/${id}/toolchain/${el.dataset.tool}`, { method: 'DELETE' }); toast('Removing'); } break;
      case 'node-update': await post(`/api/nodes/${id}/update`); toast('Update sent'); break;
      case 'ctl-update': await updateController(); return;
      case 'ctl-rollback': await rollbackController(); return;
      case 'hold-now': await restartHoldAction('now'); return;
      case 'hold-cancel': await restartHoldAction('cancel'); return;
      case 'node-rollback': {
        const n = nodeById(id);
        if (!await askConfirm(`Roll ${nodeName(n)} back to v${n.hello.rollback_to}? It restarts on that version and stays there until you update it again.`)) return;
        await post(`/api/nodes/${id}/rollback`); toast('Rolling back'); break;
      }
      case 'del-release': if (await askConfirm(`Delete the uploaded release for ${sysName(el.dataset.platform)}?`)) await api(`/api/releases/${el.dataset.platform}`, { method: 'DELETE' }); break;
      case 'view-file': viewFile(el.dataset.path, !!el.dataset.art); return;
      case 'fb-up-view': fbShowUpload(el.dataset.path); return;
      case 'fb-del': await fbDelete(el); return;
      case 'tpl-run': case 'tpl-sched': case 'tpl-del': case 'tpl-use': closeScMenu(false); await templateAction(act, id); return;
      case 'sc-toggle': case 'sc-menu': case 'sc-pause': case 'sc-resume': case 'sc-edit': case 'sc-use': case 'sc-dup': case 'sc-unsched': case 'sc-pause-all': await scheduledAction(act, el); return;
      case 'wake': await post(`/api/nodes/${id}/wake`, {}); toast('Wake packet sent. A node that wakes connects within a minute or two.'); return;
      case 'labels': editLabels(id); return;
      case 'hours': openHours(id); return;
      case 'label-filter': nodeLabel = el.dataset.label; renderNodes(); return;
      case 'upd-group': { const k = el.dataset.key; if (updOpen.has(k)) updOpen.delete(k); else updOpen.add(k); renderUpdates(); return; }
      case 'upd-toggle': updPanel = !$('upd-panel').classList.contains('hidden') ? false : true; renderUpdates(); return;
      case 'gh-check': ghAction('/api/github-updates/check', 'Checked ' + ((state.github_updates || {}).host || 'GitHub')); return;
      case 'upd-all': updateEverything(); return;
      case 'upd-more': updAll.add(el.dataset.key); renderUpdates(); return;
      case 'upd-group-go': {
        const ids = (el.dataset.ids || '').split(',').filter(Boolean);
        if (!await askConfirm(`Update ${ids.length} node${ids.length === 1 ? '' : 's'} now? Each restarts on the new version; busy nodes wait for their jobs. "Update everything" at the top updates one node first, checks it, then the rest.`, { ok: 'Update' })) return;
        const res = await Promise.allSettled(ids.map((i) => post(`/api/nodes/${i}/update`)));
        const bad = res.filter((r) => r.status === 'rejected').length;
        toast(bad ? `Update sent to ${ids.length - bad}; ${bad} could not start` : `Update sent to ${ids.length}`); break;
      }
      case 'more': { const t = el.previousElementSibling; t.classList.toggle('open'); el.textContent = t.classList.contains('open') ? 'Less' : 'More'; return; }
      case 'jobs-more': jobsLimit += parseInt(el.textContent.replace(/\D/g, ''), 10) || JOBS_STEP * 3; renderJobs(); return;
      case 'node-more': nodeMoreRows(el.dataset.key, !e.detail); return;
      case 'node-chip': nodeChip = el.dataset.chip; renderNodes(); return;
      case 'node-clear': nodeQuery = ''; nodeChip = 'all'; nodeLabel = ''; renderNodes(); return;
      case 'starter': $('chat-text').value = STARTERS[+el.dataset.i][1]; $('chat-text').dispatchEvent(new Event('input')); $('chat-text').focus(); return;
      case 'project-git-show': case 'project-git-connect':
      case 'project-delete': case 'project-save': case 'project-use': case 'project-suggest': case 'pr-review-draft': case 'pr-review-post': await projectAction(act, el); break;
      default: if (act.startsWith('proj-')) { await projPageAction(act, el); return; }
        if (act.startsWith('task-') || ['show-changes', 'rewind-round', 'rewind-files', 'undo-round'].includes(act)) { await taskAction(act, el); return; }
    }
  } catch (x) { toast(x.message, 4000); } finally { onceOn.delete(once); }
  refresh();
});
