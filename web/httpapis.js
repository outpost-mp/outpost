'use strict';
// HTTP APIs: web APIs an admin's chat may call with a saved token (server side: http_apis.go, http_apis_chat.go).
// Settings → Connections → HTTP APIs, admins only. A token is never sent back to the browser.

let haList = [];
const haKinds = { gitea: 'Gitea or Forgejo', github: 'GitHub', proxmox: 'Proxmox VE', other: 'other' };
const haHints = {
  gitea: 'Gitea and Forgejo: <b>Settings → Applications → Generate new token</b>, with only the scopes you need (repository for repos and Actions). The address is the site\'s own; Outpost adds <code>/api/v1</code>.',
  github: 'GitHub: a fine-grained token (<b>Settings → Developer settings → Personal access tokens</b>) limited to the repositories you need. <code>https://github.com</code> becomes <code>https://api.github.com</code>; a GitHub Enterprise address gets <code>/api/v3</code>.',
  proxmox: 'Proxmox VE: an API token (<b>Datacenter → Permissions → API Tokens</b>), typed as <code>user@pam!tokenid=secret</code>. Give it a role with only the rights you need. Outpost adds port 8006 and <code>/api2/json</code> if you leave them out.',
  other: 'Any other API: the header that carries the token (for example <code>Authorization</code> with <code>Bearer …</code>, or <code>X-API-Key</code>) and its whole value. The address is used as it is.',
};

function haRow(x) {
  const id = esc(x.id);
  const state = x.pending && x.pinned ? '<span class="cn-bad">· the server shows a different certificate</span>'
    : x.pending ? '<span class="cn-bad">· certificate not trusted yet</span>'
      : x.error ? `<span class="cn-bad">· ${esc(x.error)}</span>`
        : `<span class="muted">· ${esc(haKinds[x.kind] || x.kind)} · ${x.tested ? 'ready' : 'not tested yet'}</span>`;
  const cert = x.pinned && !x.pending ? `<p class="sub wrap">Certificate (pinned): <span class="ss-fp">${esc(x.pinned)}</span>. If the server ever shows a different one, Outpost refuses to send anything until you trust the new one here.</p>`
    : !x.pending && x.base_url.startsWith('https://') ? '<p class="sub wrap">Certificate: checked by the system\'s trusted authorities.</p>' : '';
  const plain = x.plain ? '<p class="sub wrap cn-bad">This address is http://, so the token crosses the network unencrypted. Use https:// unless the API runs on this machine.</p>' : '';
  const pending = x.pending ? `<p class="sub wrap">${x.pinned ? '<b class="cn-bad">The server now shows a different certificate than the one you trusted.</b> That happens when it was renewed or reinstalled, and also when something else answers at its address. Nothing is sent to it until you trust the new one.' : 'The server answered with a certificate that no trusted authority signed (normal for Proxmox and many home servers).'} Compare its SHA-256 fingerprint with the one the server shows (on Proxmox: <b>node → System → Certificates</b>; anywhere: <code>openssl x509 -noout -fingerprint -sha256 -in cert.pem</code>), then trust it.${x.pinned ? '' : ' Nothing is sent to this API, not even the token, until you do.'}</p>
      <p class="sub wrap ss-fp">${esc(x.pending)}</p>` : '';
  return `<details class="cn-row"${x.pending ? ' open' : ''} data-keep="ha-${id}" data-ha-row="${id}"><summary><b>${esc(x.name)}</b> <span class="muted">${esc(x.base_url)}</span> ${state}</summary>
      ${cert}${pending}${plain}
      <div class="btns u3"><input data-ha-tok="${id}" type="password" placeholder="New token" autocomplete="off" aria-label="New token for ${esc(x.name)}"><button type="button" data-ha-act="token" data-id="${id}">Save token</button></div>
      <label class="check"><input type="checkbox" data-ha-set="chat" data-id="${id}"${x.chat ? ' checked' : ''}> Chats may use this API</label>
      <label class="check"><input type="checkbox" data-ha-set="ask_reads" data-id="${id}"${x.ask_reads ? ' checked' : ''}> Ask before reading too</label>
      <div class="btns u3 ss-acts">${x.pending ? `<button type="button" class="primary" data-ha-act="trust" data-id="${id}" data-fp="${esc(x.pending)}">Trust this certificate</button>` : `<button type="button" data-ha-act="test" data-id="${id}">Test connection</button>`}${x.base_url.startsWith('https://') ? `<button type="button" data-ha-act="check" data-id="${id}">Check certificate again</button>` : ''}<button type="button" class="danger" data-ha-act="remove" data-id="${id}" data-name="${esc(x.name)}">Remove</button></div>
    </details>`;
}
function haRender() {
  const host = $('ha-list');
  if (!host) return;
  // As in cnRender: what was typed and not saved yet stays, and the rows stay open by data-keep.
  const boxes = () => [...host.querySelectorAll('[data-ha-tok]')], typed = boxes().filter((i) => i.value).map((i) => [i.dataset.haTok, i.value]);
  swapHTML(host, haList.length ? haList.map(haRow).join('') : '<p class="sub">No APIs yet.</p>');
  for (const [id, v] of typed) { const i = boxes().find((b) => b.dataset.haTok === id); if (i) i.value = v; }
}
async function haLoad() {
  if (!$('ha-list') || !me.name || me.role !== 'admin') return;
  try { haList = await api('/api/http-apis'); haRender(); } catch (e) { /* not an admin */ }
}
function haKeep(v) { const i = haList.findIndex((x) => x.id === v.id); if (i >= 0) haList[i] = v; else haList.push(v); haRender(); }
if ($('ha-add')) {
  const kindSync = () => {
    const k = $('ha-kind').value;
    $('ha-hdr-wrap').classList.toggle('hidden', k !== 'other');
    $('ha-kind-hint').innerHTML = haHints[k] || '';
    $('ha-url').placeholder = { gitea: 'https://git.example.local', github: 'https://github.com', proxmox: 'https://192.0.2.20:8006', other: 'https://api.example.local/v1' }[k];
    $('ha-token').placeholder = { proxmox: 'user@pam!tokenid=secret', other: 'the whole header value, for example Bearer …' }[k] || 'the API token';
  };
  $('ha-kind').onchange = kindSync;
  kindSync();
  $('ha-add').onclick = async () => {
    const body = { name: $('ha-name').value, kind: $('ha-kind').value, url: $('ha-url').value, header_name: $('ha-hdr').value, token: $('ha-token').value };
    try {
      const v = await post('/api/http-apis', body);
      ['ha-name', 'ha-url', 'ha-token', 'ha-hdr'].forEach((i) => { $(i).value = ''; });
      haKeep(v);
      const r = document.querySelector(`[data-ha-row="${CSS.escape(v.id)}"]`); if (r) r.open = true;
      toast(v.pending ? 'Added. Compare the certificate, then trust it.' : v.error ? 'Added, but: ' + v.error : 'Added. Test the connection to check the token.', 6000);
    } catch (e) { toast(e.message, 5000); }
  };
  $('ha-card').addEventListener('change', async (e) => {
    const cb = e.target.closest('[data-ha-set]');
    if (!cb) return;
    try { haKeep(await post('/api/http-apis/' + encodeURIComponent(cb.dataset.id), { [cb.dataset.haSet]: cb.checked })); } catch (err) { toast(err.message, 5000); haLoad(); }
  });
  $('ha-card').addEventListener('click', async (e) => {
    const b = e.target.closest('[data-ha-act]'); if (!b) return;
    const id = b.dataset.id, act = b.dataset.haAct, path = '/api/http-apis/' + encodeURIComponent(id);
    try {
      if (act === 'check') { b.disabled = true; const v = await post(path + '/check', {}); haKeep(v); toast(v.error ? v.error : v.pending ? 'The server shows a certificate that is not trusted yet' : 'The certificate is fine', 5000); }
      else if (act === 'trust') { haKeep(await post(path + '/trust', { fingerprint: b.dataset.fp })); toast('Certificate trusted'); }
      else if (act === 'test') { b.disabled = true; const v = await post(path + '/test', {}); haKeep(v); toast(v.error ? v.error : 'The API accepted the token: it works', 6000); }
      else if (act === 'token') {
        const box = () => document.querySelector(`[data-ha-tok="${CSS.escape(id)}"]`), sent = box().value; // the list may be drawn again meanwhile
        const v = await post(path, { token: sent });
        if (box() && box().value === sent) box().value = '';
        haKeep(v); toast('Token saved');
      } else if (act === 'remove') {
        if (!(await askConfirm(`Remove the API "${b.dataset.name}"? Its saved token is deleted too.`, { ok: 'Remove', danger: true }))) return;
        await api(path, { method: 'DELETE' });
        haList = haList.filter((x) => x.id !== id); haRender();
      }
    } catch (err) { toast(err.message, 6000); haLoad(); }
  });
  window.addEventListener('hashchange', () => { if ((location.hash || '').startsWith('#/settings')) haLoad(); });
}
