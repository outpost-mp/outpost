'use strict';
// Chat page. Plain script, no modules: shares globals with app.js and loads after it (see index.html).

// ---------- chat (chat.go) ----------
let chatESAt = 0, chatConnLost = false, chatES = null, chatESId = '', chatCur = null, chatLive = {}, chatLast = null, chatPickOpen = false, chatEditing = null, chatReplyTo = '', chatPendingInstr = null, chatPendingRun = null, chatPendingNet = false, chatPendingStash = [];
// The conversation view serves two pages: the Chat page (chats with no project) and the project page, where it
// is moved into the middle of the page (project.js pjPlaceChat). chatProject is the project id while it shows one
// of a project's conversations; chatWant is the chat id it should show ('' is a new, empty one).
let chatProject = '', chatWant = '';
const chatVisible = () => page === 'chat' || (page === 'project' && !!chatProject);
const chatShows = (id) => chatWant === id && chatVisible();
// On a phone: Enter makes a new line (the Send button sends); Ctrl+Enter still sends from a keyboard.
const chatTouch = () => window.matchMedia('(pointer: coarse)').matches;
const chatPhone = () => window.matchMedia('(max-width: 700px)').matches;
// Files and a skill picked for the next message, and the card made from it, stay with the chat they were picked in, like the
// text (BoxKeep). chatAlong names that chat ("project/?" until it is known); chatDrops counts the times they were let go.
let chatAlong = '/?', chatDrops = 0;
function chatLeave(to) {
  const was = chatAlong;
  chatAlong = to;
  if (to === was || (was.endsWith('/?') && to.startsWith(was.slice(0, -1)))) return;
  chatDrops++;
  if (speechMic.st !== 'idle' && speechMic.left === null) speechMic.left = was;
  const c = skillCardState, box = $('chat-text');
  if (c && c.typed && !c.done && c.prompt.trim()) box.value = box.value.trim() ? box.value.trimEnd() + '\n\n' + c.prompt : c.prompt; // back in the box it came from: BoxKeep saves it next
  skillCardState = chatSkill = chatUserSkill = null;
  chatImg.clear();
  $('nt-files').value = ''; $('nt-files').dispatchEvent(new Event('change')); // what Task mode attached
  skillRender();
}
// What was set for a chat not started yet stays with it, as the text and the files do, while another page is looked at.
function chatPendingReset() { chatPendingInstr = null; chatPendingRun = null; chatPendingNet = false; chatPendingStash = []; if (typeof cnPending !== 'undefined') cnPending = []; }
// to is the chat that is opened next; without it, the project page does not know yet which one that will be.
function chatReset(to = (pageArg || '') + '/?') { chatCur = null; chatNewFor = chatNewId = ''; chatFromId = ''; chatNodeFor = ''; chatTyped = {}; chatLive = {}; chatLast = null; chatPickOpen = false; chatEditing = null; chatSaid = null; chatPromptKey = ''; chatReplySet(''); chatReactNote = null; if (to !== chatAlong) chatPendingReset(); taskPick = null; chatLeave(to); } // a paid model picked for a task here stays here
async function chatOpen(id) {
  chatReset('/' + (id || '')); chatProject = ''; chatWant = id || ''; chatQueueLeave(chatWant);
  if (chatNodeAway()) $('chat-node').value = 'auto'; // the last chat waits for its node, another one does not
  pjModeSet('ask', true);
  chatPlaceholder(); BoxKeep.open();
  $('chat-title').textContent = 'New chat';
  chatChrome();
  fillChatNodes();
  if (id) await chatLoad(id); else { chatPickRender(); chatButtons(); }
  setTimeout(() => $('chat-text').focus(), 0);
}
// Open a conversation of a project (id '' is a new one): the same view, with the project's planner as the default model.
async function chatOpenProject(pid, id) {
  chatReset(pid + '/' + (id || '')); chatProject = pid; chatWant = id || ''; chatQueueLeave(chatWant);
  chatPlaceholder(); BoxKeep.open();
  $('chat-title').textContent = EMBED_PARENT ? 'New thread' : 'New chat';
  pjModeSet('ask', true);
  chatChrome();
  fillChatNodes();
  $('chat-node').value = 'planner';
  if (id) await chatLoad(id); else { chatPickRender(); chatButtons(); }
}
// What differs between a plain chat and a project conversation in the header and composer.
function chatChrome() {
  const proj = !!chatProject;
  $('chat-main').classList.toggle('in-project', proj);
  $('pj-mode').classList.toggle('hidden', proj); // a project decides that itself; the ＋ menu says it outright (chatskills.js)
  $('chat-note').classList.add('hidden'); // the wait rule shows in the answer while a chat waits for a node
  // In a project the chat's own top row (title, Instructions, New thread) joins the project's header, so the page has
  // one header row; a plain chat, and a thread in the pane (its own page), keep it above the messages.
  const top = document.querySelector('.chat-top'), bar = document.querySelector('.pj-bar');
  if (proj && !EMBED && bar) { if (top.parentNode !== bar) bar.insertBefore(top, bar.querySelector('.task-bar-tools')); }
  else if (top.parentNode !== $('chat-main')) $('chat-main').prepend(top);
  setHTML('chat-new', proj ? '＋ <span class="hide-ph">New thread</span>' : '＋ <span class="hide-ph">New chat</span>');
  chatPlaceholder();
}
// Model choice: Auto (the strongest free node) or a node with a model ready.
function chatChoices() {
  const nodes = (state ? state.nodes : []).filter((n) => n.online && n.heartbeat && n.heartbeat.loaded_model);
  // The dot is grey when nothing could answer: no loaded model and no node that may load one for Auto.
  const canAnswer = nodes.length > 0 || (state ? state.nodes : []).some((n) => n.online && n.chat_switch);
  const auto = { id: 'auto', t: 'Auto (local, strongest free node)', s: 'The best free node picks up your message', tone: canAnswer ? 'on' : 'needs', note: '' };
  const research = { id: 'research', t: 'Research (across nodes)', s: 'Splits the question, searches the web on several nodes, writes a report with sources', tone: canAnswer ? 'on' : 'needs', note: 'web' };
  const lead = [auto, research];
  if (chatProject) lead.unshift({ id: 'planner', t: pjPlannerLabel(), s: "Answers with this project's planner (project settings → Planner)", tone: canAnswer || (state && (state.has_claude_key || state.has_openrouter_key)) ? 'on' : 'needs', note: 'planner' });
  return lead.concat(nodes.map((n) => {
    const h = n.heartbeat, busy = h.inference_busy > 0, paused = h.paused;
    return { id: n.id, t: h.loaded_model, s: nodeName(n), tone: busy || paused ? 'needs' : 'on', note: paused ? 'paused' : busy ? 'busy' : h.inference_ready === false ? 'loading' : 'local' };
  }));
}
// Models grouped: one entry per loaded model with the nodes that have it. A model on several nodes answers
// from any free one ("model:<name>"); on a single node the choice is that node.
const chatLeadCount = () => (chatProject ? 3 : 2);
function chatModelGroups() {
  const by = new Map();
  chatChoices().slice(chatLeadCount()).forEach((c) => { if (!by.has(c.t)) by.set(c.t, []); by.get(c.t).push(c); });
  return [...by].map(([name, nodes]) => {
    const free = nodes.filter((c) => c.tone === 'on' && c.note !== 'loading').length;
    return { name, nodes, free, id: nodes.length > 1 ? 'model:' + name : nodes[0].id };
  });
}
let chatSpecific = false; // the list of specific models and nodes is open in the picker
function fillChatNodes() {
  const cur = $('chat-node').value || (chatCur && chatCur.node) || (chatProject ? 'planner' : 'auto');
  const groups = chatModelGroups().filter((g) => g.nodes.length > 1);
  setHTML('chat-node', chatChoices().map((c) => `<option value="${esc(c.id)}">${esc(c.id === 'auto' || c.id === 'research' || c.id === 'planner' ? c.t : `${c.t} on ${c.s}`)}</option>`)
    .concat(groups.map((g) => `<option value="${esc(g.id)}">${esc(g.name)} (any of ${g.nodes.length} nodes)</option>`)).join(''));
  chatNodeSet(cur); pickButton();
  if (chatCur && chatNodeLate === chatCur.id) chatNodeFromChat();
  if (typeof pjResearchOpt === 'function') pjResearchOpt();
  if (!chatCur && chatVisible()) chatPickRender();
}
// Empty state: one card per way to answer; picking one sets the model box under the composer.
// First-run checklist in the middle of an empty chat, in place of the "no node" line: live from state, each
// step has its own button and a ✕ to dismiss it (remembered in this browser). It goes away once a node has a
// model ready. The key step is optional: a node plans for free.
let setupGone = [];
try { setupGone = JSON.parse(localStorage.getItem('outpost.setupDismissed') || '[]'); } catch (e) { /* storage blocked */ }
function setupDismiss(id) {
  if (!setupGone.includes(id)) setupGone.push(id);
  try { localStorage.setItem('outpost.setupDismissed', JSON.stringify(setupGone)); } catch (e) { /* storage blocked */ }
  chatPickRender();
}
function setupCardHTML() {
  if (!state) return '';
  const online = state.nodes.filter((n) => n.online);
  const hasNode = online.length > 0, hasModel = workerCount() > 0, hasKey = state.has_claude_key || state.has_openrouter_key;
  if (hasNode && hasModel) return '';
  const admin = !!(me && me.role === 'admin'); // others see what is missing, without buttons that only an admin can use
  const target = online.find((n) => !(n.heartbeat && n.heartbeat.loaded_model)) || online[0];
  const row = (id, done, text, action) => (done || !setupGone.includes(id))
    ? `<li class="${done ? 'done' : ''}"><span class="tick" aria-hidden="true">${done ? '✓' : '○'}</span><span class="st">${text}</span>${action || ''}${done ? '' : `<button type="button" class="setup-x" data-act="setup-dismiss" data-id="${id}" aria-label="Dismiss this step" title="Dismiss this step">✕</button>`}</li>` : '';
  // Live state of the model row: what a node is doing now (same data as the Nodes tab), or why it stopped.
  const modelLive = (() => {
    for (const n of online) {
      const o = state.ops && state.ops[n.id];
      if (!o || !o.op) continue;
      const lf = o.last_failure && (srvNow() - new Date(o.last_failure.at)) < 3600000 ? o.last_failure : null;
      if (lf) return { err: lf.error, node: n };
      if (o.state === 'failed' && (srvNow() - new Date(o.updated)) < 3600000) return { err: o.error, node: n };
    }
    for (const n of online) {
      const o = state.ops && state.ops[n.id];
      if (o && ['runtime', 'model.push', 'model.fetch', 'model.load'].includes(o.op) && opActive(n)) return { o, node: n };
    }
    const n = online.find((x) => x.heartbeat && x.heartbeat.loaded_model && x.heartbeat.inference_ready === false);
    return n ? { o: { op: 'model.load', state: 'loading', target: n.heartbeat.loaded_model }, node: n } : null;
  })();
  const liveHTML = (l) => {
    if (l.err) return `<div class="setup-live bad"><span>Model setup on ${esc(nodeName(l.node))} failed: ${esc(l.err)}</span></div>`;
    const o = l.o, what = { runtime: 'Installing llama.cpp', 'model.push': 'Copying the model to the node', 'model.fetch': 'Downloading from Hugging Face', 'model.load': 'Loading model into memory' }[o.op] || o.op;
    const pct = o.bytes_total ? 100 * o.bytes_done / o.bytes_total : (o.state === 'loading' ? 100 : 0);
    const nums = o.bytes_total ? ` ${Math.round(pct)}% (${bytes(o.bytes_done)} of ${bytes(o.bytes_total)})` : '…';
    const wait = o.op === 'model.load' ? 'Waiting for the model to start answering.' : o.op === 'runtime' ? 'The model downloads next.' : 'It loads when the download finishes.';
    return `<div class="setup-live"><span>${esc(what)}${o.target ? ' · ' + esc(o.target) : ''}${nums}</span>${bar(pct, 'good')}<span class="hint">${wait} Details on the <a href="#/nodes">Nodes</a> page.</span></div>`;
  };
  const steps = [
    row('node', hasNode, hasNode ? `${online.length} node${online.length === 1 ? '' : 's'} online` : state.nodes.length ? 'A node to run models on (yours are offline)' : 'A node to run models on', hasNode ? '' : !admin ? '<span class="hint">an admin adds it</span>' : `<button class="small primary" data-act="setup-add">Add a node</button>${state.nodes.some((n) => n.local) ? '' : ' <button class="small" data-act="setup-local">Use this controller</button>'}`),
    row('model', hasModel, hasModel ? 'A model is ready' : 'A model loaded on a node' + (modelLive ? liveHTML(modelLive) : ''), hasModel ? '' : !admin ? '<span class="hint">an admin loads it</span>' : hasNode ? `${modelLive && !modelLive.err ? '' : `<button class="small primary" data-act="best" data-id="${esc(target.id)}">Pick a model for ${esc(nodeName(target))}</button>`}` : '<span class="hint">after a node is online</span>'),
    admin && row('key', hasKey, hasKey ? 'Cloud key saved' : 'Optional: a Claude or OpenRouter key. Not needed, a node plans for free.', hasKey ? '' : '<a class="small" href="#/settings">Settings</a>'),
  ].filter(Boolean);
  if (!steps.length) return '';
  return `<div class="setup chat-setup"><b>Get ready for your first task</b><ul class="steps">${steps.join('')}</ul></div>`;
}
function chatPickRender() {
  $('chat-main').classList.toggle('chat-fresh', !chatCur && !chatProject); // a new plain chat: the message box sits mid-page under the model choice (style.css, .chat-fresh)
  if (chatCur) return;
  chatJumpSync(); // the chat left behind may have been scrolled up
  const sel = $('chat-node').value || 'auto', ch = chatChoices(), groups = chatModelGroups(), ready = groups.length;
  const card = (c, extra) => `<button type="button" class="mcard ${c.id === sel ? 'sel' : ''}" data-model="${esc(c.id)}" aria-pressed="${c.id === sel}"><span class="tdot ${c.tone === 'on' ? 'work' : 'needs'}"></span><span class="mt">${esc(c.t)}</span><span class="mr">${c.id === sel ? '✓ selected' : esc(c.note)}</span><span class="ms">${esc(c.s)}${extra || ''}</span></button>`;
  // Research is a mode of the message box (Ask | Task | Research), as in a project, so it is not a card here.
  const lead = ch.slice(0, chatLeadCount()).filter((c) => c.id !== 'research').map((c) => card(c));
  // Specific models and nodes live behind one link under Auto, so the page stays short.
  const opt = (id, label, note, on) => `<button type="button" class="mpick-n ${on ? 'sel' : ''}" data-model="${esc(id)}" aria-pressed="${on}">${esc(label)}${note ? `<span class="mpn-note"> · ${esc(note)}</span>` : ''}</button>`;
  const rows = groups.map((g) => {
    if (g.nodes.length === 1) { const n = g.nodes[0]; return `<div class="mpick-row"><span class="mpick-m">${esc(g.name)}</span><div class="mpick-chips">${opt(n.id, n.s, n.note !== 'local' ? n.note : '', n.id === sel)}</div></div>`; }
    return `<div class="mpick-row"><span class="mpick-m">${esc(g.name)}</span><div class="mpick-chips">${opt(g.id, 'Any free node', g.free + ' of ' + g.nodes.length + ' free', g.id === sel)}${g.nodes.map((n) => opt(n.id, n.s, n.note !== 'local' ? n.note : '', n.id === sel)).join('')}</div></div>`;
  }).join('');
  const picked = ch.slice(chatLeadCount()).concat(groups.filter((g) => g.nodes.length > 1).map((g) => ({ id: g.id, t: g.name, s: 'any free node' }))).find((c) => c.id === sel);
  const label = picked ? `${picked.t} · ${picked.s}` : '';
  const specific = ready ? `<div class="mpick"><button type="button" class="link-btn" data-specific="1" aria-expanded="${chatSpecific}">${picked ? `Using ${esc(label)} · change…` : 'Pick a specific model…'}</button>${chatSpecific ? `<div class="mpick-list">${rows}${chatLoadMore()}</div>` : ''}</div>` : '';
  // A project page picks who answers in the box under the text (Ask | Task | Research and the model list), so it shows no cards.
  const pickHTML = chatProject ? `<p class="hint chat-ready">${ready} ${ready === 1 ? 'model' : 'models'} ready</p>`
    : pjMode === 'task' ? '<h1 class="chat-hello">Describe the work, or start from an example</h1>' // who plans is picked in the message box
    : `<h1 class="chat-hello">Ask a question, or switch to Task for bigger work</h1><div class="chat-pick-h"><span>Answer with</span><span class="grow"></span><span>${ready} ${ready === 1 ? 'model' : 'models'} ready</span></div><div class="chat-pick">${lead.join('')}${specific}</div>`;
  setHTML('chat-msgs', pjEmptyHead() + pickHTML
    + (pjMode === 'task' ? startersHTML() : '')
    + (ready ? '' : (setupCardHTML() || (() => {
      const first = (state ? state.nodes : []).find((n) => n.online), admin = !!(me && me.role === 'admin');
      return first && !admin ? '<p class="chat-none">No model is loaded yet. Ask an admin to load one.</p>' : first ? `<p class="chat-none">No model is loaded yet. <button type="button" class="small primary" data-act="best" data-id="${esc(first.id)}">Set up a model on ${esc(nodeName(first))}</button><br><span class="hint">Outpost suggests the best one that fits that machine; you confirm before anything downloads.</span></p>`
        : !admin ? '<p class="chat-none">No node is online yet. Ask an admin to add one.</p>' : '<p class="chat-none">No node is online yet. <a href="#/nodes">Add one on the Nodes page</a>, then ask.</p>';
    })())));
  if (pjMode === 'task') renderSaved();
}
let chatNodeLate = ''; // the chat that was here before the list of nodes was: its model is put in the box once that list comes
// A project conversation that last used research goes back to the planner: Research is chosen per message there.
function chatNodeFromChat() {
  chatNodeLate = state ? '' : chatCur.id;
  if (state) chatNodeFor = chatCur.id;
  const want = chatProject && chatCur.node === 'research' ? 'planner' : chatCur.node;
  chatNodeSet(want); askOnce = !(want || '').startsWith('cloud:'); // a paid model saved with the chat is for the whole chat
  pickButton();
  pjModeFromNode(); // a plain chat that last used research opens with the Research switch on
}
let chatNodeFor = ''; // the chat whose own model and Ask/Research choice were put in the box; after that it is the person's to change
let chatAgain = 0, chatLoadBad = false, chatLoadSeq = 0, chatLoadShown = 0; // answers can overtake each other on a slow link: an older one is not shown over a newer
async function chatLoad(id) {
  let c;
  const seq = ++chatLoadSeq;
  try { c = await api('/api/chats/' + id); } catch (e) {
    if (e.message === SIGNED_OUT) return; // the sign-in page is up
    if (e.status === 404 && chatShows(id) && chatCur && chatCur.id === id) { chatGone(); return; }
    if (e.status === 404 && chatShows(id) && chatProject && id !== pjMainChat()) { // a link to a thread that was deleted since
      const say = 'That conversation was deleted.', go = '#/projects/' + chatProject;
      if (EMBED) embedTell({ changed: true, go, say }); else { if (pjConvSel === id) pjConvSel = ''; chatWant = ''; toast(say); location.replace(go); }
      return;
    }
    if (e.message === NO_ANSWER && chatShows(id)) { clearTimeout(chatAgain); chatAgain = setTimeout(() => { if (chatShows(id)) chatLoad(id); }, 3000); } // the news that brought us here comes only once
    if (chatShows(id)) { if (chatCur && chatCur.id === id) { if (!chatLoadBad || e.message !== NO_ANSWER) toast(e.message); chatLoadBad = true; } else setHTML('chat-msgs', `<p class="error-msg">${esc(e.message)}</p>`); } // a conversation that is on screen stays there
    return;
  }
  if (!chatShows(id) || seq < chatLoadShown) return;
  chatLoadShown = seq; clearTimeout(chatAgain); chatLoadBad = false;
  chatQueueLeave(id);
  chatCur = c; chatNewMark(c);
  chatQueueRestore(c);
  if (!c.busy) chatLast = null;
  // Only once: a chat loads again whenever something in it changes, and that must not undo a choice made for the next message.
  if (chatNodeFor !== id) chatNodeFromChat();
  $('chat-title').textContent = chatCur.title || (chatProject ? 'Project chat' : 'Chat');
  chatEditBack(id);
  chatEditRescue();
  chatRender();
  seenNow();
  chatStream(id);
  if (chatProject && typeof pjConvChanged === 'function') pjConvChanged(chatCur);
  chatQueueFlush();
}
// chatBoxAdd puts text back in the box, under what is already there.
function chatBoxAdd(text) {
  const box = $('chat-text');
  box.value = box.value.trim() ? box.value.trimEnd() + '\n\n' + text : text;
  box.dispatchEvent(new Event('input'));
}
// chatBoxDone empties the box once its text was taken. text is what was sent, from chat id; the answer can take a while, so
// what was typed after it stays, and so does the box of another chat opened meanwhile. made is the chat that a message in a
// new one started: what was typed after it belongs there.
function chatBoxDone(text, id, made, proj = chatProject) {
  const box = $('chat-text');
  if (id !== undefined && ((chatWant || '') !== id || chatProject !== proj)) { BoxKeep.sent(proj + '/' + id, text); return; }
  if (text !== undefined && box.value.startsWith(text)) box.value = box.value.slice(text.length).trimStart();
  else if (text === undefined) box.value = '';
  box.style.height = ''; sendIdDone(box);
  if (text && text.trim()) composerLast.set(box.id, text); // the Up arrow brings back what was sent, also when it was not typed just now
  if (made) { BoxKeep.move(chatProject + '/' + made); chatAlong = chatProject + '/' + made; }
  BoxKeep.save();
}
const chatSendMore = () => [chatImg.payload().length, ...chatImg.docs().map((d) => d.name)].join('|'); // for sendId
// The chat on the page was deleted, in another tab or on another device. What is being typed stays.
function chatGone() {
  const id = chatCur.id, q = chatQueued && chatQueued.id === id ? chatQueued : null, edit = chatTyped.edit && chatTyped.edit.v;
  const left = [BoxKeep.take(), q && q.text, edit].filter(Boolean);
  toast('This chat was deleted.' + (left.length ? ' What you were typing is still in the box.' : ''), 5000);
  chatQueued = null; chatQueueForget(id); chatEditKeep(id, null);
  if (left.length && !EMBED) setTimeout(() => chatBoxAdd(left.join('\n\n')), 300); // the page it goes to is drawn by then
  if (EMBED) { embedTell({ changed: true, go: '#/projects/' + chatProject }); return; }
  if (chatProject) { pjConvAfterRemove(id); return; }
  chatCur = null; location.hash = '#/chat';
}
// An edit that is being typed is kept in this tab, like the text in the box: another page, another chat or a reload does not lose it.
const chatEditKey = (id) => 'outpost.chatEdit.' + id;
function chatEditKeep(id, edit) {
  try { if (edit) sessionStorage.setItem(chatEditKey(id), JSON.stringify(edit)); else sessionStorage.removeItem(chatEditKey(id)); } catch (e) { /* storage blocked or full */ }
}
function chatEditBack(id) {
  if (chatEditing) return;
  let t = null;
  try { t = JSON.parse(sessionStorage.getItem(chatEditKey(id)) || 'null'); } catch (e) { /* storage blocked */ }
  if (t && t.id && typeof t.v === 'string') { chatEditing = t.id; chatTyped.edit = t; }
}
// A message was edited on another side while it was being edited here: this edit has no message to go to any more.
function chatEditRescue() {
  const t = chatTyped.edit;
  if (!chatEditing || chatCur.messages.some((m) => m.id === chatEditing)) return;
  chatEditing = null; chatTyped.edit = null; chatEditKeep(chatCur.id, null);
  if (t && t.v && t.v.trim()) { chatBoxAdd(t.v); toast('This message was changed in another tab or on another device. Your edit is in the box.', 6000); }
}
function chatStream(id) {
  if (chatES && chatESId !== id) { chatES.close(); chatES = null; }
  if (chatES || !window.EventSource) return;
  chatESId = id;
  chatES = new EventSource(`/api/chats/${id}/events`);
  chatESAt = Date.now();
  // A dropped stream reconnects by itself, but whatever was pushed meanwhile (the end of an answer) is lost: say so, then reload the chat once it is back.
  chatES.onerror = () => { if (!chatConnLost) { chatConnLost = true; if (chatCur && chatCur.busy) toast('Connection lost, reconnecting…', 4000); } };
  chatES.onopen = () => { chatESAt = Date.now(); if (chatConnLost) { chatConnLost = false; chatLive = {}; chatLoadSoon(id); } };
  chatES.addEventListener('ping', () => { chatESAt = Date.now(); }); // the server's keep-alive every 20 s: the stream is alive, only quiet (a model loading, a program running)
  chatES.onmessage = (e) => {
    chatESAt = Date.now();
    if (!chatShows(id)) return; // another chat is opening: its live text is not this one's
    let ev; try { ev = JSON.parse(e.data); } catch (_) { return; }
    if (ev.t === 'start') { chatLast = null; chatLive[ev.call] = { text: ev.ans != null ? ev.ans : (ev.text || ''), think: ev.think || '', t0: Date.now(), tok: ev.tok || 0, node: ev.node, tps: ev.tps || 0, read: ev.read || 0, total: ev.total || 0, left: ev.left || 0 }; }
    else if (ev.t === 'end') { // keep what it wrote on screen until the saved answer replaces it (the controller still works on it after the call: blocks, memory)
      const c = chatLive[ev.call];
      if (c && (c.text || c.think)) chatLast = c;
      delete chatLive[ev.call];
    }
    else if (ev.t === 'progress' && chatLive[ev.call]) Object.assign(chatLive[ev.call], { read: ev.read, total: ev.total, left: ev.left });
    else if (ev.t === 'delta' && chatLive[ev.call]) {
      const c = chatLive[ev.call];
      if (ev.reason) { c.think = (c.think + ev.text).slice(-64000); c.tThink = c.tThink || Date.now(); }
      else { c.text += ev.text; if (!c.tWrite && ev.text.trim()) c.tWrite = Date.now(); }
      c.tps = ev.tps; c.tok = ev.tok || c.tok;
    } else if (ev.t === 'changed') { chatLoadSoon(id); return; }
    chatRenderLive();
  };
}
let chatKick = null;
function chatLoadSoon(id) { clearTimeout(chatKick); chatKick = setTimeout(() => { if (chatShows(id)) { chatLoad(id); chatListChanged(); } }, 150); }
// The sidebar lists the plain chats and the project page its conversations; both follow the pushed state or poll, so nudge them.
function chatListChanged() { if (EMBED) embedTell({ changed: true }); if (chatProject) { if (typeof pjConvsFetch === 'function') pjConvsFetch(); } else if (typeof refreshGroups === 'function') refreshGroups(true); }
// In a project the header is one row: the project chat shows no title or chat menu of its own (the project's menu has its actions); a thread shown in the main view keeps both.
function chatTopSync() {
  const main = !!chatProject && !EMBED && typeof pjMainChat === 'function' && (!chatCur || !chatCur.parent_id && (!pjMainChat() || pjMainChat() === chatCur.id));
  document.querySelector('.chat-top').classList.toggle('is-main', main);
  if (typeof pjStartersRow === 'function') pjStartersRow();
}
function chatButtons() {
  chatTopSync();
  const busy = chatCur && chatCur.busy;
  $('chat-more').classList.toggle('hidden', !chatCur);
  $('chat-stop').classList.toggle('hidden', !busy);
  chatQueueButtons(!!busy);
  const instr = chatCur ? chatCur.instructions : chatPendingInstr;
  $('chat-instr-btn').classList.remove('hidden');
  $('chat-instr-btn').classList.toggle('on', !!instr);
  const run = chatCur ? !!chatCur.run_code : chatRunPending();
  $('chat-run').classList.toggle('on', run);
  $('chat-run').setAttribute('aria-pressed', String(run));
  setHTML('chat-run', `▶<span class="hide-ph"> Run code${run ? ': on' : ''}</span>`);
  $('chat-run').setAttribute('aria-label', 'Run code');
  // "Internet for code" exists only when the cluster's setting is Per chat (ownnet.go). Off at first. Like Run code
  // it lives in the ＋ menu and shows as a chip while on; this hidden button holds its state.
  const perChat = !!(me && me.own_net === 'chat'), open = chatCur ? !!chatCur.net_open : chatPendingNet;
  $('chat-net').dataset.avail = perChat && run ? '1' : '';
  $('chat-net').classList.toggle('on', perChat && open);
  $('chat-net').setAttribute('aria-pressed', String(perChat && open));
  chatPolishButtons();
}
// A chat that is still being read has its own settings: what is set before they are here would be thrown away.
function chatNotYet() {
  if (chatCur || !chatWant) return false;
  toast('This chat has not loaded yet. Try again in a moment.', 4000);
  return true;
}
async function chatNetToggle() {
  if (chatNotYet()) return;
  if (!chatCur) { chatPendingNet = !chatPendingNet; chatButtons(); return; }
  try {
    const id = chatCur.id, open = !chatCur.net_open;
    await post(`/api/chats/${id}/netopen`, { open });
    if (!chatCur || chatCur.id !== id) return;
    chatCur.net_open = open; chatButtons();
    toast(open ? 'Programs the model runs in this chat can now use the internet' : 'Internet for code is off for this chat', 3500);
  } catch (e) { toast(e.message); }
}
$('chat-net').onclick = chatNetToggle;
// The Run code switch belongs to one chat. A chat not started yet shows the person's default (Settings, Defaults; off
// unless they selected it there); flipping the switch never changes that default.
function chatRunPending() { return chatPendingRun !== null ? chatPendingRun : !!(me && me.prefs && me.prefs.run_code); }
async function chatRunToggle() {
  if (chatNotYet()) return;
  if (!chatCur) { chatPendingRun = !chatRunPending(); chatButtons(); if (chatPendingRun) chatRunHint(); return; }
  try {
    const id = chatCur.id, on = !chatCur.run_code; // the chat may be read again before the answer comes: set it, do not flip it
    const r = await post(`/api/chats/${id}/runcode`, { on });
    if (!chatCur || chatCur.id !== id) return;
    chatCur.run_code = on; chatButtons();
    if (on) chatRunHint(r.langs);
  } catch (e) { toast(e.message); }
}
// Run code was switched on. With no node that allows commands nothing can run, so say so and offer the way to the
// Nodes page, where an admin turns on Allow commands for a node (each node has its own switch, off at first).
async function chatRunHint(langs) {
  if (!execCount()) {
    if (me.role !== 'admin') { toast('Run code is on, but no online node allows commands. Ask an admin to turn on Allow commands for a node.', 6000); return; }
    const go = await askShow({ title: 'No node allows commands', body: 'Run code is on for this chat, but nothing can run yet: no online node allows commands. Turn on Allow commands for a node on the Nodes page.', yes: 'Open Nodes', no: 'Close' });
    if (go) location.hash = '#/nodes?view=settings&focus=exec'; // the Nodes page, on the Allow commands setting of every node
    return;
  }
  toast(langs && langs.length ? `Run code on: the model can run ${langs.join(', ')}` : 'Run code on', 3500);
}
$('chat-run').onclick = chatRunToggle;

// Research mode (research.go): lanes while it works, and a record under the report.
const RS_ICON = { waiting: '·', working: '…', done: '✓', failed: '✗', stopped: '–' };
const RS_STAGE = { paused: 'Waits for Resume', planning: 'Splitting the question…', lanes: 'Researching sub-questions…', writing: 'Writing the report…', done: 'Done', stopped: 'Stopped', failed: 'Failed' };
function researchLanes(r, live) {
  return `<ol class="rs-lanes">${(r.lanes || []).map((l) => {
    const stats = [l.node && esc(l.node), l.searches && `${l.searches} search${l.searches === 1 ? '' : 'es'}`, l.pages && `${l.pages} page${l.pages === 1 ? '' : 's'} read`, l.status === 'waiting' && 'waiting for a free node', l.note && esc(l.note)].filter(Boolean).join(' · ');
    const body = !live && l.findings ? `<details><summary>${esc(l.q)}</summary><div class="md rs-find">${md(l.findings)}</div></details>` : `<span class="rs-q">${esc(l.q)}</span>`;
    return `<li class="rs-lane rs-${esc(l.status)}"><span class="rs-ic" aria-hidden="true">${RS_ICON[l.status] || ''}</span><div class="rs-t">${body}${stats ? `<div class="muted rs-s">${stats}</div>` : ''}</div></li>`;
  }).join('')}</ol>`;
}
function researchLive(r) {
  return `<div class="rs-box"><div class="rs-h"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-search"/></svg> Research <span class="muted">· ${esc(RS_STAGE[r.stage] || r.stage)}</span></div>${researchLanes(r, true)}</div>`;
}
// In a plain chat on a wide window the research runs in the right pane (chatPaneRender) and the chat keeps one line with a link.
// The project chat does the same in the project's pane; a thread in the pane (a frame) keeps its research in the conversation.
const chatRsPane = () => !EMBED && (!chatProject || (page === 'project' && !(chatCur && chatCur.parent_id))) && matchMedia('(min-width: 900px)').matches;
const chatRsHref = (mid) => (chatProject ? `#/projects/${chatProject}/research` : `#/chat/${chatCur.id}/research`) + (mid ? '/' + mid : '');
function chatRsLine(stage, href, n, q, working) {
  // The same label as a started thread: a curve, the state, what it is, and one dot per sub-question still being worked on.
  const live = ['paused', 'planning', 'lanes', 'writing'].includes(stage), bad = stage === 'failed' || stage === 'stopped';
  const what = q ? `${live ? 'Started research' : 'Research'} · ${esc(q)}` : `${live ? 'Started research' : 'Research'}${n ? ` · ${n} sub-question${n === 1 ? '' : 's'}` : ''}`;
  return `<div class="chat-answer"><div class="pj-lab dn"><span class="pj-curve" aria-hidden="true"></span>${statusIcon(live ? 'work' : bad ? 'failed' : 'done', RS_STAGE[stage] || stage)}<a class="rs-line" href="${href}" title="Open the research in the side pane">${what}</a>${live ? pjBar(working) : `<span class="muted">${bad ? esc(RS_STAGE[stage] || stage) : ''}</span>`}</div></div>`;
}
const rsWorking = (r) => { const l = ((r && r.lanes) || []).map((x) => x.status); return l.length ? l : ['work']; }; // one dot per sub-question; one breathing dot while the question is still being split
function chatAskedBefore(end) { const u = (chatCur.messages || []).slice(0, end).reverse().find((x) => x.role === 'user' && !x.auto); const t = u ? u.text.trim() : ''; return cut(t, 90); }
function chatPaneRender() {
  if ((page !== 'chat' && page !== 'project') || paneRes === null || !chatCur) return;
  const msgs = chatCur.messages || [];
  let idx = -1;
  if (chatCur.research) idx = -2; // running now
  else if (paneRes !== 'latest') idx = msgs.findIndex((x) => x.id === paneRes);
  if (idx === -1) for (let i = msgs.length - 1; i >= 0; i--) if (msgs[i].research) { idx = i; break; }
  const asked = (end) => { const u = msgs.slice(0, end).reverse().find((x) => x.role === 'user'); return u ? `<div class="pj-rs-q"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-search"/></svg> ${esc(u.text)}</div>` : ''; };
  let html;
  if (idx === -2) {
    const c = Object.values(chatLive)[0];
    html = asked(msgs.length) + researchLive(chatCur.research) + (c && c.text ? `<div class="chat-text md">${md(offerStrip(c.text))}</div>` : '');
  } else if (idx >= 0) {
    const m = msgs[idx], r = m.research;
    const head = m.question ? `<div class="pj-rs-q"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-search"/></svg> ${esc(m.question)}</div>` : asked(idx); // a project's planner words the question itself
    html = head + `<div class="rs-box"><div class="rs-h"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-search"/></svg> Research <span class="muted">· ${esc(RS_STAGE[r.stage] || r.stage)}</span></div>${researchLanes(r, false)}</div>`
      + (m.error ? `<div class="error-msg">${m.error === 'stopped' ? 'Stopped.' : esc(m.error)}</div>` : `<div class="chat-text md">${md(m.text || '')}</div>`);
  } else html = '<p class="muted pj-none">No research in this chat yet.</p>';
  setHTML(page === 'project' ? 'pj-rs' : 'chat-pane-rs', html);
}
function researchCard(m) {
  const r = m.research;
  if (!r) return '';
  const n = (r.lanes || []).length;
  return `<details class="rs-box rs-rec"><summary><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-search"/></svg> Research: ${n} sub-question${n === 1 ? '' : 's'}${r.stage !== 'done' ? ' · ' + esc(RS_STAGE[r.stage] || r.stage) : ''}</summary>${researchLanes(r, false)}</details>`;
}

// Code the model ran for an answer (chat_run.go): code, output and returned files.
// Without Details only the files a run returned show; the code and its output are a detail.
function chatRuns(m, det = true) {
  if (!(m.runs || []).length) return '';
  const src = (f, dl) => `/api/chats/${encodeURIComponent(chatCur.id)}/run-file?file=${encodeURIComponent(f)}${dl ? '&download=1' : ''}`;
  const lang = { python: 'Python', go: 'Go', sh: 'Shell' };
  return `<div class="runs">${m.runs.map((r) => {
    const ok = !r.error && r.exit === 0;
    const head = `<span class="run-st ${ok ? 'ok' : 'bad'}" aria-hidden="true">${ok ? '✓' : '✗'}</span> Ran ${lang[r.lang] || esc(r.lang)}${r.node ? ' on ' + esc(r.node) : ''} · ${r.error ? esc(r.error) : 'exit ' + r.exit}${r.ms ? ' · ' + (r.ms < 1000 ? r.ms + ' ms' : (r.ms / 1000).toFixed(1) + ' s') : ''}${(r.files || []).length ? ` · ${r.files.length} file${r.files.length === 1 ? '' : 's'}` : ''}`;
    const outText = [r.stdout && r.stdout.trim(), r.stderr && r.stderr.trim() && 'stderr:\n' + r.stderr.trim()].filter(Boolean).join('\n');
    const imgs = (r.files || []).filter((f) => /\.(png|jpe?g|gif|webp|svg)$/i.test(f.name));
    const files = (r.files || []).length ? `<div class="run-files">${imgs.map((f) => `<a href="${src(f.file)}" target="_blank" rel="noopener"><img src="${src(f.file)}" alt="${esc(f.name)}" loading="lazy"></a>`).join('')}<div class="run-dl">${r.files.map((f) => `<a href="${src(f.file, true)}" download="${esc(f.name)}" data-view data-view-src="${src(f.file)}">⤓ ${esc(f.name)}</a> <span class="muted">${bytes(f.bytes)}</span>`).join(' · ')}</div>${r.files.filter((f) => f.broken).map((f) => `<div class="run-lost" dir="auto">${esc(f.name)} may not open in Word, Excel or PowerPoint. Ask for the file again.</div>`).join('')}${r.files.filter((f) => (f.totals || []).length).map((f) => `<div class="run-lost" dir="auto">${esc(f.name)}: ${esc(f.totals.join('; '))}. Ask for it to be put right.</div>`).join('')}${r.files.filter((f) => (f.lost || []).length).map((f) => `<div class="run-lost" dir="auto">${esc(f.name)} no longer has: ${esc(f.lost.join('; '))}. If you did not ask for that, ask for it back.</div>`).join('')}</div>` : '';
    if (!det) return files ? `<div class="run-card run-quiet">${files}</div>` : '';
    return `<div class="run-card"><details><summary>${head}</summary><pre class="run-code">${esc(r.code)}</pre>${outText ? `<div class="run-lbl">Output</div><pre class="run-out">${esc(outText)}</pre>` : '<div class="run-lbl muted">No output</div>'}</details>${files}</div>`;
  }).join('')}</div>`.replace('<div class="runs"></div>', '');
}
// Version arrows (‹ 2/3 ›) on a message that has other versions of the conversation from there on.
function chatVer(m) {
  const n = (m.alts || []).length + 1, v = m.ver || 0;
  if (n < 2) return '';
  return `<button data-ver="${v - 1}" data-msg="${esc(m.id)}" ${v <= 0 ? 'disabled' : 'data-idle'} aria-label="Previous version">‹</button><span class="ver">${v + 1} / ${n}</span><button data-ver="${v + 1}" data-msg="${esc(m.id)}" ${v >= n - 1 ? 'disabled' : 'data-idle'} aria-label="Next version">›</button>`;
}
function chatTryOn(m) {
  const opts = chatChoices().filter((c) => c.id !== 'research').map((c) => `<option value="${esc(c.id)}">${esc(c.id === 'auto' ? 'Auto' : c.id === 'planner' ? c.t : `${c.t} on ${c.s}`)}</option>`).join('');
  return `<select data-tryon="${esc(m.id)}" data-idle aria-label="Answer again on another node"><option value="">Try on…</option>${opts}</select>`;
}
// Reply (quoted): the next message carries reply_to; the model gets the quoted text, the bubble shows it.
function chatQuoteText(id) {
  const q = chatCur && chatCur.messages.find((x) => x.id === id);
  return q ? { who: q.role === 'user' ? 'You' : 'Assistant', text: (q.text || '').replace(/\s+/g, ' ').trim() } : null;
}
function chatQuoteHTML(m) {
  const q = m.reply_to && chatQuoteText(m.reply_to);
  return q ? `<a class="bubble-quote" href="#" data-quote-go="${esc(m.reply_to)}"><b>${q.who}</b> ${esc(cut(q.text, 140))}</a>` : '';
}
function chatReplySet(id) {
  chatReplyTo = id || '';
  const bar = $('chat-reply'); if (!bar) return;
  const q = chatReplyTo && chatQuoteText(chatReplyTo);
  if (!q) { chatReplyTo = ''; bar.classList.add('hidden'); bar.textContent = ''; return; }
  setHTML(bar, `<span class="rq-t"><b>Replying to ${q.who === 'You' ? 'yourself' : 'the assistant'}</b> ${esc(cut(q.text, 160))}</span><button type="button" class="rq-x" data-reply-clear aria-label="Cancel reply">✕</button>`);
  bar.classList.remove('hidden');
}
function chatBubble(m, i, last) {
  if (m.role === 'user' && m.auto) return m.status ? pjStatusPost(m, i) : `${pjAbout(m, i)}${pjTaskCards(m.tasks)}`;
  if (m.role === 'user') {
    if (chatEditing === m.id) {
      return `<div class="bubble-row"><div class="bubble-edit"><textarea id="chat-edit-text" rows="3" aria-label="Edit message">${esc(chatTypedFor('edit', m.id) ?? m.text)}</textarea>
        <div class="bubble-edit-actions"><span class="hint">Sending answers again from here. The old message and what followed stay as an earlier version.</span><button class="small" data-edit-cancel>Cancel</button><button class="small primary" data-edit-send="${esc(m.id)}">Send</button></div></div></div>`;
    }
    const src = (n) => `/api/chats/${encodeURIComponent(chatCur.id)}/image?name=${encodeURIComponent(n)}`;
    const pics = (m.images || []).length ? `<div class="bubble-imgs">${m.images.map((n) => `<a href="${src(n)}" target="_blank" rel="noopener"><img src="${src(n)}" alt="attached image" loading="lazy"></a>`).join('')}</div>` : '';
    const dsrc = (f) => `/api/chats/${encodeURIComponent(chatCur.id)}/doc?file=${encodeURIComponent(f)}`;
    const docs = (m.docs || []).length ? `<div class="bubble-docs">${m.docs.map((d) => {
      const unit = { xlsx: 'sheet', pptx: 'slide', odp: 'slide', epub: 'chapter', zip: 'file' }[d.kind] || 'page';
      const what = [d.pages && `${d.pages} ${unit}${d.pages === 1 ? '' : 's'}`, `${(d.words || 0).toLocaleString()} words`, d.cut && 'cut to fit'].filter(Boolean).join(' · ');
      return `<span class="doc-chip${d.warning ? ' warn' : ''}"><span aria-hidden="true"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-doc"/></svg></span> <span class="doc-n" dir="auto">${esc(d.name)}</span> <span class="muted">${esc(what)}</span>${d.file ? ` <a href="${dsrc(d.file)}" target="_blank" rel="noopener" data-view data-view-name="${esc(d.name.replace(/\.[^.]+$/, ''))}.txt" title="Read the text taken from ${esc(d.name)}">Text</a>` : ''}${d.warning ? `<span class="doc-w">${esc(d.warning)}</span>` : ''}</span>`;
    }).join('')}</div>` : '';
    const started = chatStarted(m);
    const acts = `<div class="chat-acts">${chatVer(m)}${started ? '' : `<button data-edit="${esc(m.id)}" data-idle title="Change this message and answer again"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-edit"/></svg> Edit</button>`}<button data-copy-msg="${i}" title="Copy the text"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-copy"/></svg> Copy</button>${started ? '' : `<button data-reply="${esc(m.id)}" title="Quote this message in your next one"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-reply"/></svg> Reply</button>`}${(m.tasks || []).length + (m.threads || []).length ? `<span class="pj-when">started as a task</span>` : ''}</div>`;
    if (chatProject && (m.fwd || m.coord)) return pjForwarded(m, pics + docs, acts) + pjTaskCards(m.tasks);
    const fwd = chatProject && chatCur.parent_id && (i === 0 || m.from) ? `<div class="pj-fwd">${EMBED ? 'Forwarded from project chat' : `<a href="#/projects/${esc(chatProject)}/chats/${esc(chatCur.parent_id)}">Forwarded from project chat</a>`} ⤴</div>` : '';
    const ago = chatProject && m.at && typeof pjAgo === 'function' ? `<div class="pj-ago">${esc(pjAgo(m.at))}</div>` : '';
    return `<div class="bubble-row"><div class="bubble-col${chatProject ? ' pj-ucol' : ''}"><div class="bubble" data-mid="${esc(m.id)}">${chatQuoteHTML(m)}${mdTyped(m.text)}${pics}${docs}</div>${m.skill_name ? `<div class="bubble-skill" title="This message was sent with a skill">Skill: <a href="#/skills/${esc(m.skill)}">${esc(m.skill_name)}</a></div>` : ''}${acts}${fwd}${ago}</div></div>${pjTaskCards(m.tasks)}${pjThreadCards(m.threads)}`;
  }
  if (m.cmd) return chatCmdCard(m);
  if (m.heard) return pjHeard(m);
  const meta = [m.model && `${esc(m.model)}`, m.node && `on ${esc(m.node)}`, m.tok_s && `${m.tok_s} tok/s`, chatCacheTag(m), m.note && esc(m.note), chatNeedTag(m)].filter(Boolean).join(' · ');
  // A research report follows the answer that started it: the controller cannot write it again on its own. In a project
  // chat, writing an older answer that started work again would fold away what its threads have reported since.
  const again = i > 0 && chatCur.messages[i - 1].role === 'user' && !(chatProject && (m.threads || m.tasks || []).length && i < chatCur.messages.length - 1);
  const acts = `<div class="chat-acts">${chatVer(m)}${again ? `<button data-regen="${esc(m.id)}" data-idle title="Answer again; this answer stays as an earlier version"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-redo"/></svg> Regenerate</button>${chatTryOn(m)}` : ''}${opinionBtn(m)}${m.cut && i === chatCur.messages.length - 1 ? `<button data-continue data-idle title="The answer stopped at the length limit: ask the model to carry on">▶ Continue</button>` : ''}${m.partial ? `<button data-copy-msg="${i}" title="Copy what was written"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-copy"/></svg> Copy</button>` : ''}${m.text ? `<button data-copy-msg="${i}" title="Copy the answer"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-copy"/></svg> Copy</button><button data-reply="${esc(m.id)}" title="Quote this answer in your next message"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-reply"/></svg> Reply</button>` : ''}${m.research && m.text ? `<button data-rs-open="${esc(m.id)}" title="Open the report in the side panel to download it or save it to a project">¶ Open report</button>` : ''}<button data-branch="${esc(m.id)}" title="Start a new chat with the conversation up to here"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-branch"/></svg> Branch</button>${m.text && typeof skillAnswerAct === 'function' ? skillAnswerAct(chatCur.messages, i) : ''}</div>${chatReactNoteBox(m)}`;
  if (m.research && chatRsPane()) return chatRsLine(m.research.stage, chatRsHref(m.id), (m.research.lanes || []).length, m.question || chatAskedBefore(i), rsWorking(m.research)) + (chatProject ? `<div class="chat-answer pj-answer">${pjResearchSaved(m)}</div>`.replace('<div class="chat-answer pj-answer"></div>', '') : '') + pjTaskCards(m.tasks);
  const pj = chatProject; // project conversations add what the planner read, the research question and where it was saved, and the tasks it started
  if (m.error) return `<div class="chat-answer${pj ? ' pj-answer' : ''}">${chatRuns(m)}${pj ? pjResearchHead(m) : ''}${(pj && pjRsLive(m)) || researchCard(m)}${m.partial || m.text ? `<div class="chat-text md pj-answer-text">${md(m.partial || m.text)}</div>` : ''}<div class="error-msg">${m.error === 'stopped' ? 'Stopped.' : esc(m.error)}${pj ? pjPlannerFix(m) : ''}</div>${m.note ? `<div class="sub">${esc(m.note)}</div>` : ''}${m.held ? `<div class="sub">${esc(m.held)}</div>` : ''}${opinionCard(m)}${acts}</div>${pjTaskCards(m.tasks)}`;
  // After the answer nothing extra shows: the thinking, what was read or run, and the model line are Details (right-click the answer).
  const det = !!chatDet[m.id];
  const top = det ? `${pjReads(m.reads)}${chatThinkFold(m.id, m.think_s ? `Thought for ${m.think_s} s` : 'Thinking', m.think)}${shSearched(m)}` : '';
  const kept = chatCallsTag(m);
  const adv = m.advised ? `<span class="ans-adv">Answered with a second opinion from ${esc(m.advised)}</span>` : '';
  const foot = (det && meta) || m.react || kept || adv ? `<div class="sub ans-meta">${det ? meta : ''}${det && meta && adv ? ' · ' : ''}${adv}${kept}${m.react ? ` ${chatReactChip(m)}` : ''}</div>` : '';
  return `<div class="chat-answer${pj ? ' pj-answer' : ''}${det ? ' det' : ''}" data-mid="${esc(m.id)}">${chatRuns(m, det)}${pj ? pjResearchHead(m) : ''}${(pj && pjRsLive(m)) || researchCard(m)}${top}${pj && m.status ? pjStatusAnswer(m) : `<div class="chat-text md pj-answer-text">${pj ? pjLinkRefs(md(m.ask ? m.ask.text || '' : m.text), pjKnownFiles()) : md(m.text)}</div>${pj ? (m.ask ? askCard(m.ask) : '') + pjAskUnder(i) : ''}`}${shSources(m)}${pvCards(pvCollect(m.text))}${pj ? pjResearchSaved(m) : ''}${m.held ? `<div class="sub ans-held">${esc(m.held)}</div>` : ''}${foot}${opinionCard(m)}${acts}${offerCard(m, pj ? { project: pj, chat: chatCur.id } : { chat: chatCur.id })}${scheduleCards(m, chatCur.id)}${memSuggestCard(m, pj ? { project: pj, chat: chatCur.id } : { chat: chatCur.id })}</div>${pjTaskCards(m.tasks)}${pj ? pjThreadCards(m.threads, m.sent_to) : ''}`;
}
// Second opinions (chat_opinion.go): the button shows when an advisor is chosen that did not write the answer itself.
function opinionBtn(m) {
  const by = m.model || (m.node || '').replace(/^OpenRouter · /, ''); // a paid model's answer in a project names it in node; Outpost's own lines ("Started a thread") name nobody
  const picks = state && state.advisor_picks, adv = picks ? picks[by] ?? picks[''] : state && state.advisor; // Auto picks per answer
  if (!adv || m.opinion || m.cmd || m.status || !(m.partial || (m.text && by)) || by.toLowerCase() === adv.toLowerCase() || (state.advisor_paid && paidOff())) return '';
  const why = !state.advisor_paid ? '' : opinionHeld(m) ? '. Not possible here: this chat used your Artifacts, which are never sent to paid models' : ' (a paid model, it reads this chat and the project files the answer opened)';
  return `<button data-opinion="${esc(m.id)}" title="Ask ${esc(adv)} whether this answer is right${why}"><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-bulb"/></svg> Second opinion</button>`;
}
// The chat up to this answer was written from Artifacts, so a paid advisor is refused (usedArtifacts in chat_opinion.go); a click says why.
function opinionHeld(m) {
  const all = chatCur.messages, used = (x) => (x.sources || []).length || (x.reads || []).some((r) => /^(Read Artifacts\/|Listed Artifacts)/.test(r));
  return all.slice(0, all.indexOf(m) + 1).some(used);
}
function opinionCard(m) {
  const o = m.opinion;
  if (!o) return '';
  const who = `Second opinion from ${esc(o.model || 'the advisor')}`, again = `<button class="small" data-opinion="${esc(m.id)}">Ask again</button>`;
  if (o.state === 'waiting' || o.state === 'reading') return `<div class="opinion" role="status"><div class="opinion-h">${esc(o.model)} ${o.state === 'waiting' ? 'is busy, waiting for it…' : 'is reading this answer…'} <button class="small" data-opinion="${esc(m.id)}" data-stop="1">Stop</button></div></div>`;
  if (o.state !== 'done') return `<div class="opinion"><div class="opinion-h">${who}</div><div class="error-msg">${esc(o.error)}</div><div class="btns">${again}</div></div>`;
  const cost = o.cost_usd ? ` · $${o.cost_usd.toFixed(o.cost_usd < 0.01 ? 4 : 2)}` : '';
  return `<div class="opinion"><div class="opinion-h">${who}<span class="muted">${o.node ? ' on ' + esc(o.node) : ''}${cost}</span></div><div class="md">${md(o.text)}</div><div class="btns"><button class="small" data-opinion-use="${esc(m.id)}" data-idle title="The chat's model answers again and reads this opinion first; this answer stays as an earlier version">Answer again with this</button>${again}</div></div>`;
}
// Call captures (callcapture.go): an admin chose to keep the exact text of recent model calls. Every answer whose calls
// were kept says so, to whoever reads it, for as long as the text can still be kept (a day). Admins can open it.
function chatCallsTag(m) {
  if (!(m.calls || []).length || !m.at || srvNow() - new Date(m.at) > 864e5) return '';
  const admin = typeof me !== 'undefined' && me && me.role === 'admin';
  const title = 'An admin turned on Keep exact prompts: the full text sent to the model and its reply stay on the controller for 24 hours (never on a node), where admins can read them.';
  return ` <span class="chip calls-kept" title="${esc(title)}">Exact prompt kept${admin ? ` <button type="button" class="link-btn" data-calls="${esc(m.calls.join(','))}">View</button>` : ''}</span>`;
}
// A day line above the first message of each day: Today, Yesterday, the weekday this week, else the date.
function chatDayLabel(at) {
  const d = new Date(at); if (isNaN(d)) return '';
  const day = (x) => new Date(x.getFullYear(), x.getMonth(), x.getDate()).getTime();
  const diff = Math.round((day(new Date()) - day(d)) / 864e5);
  const time = d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
  if (diff === 0) return 'Today at ' + time;
  if (diff === 1) return 'Yesterday at ' + time;
  if (diff > 1 && diff < 7) return d.toLocaleDateString([], { weekday: 'long' }) + ' at ' + time;
  return d.toLocaleDateString([], { month: 'short', day: 'numeric', year: d.getFullYear() === new Date().getFullYear() ? undefined : 'numeric' }) + ' at ' + time;
}
// A chat of thousands of messages opens at its end: drawing all of them takes seconds, again after every answer.
// The start stays where it is while the chat is open, so messages do not disappear above what is being read.
const CHAT_ROWS = 100;
let chatFrom = 0, chatFromId = ''; // the first message drawn, and of which chat
function chatFirstShown() {
  const n = chatCur.messages.length;
  if (chatFromId !== chatCur.id || chatFrom > Math.max(0, n - 20)) { chatFromId = chatCur.id; chatFrom = n > CHAT_ROWS * 1.5 ? n - CHAT_ROWS : 0; }
  const sum = chatProject ? chatCur.messages.findLastIndex((m) => m.catch) : -1; // what a catch-up folds counts for nothing
  return sum >= chatFrom - CHAT_ROWS && sum >= 0 && sum < chatFrom ? sum : chatFrom;
}
function chatShowEarlier(to) { // draw the messages from index to on, and keep what is being read in place
  const box = $('chat-msgs'), fromEnd = box.scrollHeight - box.scrollTop;
  chatFrom = Math.max(0, to);
  chatRender();
  box.scrollTop = box.scrollHeight - fromEnd;
}
// The New line: above the first message that came since this browser last had this conversation of a project open. It is
// set when the conversation is opened or looked at again, and stays there while it is read.
const chatIsThread = () => EMBED || !!(chatCur && chatCur.parent_id);
let chatNewId = '', chatNewFor = '';
function chatNewMark(c) {
  if (!chatProject) { chatNewId = ''; return; }
  if (chatNewFor !== c.id) {
    chatNewFor = c.id;
    const seen = pjSeen.seen[c.id], own = (m) => m.role === 'user' && !m.auto && !m.from;
    const m = seen && c.messages.find((x, i) => i > 0 && new Date(x.at).getTime() > seen && !own(x));
    chatNewId = m ? m.id : '';
  }
  if (document.visibilityState === 'visible' && !(pjSeen.seen[c.id] >= new Date(c.updated).getTime())) pjMarkSeen(c.id, c.updated);
}
document.addEventListener('visibilitychange', () => {
  if (document.visibilityState !== 'visible' || !chatCur || !chatProject || !chatShows(chatCur.id)) return;
  chatNewFor = ''; chatNewMark(chatCur); chatRender();
});
function chatMsgsParts() { // the messages as HTML, one piece each
  const from = chatFirstShown();
  let prev = '', n = 0;
  // Project notices (instructions, planner, memory, uploads) fall between the messages by time; those before the first message are not shown.
  const evs = chatProject && typeof pjEventsFor === 'function' && chatCur.messages.length ? pjEventsFor().filter((e) => new Date(e.at) >= new Date(chatCur.messages[from].at)) : [];
  const evsBefore = (t) => { let h = ''; while (n < evs.length && (t === null || new Date(evs[n].at) < t)) h += pjEventLine(evs[n++]); return h; };
  const gone = catchHidden();
  const out = chatCur.messages.slice(from).map((m, k) => {
    const i = from + k, sum = m.catch ? catchBlock(m) : '', top = sum && !m.catch.below ? sum : '', foot = sum && m.catch.below ? sum : '';
    const d = m.at ? new Date(m.at) : null;
    const key = d && !isNaN(d) ? d.toDateString() : '';
    const sep = key && key !== prev ? `<div class="chat-day"><span>${esc(chatDayLabel(m.at))}</span></div>` : '';
    if (key) prev = key;
    return (d && !isNaN(d) ? evsBefore(d) : '') + sep + top + (gone.has(m.id) ? '' : (m.id === chatNewId && !top ? '<div class="chat-day pj-new"><span>New</span></div>' : '') + chatBubble(m, i)) + foot + (i === 0 && chatProject && chatCur.parent_id && typeof pjThreadCard === 'function' ? pjThreadCard() : '');
  });
  const more = from ? `<p class="chat-earlier"><button type="button" class="link-btn" data-earlier>Show ${Math.min(CHAT_ROWS * 2, from)} earlier messages</button> · ${from.toLocaleString()} not shown</p>` : '';
  return [more, ...out, evsBefore(null)];
}
// The jump-to-latest button shows while the conversation is scrolled well above its end.
function chatJumpSync() {
  const box = $('chat-msgs'), b = $('chat-jump');
  if (box && b) b.classList.toggle('hidden', !chatCur || !chatCur.messages.length || box.scrollHeight - box.scrollTop - box.clientHeight < 240);
}
// Screen readers hear when an answer starts and what it says once it is finished, instead of every redraw of the
// conversation while it is written. A long answer is cut: the rest is in the conversation to read at leisure.
let chatSaid = null; // {id, busy, n}: the chat as it was last announced
function chatAnnounce() {
  const c = chatCur, now = { id: c.id, busy: !!c.busy, n: c.messages.length }, was = chatSaid;
  chatSaid = now;
  if (!was || was.id !== now.id) return;
  if (now.busy && !was.busy) { srSay('Working on an answer'); return; }
  if (now.busy || !was.busy) return;
  const m = c.messages[c.messages.length - 1];
  if (!m || m.role !== 'assistant') return;
  if (m.error) { srSay(m.error === 'stopped' ? 'Answer stopped' : 'The answer failed: ' + m.error); return; }
  const el = document.querySelector(`#chat-msgs .chat-answer[data-mid="${CSS.escape(m.id)}"] .chat-text`);
  const t = (el ? el.textContent : m.text || '').replace(/\s+/g, ' ').trim();
  srSay('Answer: ' + (cut(t, 600, '… The rest is in the chat.')));
}
// What is being typed in the messages (an edit, the note under a thumbs-down): a redraw puts it and the caret back.
let chatTyped = {}; // 'edit' or 'note' -> { id: message, v: text }
const chatTypedFor = (what, id) => (chatTyped[what] && chatTyped[what].id === id ? chatTyped[what].v : undefined);
$('chat-msgs').addEventListener('input', (e) => {
  if (e.target.id === 'chat-edit-text') { chatTyped.edit = { id: chatEditing, v: e.target.value }; if (chatCur) chatEditKeep(chatCur.id, chatTyped.edit); }
  else if (e.target.id === 'react-note-text') chatTyped.note = { id: chatReactNote, v: e.target.value };
});
function chatRender() {
  if (!chatCur) return;
  const at = document.activeElement, caret = at && ['chat-edit-text', 'react-note-text'].includes(at.id) ? [at.id, at.selectionStart, at.selectionEnd, at.scrollTop] : null;
  if (typeof pjStartersRow === 'function') pjStartersRow();
  $('chat-main').classList.remove('chat-fresh');
  const box = $('chat-msgs'), stick = box.scrollHeight - box.scrollTop - box.clientHeight < 40;
  const instr = chatCur.instructions ? `<div class="note chat-instr">Instructions for this chat: <i>${esc(chatCur.instructions)}</i> <button class="link-btn" data-instr>Edit</button></div>` : '';
  pvReset();
  if (!chatCur.busy) delete chatThinkOpen.livetext; // the next answer starts folded again
  if (chatThinkOpen.live) { // the fold opened while it was thinking stays open on the saved answer
    const last = chatCur.messages[chatCur.messages.length - 1];
    if (last && last.role === 'assistant' && last.think) { chatThinkOpen[last.id] = true; delete chatThinkOpen.live; }
  }
  const parts = [instr, chatProject && !chatCur.messages.length ? pjEmptyHead() : '', ...chatMsgsParts(), '<div id="chat-live"></div>'];
  // Set on the elements, not in the HTML: there it would make every message a changed one. A drawing that setHTML holds
  // back gets it too, when it is made (_after).
  box._after = () => box.querySelectorAll('[data-idle]').forEach((b) => { b.disabled = !!(chatCur && chatCur.busy); });
  setHTML(box, parts.join(''), parts);
  box._after();
  if (caret && !at.isConnected && $(caret[0])) { const ta = $(caret[0]); ta.focus({ preventScroll: true }); ta.setSelectionRange(caret[1], caret[2]); ta.scrollTop = caret[3]; }
  chatRenderLive();
  chatPaneRender();
  chatButtons(); pjWorkLine(); pjThreadBar();
  chatAnnounce();
  if (stick) box.scrollTop = box.scrollHeight;
  chatJumpSync();
}
// The card shown while Auto gets a model: a question with a countdown, then a progress line.
let chatPromptKey = '', chatPromptAt = 0, chatPromptTimer = 0;
function chatPromptCard(p) {
  const key = chatCur.id + '|' + p.state + '|' + p.model + '|' + p.deadline_ms + '|' + (p.id || '');
  if (key !== chatPromptKey) {
    // A chat opened while the card waits: part of its time is gone. A card that came up on this page has all of it, whatever this device's clock says.
    const gone = p.deadline_ms && !(chatSaid && chatSaid.id === chatCur.id) ? p.seconds * 1000 - (p.deadline_ms - srvNow()) : 0;
    chatPromptKey = key; chatPromptAt = Date.now() - Math.max(0, gone);
    if (p.state === 'action' || p.state === 'allow' || p.state === 'ask') srSay(`The chat needs your OK${p.title ? ': ' + p.title : ''}. It waits ${chatPromptLeft(p)} seconds.`);
  }
  const size = bytes(p.bytes), where = `<b>${esc(p.node_name)}</b>`;
  if (p.state === 'action') { // a chat tool wants to change the cluster (cluster_tools.go): yes, no or always
    const yes = { start_task: 'Start task', load_model: 'Load it', unload_model: 'Unload it', save_skill: 'Save skill', make_image: 'Make it', make_3d_model: 'Make it', ssh_run: 'Run it', api_request: 'Send it', merge_pull_request: 'Merge', start_workflow: 'Start it' }[p.kind] || 'Do it';
    return `<div class="chat-prompt" data-card="${esc(p.id || '')}"><b>${esc(p.title)}</b>${p.what ? `<div class="act-what">${esc(p.what)}</div>` : ''}${p.quote ? `<div class="act-what act-quote">${esc(p.quote)}</div>` : ''}${p.note ? `<div class="act-note">${esc(p.note)}</div>` : ''}${(p.removals || []).length ? `<div class="list">${p.removals.map((r) => `<div><span>${esc(r.label || r.name)} <span class="pill">${esc(r.kind)}</span></span><span class="gone">remove ${bytes(r.bytes)}${r.restorable ? ' · can be copied back' : ''}</span></div>`).join('')}</div>` : ''}
      <div class="status">Waiting <span id="chat-prompt-left">${p.seconds}</span> s for your OK, then skipping</div>
      <div class="btns"><button class="btn p" data-prompt="yes">${yes}</button><button class="btn" data-prompt="no">Skip</button>${p.no_always ? '' : `<button class="btn" data-prompt="always" title="${esc(p.always_title || 'Do this and stop asking for this kind of action. You can undo it under Settings → Defaults.')}">Always allow</button>`}</div></div>`;
  }
  if (p.state === 'allow') {
    const what = { vision: 'read images', coding: 'write code' }[p.need] || 'answer this';
    return `<div class="chat-prompt" data-card="${esc(p.id || '')}"><b>This needs a model that can ${esc(what)}.</b><div class="tag">Nothing loaded right now suits it. ${esc(p.label)} (${size}) fits on ${where}${p.download ? ' and would download first' : ' and is already there'}; it would replace what is loaded there. Chat may only do that on nodes you allow (Model control in the node\'s details).</div>
      <div class="status">Waiting <span id="chat-prompt-left">${p.seconds}</span> s for your OK, then answering with the loaded model</div>
      <div class="btns"><button class="btn p" data-prompt="allow_node">Allow on ${where}, and answer</button><button class="btn" data-prompt="allow_all">Allow on every node</button><button class="btn" data-prompt="${p.loaded ? 'loaded' : 'cancel'}">${p.loaded ? 'Not now, use the loaded model' : 'Not now'}</button></div></div>`;
  }
  if (p.state !== 'ask') return `<div class="chat-prompt" data-card="${esc(p.id || '')}"><div class="status">${esc(p.text || 'Loading…')}</div>${p.loaded ? '<div class="tag">The loaded model answers if this fails.</div>' : ''}</div>`;
  const rm = (p.removals || []).length;
  const title = rm ? `Make room for ${esc(p.label)} (${size}) on ${where}?` : `Download ${esc(p.label)} (${size}) to ${where}?`;
  const list = rm ? `<div class="list">${p.removals.map((r) => `<div><span>${esc(r.label || r.name)} <span class="pill">${esc(r.kind)}</span></span><span class="gone">remove ${bytes(r.bytes)}${r.restorable ? ' · can be copied back' : ''}</span></div>`).join('')}</div>` : '';
  const what = p.auto_go ? `Starting in <span id="chat-prompt-left">${p.seconds}</span> s unless you cancel` : `Waiting <span id="chat-prompt-left">${p.seconds}</span> s for your OK, then answering with the loaded model`;
  return `<div class="chat-prompt" data-card="${esc(p.id || '')}"><b>${title}</b><div class="tag">Needed for a ${esc(p.need)} message${rm ? '. Removed models are not kept.' : ''}</div>${list}<div class="status">${what}</div><div class="btns"><button class="btn p" data-prompt="go">${rm ? 'Do it now' : 'Download now'}</button>${p.loaded ? `<button class="btn" data-prompt="loaded">Use loaded model instead</button>` : ''}<button class="btn" data-prompt="cancel">Cancel</button></div></div>`;
}
const chatPromptLeft = (p) => Math.max(0, p.seconds - Math.floor((Date.now() - chatPromptAt) / 1000));
function chatPromptTick() {
  clearInterval(chatPromptTimer);
  if (!chatCur || !chatCur.prompt || !['ask', 'allow', 'action'].includes(chatCur.prompt.state)) return;
  const p = chatCur.prompt;
  const show = () => {
    const el = document.getElementById('chat-prompt-left');
    if (!el) { clearInterval(chatPromptTimer); return; }
    el.textContent = chatPromptLeft(p);
  };
  show(); chatPromptTimer = setInterval(show, 500);
}
// A slash command's result (chat_commands.go): a compact card, long lists cut to the first rows.
function chatCmdCard(m) {
  const lines = (m.text || '').split('\n'), shown = lines.slice(0, 14), more = lines.length - shown.length;
  return `<div class="chat-answer" data-mid="${esc(m.id)}"><div class="chat-prompt cmd-card"><b>${esc(m.cmd)}</b> <span class="act-note">ran by you · no model involved</span><pre class="cmd-out">${esc(shown.join('\n'))}${more > 0 ? `\n… ${more} more` : ''}</pre>${more > 0 ? `<details><summary class="act-note">Show all ${lines.length} lines</summary><pre class="cmd-out">${esc(m.text)}</pre></details>` : ''}</div></div>`;
}
// "1,200 of 1,500 prompt tokens reused": how much of the prompt the node did not have to read again.
function chatCacheTag(m) {
  if (!m.prompt_tokens) return '';
  if (!m.cached_tokens) return `${m.prompt_tokens.toLocaleString()} prompt tokens, none reused`;
  return `${m.cached_tokens.toLocaleString()} of ${m.prompt_tokens.toLocaleString()} prompt tokens reused`;
}

function chatNeedTag(m) {
  if (!m.need) return '';
  const o = (v, t) => `<option value="${v}" ${m.need === v ? 'selected' : ''}>${t}</option>`;
  return `<span class="need-tag" title="Auto chose the model for this kind of message. Change it to answer again for another kind.">chosen for <select data-need="${esc(m.id)}" aria-label="Chosen for">${o('coding', 'coding')}${o('vision', 'vision')}${o('general', 'general')}</select></span>`;
}
// Thinking models: their thinking sits behind a fold, closed unless the reader opened it.
const chatThinkOpen = {};
const chatDet = {}; // answers whose Details the reader asked for (by message id)
function chatThinkFold(key, label, text) {
  if (!text) return '';
  return `<details class="think" data-tk="${esc(key)}" ${chatThinkOpen[key] ? 'open' : ''}><summary><svg class="gly" aria-hidden="true" focusable="false"><use href="#i-think"/></svg> ${esc(label)}</summary><div class="think-body">${esc(text)}</div></details>`;
}
// The green working bar: fills for real while the prompt is read, otherwise sweeps. The live view is rebuilt every second, which
// would restart the sweep at its offscreen start each time (a flicker); a negative delay set after each render (inline style attributes are blocked by the CSP) resumes it at the clock's phase.
// chatOnEngine: the node answering runs vLLM or an attached server, not llama.cpp.
function chatOnEngine(name) {
  return !!(name && state && (state.nodes || []).some((n) => nodeName(n) === name && n.heartbeat && n.heartbeat.engine));
}
// The one line that shows while an answer is made. It says what is happening now and is gone once the answer is there.
// A click opens it to watch: the thinking or the words so far, what was read, and the node and speed.
function chatLiveOne(what, detail, pct, body) {
  const b = pct != null ? bar(pct, 'good') : '<div class="bar"><i class="good sweep"></i></div>';
  const line = `${b}<span><span class="w-what">${esc(what)}</span><span class="w-det">${detail ? ' · ' + esc(detail) : ''}</span></span>`;
  if (!body) return `<div class="chat-answer"><div class="working">${line}</div></div>`;
  return `<div class="chat-answer"><details class="live-one" data-tk="live" ${chatThinkOpen.live ? 'open' : ''}><summary class="working" title="Show what it is doing">${line}</summary><div class="live-body">${body}</div></details></div>`;
}
// The words so far come many times a second. So the block is drawn once and only what changes in it is filled in, and the
// words only while somebody has the fold open to read them.
let chatLiveNow = null; // {c, detail, where}: what goes in the block now
let chatLiveNext = 0, chatLiveTimer = 0; // no sooner than this the words are drawn again
function chatLiveCall(before, what, detail, pct, c, reads, where) {
  const txt = c.text ? '<div class="chat-text md wfold-body"></div>' : (c.think ? '<div class="think-body"></div>' : '');
  liveHTML(before + chatLiveOne(what, '', pct, reads || txt || where ? `${reads || ''}${txt}${where ? '<div class="sub live-where"></div>' : ''}` : ''));
  chatLiveNow = { c, detail, where };
  chatLiveFill();
}
// chatLiveFill puts the seconds, the words and the speed in their places; now: the fold is being opened, do not wait.
function chatLiveFill(now) {
  const el = $('chat-live'), box = $('chat-msgs'), v = chatLiveNow;
  if (!el || !v || pressHolds(el)) return;
  const put = (sel, text) => { const e = el.querySelector(sel); if (e && e.textContent !== text) e.textContent = text; };
  put('.w-det', v.detail ? ' · ' + v.detail : '');
  if (!now && !el.querySelector('.live-one[open]')) return;
  put('.live-where', v.where || '');
  const t0 = performance.now(), wait = chatLiveNext - t0;
  if (!now && wait > 0) { if (!chatLiveTimer) chatLiveTimer = setTimeout(() => { chatLiveTimer = 0; chatLiveFill(); }, wait); return; }
  const b = el.querySelector('.live-body > .wfold-body, .live-body > .think-body');
  if (!b || selectionIn(b)) return; // what is being selected stays as it is
  if (b.classList.contains('md') ? !mdGrow(b, offerStrip(v.c.text)) : !textGrow(b, v.c.think)) return;
  b.scrollTop = b.scrollHeight;
  if (box.scrollHeight - box.scrollTop - box.clientHeight < 120) box.scrollTop = box.scrollHeight; // follow the answer down
  chatLiveNext = performance.now() + 4 * (performance.now() - t0); // a slow device spends a fifth of its time on this at most
}
// textGrow shows a text that is still being written: what was added is added.
function textGrow(el, text) {
  const n = el.firstChild, was = n ? n.data : '';
  if (text === was) return false;
  if (n && text.startsWith(was)) n.appendData(text.slice(was.length)); else el.textContent = text;
  return true;
}
$('chat-msgs').addEventListener('scroll', chatJumpSync, { passive: true });
// A pane that opens or closes changes the width, so the text takes more or fewer lines: read to its end, it stays there.
let chatAtEnd = true;
$('chat-msgs').addEventListener('scroll', (e) => { const b = e.currentTarget; if (b.clientWidth === chatWide) chatAtEnd = b.scrollHeight - b.scrollTop - b.clientHeight < 60; }, { passive: true });
let chatWide = 0;
if (typeof ResizeObserver === 'function') new ResizeObserver(() => requestAnimationFrame(() => { const b = $('chat-msgs'); if (b.clientWidth !== chatWide && chatAtEnd) b.scrollTop = b.scrollHeight; chatWide = b.clientWidth; })).observe($('chat-msgs')); // a frame later: scrolling inside the observer is what WebKit reports as a loop
$('chat-jump').addEventListener('click', () => { const box = $('chat-msgs'); box.scrollTo({ top: box.scrollHeight, behavior: matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth' }); });
$('chat-msgs').addEventListener('toggle', (e) => { const d = e.target; if (d.dataset && d.dataset.tk) { chatThinkOpen[d.dataset.tk] = d.open; if (d.open && d.dataset.tk === 'live') chatLiveFill(true); } }, true);
// The toggle event comes a moment after the click. While an answer streams, the live block is redrawn many times a second,
// and a redraw in that moment replaced the fold before its event arrived, so the fold fell shut again. Note the choice at the click too.
$('chat-msgs').addEventListener('click', (e) => { const s = e.target.closest && e.target.closest('summary'), d = s && s.parentElement; if (d && d.tagName === 'DETAILS' && d.dataset.tk) chatThinkOpen[d.dataset.tk] = !d.open; }, true);
setInterval(() => { if (chatVisible() && chatCur && chatCur.busy) chatRenderLive(); }, 1000);
// A stream that went quiet without an error (a proxy dropped it) leaves the page stuck on an old answer: silence for 45 s opens a fresh stream and reloads the chat. Also while nothing is being written: a laptop that slept missed what was sent from another device. A stream the browser gave up on is opened again too.
setInterval(() => {
  if (!chatES || $('app').classList.contains('hidden') || !chatVisible() || !chatCur || chatESId !== chatCur.id || Date.now() - chatESAt < (chatES.readyState === 2 ? 5000 : 45000)) return;
  const id = chatESId; chatES.close(); chatES = null; chatLive = {}; chatStream(id); chatLoadSoon(id);
}, 5000);
function liveHTML(html) {
  const el = $('chat-live'), was = el._h;
  chatLiveNow = null;
  setHTML(el, html);
  if (el._h === was) return; // nothing was rebuilt, so the running sweep keeps going
  const box = $('chat-msgs');
  if (box.scrollHeight - box.scrollTop - box.clientHeight < 120) box.scrollTop = box.scrollHeight;
  const ph = -(Date.now() % 1400) + 'ms';
  document.querySelectorAll('#chat-live .sweep').forEach((b) => { b.style.animationDelay = ph; });
}
// What a chat waits for: a node answers one call at a time (or a few), and people take turns (fairline.go).
function chatWaitText(ahead) {
  if (!ahead) return 'for a free node · yours is next';
  return `for a free node · ${ahead} ${ahead === 1 ? 'answer' : 'answers'} before yours, everyone takes turns`;
}

function chatRenderLive() {
  const el = $('chat-live');
  if (!el || !chatCur) return;
  const calls = Object.values(chatLive);
  if (chatCur.research && chatRsPane()) { liveHTML(chatRsLine(chatCur.research.stage, chatRsHref(''), (chatCur.research.lanes || []).length, chatAskedBefore(chatCur.messages.length), rsWorking(chatCur.research))); chatPaneRender(); return; }
  const rs = chatCur.research ? researchLive(chatCur.research) : '';
  const reads = pjReads(chatCur.reading);
  if (rs && (chatCur.research.stage !== 'writing' || !calls.length)) { liveHTML(rs); return; }
  if (chatCur.prompt) { liveHTML(chatPromptCard(chatCur.prompt)); chatPromptTick(); return; }
  const last = (chatCur.reading || []).slice(-1)[0] || ''; // the newest thing it did ("Used skill code-review", "Read main.go")
  const lastTxt = last.replace(/ \[chat:[\w:-]+\]$/, '');
  if (chatCur.busy === 'running') { liveHTML(chatLiveOne('Running code', 'on ' + (chatCur.run_on || 'a node'), null, reads)); return; }
  if (!calls.length && chatLast && chatCur.busy && !chatCur.prompt) { // between the model's last words and the saved answer
    const c = chatLast;
    chatLiveCall('', 'Finishing', '', null, c, reads, '');
    return;
  }
  if (!calls.length) { liveHTML(chatCur.busy === 'waiting' ? chatLiveOne('Waiting', chatWaitText(chatCur.ahead || 0), null, reads) : (chatCur.busy ? chatLiveOne(lastTxt || (reads ? 'Reading the project' : 'Working'), '', null, reads) : '')); return; }
  const c = calls[0], now = Date.now();
  const rate = liveRate(Object.assign({}, c, { text: c.text }));
  const secs = (a, b) => Math.max(1, Math.round(((b || now) - a) / 1000));
  let what = lastTxt || 'Working', detail = '', pct = null;
  if (c.text) { what = 'Writing'; detail = `${secs(c.tWrite || c.t0)} s`; }
  else if (c.think) { what = 'Thinking'; detail = `${secs(c.tThink)} s`; }
  else if (c.total && c.read < c.total) { what = 'Reading your message'; pct = 100 * c.read / c.total; detail = `${Math.round(pct)}%${c.left > 0 ? ', about ' + c.left + ' s left' : ''}`; }
  else if (chatCur.loading) { what = 'Loading the model'; detail = `on ${chatCur.loading}, it was unloaded while idle`; }
  else if (chatOnEngine(c.node)) { what = 'Reading your message'; detail = `${secs(c.t0)} s`; } // vLLM and attached servers report no reading progress, so the wait is timed instead
  const where = [c.node, rate, c.think && c.tok ? c.tok.toLocaleString() + ' tokens' : ''].filter(Boolean).join(' · ');
  chatLiveCall(rs, what, detail, pct, c, reads, where);
}
// True when no online node has a model (or may load one for Auto) and no cloud key could plan: sending would only fail.
function chatNothingReady() {
  if (!state) return false;
  const nodes = state.nodes.filter((n) => n.online);
  return !nodes.some((n) => (n.heartbeat && n.heartbeat.loaded_model) || n.chat_switch) && !state.has_claude_key && !state.has_openrouter_key;
}
// Why nothing can answer, and the next step for the person who asked: a new user is often just waiting for the first download.
function chatNothingReadyText() {
  const admin = !!(me && me.role === 'admin'), nodes = state.nodes.filter((n) => n.online);
  if (!nodes.length) return state.nodes.length ? 'No node is online, so nothing can answer. Start one of your nodes, then send again.'
    : admin ? 'There is no node yet, so nothing can answer. Add one on the Nodes page first.' : 'There is no node yet, so nothing can answer. Ask an admin to add one.';
  const busy = nodes.find((n) => { const o = state.ops && state.ops[n.id]; return o && ['runtime', 'model.push', 'model.fetch', 'model.load'].includes(o.op) && opActive(n); });
  if (busy) return `The model on ${nodeName(busy)} is not ready yet: ${state.ops[busy.id].op === 'model.load' ? 'it is loading' : 'it is still being downloaded or installed'}. Send again when it is.`;
  return admin ? 'No node has a model loaded, so nothing can answer. Pick one with Load model on the Nodes page.' : 'No node has a model loaded, so nothing can answer. Ask an admin to load one.';
}
// "Load another model…": admins only, opens the same dialog as the Nodes page for an online node.
const chatCanLoad = () => !!(me && me.role === 'admin' && state && state.nodes.some((n) => n.online));
function chatLoadMore() {
  if (!chatCanLoad()) return '';
  return `<div class="mpick-row"><span class="mpick-m">Not listed?</span><div class="mpick-chips"><button type="button" class="mpick-n" data-chat-load="1">Load another model…</button></div></div>`;
}
async function chatLoadModel(nodeId) {
  if (!models) await api('/api/models').then((m) => { models = m; }).catch(() => {});
  openLoad(nodeId);
}
// /load <model> [on <node>]: loads a library model on a node (admin only), or opens the dialog when only /load is typed.
async function chatSlashLoad(text) {
  if (!me || me.role !== 'admin') { toast('Only an admin can load models.'); return true; }
  const online = state.nodes.filter((n) => n.online);
  if (!online.length) { toast('No node is online to load a model on.'); return true; }
  const m = text.match(/^\/load(?:\s+(?!on\s)(.*?))?(?:\s+on\s+(\S.*))?$/i);
  const want = ((m && m[1]) || '').trim(), nodeWant = ((m && m[2]) || '').trim();
  const node = nodeWant ? null : (online.find((n) => n.id === $('chat-node').value) || online[0]);
  if (!want) {
    const on = node || online.find((n) => nodeName(n).toLowerCase() === nodeWant.toLowerCase());
    if (on) openLoad(on.id); else toast(`No online node is called ${nodeWant}.`);
    return true;
  }
  // The server finds the model (library first, then the catalog), plans the load and asks on a card when it
  // downloads, removes files or replaces the loaded model (chat_commands.go, cluster_tools.go).
  await chatServerCommand('load', want + ' on ' + (nodeWant || nodeName(node)));
  return true;
}
// A plain "load X on node02" line, when node02 is an online node, is taken as /load (admins only). Anything else
// stays an ordinary message, so "load the data on monday" is not caught unless a node is called monday.
function chatTypedLoad(text) {
  if (!me || me.role !== 'admin' || !state) return null;
  const m = /^\s*load\s+(.+?)\s+on\s+(\S+?)[.!]?\s*$/i.exec(text);
  if (!m) return null;
  const node = state.nodes.find((n) => n.online && (nodeName(n).toLowerCase() === m[2].toLowerCase() || n.id === m[2]));
  return node ? `/load ${m[1].trim()} on ${nodeName(node)}` : null;
}
// Queue a message while an answer streams (kept in this tab's sessionStorage per chat, so a reload or switching chats
// does not lose it; a closed tab does): Send turns into Queue, one message waits, and it goes out as soon as the chat is idle again (the answer ends, or Stop is pressed).
let chatQueued = null, chatQueueSending = false;
const chatQueueKey = (id) => 'outpost.chatQueued.' + id;
function chatQueueSave(q) {
  try {
    let raw = JSON.stringify(q);
    if (raw.length > 400000) raw = JSON.stringify({ ...q, images: [], docs: [], dropped: true }); // big attachments stay out of storage
    sessionStorage.setItem(chatQueueKey(q.id), raw);
  } catch (e) { /* storage blocked or full: the queue still works in memory */ }
}
// Another chat is open: a message queued in the last one waits there.
function chatQueueLeave(id) {
  if (!chatQueued || chatQueued.id === id) return;
  chatQueued = null; toast('The message you had queued in the other chat was kept there. It returns when you open that chat.', 5000);
}
// A queued message is back in the box: so are its skill and its quote, and the id under which it may have arrived after all.
function chatQueueBack(q) {
  if (q.skill && q.with && !chatUserSkill && !chatSkill) { chatUserSkill = q.with; skillRender(); }
  if (q.reply_to && !chatReplyTo) chatReplySet(q.reply_to);
  if (q.once && $('chat-text').value === q.text) $('chat-text')._send = { sig: q.text.trim() + '\n' + chatSendMore(), id: q.once };
}
function chatQueueForget(id) { try { sessionStorage.removeItem(chatQueueKey(id)); } catch (e) { /* storage optional */ } }
// A reload or reopening the chat brings the queued message back: still queued if the answer is running, otherwise
// its text goes into the box (never sent unasked).
function chatQueueRestore(c) {
  if (chatQueued) return;
  let q = null;
  try { q = JSON.parse(sessionStorage.getItem(chatQueueKey(c.id)) || 'null'); } catch (e) { q = null; }
  if (!q || q.id !== c.id || typeof q.text !== 'string') { if (q) chatQueueForget(c.id); return; }
  if (c.busy) { chatQueued = { id: c.id, text: q.text, node: q.node || 'auto', one: q.one, once: q.once, images: q.images || [], docs: q.docs || [], skill: typeof q.skill === 'string' ? q.skill : undefined, with: q.with, reply_to: typeof q.reply_to === 'string' ? q.reply_to : undefined }; return; }
  chatQueueForget(c.id);
  if (q.text) chatBoxAdd(q.text);
  chatImg.put(q.images || [], q.docs || []);
  chatQueueBack(q); // a copy of this tab may have sent it after all
  toast(`Your queued message was not sent. It is back in the box${q.dropped ? ', without its attachments: add them again' : ''}.`, 5000);
}
function chatQueueTake(text, images, docs, once, typed) {
  if (chatQueued) { toast('One message is already queued. Cancel it first to queue another.', 5000); return; }
  // once: a duplicated tab has the same queued message; the controller takes it one time (once.go).
  chatQueued = { id: chatCur.id, once: once || onceId(), text, node: $('chat-node').value, one: chatNodeBody().once, images, docs, skill: (typeof chatUserSkill !== 'undefined' && chatUserSkill) ? chatUserSkill.id : undefined, with: chatUserSkill || undefined, reply_to: chatReplyTo || undefined };
  chatQueueSave(chatQueued);
  if (typeof chatUserSkillSet === 'function') chatUserSkillSet(null, true); // the skill goes with the queued message
  chatReplySet(''); // and so does the quote
  chatBoxDone(typed); chatImg.clear();
  chatQueueButtons(true);
}
function chatQueueButtons(busy) {
  const send = $('chat-send'), has = !!$('chat-text').value.trim() || chatImg.payload().length || chatImg.docs().length;
  if (busy && pjMode !== 'task') { send.textContent = 'Queue'; send.title = 'Send this when the answer ends'; send.disabled = !has || !!chatQueued; }
  else { send.textContent = pjMode === 'task' ? 'Start task' : pjMode === 'research' ? 'Research' : 'Send'; send.removeAttribute('title'); send.disabled = !!chatSending; }
  const bar = $('chat-queued');
  if (!bar) return;
  const here = chatQueued && chatCur && chatQueued.id === chatCur.id;
  bar.classList.toggle('hidden', !here);
  if (here) setHTML('chat-queued', `<span class="rq-t"><b>Queued</b> sends when the answer ends: ${esc(cut(chatQueued.text, 120))}</span><button type="button" class="rq-x" data-queue-clear aria-label="Cancel queued message">✕</button>`);
}
async function chatQueueFlush() {
  const q = chatQueued;
  if (!q || chatQueueSending || !chatCur || chatCur.id !== q.id || chatCur.busy) return;
  chatQueueSending = true; chatQueued = null; chatQueueForget(q.id);
  try {
    await postOnce(`/api/chats/${q.id}/messages`, { text: q.text, node: q.node, once: q.one, images: q.images, docs: q.docs, skill: q.skill, reply_to: q.reply_to }, q.once);
    if (chatProject && (q.node === 'research' || q.one)) chatNodeFor = '';
    await chatLoad(q.id);
  } catch (e) {
    if (e.status === 409 && (q.waits = (q.waits || 0) + 1) < 20) { // another tab or device was first: this one waits for the next answer to end
      chatQueueSave(q);
      if (!chatQueued && chatCur && chatCur.id === q.id) { chatQueued = q; setTimeout(() => chatLoadSoon(q.id), 500); }
      return;
    }
    toast('Queued message not sent: ' + e.message, 6000);
    const here = chatCur && chatCur.id === q.id, box = $('chat-text');
    if (here && !box.value.trim() && !chatImg.payload().length && !chatImg.docs().length) { box.value = q.text; chatImg.put(q.images, q.docs); chatQueueBack(q); chatButtons(); }
    else { chatQueueSave(q); if (here && !chatQueued) { chatQueued = q; chatQueueButtons(false); } } // something else is in the box: it stays queued, and ✕ drops it
  }
  finally { chatQueueSending = false; }
}
$('chat-text').addEventListener('input', () => { if (chatCur && chatCur.busy) chatQueueButtons(true); });
document.addEventListener('click', (e) => { if (e.target.closest('#pj-mode [data-mode]')) chatButtons(); }); // Queue or Start task: the switch has moved by now
document.addEventListener('click', (e) => { if (e.target.closest('[data-queue-clear]')) { if (chatQueued) chatQueueForget(chatQueued.id); chatQueued = null; chatButtons(); } });
let chatSending = null; // the send on its way: a second Enter before it is accepted must not send the message twice
async function chatSend() {
  if (chatSending) return;
  const mine = chatSending = {};
  try { await chatSendNow(() => { if (chatSending === mine) chatSending = null; }); }
  finally { if (chatSending === mine) { chatSending = null; chatButtons(); } }
}
// What was set for a chat that does not exist yet goes along with the message or command that starts it.
function chatNewOptions() {
  const o = {};
  if (chatPendingInstr !== null) o.instructions = chatPendingInstr;
  if (chatPendingRun !== null) o.run_code = chatPendingRun;
  if (chatPendingNet && $('chat-net').dataset.avail) o.net_open = true;
  if (chatPendingStash.length) o.stashes = chatPendingStash;
  if (typeof cnPending !== 'undefined' && cnPending.length) o.connectors = cnPending;
  if (chatProject) o.project_id = chatProject;
  if (chatProject && EMBED_PARENT) o.parent_id = EMBED_PARENT; // a new thread in the pane
  return o;
}
// accepted is called once the controller has the message: the next one may be sent then.
async function chatSendNow(accepted) {
  const typed = $('chat-text').value, from = chatWant || '', proj = chatProject; let text = typed.trim(); const images = chatImg.payload(), docs = chatImg.docs();
  if (!text && !images.length && !docs.length) return;
  if (chatImg.busy()) { toast('An attachment is still being read. Wait for it, or remove it.', 4000); return; }
  if (!images.length && !docs.length) text = chatTypedLoad(text) || text; // "load X on node02" runs as /load
  if (!images.length && !docs.length && typeof chatCommandRun === 'function' && chatCommandRun(text)) return; // a slash command (chatcmds.js)
  if (pjMode === 'task') { await pjStartTask(text); return; } // Task: start it as a task (in the project, or unfiled for a plain chat)
  if (chatNothingReady()) { toast(chatNothingReadyText(), 6000); return; } // nothing could answer; don't queue
  if (chatCur && chatCur.busy) { chatQueueTake(text, images, docs); return; } // an answer is still running: hold this one and send it when the answer ends
  if (page === 'project' && !chatProject) { toast('The project is still loading, so nothing was sent. Try again in a moment.', 4000); return; }
  if (!chatCur && chatWant) { // the chat on this page has not loaded: never start another one instead
    await chatLoad(chatWant);
    if (!chatCur || chatWant !== from) { toast('This chat has not loaded yet, so nothing was sent. Try again in a moment.', 4000); return; }
    if (chatCur.busy) { chatQueueTake(text, images, docs); return; }
  }
  $('chat-send').disabled = true;
  const drops = chatDrops, sent = chatImg.mark(); // files added while this message is on its way stay
  // Research in a project is chosen per message with the Ask | Task | Research switch.
  const node = pjMode === 'research' ? 'research' : $('chat-node').value, one = pjMode === 'research' ? undefined : chatNodeBody().once;
  const once = sendId($('chat-text'), chatSendMore()), quote = chatReplyTo;
  try {
    if (!chatCur) {
      const body = { text, node, once: one, images, docs, ...chatNewOptions() };
      if (typeof chatUserSkill !== 'undefined' && chatUserSkill) body.skill = chatUserSkill.id; // a skill picked for this message (chatskills.js)
      const r = await postOnce('/api/chats', body, once); accepted();
      if (typeof cadChatOnlyMade === 'function') cadChatOnlyMade(r.id);
      chatBoxDone(typed, from, r.id, proj);
      chatImg.drop(sent); if (drops === chatDrops) chatUserSkillSet(null, true); // another chat opened meanwhile has its own
      if (!chatVisible() || (chatWant || '') !== from || chatProject !== proj) { toast('The new chat has started. It is in the list.', 4000); chatListChanged(); return; } // something else was opened meanwhile
        if (EMBED) { location.replace(`#/projects/${chatProject}/chats/${r.id}`); embedTell({ thread: r.id }); return; }
      location.hash = chatProject ? `#/projects/${chatProject}/chats/${r.id}` : '#/chat/' + r.id + (node === 'research' && chatRsPane() ? '/research' : ''); // Research opens in the pane
      return;
    }
    const id = chatCur.id;
    await postOnce(`/api/chats/${id}/messages`, { text, node, once: one, images, docs, reply_to: quote || undefined, skill: (typeof chatUserSkill !== 'undefined' && chatUserSkill) ? chatUserSkill.id : undefined }, once); accepted();
    chatBoxDone(typed, id, '', proj);
    chatImg.drop(sent); if (drops === chatDrops) chatUserSkillSet(null, true);
    if (!chatShows(id)) return; // another chat was opened meanwhile: its box, quote and attachments are its own
    if (chatReplyTo === quote) chatReplySet(''); // not one picked for the next message meanwhile
    if (chatProject && (node === 'research' || one)) chatNodeFor = ''; // in a project Research is for one message, and so is a paid model unless it was picked for the whole chat
    await chatLoad(id);
    if (node === 'research' && chatShows(id) && chatRsPane() && paneRes === null && !paneTask && !paneChatSide) location.hash = chatRsHref('');
    if (chatProject) chatListChanged();
  } catch (e) {
    const id = from;
    if (e.status === 409 && id && !chatQueued && chatShows(id)) { // another tab or device sent something first: this one waits for that answer, as if it had been written already
      await chatLoad(id);
      if (chatCur && chatCur.id === id && chatCur.busy) { chatQueueTake(text, images, docs, once, typed); return; }
    }
    toast(e.message);
  }
  chatButtons();
}
$('chat-send').onclick = chatSend;
// Desktop: Enter sends by default; Settings → Display and alerts (or the key badge by Send) switches to Ctrl+Enter. Shift+Enter is always a new line.
const chatCtrlSend = () => { try { return localStorage.getItem('outpost.chatSendKey') === 'ctrl'; } catch (e) { return false; } };
// Does this Enter keypress send? Shared by every composer (Chat, projects, task follow-ups) so the setting applies everywhere.
function composerEnterSends(e) {
  if (e.key !== 'Enter' || composing(e) || e.shiftKey || chatTouch()) return false;
  return !chatCtrlSend() || e.ctrlKey || e.metaKey;
}
// Placeholder / hint wording for the current setting.
function chatSendKeySet(ctrl) {
  try { if (ctrl) localStorage.setItem('outpost.chatSendKey', 'ctrl'); else localStorage.removeItem('outpost.chatSendKey'); } catch (e) { /* storage optional */ }
  chatPlaceholder();
  const c = document.getElementById('set-chatkey'); if (c) c.checked = ctrl;
}
composerAttach($('chat-text'), chatSend);
$('chat-key').onclick = () => chatSendKeySet(!chatCtrlSend());
const chatNew = () => {
  if (chatProject && (EMBED || (matchMedia('(min-width: 900px)').matches && typeof pjMainChat === 'function' && pjMainChat()))) { location.hash = `#/projects/${chatProject}/pane/new`; return; } // a new thread beside the project chat
  if (chatProject) { const h = `#/projects/${chatProject}/chats/new`; if (location.hash === h) chatOpenProject(chatProject, ''); else location.hash = h; return; }
  if (location.hash === '#/chat') chatOpen(null); else location.hash = '#/chat';
};
$('chat-new').onclick = chatNew;
$('chat-node').addEventListener('change', () => { pjModeFromNode(); chatPickRender(); if (typeof chatImg !== 'undefined') chatImg.refresh(); });
$('chat-msgs').addEventListener('click', (e) => { const cl = e.target.closest('[data-chat-load]'); if (cl) { const n = state.nodes.filter((x) => x.online); const cur = n.find((x) => x.id === $('chat-node').value) || n[0]; if (cur) chatLoadModel(cur.id); return; }
  const sp = e.target.closest('[data-specific]'); if (sp) { chatSpecific = !chatSpecific; chatPickRender(); return; }
  const b = e.target.closest('[data-model]'); if (b) { $('chat-node').value = b.dataset.model; pjModeFromNode(); chatPickOpen = false; chatPickRender(); $('chat-text').focus(); return; }
  if (e.target.closest('#chat-pick-more')) { chatPickOpen = !chatPickOpen; chatPickRender(); return; }
  if (e.target.closest('[data-quote-go]')) e.preventDefault(); // its # address would leave the chat
  chatAct(e.target); });
$('chat-msgs').addEventListener('change', (e) => {
  const sel = e.target.closest('[data-tryon]');
  // These selects are menus: put "Try on…" back at once, so a refused answer never leaves a node shown as picked.
  if (sel && sel.value) { const node = sel.value; sel.value = ''; chatDo('regenerate', { msg_id: sel.dataset.tryon, node }); }
  const nd = e.target.closest('[data-need]');
  if (nd && nd.value) chatDo('regenerate', { msg_id: nd.dataset.need, need: nd.value }).then((ok) => { if (!ok && nd.isConnected) { const was = [...nd.options].find((o) => o.defaultSelected); if (was) nd.value = was.value; } });
});
// Reactions on an answer (chat_react.go): right-click (or long-press) an answer for the menu.
const CHAT_WHY = ['Wrong', 'Too long', 'Ignored my instructions'];
const CHAT_GOOD = ['👍', '❤️', '🎉'], CHAT_BAD = ['👎', '😕'];
let chatReactNote = null; // id of the answer whose note box is open
function chatReactChip(m) {
  if (!m.react) return '';
  return `<button class="react on" data-react-clear="${esc(m.id)}" title="Your reaction (click to remove). The model is told about it in this chat.">${esc(m.react)}</button>`;
}
function chatReactNoteBox(m) {
  if (chatReactNote !== m.id || !CHAT_BAD.includes(m.react)) return '';
  const why = CHAT_WHY.map((w) => `<button class="react-chip" data-react-why="${esc(w)}">${w}</button>`).join('');
  return `<div class="react-note" data-react-box="${esc(m.id)}"><div class="react-chips">${why}</div><input id="react-note-text" maxlength="300" placeholder="What went wrong? (optional)" value="${esc(chatTypedFor('note', m.id) ?? (m.react_note || ''))}"><button class="small primary" data-react-save="${esc(m.id)}">Save</button><button class="small" data-react-skip>Skip</button><span class="hint">Used in this chat's next answers.</span></div>`;
}
function chatBusyNow() { return !!(chatCur && chatCur.busy); }
function chatCtxClose() { const x = $('chat-ctx'); if (x) x.remove(); }
// A message that started a task or a thread, or was forwarded (project conversations), is not answered, so it is not edited.
const chatStarted = (m) => !!((m.tasks || []).length || (m.threads || []).length || m.fwd || m.coord);
function chatCtxOpen(m, x, y) {
  chatCtxClose();
  const el = document.createElement('div');
  el.id = 'chat-ctx'; el.className = 'chat-ctx'; el.setAttribute('role', 'menu');
  const em = (e) => `<button role="menuitem" class="${m.react === e ? 'on' : ''}" data-ctx-react="${e}" title="${CHAT_BAD.includes(e) ? 'Bad answer' : 'Good answer'}">${e}</button>`;
  if (m.role === 'user') {
    // Your own message: no reactions. Edit and resend is offered when the message can be edited (not while answering, not a task's start).
    const canEdit = !chatBusyNow() && !chatStarted(m);
    el.innerHTML = `<button role="menuitem" data-ctx-copy>Copy message</button>${canEdit ? '<button role="menuitem" data-ctx-edit>Edit and resend</button>' : ''}`;
  } else {
    el.innerHTML = `<div class="chat-ctx-emoji">${CHAT_GOOD.map(em).join('')}<span class="chat-ctx-sep"></span>${CHAT_BAD.map(em).join('')}</div><button role="menuitem" data-ctx-copy>Copy message</button><button role="menuitem" data-ctx-det title="The thinking, what it read or ran, and the model, node and speed">${chatDet[m.id] ? 'Hide details' : 'Details'}</button>`;
  }
  document.body.appendChild(el);
  el.style.left = Math.max(4, Math.min(x, innerWidth - el.offsetWidth - 4)) + 'px';
  el.style.top = Math.max(4, Math.min(y, innerHeight - el.offsetHeight - 4)) + 'px';
  el.onclick = async (e) => {
    const t = e.target.closest('button'); if (!t) return;
    chatCtxClose();
    if (t.hasAttribute('data-ctx-copy')) { await copyText(m.text || m.partial || ''); toast('Copied'); return; }
    if (t.hasAttribute('data-ctx-det')) { chatDet[m.id] = !chatDet[m.id]; if (chatDet[m.id]) chatThinkOpen[m.id] = false; chatRender(); return; }
    if (t.hasAttribute('data-ctx-edit')) { chatEditOpen(m.id); return; }
    const kind = t.dataset.ctxReact, off = m.react === kind;
    chatReactNote = !off && CHAT_BAD.includes(kind) ? m.id : null;
    await chatDo('react', { msg_id: m.id, react: off ? '' : kind });
    if (chatReactNote) { const ti = $('react-note-text'); if (ti) ti.focus(); }
  };
}
document.addEventListener('click', (e) => { if (!e.target.closest('#chat-ctx')) chatCtxClose(); });
document.addEventListener('keydown', (e) => { if (e.key === 'Escape' && $('chat-ctx')) { e.preventDefault(); chatCtxClose(); } });
window.addEventListener('scroll', chatCtxClose, true);
function chatCtxMsg(target) {
  if (!chatCur || !target.closest) return null;
  if (target.closest('a, input, textarea, pre, code')) return null;
  const u = target.closest('.bubble[data-mid]'); // your own message: Copy and Edit and resend
  if (u) return chatCur.messages.find((x) => x.id === u.dataset.mid && x.role === 'user' && x.text) || null;
  const a = target.closest('.chat-answer'); if (!a) return null;
  const id = a.dataset.mid; return id ? chatCur.messages.find((x) => x.id === id && x.role === 'assistant' && x.text) : null;
}
$('chat-msgs').addEventListener('contextmenu', (e) => {
  if (window.getSelection && String(getSelection()).trim()) return; // keep the browser menu to copy a selection
  const m = chatCtxMsg(e.target); if (!m || (chatBusyNow() && m.role !== 'user')) return;
  e.preventDefault(); chatCtxOpen(m, e.clientX, e.clientY);
});
let chatLP = null; // long-press for touch screens
$('chat-msgs').addEventListener('touchstart', (e) => {
  const m = chatCtxMsg(e.target); if (!m || !e.touches[0]) return;
  const x = e.touches[0].clientX, y = e.touches[0].clientY;
  chatLP = setTimeout(() => chatCtxOpen(m, x, y), 600);
}, { passive: true });
['touchend', 'touchmove', 'touchcancel'].forEach((n) => $('chat-msgs').addEventListener(n, () => clearTimeout(chatLP), { passive: true }));
function chatEditOpen(id) {
  chatEditing = id; chatTyped.edit = null; chatEditKeep(chatCur.id, null); chatRender();
  const ta = $('chat-edit-text'); if (ta) { ta.focus(); ta.setSelectionRange(ta.value.length, ta.value.length); }
}
// A reason that is picked goes in front of what was typed in the note, and takes the place of one picked before.
function chatWhyNote(why, was) {
  const old = CHAT_WHY.find((w) => was === w || was.startsWith(w + ': ')), own = (old ? was.slice(old.length + 2) : was).trim();
  return own ? `${why}: ${own}`.slice(0, 300) : why;
}
// Edit, regenerate, versions, copy, branch and the instructions strip.
async function chatAct(t) {
  if (!chatCur) return;
  const b = (k) => t.closest(`[data-${k}]`);
  let el;
  if ((el = b('reply'))) { chatReplySet(el.dataset.reply); $('chat-text').focus(); }
  else if (b('reply-clear')) chatReplySet('');
  else if (b('earlier')) chatShowEarlier(chatFrom - CHAT_ROWS * 2);
  else if ((el = b('quote-go'))) { const q = chatCur.messages.findIndex((x) => x.id === el.dataset.quoteGo); if (q >= 0 && q < chatFrom) chatShowEarlier(q - 10); const t = document.querySelector(`[data-mid="${CSS.escape(el.dataset.quoteGo)}"]`); if (t) t.scrollIntoView({ block: 'center', behavior: 'smooth' }); }
  else if ((el = b('edit'))) chatEditOpen(el.dataset.edit);
  else if (b('edit-cancel')) { chatEditing = null; chatEditKeep(chatCur.id, null); chatRender(); }
  else if ((el = b('edit-send'))) {
    const text = $('chat-edit-text').value.trim();
    if (!text) return;
    el.disabled = true; // a second click would find the message already changed
    chatEditing = null;
    const id = el.dataset.editSend, chat = chatCur.id;
    chatEditKeep(chat, null);
    if (!await chatDo('edit', { msg_id: id, text, ...chatNodeBody() })) { // refused: the edit stays open, or is there when its chat is opened again
      chatEditKeep(chat, { id, v: text });
      if (chatCur && chatCur.id === chat) { chatEditing = id; chatTyped.edit = { id, v: text }; chatRender(); }
    }
  }
  else if ((el = b('prompt'))) await chatDo('prompt', { action: el.dataset.prompt, id: el.closest('[data-card]').dataset.card }); // the card that was tapped, not the one open by now
  else if (b('continue')) await chatDo('messages', { text: 'Please continue from exactly where you stopped.', ...chatNodeBody(), images: [], docs: [] });
  else if ((el = b('regen'))) await chatDo('regenerate', { msg_id: el.dataset.regen });
  else if ((el = b('opinion'))) await chatDo('opinion', { msg_id: el.dataset.opinion, stop: el.dataset.stop === '1' });
  else if ((el = b('opinion-use'))) await chatDo('regenerate', { msg_id: el.dataset.opinionUse, opinion: true });
  else if ((el = b('react-clear'))) { chatReactNote = null; await chatDo('react', { msg_id: el.dataset.reactClear, react: '' }); }
  else if ((el = b('react-why'))) { const ti = $('react-note-text'); if (ti) { ti.value = chatWhyNote(el.dataset.reactWhy, ti.value); chatTyped.note = { id: chatReactNote, v: ti.value }; } }
  else if ((el = b('react-save'))) {
    const m = chatCur.messages.find((x) => x.id === el.dataset.reactSave), note = $('react-note-text').value;
    if (m) { chatReactNote = null; chatTyped.note = null; if (!await chatDo('react', { msg_id: m.id, react: m.react, note })) { chatReactNote = m.id; chatRender(); const ti = $('react-note-text'); if (ti) ti.value = note; } }
  }
  else if (b('react-skip')) { chatReactNote = null; chatTyped.note = null; chatRender(); }
  else if ((el = b('ver')) && !el.disabled) await chatDo('version', { msg_id: el.dataset.msg, ver: Number(el.dataset.ver) });
  else if ((el = b('copy-msg'))) { const m = chatCur.messages[Number(el.dataset.copyMsg)]; if (m) { await copyText(m.text || m.partial || ''); toast('Copied'); } }
  else if ((el = b('branch'))) {
    const id = chatCur.id;
    el.disabled = true; // a second click would make a second copy
    try {
      const r = await post(`/api/chats/${id}/branch`, { msg_id: el.dataset.branch });
      if (!chatShows(id)) { toast('Branched into a new chat. It is in the list.', 4000); chatListChanged(); } // something else was opened meanwhile
      else { toast('Branched into a new chat'); location.hash = chatProject ? `#/projects/${chatProject}/chats/${r.id}` : '#/chat/' + r.id; }
    } catch (e) { toast(e.message); }
    el.disabled = false;
  }
  else if ((el = b('rs-open'))) {
    const m = chatCur.messages.find((x) => x.id === el.dataset.rsOpen);
    if (m) pvShow([{ kind: 'md', name: pvSlug(chatCur.title, 'research') + '-report.md', text: m.text, ver: 1 }], 0);
  }
  else if (b('instr')) chatInstrOpen();
}
async function chatDo(what, body) {
  const id = chatCur.id;
  const go = ['messages', 'edit', 'regenerate'].includes(what) ? postOnce : post; // these add something each time they arrive
  try { await go(`/api/chats/${id}/${what}`, body); if (body && body.once) chatNodeFor = ''; await chatLoad(id); chatListChanged(); return true; } catch (e) { toast(e.message); chatRender(); return false; }
}
let chatInstrWas = ''; // the instructions when the dialog was opened
async function chatInstrOpen() {
  if (chatNotYet()) return;
  $('chat-instr-text').value = chatInstrWas = (chatCur ? chatCur.instructions : chatPendingInstr) || '';
  openModal('modal-chat-instr');
  setTimeout(() => $('chat-instr-text').focus(), 0);
}
$('chat-instr-btn').onclick = chatInstrOpen;
// The line under the box links to the person's own instructions (Settings → Defaults), which apply to every chat.
$('chat-instr-mine').onclick = () => { closeModal('modal-chat-instr'); const a = document.querySelector('#set-nav a[data-sec=defaults]'); if (a) a.click(); };
$('chat-instr-save').onclick = async () => {
  const text = $('chat-instr-text').value.trim();
  try {
    if (chatCur) { const id = chatCur.id; if (!await saveText(`/api/chats/${id}/instructions`, { instructions: text, was: chatInstrWas }, 'was')) return; await chatLoad(id); }
    else { chatPendingInstr = text; chatButtons(); }
    closeModal('modal-chat-instr');
    toast(text ? 'Instructions saved' : 'Instructions removed');
  } catch (e) { toast(e.message); }
};
// Starting to type wakes a model that was unloaded for idleness, so the answer does not wait for it to load.
let chatWarmAt = 0;
function chatWarm() {
  if (Date.now() - chatWarmAt < 30000) return;
  chatWarmAt = Date.now();
  post('/api/chats/warm', { node: ($('chat-node') && $('chat-node').value) || 'auto', chat_id: chatCur ? chatCur.id : '' }).catch(() => {});
}
$('chat-text').addEventListener('input', chatWarm);
$('chat-text').addEventListener('input', () => { if (typeof pjStartersRow === 'function') pjStartersRow(); });
$('chat-text').addEventListener('input', () => boxFit($('chat-text'), window.innerHeight * 0.4));
$('chat-stop').onclick = async () => { if (chatCur) { try { await post(`/api/chats/${chatCur.id}/stop`, {}); } catch (e) { toast(e.message); } } };
// Make this a task (in the chat's sidebar menu): the conversation becomes the new task's request.
function chatToTask() {
  if (!chatCur) return;
  const lines = chatCur.messages.filter((m) => m.text).map((m) => `${m.role === 'user' ? 'Me' : 'Assistant'}: ${m.text}`);
  openTaskForm({ prompt: 'Build this, based on the chat below.\n\n' + lines.join('\n\n'), project: chatCur.project_id || '' }); // a conversation of a project starts its task in that project
}

function chatPlaceholder() {
  const what = !chatProject ? 'Ask anything…' : chatIsThread() ? 'Reply in this thread…' : 'Ask, or say what you want done…';
  const paused = chatProject && typeof projectById === 'function' && (projectById(chatProject) || {}).paused_at;
  $('chat-text').placeholder = paused ? 'Paused: work waits for Resume' : what; // the key badge by Send says which key sends
  $('chat-key').textContent = chatCtrlSend() ? 'Ctrl+Enter' : 'Enter';
  $('chat-key').title = chatCtrlSend() ? 'Ctrl+Enter sends, Enter adds a line. Click to make Enter send instead.' : 'Enter sends, Shift+Enter adds a line. Click to require Ctrl+Enter instead.';
}
chatPlaceholder();
// Keep the page the size of what is really visible: Chrome on Android lets the keyboard cover the page,
// which used to scroll the header away, and Safari on an iPhone always does. Size the pages with a message box at the
// bottom to the visual viewport and keep the page at the top.
(function () {
  const vv = window.visualViewport;
  if (!vv) return;
  const fit = () => {
    if (vv.scale > 1.01) return; // zoomed in with two fingers: what is visible is smaller, the page is not
    document.documentElement.style.setProperty('--vvh', vv.height + 'px');
    if (['chat', 'task', 'project'].includes(page) && chatPhone() && (vv.offsetTop || window.scrollY)) window.scrollTo(0, 0);
  };
  vv.addEventListener('resize', fit); vv.addEventListener('scroll', fit); fit();
})();
// Esc closes the research pane of a plain chat (not while typing)
window.addEventListener('keydown', (e) => {
  if (e.key === 'Escape' && !e.defaultPrevented && page === 'chat' && paneRes !== null && !/^(INPUT|TEXTAREA|SELECT)$/.test(e.target.tagName) && !document.querySelector('.overlay:not(.hidden), .menu[open], .ctx-menu:not(.hidden)')) location.hash = '#/chat/' + pageArg;
});
