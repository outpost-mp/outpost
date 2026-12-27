'use strict';
// Hermes: Settings → Integrations → Hermes, and the button in the sidebar (server side: hermes.go). An admin installs
// it and switches it on; everyone then has their own, which opens in a tab of its own on another port.

let hz = null;
let hzTimer = 0;

function hzDraw() {
  if (!hz || !$('hz-body')) return;
  const admin = me.role === 'admin', job = hz.job, v = hz.version;
  const [st, text] = job && !job.error ? ['running', v ? 'Updating' : 'Installing'] : !admin ? (hz.on ? ['succeeded', 'On'] : ['pending', 'Off'])
    : hz.missing && !v ? ['pending', 'Not available'] : !v ? ['pending', 'Not installed'] : hz.on ? ['succeeded', 'On'] : ['pending', 'Off'];
  const p = $('hz-state'); p.className = 'pill st-' + st; p.textContent = text;
  setHTML('hz-body', '<p class="hint">Hermes Agent is an assistant that works on longer jobs by itself, remembers how you work and can run on a schedule. It thinks with the models on your nodes, and each account has its own.</p>' + (admin ? hzAdmin(job, v) : hzMine()));
}
function hzAdmin(job, v) {
  let h = '';
  if (hz.missing) h += `<div class="note warn">${esc(hz.missing)}</div>`;
  if (hz.web_error) h += `<div class="note warn">Hermes's page cannot be opened: port ${hz.port} on the controller is not free (${esc(hz.web_error)}).</div>`;
  if (job && job.error) h += `<div class="note warn">${esc(job.error)}</div>`;
  if (job && !job.error) {
    const part = job.total ? Math.min(100, Math.round(job.done / job.total * 100)) : 0;
    h += `<div role="status"><b>${esc(job.step)}…</b>${job.step === 'Downloading' ? ` <span class="muted">${bytes(job.done)} of ${bytes(job.total)}</span>` : ''}</div>${job.total ? `<div class="hz-bar" role="progressbar" aria-label="${esc(job.step)}" aria-valuenow="${part}" aria-valuemin="0" aria-valuemax="100"><i data-w="${part}"></i></div>` : ''}`;
    if (!v) h += '<p class="hint">You can leave this page. It goes on by itself.</p>';
  }
  if (!v) {
    if (job && !job.error) return h;
    return h + `<p class="hint">Outpost downloads the makers' own release (about 1.4 GB, from Docker Hub) and keeps it up to date. It takes about 4 GB of disk here, and needs 8 GB free while it installs. This controller has ${bytes(hz.free)} free. Each account that opens Hermes uses about 0.6 GB of memory from then on.</p>
      <p class="hint">Hermes can run commands. It is sealed off: it sees its own files and the public internet, not Outpost's keys and data, and not your home network.</p>
      <div class="modal-foot"><button class="primary" type="button" data-hz="install" ${hz.missing || hz.local_only ? 'disabled' : ''}>Install Hermes</button></div>${hz.local_only ? '<p class="hint">Local-only mode is on, so nothing can be downloaded.</p>' : ''}`;
  }
  const busy = hz.working ? 'disabled' : '', seen = hz.checked && !hz.checked.startsWith('0001');
  h += `<label class="toggle"><input type="checkbox" data-hz-set="on" ${hz.on ? 'checked' : ''} ${busy}> <span>Hermes for every account</span></label>
    <p class="hint">On, everyone finds Hermes in the sidebar. Off, it stops for everyone and leaves the sidebar; what it remembers is kept.</p>
    <div class="hz-ver"><span><b>Version ${esc(v.name)}</b> <span class="muted">from ${esc(new Date(v.built).toLocaleDateString())}</span> ${hz.newer ? '<span class="pill st-pending">New version</span>' : seen && !hz.check_error ? '<span class="pill st-ready">Up to date</span>' : ''}
    <span class="sub">${hz.check_error ? 'Could not look for a new version: ' + esc(hz.check_error) : seen ? 'Checked ' + ago(hz.checked) : ''}</span></span><span class="spacer"></span>
    ${hz.newer ? `<button type="button" class="primary" data-hz="install" ${busy}>Update now</button>` : `<button type="button" data-hz="check" ${busy}>Check now</button>`}</div>
    <label class="toggle"><input type="checkbox" data-hz-set="auto" ${hz.auto ? 'checked' : ''}> <span>Update Hermes at night</span></label>
    <p class="hint">A new version is tried first. If it does not start, Outpost goes back to the one before.</p>
    <div class="lbl">Accounts</div>`;
  h += `<table class="us-table hz-table"><thead><tr><th>Account</th><th>State</th><th>Last opened</th><th>Disk</th><th><span class="sr-only">Actions</span></th></tr></thead><tbody>${hz.accounts.map((a) => `<tr data-id="${esc(a.id)}" data-name="${esc(a.name)}"><td><b>${esc(a.name)}</b></td><td>${hzState(a)}${a.error ? `<div class="sub">${esc(a.error)}</div>` : ''}</td><td class="sub">${a.opened ? esc(ago(a.opened)) : ''}</td><td class="sub">${a.bytes ? bytes(a.bytes) : ''}</td>
    <td class="us-act">${a.opened ? `${hz.on ? '<button type="button" class="small" data-hz="restart">Restart</button> ' : ''}<button type="button" class="small danger" data-hz="forget">Delete data…</button>` : ''}</td></tr>`).join('')}</tbody></table>
    <p class="hint">Outpost's backups do not hold what each Hermes remembers.</p>
    <div class="modal-foot"><button type="button" class="danger" data-hz="remove" ${busy}>Remove Hermes…</button></div>`;
  return h;
}
const hzState = (a) => ({ running: pill('succeeded', 'Running'), starting: pill('running', 'Starting'), failed: pill('failed', 'Did not start'), stopped: '<span class="muted">Stopped</span>' }[a.state] || '<span class="muted">Never opened</span>');
function hzMine() {
  if (!hz.on) return '<p class="sub">Hermes is off. An admin installs it and switches it on here.</p>';
  const a = hz.accounts[0] || {};
  return `<div class="mg-row"><span><b>Your Hermes</b> ${hzState(a)}</span><span class="spacer"></span>${a.opened ? '<button type="button" class="small" data-hz="restart">Restart</button>' : ''}<a class="btn small" href="${esc(hzURL())}" target="_blank" rel="noopener">Open</a></div>${a.error ? `<p class="sub">${esc(a.error)}</p>` : ''}`;
}
const hzURL = () => `https://${location.hostname}:${(hz && hz.port) || (state && state.hermes && state.hermes.port) || 8446}/`;

async function hzLoad() {
  clearTimeout(hzTimer);
  if (!me.name) return;
  try { hz = await api('/api/hermes'); } catch (e) { return; }
  hzShow();
}
function hzShow() {
  hzDraw();
  $('hz-body').querySelectorAll('[data-w]').forEach((x) => { x.style.width = x.dataset.w + '%'; }); // the page's rules allow no style in HTML
  clearTimeout(hzTimer);
  if ((hz.working || hz.accounts.some((a) => a.state === 'starting')) && page === 'settings') hzTimer = setTimeout(hzPoll, 2000);
}
function hzPoll() {
  if (page !== 'settings') return; // opening Settings again reads it again
  if (document.hidden) { hzTimer = setTimeout(hzPoll, 2000); return; }
  hzLoad();
}
async function hzSend(method, path, body, said) {
  try { hz = await api('/api/hermes' + path, { method, body: JSON.stringify(body || {}) }); hzShow(); if (said) toast(said); } catch (e) { toast(e.message); hzLoad(); }
}
$('hz-body').addEventListener('change', (e) => {
  const k = e.target.dataset.hzSet; if (!k) return;
  const on = e.target.checked;
  hzSend('POST', '/settings', { [k]: on }, k === 'on' ? (on ? 'Hermes is on' : 'Hermes is off') : on ? 'Hermes updates at night' : 'Hermes updates only when you say so');
});
$('hz-body').addEventListener('click', async (e) => {
  const b = e.target.closest('[data-hz]'); if (!b || b.disabled) return;
  const row = b.closest('tr'), id = row ? '/accounts/' + encodeURIComponent(row.dataset.id) : '';
  const act = b.dataset.hz;
  if (act === 'forget' && !await askConfirm(`Delete everything ${row.dataset.name}'s Hermes keeps? Its chats, memory, schedules and files are gone for good. The next time it is opened it starts empty.`, { ok: 'Delete', danger: true })) return;
  if (act === 'remove' && !await askConfirm('Remove Hermes from this controller? It stops for everyone, and every account\'s chats, memory, schedules and files in it are gone for good. To keep them, switch it off instead.', { ok: 'Remove Hermes', danger: true })) return;
  b.disabled = true;
  try {
    switch (act) {
      case 'install': await hzSend('POST', '/install'); break;
      case 'check': await hzSend('POST', '/check'); if (hz && !hz.newer && !hz.check_error) toast('Hermes is up to date'); break;
      case 'restart': await hzSend('POST', id + '/restart', {}, 'Hermes restarts'); break;
      case 'forget': await hzSend('DELETE', id, {}, 'Deleted'); break;
      case 'remove': await hzSend('DELETE', '', {}, 'Hermes is removed'); break;
    }
  } finally { b.disabled = false; }
});

// The button in the sidebar; renderSide calls this with every new state.
function hzSide() {
  const a = $('side-hermes'), h = state && state.hermes;
  a.classList.toggle('hidden', !h);
  if (h) a.href = `https://${location.hostname}:${h.port}/`;
}
$('side-hermes').addEventListener('click', async (e) => {
  const h = state && state.hermes; if (!h || h.most_ctx >= h.needs_ctx) return;
  e.preventDefault();
  const has = h.most_ctx ? `The largest one loaded now has ${h.most_ctx.toLocaleString()}.` : 'No model is loaded now.';
  const how = me.role === 'admin' ? `Load a model with a context of ${h.needs_ctx.toLocaleString()} or more on the Models page.` : `Ask an admin to load a model with a context of ${h.needs_ctx.toLocaleString()} or more.`;
  if (await askShow({ title: 'Hermes needs a model with more context', body: `Hermes needs room for ${h.needs_ctx.toLocaleString()} tokens. ${has} ${how} Until then it opens, but cannot answer.`, yes: 'Open anyway' })) window.open(e.target.closest('a').href, '_blank', 'noopener');
});
