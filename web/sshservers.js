'use strict';
// SSH servers: other machines an admin's chat may run commands on (server side: ssh_servers.go, ssh_chat.go).
// Settings → Connections → SSH servers, admins only. A login is never sent to the browser: only the public half
// of the key Outpost made, to paste into the server.

let ssList = [];

function ssRow(x) {
  const id = esc(x.id), where = `${esc(x.user)}@${esc(x.host)}:${x.port}`;
  const state = !x.trusted ? '<span class="cn-bad">· host key not trusted yet</span>'
    : x.pending ? '<span class="cn-bad">· the server shows a different host key</span>'
      : x.error ? `<span class="cn-bad">· ${esc(x.error)}</span>`
        : `<span class="muted">· ${x.auth === 'password' ? 'password' : 'key'} · ${x.tested ? 'ready' : 'not tested yet'}</span>`;
  const pinned = x.trusted ? `<p class="sub wrap">Host key (pinned): <span class="ss-fp">${esc(x.fingerprint)}</span> (${esc(x.key_type)}). If the server ever shows a different key, Outpost refuses to connect until you trust the new one here.</p>` : '';
  const pending = x.pending ? `<p class="sub wrap">${x.trusted ? '<b class="cn-bad">The server now shows a different host key than the one you trusted.</b> That happens when it was reinstalled, and also when something else answers at its address. Nothing runs on it until you trust the new key.' : 'The server answered with this host key.'} Compare it with the output of <code>ssh-keygen -lf /etc/ssh/ssh_host_${esc((x.pending_type || 'ssh-ed25519').replace(/^ssh-/, '').replace(/^ecdsa-.*/, 'ecdsa'))}_key.pub</code> on the server, then trust it.${x.trusted ? '' : ' Nothing runs on this server until you do.'}</p>
      <p class="sub wrap ss-fp">${esc(x.pending)} (${esc(x.pending_type)})</p>` : '';
  const noKey = !x.trusted && !x.pending ? `<p class="sub wrap cn-bad">${esc(x.error || 'The host key has not been read yet.')}</p>` : '';
  const pub = x.public_key ? `<p class="sub wrap">Outpost's public key for this server. It must be a line in <code>~/.ssh/authorized_keys</code> of <b>${esc(x.user)}</b> on the server:</p>
      <div class="btns u3"><input readonly value="${esc(x.public_key)}" aria-label="Public key for ${esc(x.name)}" spellcheck="false"><button type="button" data-ss-act="copy" data-id="${id}">Copy</button></div>` : `<div class="btns u3"><input data-ss-pw="${id}" type="password" placeholder="New password" autocomplete="off" aria-label="New password for ${esc(x.name)}"><button type="button" data-ss-act="password" data-id="${id}">Save password</button></div>`;
  return `<details class="cn-row"${!x.trusted || x.pending ? ' open' : ''} data-keep="ss-${id}" data-ss-row="${id}"><summary><b>${esc(x.name)}</b> <span class="muted">${where}</span> ${state}</summary>
      ${pinned}${pending}${noKey}${pub}
      <label class="check"><input type="checkbox" data-ss-chat="${id}"${x.chat ? ' checked' : ''}> Chats may use this server</label>
      <div class="btns u3 ss-acts">${x.pending ? `<button type="button" class="primary" data-ss-act="trust" data-id="${id}" data-fp="${esc(x.pending)}">Trust this key</button>` : ''}${x.trusted && !x.pending ? `<button type="button" data-ss-act="test" data-id="${id}">Test connection</button>` : ''}<button type="button" data-ss-act="scan" data-id="${id}">Check host key again</button><button type="button" class="danger" data-ss-act="remove" data-id="${id}" data-name="${esc(x.name)}">Remove</button></div>
    </details>`;
}
function ssRender() {
  const host = $('ss-list');
  if (!host) return;
  // As in cnRender: what was typed and not saved yet stays, and the rows stay open by data-keep.
  const boxes = () => [...host.querySelectorAll('[data-ss-pw]')], typed = boxes().filter((i) => i.value).map((i) => [i.dataset.ssPw, i.value]);
  swapHTML(host, ssList.length ? ssList.map(ssRow).join('') : '<p class="sub">No servers yet.</p>');
  for (const [id, v] of typed) { const i = boxes().find((b) => b.dataset.ssPw === id); if (i) i.value = v; }
}
async function ssLoad() {
  if (!$('ss-list') || !me.name || me.role !== 'admin') return;
  try { ssList = await api('/api/ssh-servers'); ssRender(); } catch (e) { /* not an admin */ }
}
function ssKeep(v) { const i = ssList.findIndex((x) => x.id === v.id); if (i >= 0) ssList[i] = v; else ssList.push(v); ssRender(); }
if ($('ss-add')) {
  const authSync = () => $('ss-pw-wrap').classList.toggle('hidden', $('ss-auth').value !== 'password');
  $('ss-auth').onchange = authSync;
  authSync();
  $('ss-add').onclick = async () => {
    const body = { name: $('ss-name').value, host: $('ss-host').value, user: $('ss-user').value, port: parseInt($('ss-port').value, 10) || 0, auth: $('ss-auth').value, password: $('ss-pw').value };
    try {
      const v = await post('/api/ssh-servers', body);
      ['ss-name', 'ss-host', 'ss-user', 'ss-port', 'ss-pw'].forEach((i) => { $(i).value = ''; });
      ssKeep(v);
      const r = document.querySelector(`[data-ss-row="${CSS.escape(v.id)}"]`); if (r) r.open = true;
      toast(v.pending ? 'Added. Compare the host key, then trust it.' : 'Added, but the server did not answer: ' + (v.error || 'no host key'), 6000);
    } catch (e) { toast(e.message, 5000); }
  };
  $('ss-card').addEventListener('change', async (e) => {
    const cb = e.target.closest('[data-ss-chat]');
    if (!cb) return;
    try { ssKeep(await post('/api/ssh-servers/' + encodeURIComponent(cb.dataset.ssChat), { chat: cb.checked })); } catch (err) { toast(err.message, 5000); ssLoad(); }
  });
  $('ss-card').addEventListener('click', async (e) => {
    const b = e.target.closest('[data-ss-act]'); if (!b) return;
    const id = b.dataset.id, act = b.dataset.ssAct, path = '/api/ssh-servers/' + encodeURIComponent(id);
    try {
      if (act === 'copy') { const x = ssList.find((y) => y.id === id); await copyText(x ? x.public_key : ''); toast('Public key copied'); }
      else if (act === 'scan') { b.disabled = true; const v = await post(path + '/scan', {}); ssKeep(v); toast(v.error ? v.error : v.pending ? 'The server shows a key that is not trusted yet' : 'The host key is the one you trusted', 5000); }
      else if (act === 'trust') { ssKeep(await post(path + '/trust', { fingerprint: b.dataset.fp })); toast('Host key trusted'); }
      else if (act === 'test') { b.disabled = true; const v = await post(path + '/test', {}); ssKeep(v); toast(v.error ? v.error : 'Signed in and out again: it works', 6000); }
      else if (act === 'password') {
        const box = () => document.querySelector(`[data-ss-pw="${CSS.escape(id)}"]`), sent = box().value; // the list may be drawn again meanwhile
        const v = await post(path, { password: sent });
        if (box() && box().value === sent) box().value = '';
        ssKeep(v); toast('Password saved');
      } else if (act === 'remove') {
        if (!(await askConfirm(`Remove the server "${b.dataset.name}"? Its saved login is deleted too.`, { ok: 'Remove', danger: true }))) return;
        await api(path, { method: 'DELETE' });
        ssList = ssList.filter((x) => x.id !== id); ssRender();
      }
    } catch (err) { toast(err.message, 6000); ssLoad(); }
  });
  window.addEventListener('hashchange', () => { if ((location.hash || '').startsWith('#/settings')) ssLoad(); });
}
