'use strict';
// Advanced setup: the optional second wizard, offered at the end of the first one and under Settings → Storage and backup and
// backup. Five short steps for settings that already exist, drawn in the frame of wizard.js (wiz.adv is true, wiz.a
// holds what is on screen). Next saves only what changed; Skip and Close leave the step's settings alone.
// Plain script, loads after wizard.js.

const WIZ_ADV_STEPS = ['Power', 'Tasks', 'Cloud and web', 'Alerts', 'Backup'];
// The idle times offered, by what the controller calls them (formatIdleDuration in idle.go) and what is saved.
const WIZ_IDLE = { '15m': '15m', '1h': '', '4h': '4h', never: '0' };

function wizAdvStart() {
  Object.assign(wiz, { adv: true, step: 0, done: new Set(), skipped: new Set() });
  wizAdvReset();
}
// What is on screen, from the saved settings (also puts a skipped step back).
function wizAdvReset() {
  const s = wiz.s;
  wiz.a = {
    idle: s.idle_unload_effective in WIZ_IDLE ? WIZ_IDLE[s.idle_unload_effective] : s.idle_unload,
    wake: !!s.wake_for_work, pool: !!s.pooling_enabled,
    exec: {}, sandbox: s.sandbox || 'basic',
    claude: '', openrouter: '', cap: s.monthly_cap_usd ? String(s.monthly_cap_usd) : s.monthly_cap_asked ? '' : '25', web: !!s.chat_web_search,
    ntfy: s.notify_ntfy_url || '', hook: s.notify_webhook_url || '',
    backup: !!s.backup_enabled, dir: s.backup_dir || '', dirShare: '', pass: '',
  };
  wizAdvDir();
}
// Skip puts this step back; what was typed in the others and not saved yet stays.
const WIZ_ADV_KEYS = [['idle', 'wake', 'pool'], ['exec', 'sandbox'], ['claude', 'openrouter', 'cap', 'capTouched', 'web'], ['ntfy', 'hook'], ['backup', 'dir', 'dirShare', 'pass']];
function wizAdvSkip() {
  const was = wiz.a;
  wizAdvReset();
  WIZ_ADV_KEYS.forEach((keys, i) => { if (i !== wiz.step) keys.forEach((k) => { wiz.a[k] = was[k]; }); });
}
// Offers the network folder set up in the first wizard for the backups, when no folder was chosen before.
function wizAdvDir() {
  const ok = wiz.shares.filter((x) => x.state === 'ok'), share = ok.find((x) => x.downloads) || ok[0];
  if (wiz.a.dir || !share) return;
  wiz.a.dir = share.path + (share.path.includes('\\') ? '\\' : '/') + 'outpost-backups';
  wiz.a.dirShare = share.name;
}
const wizAdvRow = (title, text, right) => `<div class="wz-row"><span class="grow"><b>${title}</b><small>${text}</small></span>${right}</div>`;
const wizAdvTog = (k, label) => `<label class="toggle"><input type="checkbox" data-wza="${k}" aria-label="${label}" ${wiz.a[k] ? 'checked' : ''}> ${wiz.a[k] ? 'on' : 'off'}</label>`;
const wizAdvIn = (k, label, ph, type = 'text') => `<label for="wza-${k}">${label}</label><input id="wza-${k}" data-wza="${k}" type="${type}" placeholder="${esc(ph)}" autocomplete="${type === 'password' ? 'new-password' : 'off'}" spellcheck="false" value="${esc(wiz.a[k])}">`;

function wizAdvBody() {
  const a = wiz.a, s = wiz.s;
  switch (wiz.step) {
    case 0: {
      const idle = [['15m', '15 min'], ['', '1 hour'], ['4h', '4 hours'], ['0', 'Never']];
      if (!idle.some(([v]) => v === a.idle)) idle.push([esc(a.idle), esc(a.idle)]); // a time typed in Settings
      return `<h1>Power and memory</h1><p class="wz-sub">What nodes do when nobody is using them.</p>
        ${wizAdvRow('Unload an idle model after', 'Gives its memory back. The next request loads it again.', wizSeg('wza-idle', a.idle, idle))}
        ${wizAdvRow('Wake sleeping nodes', 'Sends Wake-on-LAN when a task is waiting for a node. It must also be on in that machine\'s firmware.', wizAdvTog('wake', 'Wake sleeping nodes'))}
        ${wizAdvRow('Memory pooling', 'Lets nodes lend memory to one big model. For networks you trust.', wizAdvTog('pool', 'Memory pooling'))}
        ${wizFoot('Next')}`;
    }
    case 1: {
      const nodes = [...((state && state.nodes) || [])].sort((x, y) => (y.online ? 1 : 0) - (x.online ? 1 : 0) || nodeName(x).localeCompare(nodeName(y)));
      const rows = nodes.map((n) => {
        const os = n.hello && n.hello.os, on = a.exec[n.id] !== undefined ? a.exec[n.id] : !!n.exec_enabled;
        return wizAdvRow(esc(nodeName(n)), `${esc(wizNodeHw(n))}${n.online ? '' : ' · offline'}${os && os !== 'linux' ? ' · commands are not sandboxed on this system' : ''}`,
          `<label class="toggle"><input type="checkbox" data-wza-exec="${esc(n.id)}" aria-label="Allow commands on ${esc(nodeName(n))}" ${on ? 'checked' : ''}> Allow commands</label>`);
      }).join('');
      return `<h1>Tasks</h1><p class="wz-sub">Tasks test their own work, and chats run code, by running commands on a node. That needs at least one node that allows it.</p>
        <div class="wz-models">${rows || '<div class="note">No nodes yet. Turn on Allow commands later in a node\'s details on the Nodes page.</div>'}</div>
        ${wizAdvRow('Command sandbox', 'Basic keeps a command inside its own job folder. Strict also turns the network off, except for package downloads. Linux nodes only.', wizSeg('wza-sandbox', a.sandbox, [['off', 'Off'], ['basic', 'Basic'], ['strict', 'Strict']]))}
        ${wizFoot('Next')}`;
    }
    case 2: return `<h1>Cloud and web</h1><p class="wz-sub">All optional. Your own nodes plan and answer for free.</p>
      ${s.local_only ? '<div class="note warn">Local-only mode is on, so nothing here connects until you turn it off under Settings → Security and tokens.</div>' : ''}
      ${wizAdvRow('Let chats search the web', 'The local model searches by itself, at no cost.', wizAdvTog('web', 'Let chats search the web'))}
      ${wizAdvIn('claude', `Claude API key${s.has_anthropic_key ? ' <span class="muted">· one is saved</span>' : ''}`, 'sk-ant-…', 'password')}
      ${wizAdvIn('openrouter', `OpenRouter API key${s.has_openrouter_key ? ' <span class="muted">· one is saved</span>' : ''}`, 'sk-or-…', 'password')}
      ${wizAdvIn('cap', 'Monthly cap for both, in US dollars <span class="muted">· blank for no cap</span>', '25')}
      <p class="hint u4">With a key, a cloud model can plan tasks and write what your nodes cannot. Tasks pause before a call that would pass the cap.</p>
      ${wizFoot('Next')}`;
    case 3: return `<h1>Alerts</h1><p class="wz-sub">Get told when a task needs you or finishes. Which events are sent is under Settings → Display and alerts.</p>
      ${wizAdvIn('ntfy', 'ntfy topic address', 'https://ntfy.sh/my-topic')}
      <p class="hint u4">For phone alerts: install the ntfy app and subscribe to the same topic. Anyone who knows a public topic's name can read it, so choose one that is hard to guess.</p>
      ${wizAdvIn('hook', 'Webhook address <span class="muted">· Home Assistant, Discord and others</span>', 'https://…')}
      <div class="u4"><button type="button" class="small" data-wza-act="test">Save and send a test</button></div>
      ${wizFoot('Next')}`;
    case 4: return `<h1>Nightly backup</h1><p class="wz-sub">One encrypted file a night with settings, keys, chats and tasks. The last 7 are kept.</p>
      ${wizAdvRow('Back up every night', 'Models are left out; they can be downloaded again.', wizAdvTog('backup', 'Back up every night'))}
      ${a.backup ? `${wizAdvIn('dir', 'Folder on the controller', '/mnt/nas/outpost-backups')}
      <p class="hint u4">${a.dirShare ? `This is on your network folder <b>${esc(a.dirShare)}</b>, so the backups survive a dead controller disk.` : 'Choose a folder on another disk or a NAS, so the backups survive a dead controller disk.'}</p>
      ${wizAdvIn('pass', `Passphrase (8+ characters)${s.has_backup_pass ? ' <span class="muted">· one is saved; blank keeps it</span>' : ''}`, '', 'password')}
      <p class="hint u4">Keep it somewhere other than this controller. A backup cannot be opened without it.</p>` : ''}
      ${wizFoot('Finish')}`;
    default: return wizAdvSummary();
  }
}
function wizAdvSummary() {
  const s = wiz.s, w = wiz, execs = ((state && state.nodes) || []).filter((n) => n.exec_enabled).length;
  const keys = [s.has_anthropic_key && 'Claude', s.has_openrouter_key && 'OpenRouter'].filter(Boolean).join(' and ');
  const alerts = [s.notify_ntfy_url && 'ntfy', s.notify_webhook_url && 'a webhook'].filter(Boolean).join(' and ');
  const line = (i, ok, text) => `<li><span class="t${ok ? '' : ' s'}">${ok ? '✓' : '–'}</span>${text}${w.skipped.has(i) ? ' <span class="muted">(skipped)</span>' : ''}</li>`;
  return `<h1>Advanced setup is done</h1><ul class="wz-sum">
      ${line(0, true, `${s.idle_unload_effective === 'never' ? 'Idle models stay loaded' : `Idle models unload after ${esc(s.idle_unload_effective || '1h')}`}; waking nodes ${s.wake_for_work ? 'on' : 'off'}; memory pooling ${s.pooling_enabled ? 'on' : 'off'}`)}
      ${line(1, execs > 0, `${execs || 'No'} node${execs === 1 ? '' : 's'} allow${execs === 1 ? 's' : ''} commands; sandbox ${esc(s.sandbox || 'basic')}`)}
      ${line(2, !!keys || s.chat_web_search, `${keys ? keys + ' key saved' : 'No cloud keys'}; web search in chats ${s.chat_web_search ? 'on' : 'off'}`)}
      ${line(3, !!alerts, alerts ? `Alerts go to ${alerts}` : 'No alerts')}
      ${line(4, !!s.backup_enabled, s.backup_enabled ? `Nightly backup to <code>${esc(s.backup_dir)}</code>` : 'No nightly backup')}
    </ul>
    <p class="hint u4">All of this is in Settings, where you can change it any time.</p>
    <div class="wz-foot"><button type="button" data-wz="users">Invite people</button><span class="spacer"></span><button type="button" class="primary" data-wz="chat">Start a chat</button></div>`;
}

// Saves one step; false keeps it open (the reason is in a toast).
async function wizAdvSave(step) {
  const a = wiz.a, s = wiz.s, body = {};
  try {
    if (step === 0) {
      if (a.idle !== (s.idle_unload_effective in WIZ_IDLE ? WIZ_IDLE[s.idle_unload_effective] : s.idle_unload)) body.idle_unload = a.idle;
      if (a.wake !== !!s.wake_for_work) body.wake_for_work = a.wake;
      if (a.pool !== !!s.pooling_enabled) body.pooling_enabled = a.pool;
    } else if (step === 1) {
      if (a.sandbox !== (s.sandbox || 'basic')) body.sandbox = a.sandbox;
      for (const n of (state && state.nodes) || []) {
        const on = a.exec[n.id];
        if (on !== undefined && on !== !!n.exec_enabled) { await post(`/api/nodes/${n.id}/settings`, { exec_enabled: on }); n.exec_enabled = on; }
      }
      refresh();
    } else if (step === 2) {
      const cap = a.cap.trim().replace(/^\$/, ''), key = a.claude.trim() || a.openrouter.trim();
      if (cap && !(Number(cap) >= 0)) { toast('The monthly cap is a number of dollars, for example 25'); return false; }
      if (a.claude.trim()) body.anthropic_key = a.claude.trim();
      if (a.openrouter.trim()) body.openrouter_key = a.openrouter.trim();
      if (a.web !== !!s.chat_web_search) {
        body.chat_web_search = a.web;
        if (a.web) body.chat_search_with = 'local'; // the free search this step promises
      }
      // The cap first, so a new key is never saved without it. Untouched and without a key, nothing is sent.
      if (key ? Number(cap || 0) !== (s.monthly_cap_usd || 0) || !s.monthly_cap_asked : a.capTouched && Number(cap || 0) !== (s.monthly_cap_usd || 0)) { await post('/api/spending/cap', { cap_usd: Number(cap || 0) }); Object.assign(s, { monthly_cap_usd: Number(cap || 0), monthly_cap_asked: true }); }
    } else if (step === 3) {
      const n = {};
      if (a.ntfy.trim() !== (s.notify_ntfy_url || '')) n.ntfy_url = a.ntfy.trim();
      if (a.hook.trim() !== (s.notify_webhook_url || '')) n.webhook_url = a.hook.trim();
      if (Object.keys(n).length) body.notify = n;
    } else if (step === 4) {
      if (a.backup === !!s.backup_enabled && (!a.backup || (a.dir.trim() === (s.backup_dir || '') && !a.pass))) return true;
      const r = await post('/api/backup/schedule', { enabled: a.backup, dir: a.dir.trim(), passphrase: a.backup ? a.pass : '' });
      if (wiz) wiz.s = r;
    }
    if (Object.keys(body).length) { const r = await post('/api/settings', body); if (wiz) wiz.s = r; }
    if (step === 2) Object.assign(a, { claude: '', openrouter: '' });
    if (step === 4) a.pass = ''; // saved, so out of the page; what is typed in a step not saved yet stays
    return !!wiz;
  } catch (e) { toast(e.message, 8000); return false; }
}

$('wizard').addEventListener('input', (e) => {
  const t = e.target, k = t.dataset.wza;
  if (!wiz || !wiz.adv || !k || t.type === 'checkbox') return;
  wiz.a[k] = t.value;
  if (k === 'cap') wiz.a.capTouched = true;
  if (k === 'dir') wiz.a.dirShare = '';
});
$('wizard').addEventListener('change', (e) => {
  const t = e.target;
  if (!wiz || !wiz.adv) return;
  if (t.dataset.wzaExec) { wiz.a.exec[t.dataset.wzaExec] = t.checked; return; }
  if (!t.dataset.wza || t.type !== 'checkbox') return;
  wiz.a[t.dataset.wza] = t.checked;
  if (t.dataset.wza === 'backup') { wizRender(); $('wizard').querySelector('[data-wza=backup]').focus(); return; }
  t.nextSibling.textContent = t.checked ? ' on' : ' off';
});
$('wizard').addEventListener('click', async (e) => {
  const t = e.target.closest('[data-wza-act=test]');
  if (!t || !wiz || !wiz.adv) return;
  if (!wiz.a.ntfy.trim() && !wiz.a.hook.trim()) { toast('Enter an ntfy topic or a webhook address first'); return; }
  t.disabled = true;
  try { if (await wizAdvSave(3)) { await post('/api/notifications/test'); toast('Test sent'); } } catch (x) { toast(x.message, 8000); }
  t.disabled = false;
});
$('wiz-adv').onclick = () => wizOpen(null, true, true);
