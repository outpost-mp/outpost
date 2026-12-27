'use strict';
// Users page (admins): add people, set role, disable, send a fresh one-time link, and see recent activity.
// The server is the authority (users.go); this page only shows and asks.

let usData = [];

async function loadUsers() {
  if (typeof me !== 'undefined' && me.role !== 'admin') { location.hash = '#/'; return; }
  try { usData = await api('/api/users'); } catch (e) { setHTML('us-list', `<div class="error-msg">${esc(e.message)}</div>`); return; }
  renderUsers();
  if ($('us-audit-d').open) loadAudit();
}

function usAgo(t) {
  if (!t || t.startsWith('0001')) return 'never';
  const s = (srvNow() - new Date(t).getTime()) / 1000;
  if (s < 90) return 'just now';
  if (s < 5400) return Math.round(s / 60) + ' min ago';
  if (s < 129600) return Math.round(s / 3600) + ' h ago';
  return new Date(t).toLocaleDateString();
}

function renderUsers() {
  const rows = usData.map((u) => {
    const state = u.disabled ? pill('failed', 'Disabled') : u.pending ? pill('pending', 'Invited') : pill('succeeded', 'Active');
    const self = u.name === me.name; // your own row: no Disable or role change here (that would lock you out); Settings changes your password
    return `<tr data-id="${esc(u.id)}"><td><b>${esc(u.name)}</b>${self ? ' <span class="muted">(you)</span>' : ''}</td>
      <td><select data-us="role" ${self ? 'disabled title="Another admin can change your role"' : ''} aria-label="Role of ${esc(u.name)}"><option value="user"${u.role === 'user' ? ' selected' : ''}>User</option><option value="admin"${u.role === 'admin' ? ' selected' : ''}>Admin</option></select></td>
      <td><label class="check us-paid" title="May use Claude and OpenRouter, which cost money. Admins always may."><input type="checkbox" data-us="paid" ${u.paid ? 'checked' : ''} ${u.role === 'admin' ? 'disabled' : ''} aria-label="Paid cloud models for ${esc(u.name)}"></label></td>
      <td>${state}</td><td class="sub">${esc(usAgo(u.last_login))}</td>
      <td class="us-act">${self ? '<a class="link-btn" href="#/settings" title="Change your own password under Security">Change password in Settings</a>' : `<button class="small" data-us="invite" title="Make a one-time link to set a new password">${u.pending ? 'New link' : 'Reset password'}</button>
        <button class="small${u.disabled ? '' : ' danger'}" data-us="disable">${u.disabled ? 'Enable' : 'Disable'}</button>${u.disabled && u.id !== 'admin' ? `
        <button class="small danger" data-us="delete" title="Remove the account and everything it owns">Delete…</button>` : ''}`}</td></tr>`;
  }).join('');
  setHTML('us-list', `<table class="us-table"><thead><tr><th>Name</th><th>Role</th><th>Paid cloud models</th><th>Status</th><th>Last sign-in</th><th><span class="sr-only">Actions</span></th></tr></thead><tbody>${rows}</tbody></table>`);
}

function usShowInvite(name, path, expires) {
  const url = location.origin + path;
  const el = $('us-invite');
  el.classList.remove('hidden');
  el.innerHTML = `<b>Link for ${esc(name)}</b> (works once, until ${esc(new Date(expires).toLocaleString())})<div class="us-link"><input readonly id="us-url" value="${esc(url)}" aria-label="Invite link"><button class="small" type="button" data-us="copy">Copy</button></div>`;
  $('us-url').select();
}

async function usErr(fn) {
  $('us-err').classList.add('hidden');
  try { return await fn(); } catch (e) { $('us-err').textContent = e.message; $('us-err').classList.remove('hidden'); $('us-list')._h = null; } // the next draw puts back what was saved, even when its HTML is unchanged
}

$('us-form').onsubmit = (e) => {
  e.preventDefault();
  const go = $('us-form').querySelector('[type=submit]'); go.disabled = true; // a second press would be told that the name is taken
  usErr(async () => {
    const r = await post('/api/users', { name: $('us-name').value, role: $('us-role').value });
    $('us-name').value = '';
    usShowInvite(r.user.name, r.invite, r.expires);
    await loadUsers();
  }).finally(() => { go.disabled = false; });
};

document.addEventListener('change', (e) => {
  const paid = e.target.closest('[data-us=paid]');
  if (paid) { usErr(async () => { await post('/api/users/' + paid.closest('tr').dataset.id, { paid: paid.checked }); }).then(() => loadUsers()); return; }
  const sel = e.target.closest('[data-us=role]');
  if (!sel) return;
  const id = sel.closest('tr').dataset.id;
  usErr(async () => { await post('/api/users/' + id, { role: sel.value }); }).then(() => loadUsers());
});

document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-us]');
  if (!b || b.tagName === 'SELECT' || b.tagName === 'INPUT') return;
  const act = b.dataset.us;
  if (act === 'copy') { try { await navigator.clipboard.writeText($('us-url').value); toast('Link copied'); } catch (x) { $('us-url').select(); } return; }
  const tr = b.closest('tr'); const u = tr && usData.find((x) => x.id === tr.dataset.id);
  if (!u) return;
  if (act === 'invite') {
    if (!u.pending && !await askConfirm(`Make a one-time link for ${u.name}? Their current password stops working once they use it, and they are signed out everywhere.`)) return;
    usErr(async () => { const r = await post('/api/users/' + u.id + '/invite'); usShowInvite(u.name, r.invite, r.expires); });
  } else if (act === 'disable') {
    if (!u.disabled && !await askConfirm(`Disable ${u.name}? They are signed out everywhere and their API tokens are removed. Their chats and projects stay.`, { ok: 'Disable', danger: true })) return;
    usErr(async () => { await post('/api/users/' + u.id, { disabled: !u.disabled }); await loadUsers(); });
  } else if (act === 'delete') {
    usErr(async () => {
      const d = await api('/api/users/' + u.id + '/data');
      if (!await askConfirm(`Delete ${u.name} and everything they own? ${usOwned(d)} This cannot be undone. Backups made before now still hold it until they are replaced.`, { ok: 'Delete account', danger: true })) return;
      await api('/api/users/' + u.id, { method: 'DELETE' });
      toast(`${u.name} deleted`);
      await loadUsers();
    });
  }
});

// usOwned says what goes with an account, from GET /api/users/{id}/data.
function usOwned(d) {
  const n = (k, one, many) => (d[k] ? `${d[k]} ${d[k] === 1 ? one : many}` : '');
  const parts = [n('chats', 'chat', 'chats'), n('tasks', 'task', 'tasks'), n('projects', 'project', 'projects'), n('artifacts', 'Artifacts folder', 'Artifacts folders'),
    n('memories', 'memory', 'memories'), n('saved_tasks', 'saved task', 'saved tasks'), n('skills', 'skill', 'skills'), n('pictures', 'picture', 'pictures'),
    n('models_3d', '3D model', '3D models'), n('tokens', 'API token', 'API tokens')].filter(Boolean);
  let out = parts.length ? `That is ${parts.join(', ')}.` : 'They own nothing yet.';
  if (d.shared_projects) out += ` ${d.shared_projects === 1 ? 'One project is' : d.shared_projects + ' projects are'} shared with other people: their conversations and tasks in it are deleted too.`;
  if (d.shared_skills) out += ` ${d.shared_skills === 1 ? 'One skill is' : d.shared_skills + ' skills are'} shared with everyone and will be gone for them.`;
  return out;
}

async function loadAudit() {
  try {
    const rows = await api('/api/audit');
    setHTML('us-audit', rows.length ? `<table class="us-table">${rows.map((a) => `<tr><td class="sub">${esc(new Date(a.t).toLocaleString())}</td><td>${esc(a.user || '?')}</td><td>${esc(a.action)}</td><td class="sub wrap">${esc(a.detail || '')}</td><td class="sub">${esc(a.ip || '')}</td></tr>`).join('')}</table>` : '<p class="sub">Nothing yet.</p>');
  } catch (e) { setHTML('us-audit', `<div class="error-msg">${esc(e.message)}</div>`); }
}
$('us-audit-d').addEventListener('toggle', () => { if ($('us-audit-d').open) loadAudit(); });

// What style.css greys out for a plain user must not work without the mouse either: a press on its label, Enter, Space or
// the arrow keys. The controller refuses it anyway; this spares the person the error.
const usInert = (e) => document.body.classList.contains('is-user') && e.target.matches && e.target.matches('button, select, input, textarea, summary, a[data-act]') && getComputedStyle(e.target).pointerEvents === 'none';
for (const kind of ['click', 'keydown', 'beforeinput']) window.addEventListener(kind, (e) => { if (e.key !== 'Tab' && e.key !== 'Escape' && usInert(e)) { e.preventDefault(); e.stopImmediatePropagation(); } }, true);
