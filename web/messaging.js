'use strict';
// Messaging apps: Settings → Integrations → Telegram and Discord (server side: messaging.go). An admin connects a bot; everyone
// links their own account with a code that works once. A bot's token is never sent back to the browser.

let mgApps = [];
let mgTimer = 0;
let mgFresh = 0; // when a bot was just connected: look again soon, until it says whether it works
const mgHow = {
  telegram: {
    steps: 'In the Telegram app, search for <a href="https://t.me/BotFather" target="_blank" rel="noopener noreferrer">@BotFather</a> and open that chat. It has a blue check mark; look-alikes without one are fakes. Send it <code>/newbot</code>, choose a name and then a username ending in <b>bot</b>, and copy the token it gives you.',
    place: '123456789:AA…', open: 'Open Telegram', cmd: '/start ', at: '@',
    sees: 'Task titles, plan steps, questions, your messages, the answers and every file you ask for pass through Telegram\'s servers and stay in that chat there. Bot chats are not end-to-end encrypted. Deleting a task or a chat in Outpost does not delete what was already sent.',
  },
  discord: {
    steps: 'In a web browser, not the Discord app, open the <a href="https://discord.com/developers/applications" target="_blank" rel="noopener noreferrer">Discord developer portal</a>, select <b>New Application</b>, open its <b>Bot</b> page, select <b>Reset Token</b> and copy the token. Nothing else there needs changing.',
    place: 'MTIz….Gabc….…', open: 'Open the bot in Discord', cmd: '', at: '',
    sees: 'Task titles, plan steps, questions, your messages, the answers and every file you ask for pass through Discord\'s servers and stay in that chat there. Messages to bots are not end-to-end encrypted. Deleting a task or a chat in Outpost does not delete what was already sent.',
  },
};
// What is sent without being asked for (msgLink.Send).
const mgSend = [
  ['needs', 'Replies plus what needs me', 'Everything about tasks you start or answer there. For anything else, only questions, plans to approve, pauses and failures.'],
  ['replies', 'Only replies', 'Answers to what you send there, and everything about tasks you start or answer there. Nothing else.'],
  ['all', 'Everything', 'Every event selected under Notifications.'],
];
const mgWho = (l) => `<b>${esc(l.name)}</b>${l.handle ? ` <span class="muted">(@${esc(l.handle)})</span>` : ''}`;
const mgLast = (l) => (l.last && !l.last.startsWith('0001') ? 'last message ' + ago(l.last) : 'no message yet');

function mgAccount(a) {
  const p = a.pending, how = mgHow[a.id];
  if (p && p.name) {
    return `<div class="mg-box mg-ask" role="group" aria-label="Confirm the account"><span>${mgWho(p)} sent your code. Is this you?</span><span class="mg-acts"><button type="button" data-mg="deny">Not me</button><button type="button" class="primary" data-mg="confirm" data-ext="${esc(p.ext)}">Link this account</button></span></div>`;
  }
  if (p) {
    const min = Math.max(1, Math.round((new Date(p.expires) - srvNow()) / 60000));
    const text = how.cmd + p.code;
    return `<div class="mg-box">${p.url ? `<a class="btn primary" href="${esc(p.url)}" target="_blank" rel="noopener noreferrer">${how.open}</a><span class="muted">${how.cmd ? 'or send this to the bot from your phone:' : 'and send it this message:'}</span>` : '<span class="muted">Send this to the bot:</span>'}<code class="mg-code">${esc(text)}</code><button type="button" class="small" data-mg="copy" data-text="${esc(text)}">Copy</button><p class="hint mg-wide">Works once, for the next ${min} ${min === 1 ? 'minute' : 'minutes'}. Then confirm here that it is you.</p></div>`;
  }
  if (a.me) {
    return `<div class="mg-row"><span>${mgWho(a.me)} <span class="muted">· linked ${ago(a.me.linked)} · ${mgLast(a.me)}</span></span><span class="spacer"></span><button type="button" class="small" data-mg="test">Send test</button><button type="button" class="small danger" data-mg="unlink">Unlink…</button></div>
      <label class="lbl" for="mg-send-${a.id}">Send me</label><select id="mg-send-${a.id}" data-mg-send>${mgSend.map(([v, n]) => `<option value="${v}"${v === a.me.send ? ' selected' : ''}>${n}</option>`).join('')}</select>
      <p class="hint">${(mgSend.find(([v]) => v === a.me.send) || mgSend[0])[2]} Task updates follow the events selected under Notifications.${me.role === 'admin' && a.me.send !== 'replies' ? ' As an admin you also get node, model, backup and update failures.' : ''} Send <code>/help</code> to the bot to see what else it does.</p>`;
  }
  return `<div class="mg-row"><button type="button" class="primary" data-mg="link">Link my account</button><span class="muted">Gives you a code to send to the bot.</span></div>`;
}
function mgCard(a) {
  const admin = me.role === 'admin', how = mgHow[a.id];
  let h = `<p class="hint">Hear about your tasks, approve plans, answer questions, get finished files and chat with your models from your phone, also away from home. The controller connects out to ${esc(a.name)}; nothing connects in, so no VPN or open port is needed.</p>`;
  if (!a.connected) {
    h += admin ? `<div class="lbl">1. ${how.steps}</div>
      <label for="mg-tok-${a.id}">2. Paste the bot token <span class="muted">· kept encrypted on the controller, never shown again</span></label><div class="btns mg-tok"><input id="mg-tok-${a.id}" type="password" placeholder="${how.place}" autocomplete="off"><button type="button" class="primary" data-mg="connect">Connect</button></div>
      <p class="hint">One bot serves everyone on this controller. Each person then links their own account.</p>`
      : `<p class="sub">Not set up yet. An admin connects a ${esc(a.name)} bot here first.</p>`;
    if (!admin) return h; // nothing is sent to anyone yet, and there is nothing to decide
  } else {
    h += `<div class="mg-row"><span><b>${how.at}${esc(a.bot)}</b> <span class="pill ${a.error ? 'st-failed' : a.trying ? '' : 'st-done'}">${a.error ? 'Not connected' : a.trying ? 'Connecting…' : 'Connected'}</span></span><span class="spacer"></span>${admin ? '<button type="button" class="small danger" data-mg="disconnect">Disconnect…</button>' : ''}</div>${a.error ? `<div class="note bad">${esc(a.error)}</div>` : ''}${a.invite ? `
      <p class="hint">Discord lets people write to the bot only when they share a server with it. A private server of your own is enough. ${admin ? `<a href="${esc(a.invite)}" target="_blank" rel="noopener noreferrer">Add the bot to a server</a>` : 'Ask an admin which server it is in'}. It needs no rights there and reads nothing but its direct messages.</p>` : ''}
      <div class="lbl">Your account</div>${mgAccount(a)}`;
    const ppl = a.people || [];
    if (admin && ppl.some((l) => !a.me || l.user !== a.me.user)) {
      h += `<details class="mg-ppl"${$('mg-ppl-' + a.id)?.open ? ' open' : ''} id="mg-ppl-${a.id}"><summary>Everyone linked <span class="muted">· ${ppl.length} ${ppl.length === 1 ? 'person' : 'people'}</span></summary>${ppl.map((l) => `<div class="mg-row"><span>${esc(l.person)}${a.me && l.user === a.me.user ? ' (you)' : ''} <span class="muted">·</span> ${mgWho(l)} <span class="muted">· ${mgLast(l)}</span></span><span class="spacer"></span>${a.me && l.user === a.me.user ? '' : `<button type="button" class="small danger" data-mg="unlink" data-user="${esc(l.user)}" data-name="${esc(l.person)}">Unlink…</button>`}</div>`).join('')}</details>`;
    }
  }
  return h + `<div class="note warn"><b>What ${esc(a.name)} can see.</b> ${how.sees}</div>`;
}
function mgRender() {
  for (const a of mgApps) { // the state shows on a closed card too
    const p = $('mg-state-' + a.id); if (!p) continue;
    const [st, text] = !a.connected ? ['pending', 'Not set up'] : a.error ? ['failed', 'Not connected'] : a.trying ? ['running', 'Connecting…'] : a.me ? ['succeeded', 'On'] : ['pending', 'Not linked'];
    p.className = 'pill st-' + st; p.textContent = text;
  }
  for (const a of mgApps) { const c = $('mg-' + a.id); if (c && mgHow[a.id] && (a.connected || !($('mg-tok-' + a.id) || {}).value)) setHTML(c, mgCard(a)); } // a token being typed stays
  clearTimeout(mgTimer);
  if (mgApps.some((a) => a.pending || a.trying) || Date.now() - mgFresh < 20000) mgTimer = setTimeout(mgPoll, 2500);
}
function mgPoll() {
  if (page !== 'settings') return; // opening Settings again reads it again
  if (document.hidden) { mgTimer = setTimeout(mgPoll, 2500); return; }
  mgLoad();
}
async function mgLoad() {
  if (!me.name) return;
  try { mgApps = (await api('/api/messaging')).apps || []; } catch (e) { return; }
  mgRender();
}
document.querySelectorAll('.mg-card').forEach((card) => {
  const app = card.dataset.app, url = '/api/messaging/' + app;
  const go = async (path, body, said) => {
    try { const r = await post(url + path, body || {}); if (r.apps) { mgApps = r.apps; mgRender(); } if (said) toast(said); return true; } catch (e) { toast(e.message); mgLoad(); return false; }
  };
  card.addEventListener('keydown', (e) => { if (e.key === 'Enter' && e.target.id === 'mg-tok-' + app) { e.preventDefault(); card.querySelector('[data-mg=connect]').click(); } });
  card.addEventListener('change', (e) => { if (e.target.matches('[data-mg-send]')) go('/send', { send: e.target.value }, 'Saved'); });
  card.addEventListener('click', async (e) => {
    const b = e.target.closest('[data-mg]'); if (!b || b.disabled) return;
    const name = (mgApps.find((a) => a.id === app) || {}).name || app;
    const act = b.dataset.mg;
    if (act === 'copy') { try { await copyText(b.dataset.text); toast('Copied'); } catch (e) { toast('Select the code and copy it'); } return; }
    if (act === 'disconnect' && !await askConfirm(`Disconnect the ${name} bot? Everyone's link ends and nothing more is sent. To use it again, connect a bot and link each account again.`, { ok: 'Disconnect', danger: true })) return;
    if (act === 'unlink' && !await askConfirm(b.dataset.user ? `Unlink ${b.dataset.name}'s ${name} account? It gets nothing more from Outpost.` : `Unlink your ${name} account? It gets nothing more from Outpost.`, { ok: 'Unlink', danger: true })) return;
    b.disabled = true;
    try {
      switch (act) {
        case 'connect': {
          const token = $('mg-tok-' + app).value.trim();
          if (!token) { toast('Paste the bot token first'); break; }
          mgFresh = Date.now();
          await go('/bot', { token }, 'Bot connected');
          break;
        }
        case 'disconnect': await go('/bot', { token: '' }, 'Bot disconnected'); break;
        case 'link': await go('/link'); break;
        case 'confirm': await go('/confirm', { yes: true, ext: b.dataset.ext }, 'Account linked'); break;
        case 'deny': await go('/confirm', { yes: false }, 'Not linked. The code no longer works'); break;
        case 'unlink': await go('/unlink', { user: b.dataset.user || '' }, 'Account unlinked'); break;
        case 'test': await go('/test', {}, 'Test sent'); break;
      }
    } finally { b.disabled = false; }
  });
});
