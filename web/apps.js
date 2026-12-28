'use strict';
// Hermes and OpenClaw: a card each under Settings → Integrations, and a button each in the sidebar (server side:
// sealed.go). An admin installs an app and switches it on; everyone then has their own copy, which opens in a tab of
// its own on another port. What the two cards say is the same but for the words in APPS.

const APPS = {
  hermes: {
    name: 'Hermes', what: 'Hermes Agent is an assistant that works on longer jobs by itself, remembers how you work and can run on a schedule.',
    from: 'about 1.4 GB, from Docker Hub', disk: 'about 4 GB', room: '8 GB', mem: '0.6 GB', keeps: 'chats, memory, schedules and files',
  },
  openclaw: {
    name: 'OpenClaw', what: 'OpenClaw is a personal assistant that runs commands, works on a schedule and can answer you in messaging apps.',
    from: 'about 0.7 GB, from GitHub', disk: 'about 2 GB', room: '5 GB', mem: '1.2 GB', keeps: 'chats, memory, schedules, files and messaging accounts',
    more: 'Its messaging accounts are set up inside OpenClaw and are its own. They have nothing to do with Outpost\'s Telegram and Discord further down this page.',
  },
};
const apps = {}; // by id: what the controller last said
let appsTimer = 0;
const appCard = (id) => $('ig-' + id);
const appURL = (port) => `https://${location.hostname}:${port}/`;

function appDraw(id) {
  const a = apps[id], card = appCard(id); if (!a || !card) return;
  const t = APPS[id], admin = me.role === 'admin', job = a.job, v = a.version;
  const [st, text] = job && !job.error ? ['running', v ? 'Updating' : 'Installing'] : !admin ? (a.on ? ['succeeded', 'On'] : ['pending', 'Off'])
    : a.missing && !v ? ['pending', 'Not available'] : !v ? ['pending', 'Not installed'] : a.on ? ['succeeded', 'On'] : ['pending', 'Off'];
  const p = card.querySelector('summary .pill'); p.className = 'pill st-' + st; p.textContent = text;
  setHTML('ig-' + id + '-body', `<p class="hint">${esc(t.what)} It thinks with the models on your nodes, and each account has its own.</p>` + (admin ? appAdmin(a, t, job, v) : appMine(a, t)));
  card.querySelectorAll('[data-w]').forEach((x) => { x.style.width = x.dataset.w + '%'; }); // the page's rules allow no style in HTML
}
function appAdmin(a, t, job, v) {
  let h = '';
  if (a.missing) h += `<div class="note warn">${esc(a.missing)}</div>`;
  if (a.web_error) h += `<div class="note warn">${t.name}'s page cannot be opened: port ${a.port} on the controller is not free (${esc(a.web_error)}).</div>`;
  if (job && job.error) h += `<div class="note warn">${esc(job.error)}</div>`;
  if (job && !job.error) {
    const part = job.total ? Math.min(100, Math.round(job.done / job.total * 100)) : 0;
    h += `<div role="status"><b>${esc(job.step)}…</b>${job.step === 'Downloading' ? ` <span class="muted">${bytes(job.done)} of ${bytes(job.total)}</span>` : ''}</div>${job.total ? `<div class="hz-bar" role="progressbar" aria-label="${esc(job.step)}" aria-valuenow="${part}" aria-valuemin="0" aria-valuemax="100"><i data-w="${part}"></i></div>` : ''}`;
    if (!v) h += '<p class="hint">You can leave this page. It goes on by itself.</p>';
  }
  if (!v) {
    if (job && !job.error) return h;
    return h + `<p class="hint">Outpost downloads the makers' own release (${t.from}) and keeps it up to date. It takes ${t.disk} of disk here, and needs ${t.room} free while it installs. This controller has ${bytes(a.free)} free. Each account that opens ${t.name} uses about ${t.mem} of memory from then on.</p>
      <p class="hint">${t.name} can run commands. It is sealed off: it sees its own files and the public internet, not Outpost's keys and data, and not your home network.</p>
      <div class="modal-foot"><button class="primary" type="button" data-app-act="install" ${a.missing || a.local_only ? 'disabled' : ''}>Install ${t.name}</button></div>${a.local_only ? '<p class="hint">Local-only mode is on, so nothing can be downloaded.</p>' : ''}`;
  }
  const busy = a.working ? 'disabled' : '', seen = a.checked && !a.checked.startsWith('0001');
  h += `<label class="toggle"><input type="checkbox" data-app-set="on" ${a.on ? 'checked' : ''} ${busy}> <span>${t.name} for every account</span></label>
    <p class="hint">On, everyone finds ${t.name} in the sidebar. Off, it stops for everyone and leaves the sidebar; what it remembers is kept.</p>
    <div class="hz-ver"><span><b>Version ${esc(v.name)}</b> <span class="muted">from ${esc(new Date(v.built).toLocaleDateString())}</span> ${a.newer ? '<span class="pill st-pending">New version</span>' : seen && !a.check_error ? '<span class="pill st-ready">Up to date</span>' : ''}
    <span class="sub">${a.check_error ? 'Could not look for a new version: ' + esc(a.check_error) : seen ? 'Checked ' + ago(a.checked) : ''}</span></span><span class="spacer"></span>
    ${a.newer ? `<button type="button" class="primary" data-app-act="install" ${busy}>Update now</button>` : `<button type="button" data-app-act="check" ${busy}>Check now</button>`}</div>
    <label class="toggle"><input type="checkbox" data-app-set="auto" ${a.auto ? 'checked' : ''}> <span>Update ${t.name} at night</span></label>
    <p class="hint">A new version is tried first. If it does not start, Outpost goes back to the one before.</p>
    <div class="lbl">Who has a copy</div>
    <p class="hint">A person's own ${t.name} is made when they first open it, not before.</p>`;
  const has = a.accounts.filter((x) => x.opened || x.state), not = a.accounts.filter((x) => !has.includes(x)).map((x) => x.name);
  if (has.length) h += `<table class="us-table hz-table"><thead><tr><th>Account</th><th>State</th><th>Last opened</th><th>Disk</th><th><span class="sr-only">Actions</span></th></tr></thead><tbody>${has.map((x) => `<tr data-id="${esc(x.id)}" data-name="${esc(x.name)}"><td><b>${esc(x.name)}</b></td><td>${appState(x)}${x.error ? `<div class="sub">${esc(x.error)}</div>` : ''}</td><td class="sub">${x.opened ? esc(ago(x.opened)) : ''}</td><td class="sub">${x.bytes ? bytes(x.bytes) : ''}</td>
    <td class="us-act">${x.opened ? `${a.on ? '<button type="button" class="small" data-app-act="restart">Restart</button> ' : ''}<button type="button" class="small danger" data-app-act="forget">Delete data…</button>` : ''}</td></tr>`).join('')}</tbody></table>`;
  if (not.length) h += `<p class="hint" data-app-not>Not opened yet: ${esc(not.slice(0, 12).join(', '))}${not.length > 12 ? ` and ${not.length - 12} more` : ''}.</p>`;
  h += `<p class="hint">Outpost's backups do not hold what each ${t.name} remembers.${t.more ? ' ' + esc(t.more) : ''}</p>
    <div class="modal-foot"><button type="button" class="danger" data-app-act="remove" ${busy}>Remove ${t.name}…</button></div>`;
  return h;
}
const appState = (x) => ({ running: pill('succeeded', 'Running'), starting: pill('running', 'Starting'), failed: pill('failed', 'Did not start'), stopped: '<span class="muted">Stopped</span>' }[x.state] || '<span class="muted">Never opened</span>');
function appMine(a, t) {
  if (!a.on) return `<p class="sub">${t.name} is off. An admin installs it and switches it on here.</p>`;
  const x = a.accounts[0] || {};
  return `<div class="mg-row"><span><b>Your ${t.name}</b> ${appState(x)}</span><span class="spacer"></span>${x.opened ? '<button type="button" class="small" data-app-act="restart">Restart</button>' : ''}<a class="btn small" href="${esc(appURL(a.port))}" target="_blank" rel="noopener">Open</a></div>${x.error ? `<p class="sub">${esc(x.error)}</p>` : ''}${t.more ? `<p class="hint">${esc(t.more)}</p>` : ''}`;
}

async function appsLoad() {
  clearTimeout(appsTimer);
  if (!me.name) return;
  await Promise.all(Object.keys(APPS).map(async (id) => {
    try { apps[id] = await api('/api/apps/' + id); appDraw(id); } catch (e) { /* the card stays as it was */ }
  }));
  appsPollLater();
}
function appsPollLater() {
  clearTimeout(appsTimer);
  if (page === 'settings' && Object.values(apps).some((a) => a.working || a.accounts.some((x) => x.state === 'starting'))) appsTimer = setTimeout(appsPoll, 2000);
}
function appsPoll() {
  if (page !== 'settings') return; // opening Settings again reads it again
  if (document.hidden) { appsTimer = setTimeout(appsPoll, 2000); return; }
  appsLoad();
}
// appSend asks for something and says how it went; false when it failed.
async function appSend(id, method, path, body, said) {
  try { apps[id] = await api('/api/apps/' + id + path, { method, body: JSON.stringify(body || {}) }); appDraw(id); appsPollLater(); if (said) toast(said); return true; } catch (e) { toast(e.message); appsLoad(); return false; }
}
for (const [id, t] of Object.entries(APPS)) {
  const body = $('ig-' + id + '-body');
  body.addEventListener('change', (e) => {
    const k = e.target.dataset.appSet; if (!k) return;
    const on = e.target.checked;
    appSend(id, 'POST', '/settings', { [k]: on }, t.name + (k === 'on' ? (on ? ' is on' : ' is off') : on ? ' updates at night' : ' updates only when you say so'));
  });
  body.addEventListener('click', async (e) => {
    const b = e.target.closest('[data-app-act]'); if (!b || b.disabled) return;
    const row = b.closest('tr'), who = row ? '/accounts/' + encodeURIComponent(row.dataset.id) : '';
    const act = b.dataset.appAct;
    if (act === 'forget' && !await askConfirm(`Delete everything ${row.dataset.name}'s ${t.name} keeps? Its ${t.keeps} are gone for good. The next time it is opened it starts empty.`, { ok: 'Delete', danger: true })) return;
    if (act === 'remove' && !await askConfirm(`Remove ${t.name} from this controller? It stops for everyone, and every account's ${t.keeps} in it are gone for good. To keep them, switch it off instead.`, { ok: 'Remove ' + t.name, danger: true })) return;
    b.disabled = true;
    try {
      switch (act) {
        case 'install': await appSend(id, 'POST', '/install'); break;
        case 'check': if (await appSend(id, 'POST', '/check') && !apps[id].newer) toast(t.name + ' is up to date'); break;
        case 'restart': await appSend(id, 'POST', who + '/restart', {}, t.name + ' restarts'); break;
        case 'forget': await appSend(id, 'DELETE', who, {}, 'Deleted'); break;
        case 'remove': await appSend(id, 'DELETE', '', {}, t.name + ' is removed'); break;
      }
    } finally { b.disabled = false; }
  });
}

// The buttons in the sidebar; renderSide calls this with every new state.
const appOn = (id) => ((state && state.apps) || []).find((x) => x.id === id);
function appsSide() {
  // Whoever opens an app wants its clock and its schedules in their own time zone. The app's port gets this cookie too.
  if (state && (state.apps || []).length) document.cookie = '__Host-outpost_zone=' + (Intl.DateTimeFormat().resolvedOptions().timeZone || '') + '; path=/; secure; samesite=lax; max-age=34560000';
  for (const id of Object.keys(APPS)) {
    const b = $('side-' + id), a = appOn(id);
    b.classList.toggle('hidden', !a);
    if (a) b.href = appURL(a.port);
  }
}
for (const id of Object.keys(APPS)) {
  $('side-' + id).addEventListener('click', async (e) => {
    const a = appOn(id), name = APPS[id].name; if (!a || a.most_ctx >= a.needs_ctx) return;
    e.preventDefault();
    const has = a.most_ctx ? `The largest one loaded now has ${a.most_ctx.toLocaleString()}.` : 'No model is loaded now.';
    const how = me.role === 'admin' ? `Load a model with a context of ${a.needs_ctx.toLocaleString()} or more on the Models page.` : `Ask an admin to load a model with a context of ${a.needs_ctx.toLocaleString()} or more.`;
    if (await askShow({ title: name + ' needs a model with more context', body: `${name} needs room for ${a.needs_ctx.toLocaleString()} tokens. ${has} ${how} Until then it opens, but cannot answer.`, yes: 'Open anyway' })) openTab($('side-' + id).href);
  });
}
