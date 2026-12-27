'use strict';
// Connectors: outside MCP servers a chat can use (server side: connectors.go).
// Settings → Connections → Connectors is for admins; the chat's ＋ menu lets anyone switch on the ones they may use.

let cnPending = [];       // connectors chosen before the chat exists
let cnMine = null;        // [{id, name, tools, error}] this person may use; null = not loaded yet
let cnAdmin = [];
let cnOAuthOn = false;    // Settings: admins may sign connectors in with OAuth (off unless switched on)

// ---- Settings card (admins) ----
const CN_POLICY = [['ask', 'Ask each time'], ['always', 'Always'], ['off', 'Off']];
// OAuth sign-in is for https addresses (and plain http on the controller itself).
const cnOAuthFits = (u) => /^https:\/\//i.test(u) || /^http:\/\/(localhost|127\.\d+\.\d+\.\d+|\[::1\])(:\d+)?(\/|$)/i.test(u);
function cnOAuthHTML(x) {
  const o = x.oauth || {}, id = esc(x.id);
  if (!cnOAuthOn) return o.signed_in ? '<p class="sub">Signed in with OAuth, but OAuth sign-in is switched off above, so the sign-in is not used.</p>' : '';
  if (!cnOAuthFits(x.url)) return '';
  const when = o.at ? new Date(o.at).toLocaleDateString() : '';
  const state = o.signed_in
    ? `<p class="sub wrap">Signed in with OAuth at <b>${esc(o.host || '')}</b>${o.by ? ` by ${esc(o.by)}` : ''}${when ? `, ${esc(when)}` : ''}. The sign-in is stored encrypted and is sent only to this connector.</p>${o.need ? `<p class="sub wrap cn-bad">${esc(o.need)}</p>` : ''}
      <div class="btns u3"><button type="button" data-cn-act="oauth-out" data-id="${id}" data-name="${esc(x.name)}">Sign out</button></div>`
    : `${o.need ? `<p class="sub wrap cn-bad">${esc(o.need)} Sign in again.</p>` : ''}
      <div class="btns u3"><button type="button" data-cn-act="oauth-in" data-id="${id}" data-name="${esc(x.name)}">Sign in with OAuth</button></div>`;
  return `<div class="cn-oauth">${state}
    <details class="cn-add" data-keep="cn-cid-${id}"><summary>Client ID (only if the sign-in service asks for one)</summary>
      <p class="sub wrap">Most sign-in services register Outpost by themselves. If this one does not, register an app there by hand with the return address <code>${esc(location.origin)}/api/connectors/oauth/callback</code>, then type the client ID it gives you. Saving a client ID signs the connector out.</p>
      <div class="row2">
        <div><label>Client ID<input data-cn-cid="${id}" value="${esc(o.client_id || '')}" autocomplete="off" spellcheck="false"></label></div>
        <div><label>Client secret (optional)<input data-cn-csec="${id}" type="password" placeholder="${o.has_secret ? 'Saved; type a new one to replace it' : ''}" autocomplete="off"></label></div>
      </div>
      <div class="btns u3"><button type="button" data-cn-act="oauth-client" data-id="${id}">Save client ID</button></div>
    </details></div>`;
}
const cnBoxes = (host, k) => [...host.querySelectorAll('input')].filter((i) => k in i.dataset);
// cnSwap draws a list again (this one, the SSH servers, the web APIs). What was typed in its boxes (keys: their data
// names) and not saved yet stays, and the box being typed in keeps the cursor: the answer to a slow test of one row
// comes while a password is typed in another. The rows themselves stay open by data-keep.
function cnSwap(host, html, keys) {
  const typed = keys.flatMap((k) => cnBoxes(host, k).filter((i) => i.value !== i.defaultValue).map((i) => [k, i.dataset[k], i.value]));
  const a = document.activeElement, k = a && host.contains(a) && keys.find((x) => x in a.dataset), at = k && [k, a.dataset[k], a.selectionStart, a.selectionEnd];
  const find = (key, id) => cnBoxes(host, key).find((x) => x.dataset[key] === id);
  swapHTML(host, html);
  for (const [key, id, v] of typed) { const i = find(key, id); if (i) i.value = v; }
  const box = at && find(at[0], at[1]);
  if (box) { box.focus({ preventScroll: true }); box.setSelectionRange(at[2], at[3]); }
}
function cnRender() {
  const host = $('cn-list');
  if (!host) return;
  if (typeof cpHead === 'function') cpHead();
  if (!cnAdmin.length) { host.innerHTML = '<p class="sub">No connectors yet.</p>'; return; }
  cnSwap(host, cnAdmin.map((x) => {
    const p = x.local;
    const tools = (x.tools || []).map((t) => `<div class="cn-tool"><span class="cn-tname" title="${esc(t.description || '')}">${esc(t.name)}${t.read_only ? ' <span class="muted">· read-only hint</span>' : ''}${(x.changed || []).includes(t.name) ? ' <span class="cn-bad">· changed</span>' : ''}</span>
      <select data-cn-policy="${esc(x.id)}" data-tool="${esc(t.name)}" aria-label="Policy for ${esc(t.name)}">${CN_POLICY.map(([v, l]) => `<option value="${v}"${(x.policies[t.name] || 'ask') === v ? ' selected' : ''}>${l}</option>`).join('')}</select></div>`).join('');
    return `<details class="cn-row" data-keep="cn-${esc(x.id)}"><summary><b>${esc(x.name)}</b> ${p ? cpWhere(p) : `<span class="muted">${esc(x.url)}</span>`}
      ${p ? cpStatus(x) : x.error ? `<span class="cn-bad">${esc(x.error)}</span>` : `<span class="muted">· ${x.tools.length} tool${x.tools.length === 1 ? '' : 's'}</span>`}${(x.changed || []).length ? ' <span class="cn-bad">· changed, review</span>' : ''}</summary>
      ${(x.changed || []).length ? `<p class="sub">The server changed ${(x.changed || []).map(esc).join(', ')} since you last set ${(x.changed || []).length === 1 ? 'it' : 'them'}. ${(x.changed || []).length === 1 ? 'It asks' : 'They ask'} before every call until you choose a setting again; saved "Always allow" choices for ${(x.changed || []).length === 1 ? 'it are' : 'them are'} gone.</p>` : ''}
      ${x.warning ? `<p class="sub cn-bad">${esc(x.warning)}</p>` : ''}
      ${p ? cpFacts(x) : ''}
      <label class="check"><input type="checkbox" data-cn-everyone="${esc(x.id)}"${x.everyone ? ' checked' : ''}> Everyone may use this connector (default: admins only)</label>
      ${p ? '' : `${x.has_header ? `<p class="sub">Sends the header <code>${esc(x.header_name || '')}</code> (value hidden). Type a new one below to replace it.</p>` : ''}
      <div class="btns u3"><input data-cn-hval="${esc(x.id)}" type="password" placeholder="${x.has_header ? 'New header value' : 'Header value'}" autocomplete="off" aria-label="Header value"><button type="button" data-cn-act="header" data-id="${esc(x.id)}">Save header</button></div>
      ${cnOAuthHTML(x)}`}
      <div class="cn-tools">${tools || (p && p.state === 'installing' ? '' : '<p class="sub">The server listed no tools.</p>')}</div>
      <div class="btns u3">${p && p.people ? `<button type="button" data-cp-act="stop" data-id="${esc(x.id)}">Stop now</button>` : ''}<button type="button" data-cn-act="refresh" data-id="${esc(x.id)}">Refresh tools</button><button type="button" class="danger" data-cn-act="remove" data-id="${esc(x.id)}" data-name="${esc(x.name)}">Remove</button></div>
    </details>`;
  }).join(''), ['cnHval', 'cnCid', 'cnCsec', 'cpSite']);
}
async function cnLoadAdmin() {
  if (!$('cn-list') || !me.name || me.role !== 'admin') return;
  try {
    const [list, st] = await Promise.all([api('/api/connectors'), api('/api/settings')]);
    cnAdmin = list; cnOAuthOn = !!st.connector_oauth; cpOn = !!st.connector_programs;
    if ($('cn-oauth-on')) $('cn-oauth-on').checked = cnOAuthOn;
    cpWait();
    cnRender();
  } catch (e) { if (e.message !== SIGNED_OUT) cpWait(); } // one failed look must not end the waiting for an install
}
function cnKeep(id, view) { const i = cnAdmin.findIndex((x) => x.id === id); if (i >= 0) cnAdmin[i] = view; else cnAdmin.push(view); cnMine = null; cnRender(); }
if ($('cn-add')) {
  $('cn-add').onclick = async () => {
    const add = $('cn-add'); add.disabled = true; // a slow server: a second press would add it twice
    const body = { name: $('cn-name').value, url: $('cn-url').value, header_name: $('cn-hname').value || ($('cn-hval').value ? 'Authorization' : ''), header_value: $('cn-hval').value };
    try {
      const v = await post('/api/connectors', body);
      cnKeep(v.id, v);
      ['cn-name', 'cn-url', 'cn-hname', 'cn-hval'].forEach((i) => { $(i).value = ''; });
      toast(v.error ? 'Added, but the server did not answer: ' + v.error : `Added with ${v.tools.length} tools. Each one asks first.${v.warning ? ' ' + v.warning : ''}`, v.warning ? 8000 : 5000);
    } catch (e) { toast(e.message, 5000); } finally { add.disabled = false; }
  };
  $('cn-oauth-on').addEventListener('change', async (e) => {
    const on = e.target.checked;
    try {
      const st = await post('/api/settings', { connector_oauth: on });
      if (typeof settings !== 'undefined') settings = st;
      Guard.settingsSaved(e.target); // only this box: other fields on the page may still be unsaved
      cnOAuthOn = !!st.connector_oauth; cnRender();
      toast(cnOAuthOn ? 'OAuth sign-in for connectors is on' : 'OAuth sign-in for connectors is off; saved sign-ins are not used', 4000);
    } catch (err) { toast(err.message, 5000); e.target.checked = cnOAuthOn; }
  });
  $('cn-card').addEventListener('change', async (e) => {
    const pol = e.target.closest('[data-cn-policy]'), ev = e.target.closest('[data-cn-everyone]');
    try {
      if (pol) { const v = await post('/api/connectors/' + encodeURIComponent(pol.dataset.cnPolicy), { policies: { [pol.dataset.tool]: pol.value } }); cnKeep(pol.dataset.cnPolicy, v); }
      else if (ev) { const v = await post('/api/connectors/' + encodeURIComponent(ev.dataset.cnEveryone), { everyone: ev.checked }); cnKeep(ev.dataset.cnEveryone, v); }
    } catch (err) { toast(err.message, 5000); cnLoadAdmin(); }
  });
  $('cn-card').addEventListener('click', async (e) => {
    const b = e.target.closest('[data-cn-act]'); if (!b) return;
    const id = b.dataset.id, act = b.dataset.cnAct;
    try {
      if (act === 'refresh') { const v = await post(`/api/connectors/${encodeURIComponent(id)}/refresh`, {}); cnKeep(id, v); toast(v.error ? v.error : `${v.tools.length} tools`, 4000); }
      else if (act === 'header') {
        const box = () => document.querySelector(`[data-cn-hval="${CSS.escape(id)}"]`), sent = box().value; // the list may be drawn again meanwhile
        const x = cnAdmin.find((y) => y.id === id) || {};
        const v = await post('/api/connectors/' + encodeURIComponent(id), { header_name: x.header_name || 'Authorization', header_value: sent });
        if (box() && box().value === sent) box().value = '';
        cnKeep(id, v); toast(sent ? 'Header saved' : 'Header removed', 3000);
      } else if (act === 'oauth-in') {
        const r = await post(`/api/connectors/${encodeURIComponent(id)}/oauth/start`, {});
        if (!(await askConfirm(`Sign in to "${b.dataset.name}" at ${r.host}? Your browser opens that page and comes back here afterwards. Check that the address is the one you expect before you type a password there; Outpost never sees it.`, { ok: 'Continue' }))) return;
        location.href = r.url;
      } else if (act === 'oauth-out') {
        if (!(await askConfirm(`Sign "${b.dataset.name}" out? Outpost forgets its sign-in. To end the access on the other side too, remove Outpost in that service's own settings.`, { ok: 'Sign out' }))) return;
        const v = await post(`/api/connectors/${encodeURIComponent(id)}/oauth/signout`, {});
        cnKeep(id, v); toast('Signed out', 3000);
      } else if (act === 'oauth-client') {
        const box = (k) => document.querySelector(`[data-cn-${k}="${CSS.escape(id)}"]`), cid = box('cid').value, sec = box('csec').value;
        const body = { oauth_client_id: cid };
        if (sec || !cid) body.oauth_client_secret = sec;
        const v = await post('/api/connectors/' + encodeURIComponent(id), body);
        for (const [k, sent] of [['cid', cid], ['csec', sec]]) if (box(k) && box(k).value === sent) box(k).value = box(k).defaultValue;
        cnKeep(id, v); toast(cid ? 'Client ID saved' : 'Client ID removed', 3000);
      } else if (act === 'remove') {
        if (!(await askConfirm(`Remove the connector "${b.dataset.name}"? Chats that used it stop seeing its tools.`, { ok: 'Remove', danger: true }))) return;
        await api('/api/connectors/' + encodeURIComponent(id), { method: 'DELETE' });
        cnAdmin = cnAdmin.filter((x) => x.id !== id); cnMine = null; cnRender();
      }
    } catch (err) { toast(err.message, 5000); }
  });
  window.addEventListener('hashchange', () => { if ((location.hash || '').startsWith('#/settings')) cnLoadAdmin(); });
}

// ---- Chat: the ＋ menu entry, the chip and the picker ----
const cnChatIds = () => (typeof chatCur !== 'undefined' && chatCur ? chatSetIds('connectors') : cnPending) || [];
let cnMineGoing = null, cnMineAt = 0, cnMineBad = 0; // the load under way, when the list came, when a load failed
// One load at a time. After a failure the list stays as it was (null: not known), so it is asked for again.
function cnLoadMine() {
  if (!cnMineGoing) {
    cnMineGoing = (async () => {
      try { cnMine = await api('/api/me/connectors'); cnMineAt = Date.now(); } catch (e) { cnMineBad = Date.now(); }
      cnMineGoing = null;
      if (typeof skillRender === 'function') skillRender();
    })();
  }
  return cnMineGoing;
}
// An entry for the ＋ menu; nothing when this person has no connector to use.
function cnMenuItem() {
  if (cnMine === null || Date.now() - cnMineAt > 30000) { // an admin may have added or repaired one since
    const at = cnMineAt;
    cnLoadMine().then(() => { if (cnMineAt !== at && !$('chat-plus-menu').classList.contains('hidden')) skillMenuRender(); });
  }
  if (!cnMine || !cnMine.length) return '';
  const n = cnChatIds().length;
  return `<button type="button" role="menuitem" data-sk-menu="connectors"><span aria-hidden="true">⌁</span> Connectors${n ? ` <span class="muted">· ${n} on</span>` : ''}</button>`;
}
function cnChips() {
  if (!cnMine && cnChatIds().length && Date.now() - cnMineBad > 5000) cnLoadMine(); // it draws the chips again
  if (!cnMine) return '';
  const names = Object.fromEntries(cnMine.map((x) => [x.id, x.name]));
  return cnChatIds().filter((id) => names[id]).map((id) => `<button type="button" class="chat-pill on" data-sk-chip="connector" data-id="${esc(id)}" title="Stop using this connector in this chat" aria-label="Using ${esc(names[id])}. Remove">⌁ ${esc(names[id])} ✕</button>`).join('');
}
function cnSet(ids) {
  const draw = () => { if (typeof chatButtons === 'function') chatButtons(); cnPickRender(); if (typeof skillRender === 'function') skillRender(); };
  if (typeof chatCur !== 'undefined' && chatCur) return chatSetSave('connectors', 'connectors', ids, draw); // stash.js
  cnPending = ids.slice();
  draw();
}
async function cnPickOpen() {
  let pop = $('cn-pop');
  if (pop) { pop.remove(); return; }
  if (cnMine === null) await cnLoadMine(); else cnLoadMine().then(cnPickRender); // the list on screen may be old
  if (cnMine === null) { toast('The connectors could not be loaded. Try again in a moment.', 4000); return; }
  if ($('cn-pop')) return; // pressed twice
  pop = document.createElement('div');
  pop.id = 'cn-pop'; pop.className = 'sh-pop'; pop.setAttribute('role', 'dialog'); pop.setAttribute('aria-label', 'Connectors for this chat');
  document.querySelector('.plus-wrap').appendChild(pop);
  cnPickRender();
}
function cnPickRender() {
  const pop = $('cn-pop');
  if (!pop || !cnMine) return;
  const on = new Set(cnChatIds());
  const items = cnMine.map((x) => `<label class="sh-opt"><input type="checkbox" data-cn-pick="${esc(x.id)}"${on.has(x.id) ? ' checked' : ''}${x.error ? ' disabled' : ''}><span><b>${esc(x.name)}</b><span class="sub">${x.error ? 'not answering' : x.tools + ' tool' + (x.tools === 1 ? '' : 's')}</span></span></label>`).join('');
  const html = `<b>Connectors in this chat</b>${items}<p class="sub wrap">Only models on your nodes use them. Anything a connector does asks you first, unless you chose Always allow.</p>`;
  if (pop._h !== html) { swapHTML(pop, html); pop._h = html; }
}
document.addEventListener('change', (e) => {
  const cb = e.target.closest('[data-cn-pick]');
  if (!cb) return;
  const id = cb.dataset.cnPick, ids = cnChatIds().filter((x) => x !== id);
  if (cb.checked) ids.push(id);
  cnSet(ids);
});
document.addEventListener('click', (e) => { const p = $('cn-pop'); if (p && !e.target.closest('#cn-pop') && !e.target.closest('[data-sk-menu="connectors"]')) p.remove(); });
document.addEventListener('keydown', (e) => { if (e.key === 'Escape') { const p = $('cn-pop'); if (p) { e.preventDefault(); p.remove(); } } });
