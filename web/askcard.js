'use strict';
// Question cards in the project chat and its threads (project_ask.go): what a thread or a task waits for, answered on
// the spot. One question with choices is answered with one click. Several questions, a choice of more than one and a
// plan have a button of their own, so nothing starts by a stray click. Every question also takes the person's own words.
const askSay = new Set(); // cards whose box for an own answer is open
const askOpened = new Set(); // answered cards that are opened again
const askPicks = {}; // card -> question id -> Set of options, until they are sent
let askBusy = '';
const askLetter = (k) => String.fromCharCode(65 + k);
// "SQLite: one file, no server" is a name and what it leads to.
function askSplit(o) {
  const m = /^(.{1,60}?)(?::| [-\u2013\u2014]) +(.+)$/s.exec(o);
  return m ? [m[1], m[2]] : [o, ''];
}
const askQuestions = (a) => (a.questions || []).filter((q) => q.question);
const askQuick = (a) => a.kind !== 'plan' && askQuestions(a).length === 1 && !askQuestions(a)[0].multi;
const askId = (a) => `${a.task || 'chat'}:${a.msg || ''}`;
function askChosen(a, q) { // what is picked now: at first what the planner recommends
  const all = askPicks[askId(a)] || (askPicks[askId(a)] = {});
  return all[q.id] || (all[q.id] = new Set(q.recommended || []));
}
function askOption(a, q, o, k, state) {
  const [name, why] = askSplit(o), rec = (q.recommended || []).includes(o), on = state === 'live' && !askQuick(a) && askChosen(a, q).has(o);
  const inner = `<span class="ask-l" aria-hidden="true">${askLetter(k)}</span><span class="ask-o"><span class="ask-n" dir="auto">${esc(name)}${rec ? '<span class="ask-rec">Recommended</span>' : ''}</span>${why ? `<span class="ask-w" dir="auto">${esc(why)}</span>` : ''}</span>`;
  if (state !== 'live') return `<div class="ask-opt still">${inner}</div>`;
  return `<button type="button" class="ask-opt${on ? ' on' : ''}" ${askQuick(a) ? '' : `aria-pressed="${on}"`} data-ask-opt="${k}" data-q="${esc(q.id)}" ${askBusy ? 'disabled' : ''}>${inner}</button>`;
}
// it: the thread or task the card belongs to, when it is shown in the project chat.
function askCard(a, it) {
  const key = askId(a), qs = askQuestions(a), chat = it && it.kind === 'thread' ? it.id : !it && chatCur ? chatCur.id : '';
  if (!qs.length) return '';
  const at = `data-ask="${esc(key)}" data-kind="${esc(a.kind)}" data-task="${esc(a.task || '')}" data-msg="${esc(a.msg || '')}" data-chat="${esc(chat)}"`;
  const say = `<div class="ask-say"><input class="ask-text-in" id="ask-in-${esc(key.replace(/\W/g, '-'))}" maxlength="4000" placeholder="Your answer…" aria-label="Your own answer"><button type="button" class="small primary" data-ask-act="say" ${askBusy ? 'disabled' : ''}>Send</button></div>`;
  if (a.closed) {
    const q = qs[0], k = qs.length === 1 ? (q.options || []).findIndex((o) => o === a.answer || askSplit(o)[0] === a.answer) : -1, open = askOpened.has(key);
    const got = a.answer ? `<div class="ask-got">${k >= 0 ? `<span class="ask-l" aria-hidden="true">${askLetter(k)}</span>` : ''}<span class="ask-n" dir="auto">${esc(k >= 0 ? askSplit(a.answer)[0] : a.answer.split('\n').map((x) => askSplit(x)[0]).join(', '))}</span><span class="ask-ok" role="img" aria-label="Answered"></span></div>` : '<div class="ask-got muted">No longer waiting for an answer.</div>';
    const all = open ? `<div class="ask-was">${qs.map((x) => `${qs.length > 1 ? `<div class="ask-q" dir="auto">${esc(x.question)}</div>` : ''}${(x.options || []).map((o, i) => askOption(a, x, o, i, 'was')).join('')}`).join('')}${(a.steps || []).length ? `<ol class="ask-steps">${a.steps.map((s) => `<li dir="auto">${esc(s)}</li>`).join('')}</ol>` : ''}</div>` : '';
    const more = qs.length > 1 || (q.options || []).length || (a.steps || []).length;
    const title = `<span dir="auto">${esc(qs.length > 1 ? `${q.question} and ${qs.length - 1} more` : q.question)}</span>`;
    return `<div class="ask-card done" ${at}>${more ? `<button type="button" class="ask-head" data-ask-act="fold" aria-expanded="${open}">${title}<span class="ask-chev" aria-hidden="true"></span></button>` : `<div class="ask-head">${title}</div>`}${all}${got}</div>`;
  }
  const text = a.text && it ? `<div class="ask-note md">${md(a.text)}</div>` : '';
  if (a.kind === 'plan') {
    return `<div class="ask-card" ${at}><div class="ask-q">${esc(qs[0].question)}</div>${text}${(a.steps || []).length ? `<ol class="ask-steps">${a.steps.map((s) => `<li dir="auto">${esc(s)}</li>`).join('')}</ol>` : ''}<div class="ask-foot"><button type="button" class="small primary" data-ask-act="approve" ${askBusy ? 'disabled' : ''}>Approve and start</button><a class="btn small" href="#/tasks/${esc(a.task)}">Review plan</a></div></div>`;
  }
  const own = qs.length === 1 && !(qs[0].options || []).length, quick = askQuick(a);
  const body = qs.map((q) => `<div class="ask-q" dir="auto">${esc(q.question)}</div>${(q.options || []).length ? `<div class="ask-opts" role="group" aria-label="${esc(q.question)}">${q.options.map((o, i) => askOption(a, q, o, i, 'live')).join('')}</div>` : ''}`).join('');
  const foot = own || (askSay.has(key) && quick) ? say
    : quick ? '<div class="ask-foot plain">Or <button type="button" class="link-btn" data-ask-act="own">answer in your own words</button></div>'
      : `<div class="ask-say"><input class="ask-text-in" id="ask-in-${esc(key.replace(/\W/g, '-'))}" maxlength="4000" placeholder="Anything to add… (optional)" aria-label="Anything to add"><button type="button" class="small primary" data-ask-act="send" ${askBusy ? 'disabled' : ''}>Send answers</button></div>`;
  return `<div class="ask-card" ${at}>${text}${body}${foot}</div>`;
}
async function askSend(card, a, what) {
  const d = card.dataset, key = d.ask;
  if (askBusy) return;
  askBusy = key; chatRender();
  try {
    if (d.kind === 'plan') await post(`/api/tasks/${d.task}/approve`, { seen: d.msg });
    else if (d.kind === 'questions') await post(`/api/tasks/${d.task}/answers`, Object.assign({ seen: d.msg }, what));
    else if (d.kind === 'agent') await post(`/api/tasks/${d.task}/agent-answer`, { id: d.msg, answer: what.text });
    else await postOnce(`/api/chats/${d.chat}/messages`, { text: what.text, pick: !!what.pick, card: !!chatCur && d.chat !== chatCur.id }, 'ask-' + d.msg);
    delete askPicks[key]; askSay.delete(key);
  } catch (e) { toast(e.message, 6000); }
  askBusy = '';
  const here = chatCur && chatCur.id;
  if (here) await chatLoad(here);
  if (EMBED) embedTell({ changed: true }); else if (chatProject) { pjConvsFetch(); chatListChanged(); }
  chatRender();
}
// The card's own data, found again by its message: a click must act on what is on the screen.
function askFind(key) {
  for (const m of (chatCur || {}).messages || []) {
    if (m.ask && askId(m.ask) === key) return m.ask;
    for (const it of (m.status || {}).items || []) if (it.ask && askId(it.ask) === key) return it.ask;
  }
  return null;
}
document.addEventListener('click', (e) => {
  const card = e.target.closest('.ask-card'), b = card && e.target.closest('[data-ask-opt], [data-ask-act]'); if (!b) return;
  const key = card.dataset.ask, a = askFind(key); if (!a) return;
  const act = b.dataset.askAct, box = card.querySelector('.ask-text-in'), typed = box ? box.value.trim() : '';
  if (act === 'fold') { if (askOpened.has(key)) askOpened.delete(key); else askOpened.add(key); chatRender(); return; }
  if (act === 'own') { askSay.add(key); chatRender(); const el = document.querySelector(`.ask-card[data-ask="${CSS.escape(key)}"] .ask-text-in`); if (el) el.focus(); return; }
  if (act === 'approve') { askSend(card, a, {}); return; }
  if (act === 'say') {
    if (!typed) { toast('Write an answer first'); if (box) box.focus(); return; }
    askSend(card, a, a.kind === 'questions' ? { answers: { [askQuestions(a)[0].id]: [typed] } } : { text: typed }); return;
  }
  if (act === 'send') {
    const answers = {}; askQuestions(a).forEach((q) => { answers[q.id] = [...askChosen(a, q)]; });
    askSend(card, a, a.kind === 'questions' ? { answers, note: typed } : { text: [...Object.values(answers).flat(), typed].filter(Boolean).join(', ') }); return;
  }
  const q = askQuestions(a).find((x) => x.id === b.dataset.q), o = q && q.options[+b.dataset.askOpt]; if (o === undefined) return;
  if (askQuick(a)) { askSend(card, a, a.kind === 'questions' ? { answers: { [q.id]: [o] } } : { text: a.kind === 'agent' ? o : askSplit(o)[0], pick: true }); return; }
  const set = askChosen(a, q), had = set.has(o);
  if (!q.multi) set.clear();
  if (had) set.delete(o); else set.add(o);
  chatRender();
});
document.addEventListener('keydown', (e) => {
  if (e.key !== 'Enter' || e.isComposing || !e.target.classList || !e.target.classList.contains('ask-text-in')) return;
  const b = e.target.closest('.ask-card').querySelector('[data-ask-act="say"], [data-ask-act="send"]');
  if (b) { e.preventDefault(); b.click(); }
});
