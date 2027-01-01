'use strict';
// Settings page. Plain script, no modules: shares globals with app.js and loads after it (see index.html).

// ---------- settings ----------
// The planner a task really uses: the old stock default, Claude, cannot plan without a key, and task start already
// falls back to Auto (a ready node, then any API key) then, so the pages say so instead of naming Claude.
function shownPlanner(p) {
  p = p || 'auto';
  return p === 'claude' && !(state && state.has_claude_key) ? 'auto_api' : p;
}
// Settings shows one section at a time; the list on the left switches between them (remembered in this browser).
// Clicking a link never touches the #/settings route, so the palette and other pages can open a section by clicking its link.
(function settingsNav() {
  const links = [...document.querySelectorAll('#set-nav a')];
  if (!links.length) return;
  // Section ids differ from data-sec for 'model': #set-model is the Claude model <select>, so never build ids from data-sec alone.
  const secs = links.map((a) => document.querySelector('section.set-sec' + a.getAttribute('href')));
  const show = (i) => {
    links.forEach((a, j) => { a.classList.toggle('active', i === j); a.setAttribute('aria-current', i === j ? 'true' : 'false'); });
    secs.forEach((x, j) => x.classList.toggle('hidden', i !== j));
    const strip = links[i].parentElement; if (strip.scrollWidth > strip.clientWidth) strip.scrollLeft = links[i].offsetLeft - (strip.clientWidth - links[i].offsetWidth) / 2; // phone: the strip scrolls sideways, keep the open section's link in view
    try { localStorage.setItem('outpost.settingsSec', links[i].dataset.sec); } catch (e) { /* storage blocked */ }
    if (typeof clampHints === 'function' && typeof page !== 'undefined' && page === 'settings') clampHints();
  };
  links.forEach((a, i) => a.addEventListener('click', (e) => {
    e.preventDefault();
    // A link can lead a member to an admin's section ("Open Settings → Tasks"). Left open, the next news about the
    // account moved them to another one, and emptied the search they were typing in by then.
    if (a.hasAttribute('data-admin') && document.body.classList.contains('is-user')) return;
    show(i);
    if (typeof page !== 'undefined' && page === 'settings') scrollTo({ top: 0 });
  }));
  let start = 0;
  try { const k = localStorage.getItem('outpost.settingsSec'); const i = links.findIndex((a) => a.dataset.sec === k); if (i >= 0) start = i; } catch (e) { /* storage blocked */ }
  show(start);
})();
// Mine → Defaults: the person's own planner and instructions; empty uses the cluster's (userprefs.go).
async function loadPrefs() {
  let p;
  try { p = (await api('/api/me')).prefs; } catch (e) { return; }
  if (!p) return;
  if (!state) state = await api('/api/state').catch(() => null);
  const unsaved = SaveBar.unsaved(); // as in loadSettings
  const raw = p.cluster_default_planner || 'auto', cl = shownPlanner(raw);
  $('pref-planner').innerHTML = `<option value="">Cluster default (${esc(cl === 'auto' || (cl !== raw && cl === 'auto_api') ? 'Auto (local)' : cl === 'auto_api' ? 'Auto (local + API)' : cl.startsWith('node:') ? 'a node' : ({ claude: 'Claude', openrouter: 'OpenRouter' }[cl] || cl))})</option>` + (state ? plannerOptions(p.default_planner) : '');
  $('pref-chat').value = p.chat_instructions || '';
  $('pref-chat').placeholder = p.cluster_chat_instructions ? 'Cluster default: ' + p.cluster_chat_instructions : 'Cluster default: none';
  $('pref-task').value = p.task_instructions || '';
  $('pref-run').checked = !!p.run_code;
  $('pref-task').placeholder = p.cluster_task_instructions ? 'Cluster default: ' + p.cluster_task_instructions : 'Cluster default: none';
  const kinds = { start_task: 'Start tasks', load_model: 'Load models', unload_model: 'Unload models' }, al = p.always_allow || [];
  $('pref-allow-row').classList.toggle('hidden', !al.length);
  const kindLabel = (k) => kinds[k] || (k.startsWith('mcp:') ? 'Use ' + (k.split(':').slice(2).join(':') || 'a connector tool') : k);
  $('pref-allow').innerHTML = al.map((k) => `<span class="chip">${esc(kindLabel(k))} <button type="button" class="link-btn" data-ask-again="${esc(k)}">Ask again</button></span>`).join(' ');
  // Without accounts (the single-password setup) only the instructions box applies, and it is the cluster's.
  prefNoAccount = !p.has_account;
  if (prefNoAccount) $('pref-chat').value = p.cluster_chat_instructions || '';
  ['pref-planner', 'pref-task'].forEach((id) => { $(id).disabled = prefNoAccount; });
  SaveBar.putBack(unsaved);
  // Personas were replaced by the box above; saved ones stay readable here so nothing is lost.
  let ps = [];
  try { ps = (await api('/api/settings')).chat_personas || []; } catch (e) { /* not an admin: nothing to show */ }
  $('pref-personas').classList.toggle('hidden', !ps.length);
  setHTML('pref-personas-list', ps.map((x) => `<div class="mem-row"><div><b>${esc(x.name)}</b><pre class="out">${esc(x.text)}</pre></div></div>`).join(''));
}
let prefNoAccount = false;
// The controller takes the whole list, so each press starts from the list as it is then, one after the other: from the
// one on screen, a second press would allow again what the first one took back.
let askAgain = Promise.resolve();
$('pref-allow').onclick = (e) => {
  const b = e.target.closest('[data-ask-again]'); if (!b) return;
  askAgain = askAgain.then(async () => {
    try {
      const now = (await api('/api/me')).prefs.always_allow || [];
      await post('/api/me/prefs', { always_allow: now.filter((k) => k !== b.dataset.askAgain) }); loadPrefs();
    } catch (err) { toast(err.message); }
  });
};
$('pref-run').onchange = async () => {
  const on = $('pref-run').checked;
  try { await post('/api/me/prefs', { run_code: on }); if (me && me.prefs) me.prefs.run_code = on; toast(on ? 'New chats start with Run code on' : 'New chats start with Run code off'); }
  catch (err) { $('pref-run').checked = !on; toast(err.message); }
};
$('pref-save').onclick = async () => {
  try {
    await post('/api/me/prefs', prefNoAccount ? { chat_instructions: $('pref-chat').value } : { default_planner: $('pref-planner').value, chat_instructions: $('pref-chat').value, task_instructions: $('pref-task').value });
    toast('Defaults saved'); if (!SaveBar.saving()) loadPrefs(); // the save bar reads everything back itself
    return true;
  } catch (err) { toast(err.message); }
};
let settingsSeq = 0; // the newest read wins, and a save makes a read already on its way out of date
let settingsReading = 0; // the read under way
async function loadSettings() {
  const seq = settingsReading = ++settingsSeq;
  let got; try { got = await api('/api/settings'); } catch (e) { return; } finally { if (settingsReading === seq) settingsReading = 0; }
  if (!state) state = await api('/api/state').catch(() => null); // before the fields are filled: from there on nothing waits
  if (!got || seq !== settingsSeq) return; // no answer: Safari cancels a read when the page is left
  if (autosaves.size) { revWaits = true; return; } // a switch was just ticked and is not sent yet: read again after it is
  settings = got;
  loadPrefs();
  iaLoad(); // importapps.js
  if (typeof mgLoad === 'function') mgLoad(); // messaging.js
  if (typeof appsLoad === 'function') appsLoad(); // apps.js
  if (typeof ssLoad === 'function') ssLoad(); // sshservers.js: also after a sign-in on this page
  if (settings.limited) { // a plain user: only their own memory, password, sessions and tokens
    loadMemory(); loadSecurity();
    return;
  }
  const unsaved = SaveBar.unsaved(); // changed meanwhile, for example right after a Save: the values below must not undo it
  $('set-key-state').innerHTML = settings.has_anthropic_key ? `<span class="st-done">· saved (${esc(settings.anthropic_key_hint)})</span>` : '<span class="muted">· not set</span>';
  $('set-or-key-state').innerHTML = settings.has_openrouter_key ? `<span class="st-done">· saved (${esc(settings.openrouter_key_hint)})</span>` : '<span class="muted">· not set</span>';
  $('set-searxng-state').innerHTML = settings.searxng_url ? '<span class="st-done">· saved</span>' : '<span class="muted">· not set</span>';
  ownFill('set-searxng', settings.searxng_url || '');
  $('set-brave-key-state').innerHTML = settings.has_brave_key ? `<span class="st-done">· saved (${esc(settings.brave_key_hint)})</span>` : '<span class="muted">· not set</span>';
  brandRender();
  ownFill('set-or-model', settings.openrouter_model || '');
  if (settings.has_openrouter_key) loadOpenRouterModels();
  $('set-hf-state').innerHTML = settings.has_hf_token ? '<span class="st-done">· saved</span>' : '<span class="muted">· not set</span>';
  $('set-model').innerHTML = claudeModelOptions(settings.claude_model);
  $('set-cap').value = settings.default_cap_usd;
  $('set-mcap').value = settings.monthly_cap_usd || '';
  claudeTestReady();
  $('set-autoresume').checked = !!settings.auto_resume;
  $('set-bestofn').value = settings.best_of_n || 'hard';
  $('set-instr').value = settings.instructions || '';
  $('set-ghrepo').value = settings.github_repo || '';
  $('set-ghrepo').placeholder = settings.github_repo_default || 'https://github.com/outpost-mp/outpost';
  $('set-ghkind').value = settings.update_host_kind || '';
  $('set-llbuild').value = settings.llama_build || '';
  $('set-llrepo').value = settings.llama_repo || '';
  $('set-llrepo').placeholder = settings.llama_repo_default || 'ggml-org/llama.cpp';
  ghHttpNote();
  $('set-ghtoken').value = ''; $('set-ghtest-out').textContent = '';
  $('set-ghtoken-state').innerHTML = settings.github_token_set ? '<span class="st-done">· token set</span>' : '<span class="muted">· not set</span>';
  $('set-ghupd').checked = settings.github_updates !== false; $('set-ghauto').checked = !!settings.github_auto_install;
  $('set-idle').value = settings.idle_unload || '';
  if (saveRefused || document.activeElement !== $('set-advisor')) $('set-advisor').innerHTML = advisorOptions(settings.advisor || '');
  saveRefused = false; advisorCost();
  if (document.activeElement !== $('set-kvcache')) $('set-kvcache').value = settings.kv_cache || 'keep';
  if (document.activeElement !== $('set-health-amber')) $('set-health-amber').value = settings.health_amber || 5;
  if (document.activeElement !== $('set-health-red')) $('set-health-red').value = settings.health_red || 15;
  $('set-wake').checked = !!settings.wake_for_work;
  $('set-localonly').checked = !!settings.local_only;
  ownNetRender();
  $('set-localnode').checked = !!settings.local_node;
  $('set-sandbox').value = settings.sandbox || 'basic';
  $('set-idle-now').textContent = settings.idle_unload_effective ? 'Nodes unload after: ' + settings.idle_unload_effective + (settings.idle_unload ? '' : ' (default)') : '';
  $('set-pooling').checked = !!settings.pooling_enabled;
  $('set-keep-copies').checked = !!settings.keep_model_copies;
  if (document.activeElement !== $('set-model-source')) $('set-model-source').value = settings.model_source || '';
  loadShares();
  $('set-autofree').checked = settings.auto_free !== false;
  $('set-pooling-notice').classList.toggle('hidden', !settings.pooling_notice);
  $('set-agent').checked = settings.agent_mode !== false; $('set-websearch').checked = !!settings.web_search; $('set-chatweb').checked = !!settings.chat_web_search; $('set-clustertools').checked = settings.chat_cluster_tools !== false; $('set-chatskills').checked = settings.chat_skills !== false; $('set-chatsearchwith').value = settings.chat_search_with || ''; $('set-webprivate').checked = !!settings.web_allow_private;
  if (state) $('set-planner').innerHTML = plannerOptions(shownPlanner(settings.default_planner));
  renderAutoOrder(settings.auto_order || ['local', 'claude', 'openrouter']);
  loadNotifySettings();
  loadMemory();
  loadSecurity();
  loadStorage();
  loadScorecard();
  loadBgSkills();
  if (document.activeElement !== $('set-calls')) $('set-calls').value = String(settings.keep_calls || 0);
  loadCalls();
  SaveBar.putBack(unsaved);
  claudeModelNote(); // for the model now in the box, saved or not
  brandPaint();
  markDefaults();
  if (!unsaved.length && !ownTyped()) Guard.settingsReset();
}
// Order of providers for the Auto (local + API) planner: ticked ones are tried top to bottom.
const AUTO_NAMES = { local: 'A ready node (local model)', claude: 'Claude', openrouter: 'OpenRouter' };
function renderAutoOrder(enabled) {
  const on = new Set(enabled), box = $('set-autoorder');
  const all = [...enabled, ...['local', 'claude', 'openrouter'].filter((k) => !on.has(k))];
  box.innerHTML = all.map((k, i) => `<div class="ao-row" data-ao-row="${k}"><label class="check"><input type="checkbox" data-ao="${k}" ${on.has(k) ? 'checked' : ''}> ${AUTO_NAMES[k]}</label>
    <button class="msg-tool shown" data-ao-move="-1" ${i ? '' : 'disabled'} aria-label="Move up" title="Move up">↑</button>
    <button class="msg-tool shown" data-ao-move="1" ${i < all.length - 1 ? '' : 'disabled'} aria-label="Move down" title="Move down">↓</button></div>`).join('');
}
// Full order as shown (ticked or not), and the ticked part of it.
const autoOrderRows = () => [...$('set-autoorder').querySelectorAll('[data-ao-row]')];
function autoOrderValue() { return autoOrderRows().filter((r) => r.querySelector('[data-ao]').checked).map((r) => r.dataset.aoRow); }
$('set-autoorder').addEventListener('click', (e) => {
  const b = e.target.closest('[data-ao-move]'); if (!b) return;
  const rows = autoOrderRows(), row = b.closest('[data-ao-row]'), i = rows.indexOf(row), j = i + +b.dataset.aoMove;
  if (j < 0 || j >= rows.length) return;
  const keys = rows.map((r) => r.dataset.aoRow), on = new Set(autoOrderValue());
  [keys[i], keys[j]] = [keys[j], keys[i]];
  // Unticked providers keep their place in the list but are not sent.
  renderAutoOrderKeys(keys, on);
  // the row moved: keep the focus on it, on the other arrow when it reached an end
  const at = autoOrderRows()[j], again = at.querySelector(`[data-ao-move="${b.dataset.aoMove}"]`);
  (again.disabled ? at.querySelector('[data-ao-move]:not(:disabled)') : again).focus();
  srSay(`${AUTO_NAMES[keys[j]]}: ${j + 1} of ${keys.length}`);
  $('set-autoorder').dispatchEvent(new Event('change', { bubbles: true })); // autosave (see autosaveCard)
});
function renderAutoOrderKeys(keys, on) {
  $('set-autoorder').innerHTML = keys.map((k, i) => `<div class="ao-row" data-ao-row="${k}"><label class="check"><input type="checkbox" data-ao="${k}" ${on.has(k) ? 'checked' : ''}> ${AUTO_NAMES[k]}</label>
    <button class="msg-tool shown" data-ao-move="-1" ${i ? '' : 'disabled'} aria-label="Move up" title="Move up">↑</button>
    <button class="msg-tool shown" data-ao-move="1" ${i < keys.length - 1 ? '' : 'disabled'} aria-label="Move down" title="Move down">↓</button></div>`).join('');
}
let orLoaded = false;
async function loadOpenRouterModels() {
  if (orLoaded) return;
  try {
    const r = await api('/api/openrouter/models');
    orLoaded = true;
    setHTML('or-models', r.models.map((m) => `<option value="${esc(m.id)}">${esc(m.name)} ($${m.in.toFixed(2)} in / $${m.out.toFixed(2)} out per M tokens)</option>`).join(''));
    $('set-or-model-state').textContent = `· ${r.models.length} models`;
  } catch (e) { $('set-or-model-state').textContent = '· ' + e.message; }
}
function loadNotifySettings() {
  const hour = settings.notify_digest_hour ?? 8;
  const hours = Array.from({ length: 24 }, (_, h) => `<option value="${h}" ${h === hour ? 'selected' : ''}>${String(h).padStart(2, '0')}:00</option>`).join('');
  setHTML('nf-events', (settings.notify_event_list || []).map(({ id, label }) => `<label class="check"><input type="checkbox" data-nf="${id}" ${settings.notify_events[id] ? 'checked' : ''}> ${esc(label)}${id === 'digest' ? ` at <select class="small" id="nf-digest-hour" aria-label="Summary time">${hours}</select> <span class="muted">(controller's clock)</span>` : ''}</label>`).join(''));
  $('nf-browser').checked = !!settings.notify_browser;
  $('nf-actions').checked = !!settings.notify_actions;
  $('nf-ntfy').value = settings.notify_ntfy_url || ''; $('nf-webhook').value = settings.notify_webhook_url || ''; $('nf-public').value = settings.notify_public_url || '';
  $('nf-heartbeat').value = settings.notify_heartbeat_url || '';
  const hb = settings.notify_heartbeat || {};
  $('nf-heartbeat-state').textContent = hb.at ? (hb.ok ? '· last request ' + ago(hb.at) + ' worked' : '· last request ' + ago(hb.at) + ' failed: ' + hb.error) : '';
  $('nf-ntfy-token-state').textContent = settings.notify_has_ntfy_token ? '· saved' : '· not set';
  $('nf-browser-state').textContent = 'Notification' in window ? (Notification.permission === 'denied' ? '· blocked in this browser' : '') : '· not supported here';
}
function notifyBody() {
  const events = {}; document.querySelectorAll('[data-nf]').forEach((b) => { events[b.dataset.nf] = b.checked; });
  const n = { browser: $('nf-browser').checked, actions: $('nf-actions').checked, ntfy_url: $('nf-ntfy').value, webhook_url: $('nf-webhook').value, public_url: $('nf-public').value, heartbeat_url: $('nf-heartbeat').value, events };
  if ($('nf-digest-hour')) n.digest_hour = parseInt($('nf-digest-hour').value, 10);
  if ($('nf-ntfy-token').value.trim()) n.ntfy_token = $('nf-ntfy-token').value.trim();
  return n;
}
$('nf-save').onclick = async () => {
  if ($('nf-browser').checked && 'Notification' in window && Notification.permission === 'default') await Notification.requestPermission();
  return keySaved('nf-ntfy-token', saveSettings({ notify: notifyBody() }, 'Notification settings saved'));
};
$('nf-test').onclick = async () => {
  try {
    await post('/api/settings', { notify: notifyBody() }); $('nf-ntfy-token').value = ''; SaveBar.saved($('nf-test')); // saved, also when the test then fails
    try { await post('/api/notifications/test'); toast('Test sent'); } finally { loadSettings(); }
  } catch (e) { toast(e.message); }
};
// Desktop notifications: the controller keeps recent events; each tab asks for the ones after its last position.
// The pushed state carries the newest id (notify_last), so a tab on the stream asks only when it moves.
let notifyLast = null, notifyPushed;
async function pollNotifications() {
  if (notifyLast !== null && notifyPushed === notifyLast) return;
  try {
    const r = await api('/api/notifications' + (notifyLast === null ? '' : '?since=' + notifyLast));
    notifyLast = r.last;
    if (!r.notifications.length || !('Notification' in window) || Notification.permission !== 'granted') return;
    const s = settings || await api('/api/settings').catch(() => null);
    if (!s || !s.notify_browser) return;
    for (const n of r.notifications) {
      if (!s.notify_events[n.event]) continue;
      const x = new Notification(n.title, { body: n.message, tag: 'outpost-' + n.id });
      x.onclick = () => { window.focus(); if (n.task_id) location.hash = '#/tasks/' + n.task_id; else location.hash = '#/nodes'; x.close(); };
    }
  } catch (e) {}
}
// Boxes with their own Save button beside them, which the save bar does not follow: the saved value goes in only while
// the box still shows what was put there last, so a redraw does not wipe what is being typed.
const ownShown = new Map(); // box -> the saved value it was given
const ownVal = (el) => (el.type === 'checkbox' ? el.checked : el.value);
function ownFill(id, v) {
  const el = $(id);
  if (ownShown.has(el) && ownVal(el) !== ownShown.get(el)) return;
  if (el.type === 'checkbox') el.checked = v; else if (el.value !== v) el.value = v;
  ownShown.set(el, ownVal(el));
}
// ownSaving follows a save of some of them: what was sent counts as shown, so the controller's spelling may go in, unless more was typed meanwhile.
async function ownSaving(ids, saving) {
  const sent = ids.map((id) => ownVal($(id))), ok = await saving;
  if (ok) ids.forEach((id, i) => ownShown.set($(id), sent[i]));
  return ok;
}
const ownTyped = () => [...ownShown].some(([el, v]) => ownVal(el) !== v);
// "Discard changes" on leaving the page: the saved values are in the boxes again, or the next Save would save what was discarded.
function settingsDrop() {
  for (const [el, v] of ownShown) if (el.type === 'checkbox') el.checked = v; else el.value = v;
  SaveBar.drop();
}
async function loadSecurity() {
  try {
    if (!me.name) await loadMe(); // opened at Settings: who is signed in is not known yet
    const admin = me.role === 'admin';
    const [ss, tk, tl] = await Promise.all([api('/api/sessions'), api('/api/apitokens'), admin ? api('/api/tls') : Promise.resolve({})]);
    const lk = settings ? settings.locked_ips || [] : [];
    $('sec-lock').textContent = settings ? `${settings.login_failures} failed sign-in${settings.login_failures === 1 ? '' : 's'} in the last 15 minutes.` + (lk.length ? ` Locked out: ${lk.join(', ')}.` : '') + ' After 10 wrong passwords for one name, that name is blocked at that address for 15 minutes; after 30 from one address, the whole address is.' : '';
    setHTML('sessions-list', ss.map((s) => `<div class="rowline"><span>${esc(s.ip || 'unknown')} · <span title="${esc(s.ua || '')}">${esc(uaShort(s.ua))}</span> <span class="muted">· signed in ${ago(s.created)}</span>${s.current ? ' ' + pill('done', 'this browser') : ''}</span>${s.current ? '' : `<button class="danger" data-sess="${esc(s.id)}">Sign out</button>`}</div>`).join('') || '<p class="muted">None</p>');
    setHTML('tokens-list', tk.map((t) => `<div class="rowline"><span>${esc(t.name)}${t.scope === 'chat' ? ' ' + pill('ready', 'chat only') : t.scope === 'images' ? ' ' + pill('ready', 'chat and images') : t.scope === 'mcp' ? ' ' + pill('ready', 'MCP only') : t.scope === 'run' ? ' ' + pill('ready', 'run saved tasks') : ' ' + pill('warn', 'full access') + (t.approve_held ? ' ' + pill('warn', 'approves held plans') : '')} <span class="muted">${t.owner && !t.mine ? '· ' + esc(t.owner) + ' ' : ''}· created ${ago(t.created)}${t.last_used && !t.last_used.startsWith('0001') ? ' · last used ' + ago(t.last_used) : ' · never used'}</span></span><button class="danger" data-tok="${esc(t.id)}">Revoke</button></div>`).join('') || '<p class="muted">No tokens yet.</p>');
    setHTML('agent-hint', 'To connect an editor, agent or Claude Code, create a token (Chat only, or MCP only for MCP clients) and see <b>Connect a tool</b> below.');
    connectRender();
    if (!admin) return;
    let info = `Fingerprint <code>${esc(tl.fingerprint)}</code>`;
    if (tl.subject) info += `<br>${tl.self_signed ? 'Self-signed' : 'Issued by ' + esc(tl.issuer)} for ${esc(tl.subject)}; expires ${new Date(tl.expires).toLocaleDateString()}.`;
    if ((tl.needs_repin || []).length) info += `<br><b>Waiting for the new certificate: ${tl.needs_repin.map(esc).join(', ')}.</b> They take it over by themselves when they next connect. Only a node on a version from before that handoff, still offline, needs <code>outpost repin --fingerprint ${esc(tl.fingerprint)}</code> run on it by hand.`;
    setHTML('tls-info', info);
    tlsAuthorityRender(tl);
    if (settings) {
      ownFill('bk-on', !!settings.backup_enabled); ownFill('bk-dir', settings.backup_dir || '');
      $('bk-pass-state').textContent = settings.has_backup_pass ? '· saved' : '· not set';
      const lb = settings.last_backup, el = $('bk-last');
      el.classList.toggle('hidden', !lb);
      if (lb) setHTML('bk-last', lb.verified
        ? `Last nightly copy <code>${esc(lb.file)}</code>, ${ago(lb.at)}: read back and verified (${lb.files} files).${lb.error ? ` <b class="st-failed">But ${esc(lb.error)}.</b>` : ''}`
        : `<b class="st-failed">${lb.file ? `Last nightly copy <code>${esc(lb.file)}</code>` : 'The nightly backup'} failed ${ago(lb.at)}:</b> ${esc(lb.error)}. Check the folder and passphrase.`);
    }
  } catch (e) {}
}
$('sessions-list').onclick = async (e) => { const id = e.target.dataset.sess; if (id) { await api('/api/sessions/' + id, { method: 'DELETE' }).catch((x) => toast(x.message)); loadSecurity(); } };
$('tokens-list').onclick = async (e) => { const id = e.target.dataset.tok; if (id && await askConfirm('Revoke this token? Scripts using it stop working.')) { await api('/api/apitokens/' + id, { method: 'DELETE' }).catch((x) => toast(x.message)); loadSecurity(); } };
$('sess-all').onclick = async () => { if (await askConfirm('Sign out every browser, including this one?')) { try { await post('/api/sessions/logout-all'); tabLeave(); } catch (e) { toast(e.message); } } };
// "May approve held plans" is offered for a full-access token only, and is off each time it appears.
function tokHeldShow() { const pick = document.querySelector('input[name=tok-scope]:checked'); const full = !!pick && pick.value === 'full'; $('tok-held-row').classList.toggle('hidden', !full); if (!full) $('tok-held').checked = false; }
document.querySelectorAll('input[name=tok-scope]').forEach((el) => { el.onchange = tokHeldShow; });
// The text of a box a button needs, or '' after saying what is missing and putting the cursor there: a button that does nothing looks broken.
function needText(id, ask) { const v = $(id).value.trim(); if (!v) { toast(ask); $(id).focus(); } return v; }
$('tok-create').onclick = async () => {
  const name = needText('tok-name', 'Give the token a name first, such as the app that will use it'); if (!name) return;
  $('tok-create').disabled = true; // a slow line: a second press would make a second token that is never shown
  try {
    const pick = document.querySelector('input[name=tok-scope]:checked'), scope = pick ? pick.value : 'chat';
    const chat = scope === 'chat' || scope === 'images', run = scope === 'run';
    // Full access is stored as an empty scope, as it always was, so older tokens keep their meaning.
    const t = await post('/api/apitokens', { name, scope: scope === 'full' ? '' : scope, approve_held: scope === 'full' && $('tok-held').checked }); $('tok-name').value = ''; document.querySelector('input[name=tok-scope][value=chat]').checked = true; tokHeldShow();
    const n = $('tok-new'); n.classList.remove('hidden');
    setHTML('tok-new', `Copy this now, it is shown only once:<div class="codebox"><span id="tok-val">${esc(t.token)}</span><button id="tok-copy">Copy</button></div>${chat ? `<p class="hint u6">In your editor or chat app use the OpenAI provider with base URL <code>${esc(location.origin)}/v1</code>, this token as the API key, and model <code>auto</code> (or a model name from <code>/v1/models</code>). The controller's certificate is self-signed unless you replaced it, so the app may need to trust it.</p>` : ''}${run ? `<p class="hint u6">Start a headless saved task with <code>POST ${esc(location.origin)}/api/templates/&lt;id&gt;/run</code> and the header <code>Authorization: Bearer &lt;this token&gt;</code>. The id is shown when you open the saved task on the Scheduled page. <code>GET …/status</code> tells you how the run is going.</p>` : ''}`);
    $('tok-copy').onclick = async () => { try { await navigator.clipboard.writeText(t.token); toast('Copied'); } catch (e) { toast('Select the token and press Ctrl+C'); } };
    loadSecurity();
  } catch (e) { toast(e.message); } finally { $('tok-create').disabled = false; }
};
// A certificate other apps trust: the controller's own authority (controller_ca.go). One block, drawn from /api/tls.
function tlsAuthorityRender(tl) {
  const a = tl.authority || {}, box = $('tls-ca');
  const typed = $('tls-names') ? $('tls-names').value : null;
  const names = (a.in_use ? tl.names : tl.suggested) || [];
  let h = '<h3 class="tls-h">A certificate other apps trust</h3>';
  if (a.in_use) {
    h += `<p class="hint">Issued by this controller's own certificate authority and renewed by Outpost before it ends.</p>
      <div class="rowline tls-ca-file"><span><b>outpost-ca.crt</b> <span class="muted">· add it once to each app, phone or browser that should trust this controller. In Home Assistant: the Additional CA integration.</span></span><a class="btn" href="/api/tls/authority.crt" download="outpost-ca.crt">Download</a></div>
      <p class="hint whole">Its fingerprint, to compare where you add it: <code>${esc(a.fingerprint)}</code>. Valid until ${new Date(a.expires).toLocaleDateString()}.</p>`;
    if (a.ending) h += `<p class="hint"><b>The authority itself ends on ${new Date(a.expires).toLocaleDateString()}</b>, and no certificate from it can last longer. Make a new authority below, and give its file to every app that has the old one.</p>`;
    if ((a.missing || []).length) h += `<p class="hint"><b>This machine also has the address ${a.missing.map(esc).join(', ')}, which the certificate does not name.</b> An app that uses that address is refused: add it below and issue again.</p>`;
  } else {
    h += `<p class="hint">Apps such as Home Assistant refuse the certificate Outpost made for itself. Outpost can issue one from a small certificate authority of its own, whose file you add once to the other app, phone or browser.</p>`;
    if (a.damaged) h += `<p class="hint"><b>The authority's files are damaged</b> (${esc(a.damaged)}). Make a new authority below, and give its file to every app that had the old one.</p>`;
    else if (a.present) h += `<p class="hint">The authority made earlier is kept, so apps that have its file trust a certificate issued again from it. <a href="/api/tls/authority.crt" download="outpost-ca.crt">Download outpost-ca.crt</a></p>`;
  }
  h += `<label for="tls-names">Names and addresses in the certificate</label><textarea id="tls-names" rows="2" spellcheck="false" placeholder="outpost.example.local, 192.0.2.10"></textarea>
    <p class="hint">What other apps and browsers type to reach this controller, without <code>https://</code> and the port. Nodes are not affected by this list.</p>
    ${!a.in_use && (tl.left_out || []).length ? `<p class="hint whole">Not in the list: <b>${tl.left_out.map(esc).join(', ')}</b>. The authority made earlier cannot vouch for ${tl.left_out.length === 1 ? 'it' : 'them'}. To have ${tl.left_out.length === 1 ? 'it' : 'them'} in the certificate, add ${tl.left_out.length === 1 ? 'it' : 'them'} above and make a new authority.</p>` : ''}
    <p class="hint">${a.present && !a.damaged ? 'The authority' : 'The new authority'} can only vouch for private network addresses, names ending in <code>.local</code>, <code>.lan</code>, <code>.home.arpa</code> or <code>.internal</code>, this machine's name, and what is listed here when it is made (a listed name such as <code>example.com</code> covers the names under it too). A copy of its key is then of little use outside your network.</p>
    <div class="modal-foot">${a.present ? '<button class="link-btn" id="tls-ca-fresh">Make a new authority…</button>' : ''}<button class="${a.in_use ? '' : 'primary'}" id="tls-ca-issue">${a.in_use ? 'Issue again with these names' : a.damaged ? 'Make a new authority' : a.present ? 'Issue from the authority' : 'Make a certificate other apps can trust'}</button></div>`;
  setHTML(box, h);
  $('tls-names').value = typed !== null && typed.trim() ? typed : names.join(', ');
  const issue = async (fresh) => {
    const list = $('tls-names').value.split(/[\s,;]+/).filter(Boolean);
    if (!list.length) { toast('Give at least one name or address'); return; }
    const again = ' The page then loads again, and your browser asks you once more to accept the certificate unless it already has outpost-ca.crt.';
    const q = fresh
      ? 'Make a new certificate authority? Every app, phone and browser that has the old outpost-ca.crt stops trusting this controller until it gets the new file. Connected nodes keep working.' + again
      : a.in_use ? 'Issue the certificate again with these names? Connected nodes are told the new fingerprint by themselves, and apps that have outpost-ca.crt notice nothing.' + again
        : 'Replace the HTTPS certificate with one from the controller\'s own authority? Connected nodes are told the new fingerprint by themselves.' + again;
    if (!await askConfirm(q, fresh ? { danger: true } : {})) return;
    const b = (fresh && $('tls-ca-fresh')) || $('tls-ca-issue'); b.disabled = true;
    try {
      const r = await post('/api/tls/authority', { names: list, fresh: !!fresh });
      $('tls-names').value = '';
      toast((r.needs_repin || []).length ? 'Certificate issued; some nodes are still waiting for it' : 'Certificate issued', 5000);
      // A connection made from now on shows the new certificate, which this browser has not accepted yet: asked
      // for here, in the open, not by a request in the background that just fails.
      setTimeout(() => location.reload(), 1500);
    } catch (e) { toast(e.message, 9000); b.disabled = false; }
  };
  $('tls-ca-issue').onclick = () => issue(!!a.damaged); // damaged files cannot issue: the one button there makes a new authority
  if ($('tls-ca-fresh')) $('tls-ca-fresh').onclick = () => issue(true);
}
$('tls-save').onclick = async () => {
  if (!await askConfirm('Replace the HTTPS certificate? Connected nodes are re-pinned automatically; the page will reload.')) return;
  try { const r = await post('/api/tls', { cert: $('tls-cert').value, key: $('tls-key').value }); $('tls-cert').value = ''; $('tls-key').value = ''; toast((r.needs_repin || []).length ? 'Certificate changed; some nodes need a re-pin' : 'Certificate changed'); loadSecurity(); return true; } catch (e) { toast(e.message); }
};
$('bk-download').onclick = async () => {
  const passphrase = $('bk-pass').value;
  if (passphrase.length < 8) return toast('The passphrase needs 8 or more characters');
  $('bk-download').disabled = true; toast('Building the backup…', 8000);
  try {
    const r = await send('/api/backup', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ passphrase, include_large: $('bk-large').checked }) });
    if (!r.ok) throw new Error(failText(r, await r.json().catch(() => null)));
    const a = document.createElement('a'); a.href = URL.createObjectURL(await r.blob());
    a.download = (r.headers.get('Content-Disposition') || '').split('filename=')[1]?.replace(/"/g, '') || 'outpost-backup.opb'; a.click(); $('bk-pass').value = ''; Guard.settingsSaved($('bk-large')); toast('Backup downloaded');
  } catch (e) { toast(e.message); } finally { $('bk-download').disabled = false; }
};
$('bk-sched-save').onclick = async () => {
  try { settings = await ownSaving(['bk-on', 'bk-dir'], post('/api/backup/schedule', { enabled: $('bk-on').checked, dir: $('bk-dir').value, passphrase: $('bk-sched-pass').value })); $('bk-sched-pass').value = ''; Guard.settingsSaved(); toast('Schedule saved'); loadSecurity(); } catch (e) { toast(e.message); }
};
const autosaves = new Set(); // cards with a switch ticked but not sent yet: the form must not be drawn again before that (see revLoad in tabs.js)
let quietSave = false; // an autosave must not redraw the form under the user's hands
// A key box is emptied once its key is saved: after a refused save it still holds what was pasted.
async function keySaved(id, saving) { const ok = await saving; if (ok) $(id).value = ''; return ok; }
let saveRefused = false; // a dropdown that has the focus is left alone by a reload, but not when its choice was refused
async function saveSettings(body, msg) {
  const quiet = quietSave; quietSave = false;
  if (settingsReading) { settingsSeq++; revWaits = true; } // it began before this save and may hold the old values: read again after it (autosaveCard, or below)
  const hadKey = !!(settings && (settings.has_anthropic_key || settings.has_openrouter_key));
  try { settings = await post('/api/settings', body); if (!SaveBar.saving()) Guard.settingsSaved(); toast(msg); if (!quiet) loadSettings(); refresh(); }
  catch (e) {
    toast(e.message);
    // A box that saves as soon as it is ticked (or a card that saves itself) must not keep showing the refused value:
    // read the saved settings back. The save bar reloads by itself after its own saves; fields still waiting in it keep what was typed.
    $('ct-body')._h = null; // this list is drawn only when it changed
    if (!SaveBar.saving()) { saveRefused = true; loadSettings(); }
    return false;
  }
  if (!hadKey && (body.anthropic_key || body.openrouter_key)) askMonthlyCap();
  return true;
}
// Asked once, when the first cloud key is saved: money should have a limit before the first task, not after the bill.
async function askMonthlyCap() {
  if (!settings || settings.monthly_cap_usd > 0 || settings.monthly_cap_asked) return;
  const about = 'Dollars per month across every task, Claude and OpenRouter together. Tasks pause before a call that would pass it. You can change it any time here or under Usage.';
  let v = '25', cap = NaN;
  for (let again = ''; !(Number.isFinite(cap) && cap >= 0); again = 'That is not an amount. Type only the number, for example 25 or 12.50. ') { // never "no cap" from an amount that cannot be read
    v = await askText('Set a monthly cap for cloud models?', v, { ok: 'Set cap', no: 'No cap', body: again + about });
    cap = v === null ? 0 : Number(v.trim().replace(/^\$/, ''));
  }
  try {
    await post('/api/spending/cap', { cap_usd: cap });
    settings.monthly_cap_usd = cap; settings.monthly_cap_asked = true;
    $('set-mcap').value = cap || '';
    toast(cap ? `Monthly cap set to $${cap}` : 'No monthly cap. Set one any time here or under Usage.');
    refresh();
  } catch (e) { toast(e.message); }
}
$('set-key-save').onclick = () => { const v = needText('set-key', 'Paste the API key first'); if (!v) return; return saveSettings({ anthropic_key: v }, 'API key saved').then((ok) => { if (ok) { $('set-key').value = ''; claudeTest(); } return ok; }); };
$('set-key-clear').onclick = async () => { if (await askConfirm('Remove the Claude API key?')) { claudeTestSay(''); saveSettings({ anthropic_key: '' }, 'API key removed'); } };
$('set-or-key-save').onclick = () => { const v = needText('set-or-key', 'Paste the OpenRouter key first'); if (!v) return; orLoaded = false; return keySaved('set-or-key', saveSettings({ openrouter_key: v }, 'OpenRouter key saved')); };
$('set-or-key-clear').onclick = async () => { if (await askConfirm('Remove the OpenRouter API key?')) saveSettings({ openrouter_key: '' }, 'OpenRouter key removed'); };
$('set-searxng-save').onclick = () => { const v = needText('set-searxng', 'Type the SearXNG address first'); if (!v) return; return ownSaving(['set-searxng'], saveSettings({ searxng_url: v }, 'SearXNG address saved')); };
$('set-searxng-clear').onclick = () => { $('set-searxng').value = ''; ownShown.delete($('set-searxng')); saveSettings({ searxng_url: '' }, 'SearXNG address removed'); };
$('set-brave-key-save').onclick = () => { const v = needText('set-brave-key', 'Paste the Brave key first'); if (!v) return; return keySaved('set-brave-key', saveSettings({ brave_key: v }, 'Brave key saved')); };
$('set-brave-key-clear').onclick = async () => { if (await askConfirm('Remove the Brave Search API key?')) saveSettings({ brave_key: '' }, 'Brave key removed'); };
$('set-or-model-save').onclick = () => ownSaving(['set-or-model'], saveSettings({ openrouter_model: $('set-or-model').value.trim() }, 'OpenRouter model saved'));
$('set-hf-save').onclick = () => { const v = needText('set-hf', 'Paste the Hugging Face token first'); if (!v) return; return keySaved('set-hf', saveSettings({ hf_token: v }, 'Token saved')); };
$('set-hf-clear').onclick = () => saveSettings({ hf_token: '' }, 'Token removed');
$('set-instr-save').onclick = () => saveSettings({ instructions: $('set-instr').value }, 'Instructions saved');
$('set-ghupd-save').onclick = async () => {
  const body = { github_updates: $('set-ghupd').checked, github_auto_install: $('set-ghauto').checked, github_repo: $('set-ghrepo').value.trim(), update_host_kind: $('set-ghkind').value };
  const norm = (u) => u.toLowerCase().replace(/^[a-z]+:\/\//, '').replace(/^www\./, '').replace(/(\.git)?\/*$/, '');
  const cur = settings.github_repo || settings.github_repo_default || '';
  if (body.github_repo && norm(body.github_repo) !== norm(cur) && !await askConfirm('Trust ' + body.github_repo + ' to supply updates for this controller and all nodes?' + (settings.github_token_set && !$('set-ghtoken').value.trim() ? ' If it is on another server, the saved access token is removed.' : ''))) return;
  const tok = $('set-ghtoken').value.trim();
  if (tok) body.github_token = tok;
  return keySaved('set-ghtoken', saveSettings(body, 'Update settings saved'));
};
$('set-ll-save').onclick = async () => {
  const body = { llama_build: $('set-llbuild').value.trim(), llama_repo: $('set-llrepo').value.trim() };
  const def = settings.llama_repo_default || 'ggml-org/llama.cpp';
  if (body.llama_repo && body.llama_repo !== def && body.llama_repo !== (settings.llama_repo || def) && !await askConfirm('Download llama.cpp builds from ' + body.llama_repo + '? Whatever it publishes will run on your nodes.')) return;
  return saveSettings(body, 'llama.cpp settings saved');
};
$('set-ghtoken-clear').onclick = () => saveSettings({ github_token: '' }, 'Access token removed');
function ghHttpNote() { $('set-ghrepo-http').classList.toggle('hidden', !/^\s*http:\/\//i.test($('set-ghrepo').value)); }
$('set-ghrepo').addEventListener('input', ghHttpNote);
let ghTestSeq = 0; // the newest test: an earlier address may answer later
$('set-ghtest').onclick = async () => {
  const out = $('set-ghtest-out'), seq = ++ghTestSeq; out.className = 'hint'; out.textContent = 'Testing…';
  try {
    const r = await post('/api/github-updates/test', { repo: $('set-ghrepo').value.trim(), kind: $('set-ghkind').value, token: $('set-ghtoken').value.trim() });
    if (seq !== ghTestSeq) return;
    out.className = 'st-done'; out.textContent = r.message;
  } catch (e) { if (seq === ghTestSeq) { out.className = 'error-msg'; out.textContent = e.message; } }
};
$('set-sandbox-save').onclick = () => saveSettings({ sandbox: $('set-sandbox').value }, 'Sandbox saved');
$('set-autofree-save').onclick = () => saveSettings({ auto_free: $('set-autofree').checked }, $('set-autofree').checked ? 'Automatic disk cleanup on' : 'Automatic disk cleanup off');
try { $('set-theme').value = localStorage.getItem('outpost.theme') || ''; } catch (e) {}
$('set-theme').addEventListener('change', () => {
  const v = $('set-theme').value;
  try { if (v) localStorage.setItem('outpost.theme', v); else localStorage.removeItem('outpost.theme'); } catch (e) {}
  if (v) document.documentElement.setAttribute('data-theme', v); else document.documentElement.removeAttribute('data-theme');
  toast(v ? `Theme: ${v}` : 'Theme follows the system');
});
try { $('set-chatkey').checked = chatCtrlSend(); } catch (e) {}
$('set-chatkey').addEventListener('change', () => { chatSendKeySet($('set-chatkey').checked); toast($('set-chatkey').checked ? 'Chat: Ctrl+Enter sends' : 'Chat: Enter sends'); });
$('set-localnode').addEventListener('change', () => saveSettings({ local_node: $('set-localnode').checked }, $('set-localnode').checked ? 'Starting the node on this controller' : 'Built-in node stopped'));
// Phoning home (ownnet.go): Off, On or Per chat.
const OWNNET_HINT = {
  off: '<b>Off:</b> model programs may connect to the internet. A program a model runs in a chat still cannot.',
  on: '<b>On:</b> model programs cannot reach the internet, and neither can a program a model runs in a chat.',
  chat: '<b>Per chat:</b> model programs cannot reach the internet. A program a model runs in a chat cannot either, unless you turn on Internet for code in that chat\'s ＋ menu (shown when Run code is on).',
};
function ownNetRender() {
  const mode = settings.own_net || 'chat';
  $('set-ownnet').querySelectorAll('button').forEach(b => b.classList.toggle('on', b.dataset.v === mode));
  setHTML('set-ownnet-mode', OWNNET_HINT[mode]);
  const cant = settings.own_net_unlocked || [], el = $('set-ownnet-nodes');
  el.classList.toggle('hidden', mode === 'off' || !cant.length);
  if (cant.length) {
    const shown = cant.slice(0, 6).map(n => `<b>${esc(n.name)}</b> (${esc(n.why)})`).join(', ');
    setHTML('set-ownnet-nodes', `<span class="tdot needs"></span>${cant.length} of ${settings.own_net_online} online ${settings.own_net_online === 1 ? 'node' : 'nodes'} cannot block model programs yet and run them as before: ${shown}${cant.length > 6 ? ` and ${cant.length - 6} more` : ''}.`);
  }
}
$('set-ownnet').addEventListener('click', e => {
  const b = e.target.closest('button[data-v]');
  if (!b || b.classList.contains('on')) return;
  const v = b.dataset.v;
  saveSettings({ own_net: v }, { off: 'Phoning home is no longer blocked', on: 'Phoning home blocked in every chat', chat: 'Phoning home blocked; each chat has its own switch' }[v]).then((ok) => { if (ok && me) me.own_net = v; });
});
$('set-localonly').addEventListener('change', () => saveSettings({ local_only: $('set-localonly').checked }, $('set-localonly').checked ? 'Local-only mode on' : 'Local-only mode off'));
$('set-wake').addEventListener('change', () => saveSettings({ wake_for_work: $('set-wake').checked }, $('set-wake').checked ? 'Nodes are woken for waiting tasks' : 'Automatic wake off'));
// The advisor (advisor_model.go): a model that is loaded somewhere, a Claude model or the saved OpenRouter model.
function advisorOptions(cur) {
  const opt = (v, label, off) => `<option value="${esc(v)}" ${v === cur ? 'selected' : ''} ${off && v !== cur ? 'disabled' : ''}>${esc(label)}</option>`;
  const seen = new Set();
  const add = (v, label, off) => { if (seen.has(v)) return ''; seen.add(v); return opt(v, label, off); };
  const local = [...new Set(((state && state.nodes) || []).filter((n) => n.online && n.heartbeat && n.heartbeat.loaded_model).map((n) => n.heartbeat.loaded_model))].sort().map((m) => add('model:' + m, m)).join('');
  const claude = (settings.claude_models || []).filter((m) => !m.gone).map((m) => add('claude:' + m.id, m.label + (pickCost(m, true) ? ` · ${pickCost(m, true)}` : ''), !settings.has_anthropic_key)).join('');
  const or = settings.openrouter_model ? add('openrouter:' + settings.openrouter_model, settings.openrouter_label || settings.openrouter_model, !settings.has_openrouter_key) : '';
  const gone = cur && cur !== 'off' && !seen.has(cur) ? opt(cur, cur.replace(/^[a-z]+:/, '') + (cur.startsWith('model:') ? ' (not loaded now)' : '')) : '';
  const group = (label, o) => (o ? `<optgroup label="${label}">${o}</optgroup>` : '');
  return opt('', 'Auto') + opt('off', 'Off') + gone + group('Loaded on your nodes', local) + group(settings.has_anthropic_key ? 'Claude (paid)' : 'Claude (add an API key first)', claude) + group('OpenRouter (paid)', or);
}
// The list gives the same rough cost as the model picker (pickCost, planner.js); the line under it has the exact price of the one picked.
function advisorCost() {
  const v = $('set-advisor').value, m = v.startsWith('claude:') && (settings.claude_models || []).find((x) => x.id === v.slice(7)), c = m && pickCost(m, true);
  const now = v === '' && state && state.advisor_picks && state.advisor_picks[''];
  $('set-advisor-cost').textContent = c ? `A second opinion costs ${c}, more in a long chat or when project files were opened. Price per million tokens: $${m.in} in, $${m.out} out.` : v === '' ? `Auto asks the strongest other model loaded on your nodes, never a paid one.${now ? ` Now that is ${now} for most answers.` : ''}` : '';
}
$('set-advisor').addEventListener('change', advisorCost);
$('set-advisor-save').onclick = () => saveSettings({ advisor: $('set-advisor').value }, 'Advisor saved');
$('set-kvcache-save').onclick = () => saveSettings({ kv_cache: $('set-kvcache').value }, 'Chat caches saved');
$('set-idle-save').onclick = () => saveSettings({ idle_unload: $('set-idle').value.trim() }, 'Idle unload saved');
$('set-model-source-save').onclick = async () => {
  const v = $('set-model-source').value.trim();
  if (v && v !== (settings.model_source || '') && !await askConfirm('Download models from ' + v + '? Whatever it serves is put on your nodes, so use an address you trust.')) return;
  return saveSettings({ model_source: v }, v ? 'Models will be downloaded from ' + v : 'Models will be downloaded from Hugging Face');
};
$('set-keep-copies').onchange = (e) => saveSettings({ keep_model_copies: e.target.checked }, e.target.checked ? 'Controller copies kept' : 'Controller copies freed once a node has the model');
$('set-pooling-save').onclick = () => saveSettings({ pooling_enabled: $('set-pooling').checked }, $('set-pooling').checked ? 'Pooling enabled' : 'Pooling off; pools dissolved');
$('set-claude-save').onclick = async () => {
  const raw = $('set-mcap').value.trim(), cap = raw === '' ? 0 : Number(raw);
  if ($('set-mcap').validity.badInput || !Number.isFinite(cap) || cap < 0) return toast('The monthly cap is a number of dollars, for example 25. Leave it empty for no cap');
  const each = $('set-cap').valueAsNumber; // the controller takes no other amount (planningLocked)
  if (!(each > 0 && each <= 1000)) return toast('The cap per task is a number of dollars, more than 0 and at most 1000, for example 2');
  if (cap !== (settings.monthly_cap_usd || 0)) {
    try { await post('/api/spending/cap', { cap_usd: cap }); } catch (e) { toast(e.message); return; }
    settings.monthly_cap_usd = cap;
  }
  return saveSettings({ claude_model: $('set-model').value, default_cap_usd: each }, 'Claude model and caps saved');
};

// The key test (claude_settings.go): the typed key, or the saved one when the box is empty. Saving a key tests it too.
let claudeTestSeq = 0;
function claudeTestReady() { $('set-key-test').disabled = !$('set-key').value.trim() && !(settings && settings.has_anthropic_key); }
function claudeTestSay(html) {
  claudeTestSeq++; // an answer still on its way is about something else now
  setHTML('set-key-out', html || 'Test checks the key and asks the default model for one word, which costs far less than a cent.');
}
async function claudeTest() {
  claudeTestSay('Testing…');
  const seq = claudeTestSeq, b = $('set-key-test'); b.disabled = true;
  let r;
  try { r = await post('/api/claude/test', { key: $('set-key').value.trim(), model: $('set-model').value }); } catch (e) { r = { error: e.message }; }
  claudeTestReady();
  if (seq !== claudeTestSeq) return;
  claudeTestSay(r.reply ? `<span class="st-done">✓ The key works and ${esc(r.model)} answered.</span> ${r.models} model${r.models === 1 ? '' : 's'} available.`
    : `<b class="st-failed">${r.key ? 'The key is right, but ' + esc(r.model) + ' did not answer' : 'Not working'}</b> · ${esc(r.error || 'no reason given')}`);
}
$('set-key-test').onclick = claudeTest;
$('set-key').addEventListener('input', () => { claudeTestSay(''); claudeTestReady(); });
claudeTestSay('');

// What the picked model's line in the list cannot say: a price that is a guess, or a model that is going away.
function claudeModelNote() {
  const m = ((settings && settings.claude_models) || []).find((x) => x.id === $('set-model').value);
  $('set-model-note').textContent = !m ? '' : m.gone ? 'Anthropic no longer lists this model for your key. Pick another one.'
    : (m.retires ? (m.retires === 'soon' ? 'Anthropic is retiring this model. ' : `Anthropic retires this model on ${new Date(m.retires + 'T12:00:00').toLocaleDateString()}. `) : '')
    + (m.guess ? 'This model is newer than this version of Outpost, so its price is not known yet. Costs are counted at the highest known price of its kind, so a cap may stop work early but not late.' : '');
}
$('set-model').addEventListener('input', claudeModelNote); // also after Discard
$('set-save').onclick = () => saveSettings({ default_planner: $('set-planner').value, auto_order: autoOrderValue(), web_search: $('set-websearch').checked, chat_web_search: $('set-chatweb').checked, chat_cluster_tools: $('set-clustertools').checked, chat_skills: $('set-chatskills').checked, chat_search_with: $('set-chatsearchwith').value, web_allow_private: $('set-webprivate').checked }, 'Defaults saved');
// Cards made only of switches and dropdowns save themselves: no Save button to forget. Text boxes, keys and
// numbers keep their Save button, because half-typed text must not be sent.
function autosaveCard(btnId) {
  const btn = $(btnId), card = btn.closest('.card');
  btn.closest('.modal-foot').classList.add('hidden');
  card.dataset.autosave = '1';
  let t = null;
  card.addEventListener('change', () => {
    clearTimeout(t); autosaves.add(btnId);
    t = setTimeout(() => {
      quietSave = true; const sent = btn.onclick(); quietSave = false; // reads the switches now
      autosaves.delete(btnId);
      Promise.resolve(sent).then((ok) => { if (ok === true) Guard.settingsSaved(card); if (revWaits) revLoad(); }); // nothing left to lose here; and a read held back until this was saved
    }, 300);
  });
}
$('set-run-save').onclick = () => saveSettings({ agent_mode: $('set-agent').checked, auto_resume: $('set-autoresume').checked, best_of_n: $('set-bestofn').value }, 'Task settings saved');
$('pw-form').onsubmit = async (e) => {
  e.preventDefault();
  const err = $('pw-err'); err.classList.add('hidden');
  if ($('pw-new').value !== $('pw-new2').value) { err.textContent = 'The new passwords do not match.'; err.classList.remove('hidden'); return; }
  const go = $('pw-form').querySelector('[type=submit]'); go.disabled = true; // a second press would be told that the current password is wrong
  try {
    await post('/api/password', { current: $('pw-cur').value, new: $('pw-new').value });
    ['pw-cur', 'pw-new', 'pw-new2'].forEach((id) => { $(id).value = ''; });
    toast('Password changed. Other browsers were signed out.', 4000);
  } catch (x) { err.textContent = x.message; err.classList.remove('hidden'); } finally { go.disabled = false; }
};

$('cfg-export').onclick = () => { location.href = '/api/config/export'; };
$('cfg-import').onclick = () => $('cfg-file').click();
$('cfg-file').onchange = async () => {
  const f = $('cfg-file').files[0]; $('cfg-file').value = '';
  if (!f) return;
  try {
    const body = JSON.parse(await f.text());
    if (!await askConfirm('Replace the settings, saved tasks and node labels in this file on this controller? Keys and passwords stay as they are.')) return;
    const r = await post('/api/config/import', body);
    toast(`Imported ${r.settings} settings, ${r.templates} saved tasks, ${r.labels} node labels`);
    SaveBar.reset(); ownShown.clear(); Guard.settingsReset(); loadSettings(); refresh(); // the form must not save the old values back
  } catch (e) { toast(e.message); }
};

$('set-health-save').onclick = () => {
  const a = parseInt($('set-health-amber').value, 10), r = parseInt($('set-health-red').value, 10);
  if (!(a >= 1) || !(r > a)) return toast('Red must be more points than amber, and amber at least 1');
  return saveSettings({ health_amber: a, health_red: r }, 'Health colors saved');
};
$('set-health-default').onclick = async () => { if (await saveSettings({ health_amber: 5, health_red: 15 }, 'Health colors reset to 5 and 15')) SaveBar.saved($('set-health-default')); };

async function loadScorecard() {
  const r = await api('/api/scorecard').catch(() => null);
  const rows = (r && r.rows) || [];
  if (!rows.length) { setHTML('scorecard', '<span class="muted">No finished tasks counted yet.</span>'); return; }
  setHTML('scorecard', `<div class="table-wrap"><table><thead><tr><th>Model</th><th>Language</th><th>Subtasks</th><th>Clean</th><th>Retries</th><th>Reviewer changed</th></tr></thead><tbody>${rows.map((x) =>
    `<tr><td>${esc(x.model)}</td><td>${esc(x.language || '—')}</td><td>${x.subtasks}</td><td>${Math.round(100 * x.clean / x.subtasks)}%</td><td>${x.retries}</td><td>${x.review_fixed}</td></tr>`).join('')}</tbody></table></div>`);
}

// ---------- Settings → Security and tokens → Connect a tool: snippets for the OpenAI, Anthropic and Ollama APIs ----------
let connectTab = 'openai';
function connectRender() {
  const o = esc(location.origin), box = (t) => `<div class="codebox"><span>${t}</span><button data-copy-text="${t.replace(/"/g, '&quot;')}">Copy</button></div>`;
  const tabs = {
    openai: `<p class="hint">For Continue, aider, Open WebUI, Hermes, OpenClaw and most editors and agents.</p>
      <label>Base URL</label>${box(`${o}/v1`)}<label>API key</label><p class="hint">A token from above. Model: <code>auto</code>, or a name from <code>/v1/models</code>.</p>`,
    anthropic: `<p class="hint">For tools that only speak Claude's API, including Claude Code. Any <code>claude-…</code> model name means <code>auto</code>. Text, images, tool use and streaming are passed to the local model; thinking text is left out.</p>
      <label>Base URL</label>${box(`${o}/anthropic`)}
      <label>Claude Code (one line in a terminal)</label>${box(`ANTHROPIC_BASE_URL=${o}/anthropic ANTHROPIC_AUTH_TOKEN=your-token ANTHROPIC_MODEL=auto claude`)}
      <p class="hint">The certificate is self-signed unless you replaced it, so Node-based tools need <code>NODE_EXTRA_CA_CERTS=/path/to/outpost.crt</code> (download it from the browser's certificate viewer) or your own certificate. Claude Code sends long prompts and many tools: use the biggest model you have.</p>`,
    ollama: `<p class="hint">For apps that only know Ollama. They must be able to send an <code>Authorization: Bearer</code> header with the token. Pulling and deleting models is refused: use the Models page.</p>
      <label>Ollama URL</label>${box(`${o}/ollama`)}<p class="hint">Answers <code>/api/chat</code>, <code>/api/generate</code>, <code>/api/tags</code>, <code>/api/show</code> and <code>/api/version</code>.</p>`,
    mcp: `<p class="hint">Outpost as an MCP server: Claude Code, Claude Desktop and other MCP clients can start tasks on the cluster, answer their questions, check progress, read the files and ask a local model. Use a token with <b>MCP only</b> selected.</p>
      <label>Claude Code (one line in a terminal)</label>${box(`claude mcp add --transport http outpost ${o}/mcp --header "Authorization: Bearer your-token"`)}
      <label>Claude Desktop and others (MCP config file)</label>${box(`{"mcpServers":{"outpost":{"type":"http","url":"${o}/mcp","headers":{"Authorization":"Bearer your-token"}}}}`)}
      <p class="hint">Tools: <code>start_task</code>, <code>task_status</code>, <code>answer_task</code>, <code>approve_plan</code>, <code>get_files</code>, <code>list_tasks</code>, <code>ask_local_model</code>, <code>cluster_status</code>. The certificate must be trusted (<code>NODE_EXTRA_CA_CERTS</code>, or your own certificate).</p>
      <label class="toggle" data-admin><input type="checkbox" id="ct-mcp-paid" ${settings && settings.mcp_allow_paid ? 'checked' : ''}> Let MCP start tasks with Claude or OpenRouter planners (off: local planners only)</label>
      <label class="toggle" data-admin><input type="checkbox" id="ct-mcp-approve" ${settings && settings.mcp_allow_approve ? 'checked' : ''}> Let MCP approve plans (off: you approve each plan here)</label>`,
  };
  document.querySelectorAll('#ct-tabs [data-ct]').forEach((b) => { b.classList.toggle('on', b.dataset.ct === connectTab); b.setAttribute('aria-selected', String(b.dataset.ct === connectTab)); });
  setHTML('ct-body', tabs[connectTab] || '');
  if (settings) { ownFill('sec-proxies', settings.trusted_proxies || ''); ownFill('ct-cors', (settings.api_cors_origins || []).join('\n')); }
}
$('ct-tabs').addEventListener('click', (e) => { const b = e.target.closest('[data-ct]'); if (b) { connectTab = b.dataset.ct; connectRender(); } });
$('ct-body').addEventListener('change', (e) => {
  if (e.target.id === 'ct-mcp-paid') saveSettings({ mcp_allow_paid: e.target.checked }, e.target.checked ? 'MCP may use paid planners' : 'MCP uses local planners only');
  if (e.target.id === 'ct-mcp-approve') saveSettings({ mcp_allow_approve: e.target.checked }, e.target.checked ? 'MCP may approve plans' : 'You approve MCP plans');
});
$('ct-body').addEventListener('click', async (e) => { const b = e.target.closest('[data-copy-text]'); if (b) { await copyText(b.dataset.copyText); toast('Copied'); } });
$('sec-proxies-save').onclick = () => ownSaving(['sec-proxies'], saveSettings({ trusted_proxies: $('sec-proxies').value }, 'Proxies saved'));
$('ct-cors-save').onclick = () => ownSaving(['ct-cors'], saveSettings({ api_cors_origins: $('ct-cors').value.split(/\s+/).filter(Boolean) }, 'Origins saved'));

// Name and colour (admin): one Save; applied to this tab at once, other tabs pick it up on their next load.
// The picked color is in a hidden field, so the save bar follows it like any other.
function brandPaint() { document.querySelectorAll('#brand-swatches .brand-swatch').forEach((b) => b.setAttribute('aria-pressed', String(b.dataset.accent === $('brand-accent').value))); }
$('brand-accent').addEventListener('input', brandPaint); // also after Discard
function brandRender() {
  if (!settings || settings.limited) return;
  if (document.activeElement !== $('brand-name')) $('brand-name').value = settings.instance_name || '';
  const accent = $('brand-accent').value = settings.instance_accent || '';
  const names = { '': 'blue', teal: 'teal', green: 'green', purple: 'purple', orange: 'orange', rose: 'rose' };
  $('brand-sum').textContent = '· ' + (settings.instance_name || settings.instance_accent ? (settings.instance_name || 'Outpost') + ', ' + names[accent] : 'default: Outpost, blue');
}
$('brand-swatches').addEventListener('click', (e) => {
  const b = e.target.closest('.brand-swatch'); if (!b) return;
  const el = $('brand-accent'); SaveBar.touch(el);
  el.value = b.dataset.accent; el.dispatchEvent(new Event('input', { bubbles: true }));
});
$('brand-save').onclick = async () => {
  const ok = await saveSettings({ instance_name: $('brand-name').value, instance_accent: $('brand-accent').value }, 'Name and color saved');
  if (settings) applyBrand({ name: settings.instance_name, accent: settings.instance_accent });
  return ok;
};
$('brand-reset').onclick = async () => {
  if (await saveSettings({ instance_name: '', instance_accent: '' }, 'Name and color reset')) SaveBar.saved($('brand-reset'));
  if (settings) applyBrand({ name: settings.instance_name, accent: settings.instance_accent });
};

$('set-chat-save').onclick = () => $('set-save').onclick(); // the Chat card's switches travel with the planner defaults
['set-save', 'set-chat-save', 'set-run-save', 'set-autofree-save', 'set-advisor-save'].forEach(autosaveCard);

// uaShort turns a browser's user-agent string into "Firefox on Windows"; the full string stays in the tooltip.
function uaShort(ua) {
  ua = ua || '';
  if (!ua) return 'unknown browser';
  const b = /Edg\//.test(ua) ? 'Edge' : /OPR\//.test(ua) ? 'Opera' : /Firefox\//.test(ua) ? 'Firefox' : /Chrome\//.test(ua) ? 'Chrome' : /Safari\//.test(ua) ? 'Safari'
    : /^curl\//.test(ua) ? 'curl' : /^outpost/i.test(ua) ? 'Outpost command line' : '';
  const o = /iPhone|iPad/.test(ua) ? 'iOS' : /Android/.test(ua) ? 'Android' : /Windows/.test(ua) ? 'Windows' : /Mac OS X|Macintosh/.test(ua) ? 'macOS' : /Linux|X11/.test(ua) ? 'Linux' : '';
  if (!b) return ua.length > 40 ? ua.slice(0, 40) + '…' : ua;
  return o ? `${b} on ${o}` : b;
}

// ---------- one save bar for Settings ----------
// Cards no longer carry their own Save buttons: changing a field marks its card, and a bar at the bottom of the
// page saves every changed card at once (or puts the old values back). Each card's original Save button still does
// the work; it is hidden (class sb-btn) and clicked from here, so every save keeps its own checks and messages.
// Cards that save as soon as a box is ticked have no Save button and never show up in the bar.
const SaveBar = (() => {
  const root = () => document.querySelector('section[data-page="settings"]');
  const orig = new Map(); // field -> value when first touched
  const val = (el) => (el.type === 'checkbox' || el.type === 'radio' ? el.checked : el.value);
  const saveBtn = (card) => card && [...card.querySelectorAll('button.primary')].find((b) => /-save$/.test(b.id) && /^Save/.test(b.textContent.trim()) && !b.closest('.modal'));
  const ownSave = (el, c) => { const r = el.closest('.btns'); return !!(r && c.contains(r) && [...r.querySelectorAll('button[id$="-save"]')].some((b) => b !== saveBtn(c))); }; // a key box with its own Save beside it
  const cardOf = (el) => { const c = el.closest('.card'); return c && c.closest('.set-sec') && !c.dataset.autosave && saveBtn(c) && !ownSave(el, c) ? c : null; }; // autosave cards (autosaveCard) need no bar
  let bar = null;
  function mark() {
    const r = root(); if (!r) return;
    r.querySelectorAll('button.primary[id$="-save"]').forEach((b) => { if (saveBtn(b.closest('.card')) === b && b.closest('.set-sec')) b.classList.add('sb-btn'); });
  }
  function dirtyCards() {
    const out = new Map(); // card -> labels changed
    for (const [el, o] of orig) {
      if (!el.isConnected) { orig.delete(el); continue; }
      if (val(el) === o) continue;
      const c = cardOf(el); if (!c) continue;
      const sec = c.closest('.set-sec'), t = sec && sec.querySelector('.set-sec-title');
      if (!out.has(c)) out.set(c, t ? t.textContent.trim() : '');
    }
    return out;
  }
  function draw() {
    if (!bar) {
      const m = document.querySelector('section[data-page="settings"] .set-main'); if (!m) return;
      bar = document.createElement('div'); bar.className = 'sb-bar hidden'; bar.setAttribute('role', 'status');
      bar.innerHTML = '<span class="sb-what"></span><span class="spacer"></span><button type="button" data-sb="drop">Discard</button><button type="button" class="primary" data-sb="save">Save</button>';
      m.appendChild(bar);
      bar.addEventListener('click', (e) => { const b = e.target.closest('[data-sb]'); if (b) (b.dataset.sb === 'save' ? save() : drop()); });
    }
    const d = dirtyCards(), secs = [...new Set(d.values())].filter(Boolean);
    bar.classList.toggle('hidden', !d.size);
    bar.querySelector('.sb-what').textContent = d.size ? `${d.size} unsaved change${d.size === 1 ? '' : 's'}${secs.length ? ' in ' + secs.join(', ') : ''}` : '';
  }
  let saving = false;
  async function save() {
    if (saving) return;
    saving = true; settingsSeq++; bar.querySelector('[data-sb=save]').disabled = true;
    // One card at a time, so a confirm dialog (a new update source, say) never stacks on another. quietSave stops
    // saveSettings reloading the form, which would put server values over the cards not saved yet.
    // A card's Save returns true when it went through. A card that was refused, or whose question was answered
    // with no, stays in the bar with what was typed, and its message is shown last so the next card's does not hide it.
    let left = 0, why = '';
    try {
      for (const c of dirtyCards().keys()) {
        const b = saveBtn(c), said = toastSeq, sent = new Map([...orig.keys()].map((el) => [el, val(el)]));
        let ok = false;
        quietSave = true;
        try { ok = await b.onclick(); } catch (e) { toast(e.message); }
        if (ok !== true) { left++; if (toastSeq !== said) why = $('toast').textContent; continue; }
        let more = false; // typed while it was being saved: still to be saved. A key box is emptied by its save.
        for (const [el, o] of [...orig]) {
          if (!c.contains(el)) continue;
          const was = sent.has(el) ? sent.get(el) : o;
          if (val(el) === was || (el.type === 'password' && !el.value)) orig.delete(el); else { orig.set(el, was); more = true; }
        }
        if (more) left++; else Guard.settingsSaved(c);
      }
    } finally {
      quietSave = false; saving = false; bar.querySelector('[data-sb=save]').disabled = false;
      if (!left) Guard.settingsReset();
      if (why) toast(why, 6000);
      draw();
      if (page === 'settings') loadSettings();
    }
  }
  function drop() {
    for (const [el, o] of orig) { if (el.type === 'checkbox' || el.type === 'radio') el.checked = o; else el.value = o; el.dispatchEvent(new Event('input', { bubbles: true })); }
    orig.clear(); Guard.settingsReset(); draw();
  }
  const note = (el) => {
    const r = root();
    if (!r || !r.contains(el) || !el.matches('input, textarea, select') || el.type === 'file' || el.id === 'set-q' || el.onchange || !cardOf(el)) return; // a field with its own onchange saves itself
    if (!orig.has(el)) orig.set(el, el.type === 'checkbox' ? !el.checked : val(el));
  };
  document.addEventListener('focusin', (e) => { const el = e.target; const r = root(); if (r && r.contains(el) && el.matches('input:not([type=checkbox]):not([type=radio]), textarea, select') && !el.onchange && el.type !== 'file' && cardOf(el) && !orig.has(el)) orig.set(el, val(el)); }, true);
  document.addEventListener('change', (e) => { if (e.isTrusted && (e.target.type === 'checkbox' || e.target.type === 'radio')) note(e.target); draw(); }, true);
  document.addEventListener('input', () => { if (page === 'settings') draw(); }, true);
  // A card's own Save (Enter in a field, or a handler) saved it: forget its fields.
  document.addEventListener('click', (e) => { const b = e.target.closest('button.sb-btn'); if (b) { const c = b.closest('.card'); for (const el of [...orig.keys()]) if (c.contains(el)) orig.delete(el); setTimeout(draw, 0); } }, true);
  // loadSettings puts the saved values in every field; a field changed but not saved yet keeps its new value. unsaved()
  // notes those and shows their saved values again, the caller fills in the fields it has read (at once, without
  // waiting for anything), and what they hold when putBack() is called is what is saved now: Discard goes back to that.
  const set = (el, v) => { if (val(el) === v) return; if (el.type === 'checkbox' || el.type === 'radio') el.checked = v; else el.value = v; };
  function unsaved() {
    const keep = [...orig].filter(([el, o]) => el.isConnected && val(el) !== o).map(([el]) => [el, val(el)]);
    for (const [el] of keep) if (el !== document.activeElement) set(el, orig.get(el)); // writing in a box being typed in moves its cursor
    return keep;
  }
  function putBack(keep) {
    const typing = keep.find(([el, v]) => el === document.activeElement && val(el) === v); // not filled in: its saved value is not known here
    for (const el of orig.keys()) if (!typing || el !== typing[0]) orig.set(el, val(el));
    for (const [el, v] of keep) set(el, v);
    draw();
  }
  // saved: another button (at) of the card has just saved it all.
  function saved(at) { const c = at.closest('.card'); for (const el of orig.keys()) if (c.contains(el)) orig.set(el, val(el)); Guard.settingsSaved(c); draw(); }
  // touch remembers a field's value before code (not a person) changes it, so the bar can offer to save or discard it.
  const touch = (el) => { if (cardOf(el) && !el.onchange && !orig.has(el)) orig.set(el, val(el)); };
  return { mark, draw, drop, unsaved, putBack, saved, touch, saving: () => saving, reset: () => { orig.clear(); draw(); } };
})();
SaveBar.mark();

// ---------- settings changed from their default ----------
// A quiet "Changed" with a Reset button beside each cluster setting that differs from what a fresh install has
// (the defaults come from the controller: settingsDefaults in controller_settings.go), and a dot on the sidebar
// link of each section holding one. Reset puts the default in the field and lets the field save the way it
// always does: a switch that saves itself saves at once, a field in a card with a Save button joins the save bar.
const SET_DEFAULT_FIELDS = {
  default_planner: 'set-planner', advisor: 'set-advisor', claude_model: 'set-model', default_cap_usd: 'set-cap',
  web_search: 'set-websearch', chat_web_search: 'set-chatweb', chat_cluster_tools: 'set-clustertools', chat_skills: 'set-chatskills',
  chat_search_with: 'set-chatsearchwith', web_allow_private: 'set-webprivate',
  auto_resume: 'set-autoresume', best_of_n: 'set-bestofn', agent_mode: 'set-agent',
  local_only: 'set-localonly', own_net: 'set-ownnet', wake_for_work: 'set-wake', local_node: 'set-localnode',
  auto_free: 'set-autofree', pooling_enabled: 'set-pooling', keep_model_copies: 'set-keep-copies', model_source: 'set-model-source',
  github_updates: 'set-ghupd', github_auto_install: 'set-ghauto',
  sandbox: 'set-sandbox', health_amber: 'set-health-amber', health_red: 'set-health-red',
  llama_build: 'set-llbuild', llama_repo: 'set-llrepo', kv_cache: 'set-kvcache', idle_unload: 'set-idle',
  memory_on: 'set-mem-on', memory_suggest: 'set-mem-suggest', keep_calls: 'set-calls',
};
const setSeg = (el) => el.matches('.nset-seg'); // a group of buttons (Phoning home), not a form field
function setFieldValue(el) {
  if (setSeg(el)) { const b = el.querySelector('button.on'); return b ? b.dataset.v : ''; }
  return el.type === 'checkbox' ? el.checked : el.value.trim();
}
function setDefaultText(el, d) {
  if (el.type === 'checkbox') return d ? 'on' : 'off';
  if (setSeg(el)) { const b = el.querySelector(`button[data-v="${CSS.escape(String(d))}"]`); return b ? b.textContent.trim() : String(d); }
  if (el.tagName === 'SELECT') { const o = [...el.options].find((x) => x.value === String(d)); return o ? o.textContent.trim() : String(d); }
  return d === '' ? (el.placeholder ? 'empty, meaning ' + el.placeholder : 'empty') : String(d);
}
// Where the marker goes: the field's own label, or right after the field when it has none.
function setMarkSpot(el) {
  if (el.type === 'checkbox') return el.closest('label');
  return document.querySelector(`label[for="${el.id}"]`);
}
function markDefaults() {
  const defs = settings && !settings.limited && settings.defaults;
  document.querySelectorAll('.set-chg').forEach((m) => m.remove());
  document.querySelectorAll('#set-nav a.chg').forEach((a) => a.classList.remove('chg'));
  if (!defs) return;
  for (const [key, id] of Object.entries(SET_DEFAULT_FIELDS)) {
    const el = $(id);
    if (!el || !(key in defs) || el.disabled) continue;
    const d = defs[key], v = setFieldValue(el);
    if (typeof d === 'boolean' ? v === d : String(v) === String(d)) continue;
    const m = document.createElement('span');
    m.className = 'set-chg'; m.dataset.chgKey = key;
    m.innerHTML = `<span class="set-chg-dot" aria-hidden="true"></span><span aria-hidden="true" title="${esc('Default: ' + setDefaultText(el, d))}">Changed</span> <button type="button" class="link-btn" data-set-reset="${key}" aria-label="${esc('Reset to the default: ' + setDefaultText(el, d))}">Reset</button>`;
    const spot = setMarkSpot(el);
    if (spot) spot.appendChild(m); else el.after(m);
    const sec = el.closest('section.set-sec');
    if (sec) { const a = document.querySelector(`#set-nav a[href="#${sec.id}"]`); if (a) a.classList.add('chg'); }
  }
}
function resetToDefault(key) {
  const el = $(SET_DEFAULT_FIELDS[key]), d = settings && settings.defaults && settings.defaults[key];
  if (!el || d === undefined) return;
  if (setSeg(el)) { const b = el.querySelector(`button[data-v="${CSS.escape(String(d))}"]`); if (b) b.click(); return; }
  SaveBar.touch(el);
  if (el.type === 'checkbox') el.checked = d; else el.value = String(d);
  el.dispatchEvent(new Event('input', { bubbles: true }));
  el.dispatchEvent(new Event('change', { bubbles: true }));
  markDefaults();
}
document.addEventListener('click', (e) => {
  const m = e.target.closest && e.target.closest('.set-chg'); if (!m) return;
  e.preventDefault(); e.stopPropagation(); // the marker sits inside a label: a click on it must not toggle (and save) its box
  const b = e.target.closest('[data-set-reset]');
  if (b) resetToDefault(b.dataset.setReset);
}, true);
['input', 'change'].forEach((t) => document.addEventListener(t, (e) => { if (typeof page !== 'undefined' && page === 'settings' && e.target.closest && e.target.closest('section.set-sec')) markDefaults(); }));

// Model folders on the network (model_share.go): folders the controller's OS has mounted, read for models.
let shareWatch = 0, shareList = [];
function renderShares(list) {
  // A folder that is not found yet (a share being mounted) or being read is looked at again every 10 s
  // while this card is on screen; the controller rescans it by itself within seconds of it appearing.
  clearTimeout(shareWatch); shareList = list;
  const look = () => { shareWatch = setTimeout(() => { if ($('set-shares').offsetParent) loadShares(); else look(); }, 10000); }; // out of sight now, and back later
  if (list.some((s) => s.state === 'missing' || s.state === 'checking')) look();
  const stateText = (s) => s.state === 'ok' ? `<span class="st-ready">Reachable</span> <span class="muted">· ${s.models} model${s.models === 1 ? '' : 's'}${s.free ? ' · ' + bytes(s.free) + ' free' : ''}${s.truncated ? ' · too many files: only part was searched' : ''}</span>`
    : s.state === 'checking' ? '<span class="muted">Checking…</span>'
    : `<span class="st-failed">${s.state === 'missing' ? 'Not found' : s.state === 'slow' ? 'Not responding' : 'Cannot read'}</span> <span class="muted">· ${esc(s.error || '')}${s.offline_models ? ` · ${s.offline_models} library model${s.offline_models === 1 ? '' : 's'} offline` : ''}</span>`;
  setHTML('set-shares', !list.length ? '<p class="muted">No folders yet.</p>' : `<div class="table-wrap"><table><thead><tr><th>Name</th><th>Folder on the controller</th><th>State</th><th><span class="sr-only">Actions</span></th></tr></thead><tbody>${list.map((s) => `<tr>
    <td><b>${esc(s.name)}</b></td><td class="mono">${esc(s.path)}</td><td>${stateText(s)}</td>
    <td class="r"><div class="btns u24">
      <label class="check" title="Every model that appears in this folder joins the library by itself (its files are checked first, one model at a time)"><input type="checkbox" data-share-auto="${esc(s.id)}" ${s.auto_add ? 'checked' : ''}> Add new models</label>
      <label class="check" title="Models you store on the controller are downloaded into this folder instead of the controller's disk. One folder at most."><input type="checkbox" data-share-dl="${esc(s.id)}" ${s.downloads ? 'checked' : ''}> Download here</label>
      <button class="small danger" data-share-del="${esc(s.id)}">Remove</button></div></td></tr>`).join('')}</tbody></table></div>`);
}
let shareOS = '', shareMountBase = '/mnt/outpost', shareExe = '', shareExeUpdate = null;
async function loadShares() {
  try {
    const r = await api('/api/model-shares');
    shareOS = r.os || ''; shareMountBase = r.mount_base || shareMountBase; shareExe = r.exe || ''; shareExeUpdate = r.exe_update || null;
    renderShares(r.shares || []);
    const win = shareOS === 'windows';
    $('set-mount-form').classList.toggle('hidden', win);
    $('set-mount-hint').textContent = win ? 'On Windows nothing needs mounting: add the share above as \\\\server\\share (the Outpost service must be allowed to read it; see how).' : $('set-mount-hint').textContent;
  } catch (e) { /* not an admin, or offline: the card stays as it was */ }
}
// Mount a share: the command for `outpost share mount` (share_mount.go), run with sudo on the controller.
// It names the installed program (/usr/local/bin/outpost), never the copy the service updates in its data folder:
// the service can write there, and this command runs as root. Updates from the web UI do not replace the installed
// program, so when it is older than the controller (u, from admin_exe.go) a command that updates it comes first.
function exeUpdateText(u) {
  const why = u.have ? `The installed program (${u.path}) is ${u.have}, older than this controller (${u.want}): updates here do not replace it.` : `This machine has no working Outpost program at ${u.path}.`;
  return `${why} ${u.fetches ? `Paste this first. It downloads version ${u.want}, checks it and installs it; the controller keeps running.` + (u.want.includes('-') ? ' If it answers 404, that build is no longer on GitHub: update the controller, then open this page again.' : '') : `Put the file ${u.file} of ${u.want} in your home folder on that machine, from where you get your updates, then paste this first.`}`;
}
const shq = (s) => "'" + String(s).replace(/'/g, "'\\''") + "'";
function mountName(target) {
  const last = target.replace(/[\\/]+$/, '').split(/[\\/:]/).pop() || 'share';
  return last.toLowerCase().replace(/[^a-z0-9._-]+/g, '-').replace(/^[-.]+|[-.]+$/g, '').slice(0, 40) || 'share';
}
$('set-mount-kind').onchange = () => {
  const smb = $('set-mount-kind').value === 'smb';
  $('set-mount-user').classList.toggle('hidden', !smb);
  $('set-mount-target').placeholder = smb ? '//192.0.2.20/models' : '192.0.2.20:/volume1/models';
};
$('set-mount-go').onclick = async () => {
  const kind = $('set-mount-kind').value, user = $('set-mount-user').value.trim();
  let target = $('set-mount-target').value.trim();
  if (kind === 'nfs' && !/^[^:\s]+:\//.test(target)) return toast('Give the NFS share as server:/path, for example 192.0.2.20:/volume1/models');
  if (kind === 'smb') { target = target.replace(/\\/g, '/'); if (!target.startsWith('//')) target = '//' + target.replace(/^\/+/, ''); if (!/^\/\/[^/]+\/./.test(target)) return toast('Give the SMB share as //server/share'); if (!user) return toast('Enter the SMB user name'); }
  const name = mountName($('set-mount-name').value.trim() || target.slice(target.indexOf('/', kind === 'smb' ? 2 : 0)));
  const exe = shareExe ? shq(shareExe) : 'outpost';
  const cmd = `sudo ${exe} share mount ${kind} ${shq(target)}${kind === 'smb' ? ' --user ' + shq(user) : ''} --name ${shq(name)}`;
  const mp = shareMountBase + '/' + name;
  // The folder is there from an earlier press, and nothing is mounted on it yet: the command is only shown again, corrected.
  const there = shareList.find((s) => s.path === mp), empty = there && (there.state === 'missing' || (there.state === 'ok' && !there.models));
  if (!empty && !await shareCall('/api/model-shares', 'POST', { path: mp, name }, 'Folder added; it turns reachable once the command has run')) return;
  const u = shareExeUpdate;
  setHTML('set-mount-out', `${u ? `<p class="hint">${esc(exeUpdateText(u))}</p>
    <div class="btns"><code class="mono" id="set-mount-update">${esc(u.cmd)}</code><button class="small" id="set-mount-update-copy">Copy</button></div>` : ''}<p class="hint">${u ? 'Then run' : 'Run'} this on the controller's machine (it asks for ${kind === 'smb' ? 'the SMB password and ' : ''}your sudo password), then click <b>Rescan now</b>:</p>
    <div class="btns"><code class="mono" id="set-mount-cmd">${esc(cmd)}</code><button class="small" id="set-mount-copy">Copy</button></div>
    <p class="hint">To undo: <code>${esc(`sudo ${exe} share unmount ${shq(name)}`)}</code>, then Remove the folder above.</p>`);
  Guard.settingsSaved($('set-share-mount')); // nothing in it waits to be saved
  const copy = (id, text) => { if ($(id)) $(id).onclick = () => { navigator.clipboard.writeText(text).then(() => toast('Copied'), () => toast('Select the command and copy it')); }; };
  copy('set-mount-copy', cmd); if (u) copy('set-mount-update-copy', u.cmd);
};
async function shareCall(path, method, body, msg) {
  try { renderShares((await api(path, { method, body: body ? JSON.stringify(body) : undefined })).shares || []); if (msg) toast(msg); return true; } catch (e) {
    toast(e.message);
    $('set-shares')._h = undefined; // draw the table again even if unchanged, so a refused tick is undone on screen
    loadShares();
    return false;
  }
}
$('set-share-add').onclick = async () => {
  const path = $('set-share-path').value.trim();
  if (!path) return toast('Enter the folder\'s path on the controller');
  if (!await shareCall('/api/model-shares', 'POST', { path, name: $('set-share-name').value.trim() }, 'Folder added; reading it now')) return;
  $('set-share-path').value = ''; $('set-share-name').value = '';
  setTimeout(loadShares, 3000);
};
$('set-share-rescan').onclick = () => shareCall('/api/model-shares/rescan', 'POST', null, 'Folders read again');
$('set-shares').addEventListener('change', (e) => {
  const t = e.target;
  if (t.dataset.shareAuto) shareCall('/api/model-shares/' + encodeURIComponent(t.dataset.shareAuto), 'POST', { auto_add: t.checked }, t.checked ? 'New models in this folder will be added to the library' : 'New models in this folder will wait under Found on a disk');
  if (t.dataset.shareDl) shareCall('/api/model-shares/' + encodeURIComponent(t.dataset.shareDl), 'POST', { downloads: t.checked }, t.checked ? 'Models stored on the controller will be downloaded into this folder' : 'Models stored on the controller will be downloaded to the controller again');
});
$('set-shares').addEventListener('click', async (e) => {
  const id = e.target.dataset && e.target.dataset.shareDel;
  if (!id) return;
  if (!await askConfirm('Remove this folder from Outpost? Nothing in it is deleted. Library models kept in it stay listed but cannot be sent to nodes until you add the folder again.')) return;
  shareCall('/api/model-shares?id=' + encodeURIComponent(id), 'DELETE', null, 'Folder removed');
});

// Storage and backup → the network model folders, which live with the other model settings.
$('st-shares-link').onclick = (e) => {
  e.preventDefault();
  const a = document.querySelector('#set-nav a[data-sec="model"]'); if (a) a.click();
  setTimeout(() => $('set-shares-head').scrollIntoView({ block: 'start' }), 100);
};

// Background skills (skills_background.go): admins view, edit, reset or turn off each one for everyone.
let bgSkills = [], bgEditing = null;
async function loadBgSkills() {
  try { bgSkills = (await api('/api/background-skills')).skills || []; } catch (e) { return; }
  const on = bgSkills.filter((s) => s.on).length;
  $('bgs-count').textContent = `${on} of ${bgSkills.length} on`;
  setHTML('bgs-list', bgSkills.map((s) => `<div class="mem-row${s.on ? '' : ' bgs-off'}"><div class="mem-t"><div><b>${esc(s.title)}</b> ${s.edited ? pill('edited', 'Edited') : ''}${s.on ? '' : pill('off', 'Off')}</div>
    <div class="muted">Loads: ${esc(s.when)}${s.by ? ' · changed by ' + esc(s.by) + ' ' + ago(s.updated) : ''}</div></div>
    <div class="mem-acts"><label class="check"><input type="checkbox" data-bgs-on="${esc(s.name)}" ${s.on ? 'checked' : ''} aria-label="Use ${esc(s.title)}"> On</label>
    <button class="small" data-bgs-edit="${esc(s.name)}">Edit…</button><button class="small" data-bgs-reset="${esc(s.name)}" ${s.edited ? '' : 'disabled title="Already the default text"'}>Reset…</button></div></div>`).join(''));
}
async function bgSave(name, body, msg) {
  try { await post('/api/background-skills/' + encodeURIComponent(name), body); toast(msg); loadBgSkills(); return true; }
  catch (e) { toast('Save failed: ' + e.message); $('bgs-list')._h = null; loadBgSkills(); return false; } // drawn again even if unchanged, so a refused tick is undone
}
function bgChars() { const n = $('bgs-text').value.length, s = bgSkills.find((x) => x.name === bgEditing), mx = (s && s.max) || 6000; $('bgs-chars').textContent = `${n.toLocaleString()} of ${mx.toLocaleString()} characters · about ${Math.round(n / 4).toLocaleString()} tokens when it loads`; }
$('bgs-text').addEventListener('input', bgChars);
$('bgs-list').addEventListener('change', (e) => {
  const t = e.target.closest('[data-bgs-on]'); if (!t) return;
  const s = bgSkills.find((x) => x.name === t.dataset.bgsOn);
  bgSave(t.dataset.bgsOn, { on: t.checked }, `${s ? s.title : 'Skill'} turned ${t.checked ? 'on' : 'off'}`);
});
$('bgs-list').addEventListener('click', async (e) => {
  const ed = e.target.closest('[data-bgs-edit]'), rs = e.target.closest('[data-bgs-reset]');
  if (ed) {
    const s = bgSkills.find((x) => x.name === ed.dataset.bgsEdit); if (!s) return;
    bgEditing = s.name;
    $('bgs-title').textContent = s.title;
    $('bgs-when').textContent = 'Loads: ' + s.when + '. Write it as instructions to the model; plain text or Markdown.';
    $('bgs-text').maxLength = s.max || 6000; $('bgs-text').value = s.text; $('bgs-default').textContent = s.default; bgChars();
    openModal('modal-bgs'); $('bgs-text').focus();
  }
  if (rs) {
    const s = bgSkills.find((x) => x.name === rs.dataset.bgsReset); if (!s) return;
    if (await askConfirm(`Reset ${s.title} to the default text? The edited text is lost; the on/off switch stays.`)) bgSave(s.name, { reset: true }, `${s.title} reset`);
  }
});
$('bgs-save').onclick = async () => {
  const text = $('bgs-text').value.trim();
  if (!text) { toast('The text is empty: use Reset for the default, or turn the skill off'); return; }
  const name = bgEditing, s = bgSkills.find((x) => x.name === name);
  if (await bgSave(name, { text }, `${s ? s.title : 'Skill'} saved`) && bgEditing === name && $('bgs-text').value.trim() === text) closeModal('modal-bgs'); // unless another one is open by now, or more was typed
};

// ---------- Settings → Chat → Keep exact prompts (callcapture.go) ----------
// Off by default. Turning it on asks first, because it keeps other people's chat text where admins can read it.
$('set-calls-save').onclick = async () => {
  const n = parseInt($('set-calls').value, 10) || 0;
  if (n && !(settings.keep_calls > 0) && !await askConfirm(`Keep the exact text of the last ${n} model calls? Admins can read them, including other people's chats, for 24 hours. Every such answer shows Exact prompt kept.`)) return;
  return saveSettings({ keep_calls: n }, n ? `Keeping the last ${n} calls` : 'Exact prompts no longer kept; kept ones removed');
};
async function loadCalls() {
  const box = $('set-calls-list');
  if (!settings || !(settings.keep_calls > 0)) { setHTML(box, ''); $('set-calls-count').textContent = ''; return; }
  let r; try { r = await api('/api/calls'); } catch (e) { return; }
  $('set-calls-count').textContent = `${r.calls.length} kept`;
  setHTML('set-calls-list', r.calls.length ? `<div class="table-wrap"><table><thead><tr><th>When</th><th>For</th><th>Node</th><th>Model</th><th><span class="sr-only">Actions</span></th></tr></thead><tbody>${r.calls.slice(0, 50).map((x) =>
    `<tr><td>${ago(x.at)}</td><td>${esc(x.label)}${x.error ? ' ' + pill('failed', 'failed') : ''}</td><td>${esc(x.node)}</td><td>${esc(x.model || '—')}</td><td><button type="button" class="small" data-calls="${esc(x.id)}">View</button></td></tr>`).join('')}</tbody></table></div>` : '<p class="muted">No calls kept yet. The next model call is kept.</p>');
}
// The viewer: the messages as the model got them (system, user, assistant, tool), the tools offered, the parameters, then the reply.
let callsSeq = 0; // the newest one opened: an earlier one may answer later
async function openCalls(ids) {
  ids = ids.filter(Boolean);
  const seq = ++callsSeq;
  setHTML('call-body', '<p class="muted">Loading…</p>'); $('call-sub').textContent = '';
  $('call-title').textContent = ids.length > 1 ? `Exact prompts (${ids.length} calls)` : 'Exact prompt';
  openModal('modal-call');
  const got = await Promise.all(ids.map((id) => api('/api/calls/' + encodeURIComponent(id)).catch((e) => ({ id, missing: e.message }))));
  if (seq !== callsSeq) return;
  const block = (title, text) => `<details class="u6"${text.length < 4000 ? ' open' : ''}><summary><b>${esc(title)}</b> <span class="muted">· ${text.length.toLocaleString()} characters</span></summary><pre class="out">${esc(text)}</pre></details>`;
  const one = (c, i) => {
    if (c.missing) return `<p class="muted">${ids.length > 1 ? `Call ${i + 1}: ` : ''}${esc(c.missing)}</p>`;
    const req = typeof c.request === 'string' ? { cut: c.request } : c.request || {};
    const head = `<div class="section-head"><h2>${ids.length > 1 ? `Call ${i + 1} · ` : ''}${esc(c.label)}</h2><span class="sub">${esc(c.node)}${c.model ? ' · ' + esc(c.model) : ''} · ${new Date(c.at).toLocaleString()}${c.cut ? ' · shortened (very long)' : ''}</span></div>`;
    const msgs = (req.messages || []).map((m, j) => block(`${j + 1}. ${m.role}${m.tool_call_id ? ' (tool result)' : ''}`, typeof m.content === 'string' ? m.content + (m.tool_calls ? '\n' + JSON.stringify(m.tool_calls, null, 2) : '') : JSON.stringify(m.content, null, 2))).join('');
    const rest = { ...req }; delete rest.messages;
    const rep = c.reply || {};
    return head + msgs + (req.cut ? block('Request (shortened)', req.cut) : '') + block('Tools and parameters', JSON.stringify(rest, null, 2))
      + (rep.reasoning ? block('Reply: thinking', rep.reasoning) : '') + block('Reply', (rep.text || '') + ((rep.tool_calls || []).length ? '\n' + JSON.stringify(rep.tool_calls, null, 2) : ''))
      + (c.error ? `<div class="error-msg">${esc(c.error)}</div>` : '');
  };
  $('call-sub').textContent = 'Kept in the controller\'s memory for 24 hours after the call. Only admins can open this.';
  setHTML('call-body', got.map(one).join(''));
}
document.addEventListener('click', (e) => { const b = e.target.closest && e.target.closest('[data-calls]'); if (b) { e.preventDefault(); openCalls(b.dataset.calls.split(',')); } });
