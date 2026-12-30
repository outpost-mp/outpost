'use strict';
// A schedule asked for in a project chat (project_schedule.go): the card under the answer with the request and the
// times. Nothing is saved until Save schedule. Plain script: shares globals with app.js (see index.html).

function scheduleCards(m, chat) {
  return (m.schedules || []).map((s) => {
    const head = `<div class="offer-t">Schedule: ${esc(s.title)}</div><div class="offer-h">${esc(s.when)}, controller time · planned and run on your nodes</div>`;
    const ask = `<div class="sched-ask">${esc(s.prompt)}</div>`;
    if (s.saved) {
      const next = s.next ? ` Next run ${esc(nextRunText(s.next))}.` : '';
      const off = state.schedules_paused ? ' All schedules are paused.' : '';
      if (s.paused) return `<div class="offer-card sched-card">${head}<div class="offer-h">✓ Already saved, and paused. <a href="#/scheduled">Resume it on the Scheduled page</a></div></div>`;
      return `<div class="offer-card sched-card">${head}<div class="offer-h">✓ Saved.${next}${off} <a href="#/scheduled">Change or remove it on the Scheduled page</a></div></div>`;
    }
    return `<div class="offer-card sched-card" data-sched-chat="${esc(chat)}" data-sched-msg="${esc(m.id)}" data-sched-card="${esc(s.id)}">${head}${s.note ? `<div class="offer-h">${esc(s.note)}</div>` : ''}${ask}
      ${s.outside ? '<div class="offer-h warn-text">The model had read outside text (a web page or a file) when it wrote this. Read the request before you save it.</div>' : ''}
      <div class="mem-sug-acts"><button class="small primary" data-sched-act="save">Save schedule</button><button class="small" data-sched-act="dismiss">Not now</button></div></div>`;
  }).join('');
}

document.addEventListener('click', async (e) => {
  const b = e.target.closest('button[data-sched-act]');
  const card = b && b.closest('.sched-card');
  if (!card) return;
  const { schedChat: chat, schedMsg: msg, schedCard: id } = card.dataset;
  const act = b.dataset.schedAct;
  card.querySelectorAll('button').forEach((x) => { x.disabled = true; });
  try {
    await post(`/api/chats/${encodeURIComponent(chat)}/schedule`, { msg, card: id, act });
    if (act === 'save') { toast('Scheduled'); refresh(); }
    if (chatVisible()) await chatLoad(chat);
  } catch (err) { toast(err.message); card.querySelectorAll('button').forEach((x) => { x.disabled = false; }); }
});
