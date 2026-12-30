'use strict';
// Slash commands in the chat box (plain chats and project conversations share it): typing "/" lists the commands,
// "/help" shows a card with the commands, the chat actions, the keyboard shortcuts and the attachment tips.
// Everything here runs in the browser: no model is called and nothing is sent to a node.
// Register a command with chatCommand(name, description, run, opts); it then shows in the "/" list and in /help by itself.
//   opts.args  a short hint for what follows the name, for example '<node>'
//   opts.admin true hides the command from people who are not admins
//   opts.when  optional () => bool, false hides the command (for example outside a project)
// run(argText) is called with the text after the name. Unknown "/words" are sent as an ordinary message.
const CHAT_COMMANDS = [];
function chatCommand(name, desc, run, opts) { CHAT_COMMANDS.push({ name, desc, run, args: (opts && opts.args) || '', admin: !!(opts && opts.admin), when: (opts && opts.when) || null }); }
const chatCommandsNow = () => CHAT_COMMANDS.filter((c) => (!c.admin || (typeof me !== 'undefined' && me && me.role === 'admin')) && (!c.when || c.when()));

let cmdSel = 0, cmdMenuOpen = false;
// The command typed in the box ("/help", "/help extra"), or null for ordinary text.
function chatCommandParse(text) {
  const m = /^\/([a-z0-9][\w-]*)(?:\s+([\s\S]*))?$/i.exec(text.trim()); // skill names may start with a digit (3d-modeling)
  if (!m) return null;
  const c = chatCommandsNow().find((x) => x.name === m[1].toLowerCase());
  return c ? { cmd: c, arg: (m[2] || '').trim() } : null;
}
// Called by chatSend before anything else; true means the text was a command and has been handled.
function chatCommandRun(text) {
  const p = chatCommandParse(text);
  if (!p) return false;
  const ta = $('chat-text');
  ta.value = ''; ta.style.height = ''; cmdMenuClose();
  p.cmd.run(p.arg);
  return true;
}

function cmdMatches() {
  const v = $('chat-text').value;
  if (!/^\/[\w-]*$/.test(v)) return [];
  const q = v.slice(1).toLowerCase();
  return chatCommandsNow().filter((c) => c.name.startsWith(q)).sort((a, b) => (b.name === q) - (a.name === q)); // a full name comes first, so /task is not taken for /tasks
}
function cmdMenuClose() { cmdMenuOpen = false; const m = $('chat-cmd-menu'); m.classList.add('hidden'); m.innerHTML = ''; m._h = null; $('chat-text').removeAttribute('aria-activedescendant'); }
function cmdMenuRender() {
  const list = cmdMatches();
  if (!list.length) { cmdMenuClose(); return; }
  cmdSel = Math.min(cmdSel, list.length - 1);
  cmdMenuOpen = true;
  const m = $('chat-cmd-menu');
  setHTML('chat-cmd-menu', list.map((c, i) => `<button type="button" role="option" id="cmd-opt-${i}" class="cmd-opt${i === cmdSel ? ' on' : ''}" aria-selected="${i === cmdSel}" data-cmd="${esc(c.name)}"><b>/${esc(c.name)}</b>${c.args ? ` <span class="muted">${esc(c.args)}</span>` : ''} <span class="sub">${esc(c.desc)}</span></button>`).join(''));
  m.classList.remove('hidden');
  $('chat-text').setAttribute('aria-activedescendant', 'cmd-opt-' + cmdSel);
}
// Put "/name " in the box (or run it straight away when it takes no argument).
function cmdPick(name) {
  const c = chatCommandsNow().find((x) => x.name === name), ta = $('chat-text');
  if (!c) return;
  if (!c.args) { ta.value = '/' + c.name; chatCommandRun(ta.value); ta.focus(); return; }
  ta.value = '/' + c.name + ' '; cmdMenuClose(); ta.focus(); ta.setSelectionRange(ta.value.length, ta.value.length);
}
$('chat-text').addEventListener('input', () => { cmdSel = 0; cmdMenuRender(); });
$('chat-text').addEventListener('blur', () => setTimeout(cmdMenuClose, 150));
$('chat-cmd-menu').addEventListener('mousedown', (e) => e.preventDefault()); // keep the focus in the box
$('chat-cmd-menu').addEventListener('click', (e) => { const b = e.target.closest('[data-cmd]'); if (b) cmdPick(b.dataset.cmd); });
// Capture phase on the document so these keys win over the box's own Enter-sends handler.
document.addEventListener('keydown', (e) => {
  if (e.target !== $('chat-text') || composing(e)) return;
  if (cmdMenuOpen) {
    const list = cmdMatches(), n = list.length;
    if (!n) { cmdMenuClose(); return; }
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') { e.preventDefault(); e.stopPropagation(); cmdSel = (cmdSel + (e.key === 'ArrowDown' ? 1 : n - 1)) % n; cmdMenuRender(); return; }
    if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); cmdMenuClose(); return; }
    if (e.key === 'Tab' && !e.shiftKey) { e.preventDefault(); e.stopPropagation(); const v = $('chat-text').value; $('chat-text').value = '/' + list[cmdSel].name + (list[cmdSel].args ? ' ' : ''); cmdMenuRender(); return; }
    // Enter on a half-typed name picks the highlighted command; on a full name the normal send runs it.
    if (composerEnterSends(e) && $('chat-text').value.slice(1).toLowerCase() !== list[cmdSel].name) { e.preventDefault(); e.stopPropagation(); cmdPick(list[cmdSel].name); }
  }
}, true);

// The help card sits above the box until closed; /help again, Esc in the box or ✕ closes it.
function chatHelpClose() { setHTML('chat-cmd', ''); }
function chatHelpShow() {
  const key = (k) => `<kbd>${k}</kbd>`, send = chatCtrlSend() ? 'Ctrl+Enter' : 'Enter', nl = chatCtrlSend() ? 'Enter' : 'Shift+Enter';
  const touch = chatTouch();
  const row = (a, b) => `<div class="help-row"><span class="help-k">${a}</span><span class="sub">${b}</span></div>`;
  const cmds = chatCommandsNow().map((c) => row(`<b>/${esc(c.name)}</b>${c.args ? ` <span class="muted">${esc(c.args)}</span>` : ''}`, esc(c.desc))).join('');
  const inProject = !!chatProject;
  const actions = [
    ['＋ menu', 'Attach images or documents, turn on Run code, search Artifacts, or start an image or 3D model' + (inProject ? ' (image and 3D are in plain chats)' : '')],
    ['Model cards', 'Choose Auto or one node to answer; Auto loads a model by what the message needs'],
    inProject ? ['Start as a task, Research', 'In the ＋ menu, for one message: a task is planned, built and tested; Research reads the web and your files for a report']
      : ['Ask | Task | Research', 'The switch above the box: Ask answers, Task starts a task from the message, Research reads the web and your files for a report'],
  ].map((r) => row(`<b>${r[0]}</b>`, r[1])).join('');
  const keys = [
    [key(send), 'send'], [key(nl), 'new line'], [`${key('↑')} in an empty box`, 'bring back your last message'],
    [`${key('Ctrl')}+${key('B')} / ${key('I')}`, 'bold / italic'], [key('Tab'), 'indent a list line (Shift+Tab outdents)'],
    [key('Esc'), 'close this card or the command list'],
  ].map((r) => row(r[0], r[1])).join('');
  const tips = [
    'Attach with ＋, or drop files anywhere on the chat window.',
    'Images need a vision model; Outpost tells you when the chosen node has none.',
    'Documents, JSON and text or code files are read as text and sent with your message.',
    'Large files are better put in Artifacts, which any chat can search.',
  ].map((t) => `<li class="sub">${t}</li>`).join('');
  setHTML('chat-cmd', `<div class="skill-card help-card" role="region" aria-label="Chat help"><div class="rowline"><b>Chat help</b><span class="sub">Type / to list commands</span><span class="spacer"></span><button type="button" class="link-btn" data-help="close" aria-label="Close help">✕</button></div>
    <div class="help-h">Commands</div>${cmds}
    <div class="help-h">In the box</div>${actions}
    ${touch ? '' : `<div class="help-h">Keys</div>${keys}`}
    <div class="help-h">Attachments</div><ul class="help-tips">${tips}</ul></div>`);
}
$('chat-cmd').addEventListener('click', (e) => { if (e.target.closest('[data-help=close]')) { chatHelpClose(); $('chat-text').focus(); } });
document.addEventListener('keydown', (e) => { if (e.key === 'Escape' && !e.defaultPrevented && $('chat-cmd').firstChild && e.target === $('chat-text')) { e.preventDefault(); chatHelpClose(); } });

chatCommand('help', 'Show the commands, chat actions, keys and attachment tips', () => { if ($('chat-cmd').firstChild) chatHelpClose(); else chatHelpShow(); });
chatCommand('new', 'Start a new chat', () => chatNew());
chatCommand('load', 'Load a model on a node (asks first before a download or a removal)', (arg) => chatSlashLoad('/load' + (arg ? ' ' + arg : '')), { args: '[model] [on <node>]', admin: true });

// Cluster commands (cluster_tools.go, chat_commands.go): the server runs them as you, with no model and no ask card.
// The command and its result stay in the conversation, so the model sees them on the next turn.
async function chatServerCommand(name, arg) {
  const text = '/' + name + (arg ? ' ' + arg : ''), from = chatWant || '', proj = chatProject;
  const here = () => (chatWant || '') === from && chatProject === proj;
  try {
    if (!chatCur && from) { // the chat on this page has not loaded: never start another one instead
      await chatLoad(from);
      if (!chatCur || !here()) throw new Error('This chat has not loaded yet, so nothing was run. Try again in a moment.');
    }
    if (!chatCur) {
      const r = await post('/api/chats', { text, command: true, ...chatNewOptions() });
      chatBoxDone('', from, r.id, proj); // what was typed since, and files and a skill picked for the first message, are for it
      if (!chatVisible() || !here()) { toast('The new chat has started. It is in the list.', 4000); chatListChanged(); return; } // something else was opened meanwhile
      if (EMBED) { location.replace(`#/projects/${chatProject}/chats/${r.id}`); embedTell({ thread: r.id }); return; }
      location.hash = chatProject ? `#/projects/${chatProject}/chats/${r.id}` : '#/chat/' + r.id;
      return;
    }
    const id = chatCur.id;
    await post(`/api/chats/${id}/command`, { text });
    await chatLoad(id);
    if (chatProject) chatListChanged();
  } catch (e) { // refused, for example while another command runs: what was typed goes back in the box
    toast(e.message);
    if (!here()) BoxKeep.add(proj + '/' + from, text); else if (!$('chat-text').value) $('chat-text').value = text;
  }
}
chatCommand('status', 'Nodes, loaded models, running tasks', (a) => chatServerCommand('status', a));
chatCommand('models', 'Library models and where each is loaded', (a) => chatServerCommand('models', a));
chatCommand('tasks', 'Your recent tasks', (a) => chatServerCommand('tasks', a), { args: '[how many]' });
chatCommand('task', 'One task: questions, plan, progress', (a) => chatServerCommand('task', a), { args: '<id>' });
chatCommand('files', "A task's files, or one file", (a) => chatServerCommand('files', a), { args: '<task> [path]' });
chatCommand('start', 'Start a task with the local planner', (a) => chatServerCommand('start', a), { args: '<request>', when: () => !chatProject });
chatCommand('unload', "Unload a node's model", (a) => chatServerCommand('unload', a), { args: '<node>', admin: true });
chatCommand('ssh', 'Run a command on a saved SSH server', (a) => chatServerCommand('ssh', a), { args: '<server> <command>', admin: true, when: () => !chatProject });
