'use strict';
// Usage page (route #/spending): what your own nodes answered this month and the electricity they used, then what
// Claude and OpenRouter cost per day and per task, from the controller's ledger (spend.go), with the monthly cap.
// The money parts show only when a cloud key is saved, a cap is set or the month has cloud spend.

let spendMonth = '';
let spendData = null;
let spendSaves = 0; // an answer asked for before the cap was saved still has the old one
let spendAt = 0; // when the page last fetched, so polling refreshes it every 10 s

async function loadSpending() {
  spendAt = Date.now();
  const month = spendMonth, saves = spendSaves; // another one may be picked before the answer is there: that one has its own request
  try {
    const got = await api('/api/spending' + (month ? '?month=' + encodeURIComponent(month) : ''));
    if (month !== spendMonth || saves !== spendSaves) return;
    spendData = got;
  } catch (e) {
    if (month !== spendMonth) return;
    setHTML('sp-tiles', `<div class="error-msg">${esc(e.message)}</div>`);
    return;
  }
  renderSpending();
}

// boxShow puts a saved number in its box, unless something else was typed there and not saved yet. boxSaved: it was, as v.
function boxShow(box, v) {
  if (document.activeElement === box || box.validity.badInput || (box._was !== undefined && box.value !== box._was)) return;
  box.value = v; box._was = box.value;
}
const boxSaved = (box, v) => { box._was = v; };

function monthLabel(key) {
  const [y, m] = key.split('-').map(Number);
  return new Date(y, m - 1, 1).toLocaleDateString(undefined, { month: 'long', year: 'numeric' });
}

function spendTokens(n) {
  if (n >= 1e6) return (n / 1e6).toFixed(1) + 'M';
  if (n >= 1e3) return Math.round(n / 1e3) + 'k';
  return String(n || 0);
}

function renderSpending() {
  const d = spendData;
  if (!d) return;
  const sel = $('sp-month');
  const opts = d.months.map((m) => `<option value="${esc(m)}"${m === d.month ? ' selected' : ''}>${esc(monthLabel(m))}</option>`).join('');
  if (sel._h !== opts) { sel.innerHTML = opts; sel._h = opts; }
  sel.value = d.month;

  const capOn = d.cap_usd > 0;
  const pct = capOn ? Math.min(100, Math.round((d.total / d.cap_usd) * 100)) : 0;
  const capLine = capOn
    ? (d.current ? `of ${usd(d.cap_usd)} monthly cap` : `monthly cap is now ${usd(d.cap_usd)}`)
    : me.role === 'admin' ? 'no monthly cap' : ''; // a plain user is not told the cap (spendViewFor), so it may be on
  const bar = capOn && d.current ? `<progress class="sp-bar${pct >= 100 ? ' over' : pct >= 80 ? ' near' : ''}" max="100" value="${pct}" aria-label="${pct}% of the monthly cap"></progress>` : '';
  const avg = d.tasks ? d.total / d.tasks : 0;
  // Local first: most clusters never call the cloud. Money tiles, the chart, the task table and the cap show only
  // when a cloud key is saved, a cap is set or this month has cloud calls.
  const cloud = !!(state && (state.has_claude_key || state.has_openrouter_key)) || d.total > 0 || d.calls > 0 || capOn;
  const en = d.energy, kwh = en ? (en.kwh >= 10 ? en.kwh.toFixed(1) : en.kwh.toFixed(2)) + ' kWh' : '';
  setHTML('sp-tiles', `${localTile(d.local, d.cap_hidden)}${en ? `<div class="tile"><span class="tile-k">Electricity (estimate)</span><span class="tile-v">${kwh}</span><span class="sub">${en.price_per_kwh ? 'about $' + en.cost.toFixed(2) : 'set a price below to see the cost'}</span></div>` : ''}${cloud ? `
    <div class="tile"><span class="tile-k">Cloud ${d.current ? 'this month' : 'in ' + esc(monthLabel(d.month))}</span><span class="tile-v">${usd(d.total)}</span><span class="sub">${capLine}</span>${bar}</div>
    <div class="tile"><span class="tile-k">Cloud tasks and chats</span><span class="tile-v">${d.tasks}</span><span class="sub">${d.calls} call${d.calls === 1 ? '' : 's'} · ${usd(avg)} each</span></div>
    <div class="tile"><span class="tile-k">Claude · OpenRouter</span><span class="tile-v">${usd(d.claude)}</span><span class="sub">OpenRouter ${usd(d.openrouter)}</span></div>` : ''}`);
  $('sp-cap-card').classList.toggle('hidden', !cloud);
  setHTML('sp-tokens', tokenUseHTML(d));

  const paused = $('sp-paused');
  paused.classList.toggle('hidden', !d.paused || !d.current);
  if (d.paused) paused.textContent = `${d.paused} task${d.paused === 1 ? ' is' : 's are'} paused at the monthly cap. Raise the cap below, or open the task and finish it with a local planner.`;

  // Bar chart: one stacked column per day, drawn as SVG (no inline styles under the CSP).
  const max = Math.max(...d.days.map((x) => x.claude + x.openrouter), 0);
  const W = 100 / d.days.length;
  const H = 120;
  const cols = d.days.map((x, i) => {
    const c = max ? (x.claude / max) * H : 0;
    const o = max ? (x.openrouter / max) * H : 0;
    const tip = `${x.day}: ${usd(x.claude + x.openrouter)}${x.openrouter ? ` (OpenRouter ${usd(x.openrouter)})` : ''}`;
    const xpos = (i * W + W * 0.12).toFixed(3);
    const w = (W * 0.76).toFixed(3);
    return `<g><title>${esc(tip)}</title>
      <rect class="sp-c" x="${xpos}" y="${(H - c).toFixed(2)}" width="${w}" height="${c.toFixed(2)}"></rect>
      <rect class="sp-o" x="${xpos}" y="${(H - c - o).toFixed(2)}" width="${w}" height="${o.toFixed(2)}"></rect>
      <rect class="sp-hit" x="${(i * W).toFixed(3)}" y="0" width="${W.toFixed(3)}" height="${H}"></rect></g>`;
  }).join('');
  const last = d.days.length;
  const mon = monthLabel(d.month).split(' ')[0].slice(0, 3);
  setHTML('sp-chart', max
    ? `<svg viewBox="0 0 100 ${H}" preserveAspectRatio="none" role="img" aria-label="Cloud spend per day">${cols}<line class="sp-base" x1="0" x2="100" y1="${H}" y2="${H}"></line></svg>
       <div class="sp-axis"><span>1 ${esc(mon)}</span><span>${last} ${esc(mon)}</span></div>`
    : '<div class="empty">No cloud planner calls this month.</div>');
  setHTML('sp-peak', max ? 'busiest day ' + usd(max) : '');

  setHTML('sp-top', d.top.length
    ? `<div class="table-wrap"><table><thead><tr><th>Task</th><th class="sp-wide">Planner</th><th class="r sp-wide">Calls</th><th class="r sp-wide">Tokens in / out</th><th class="r">Cost</th></tr></thead><tbody>${
      d.top.map((t) => `<tr${t.deleted ? '' : ` class="click" data-act="sp-open" data-id="${esc(t.id)}"`}><td>${t.deleted ? esc(t.title || 'Deleted task') : `<button type="button" class="row-btn">${esc(t.title || 'Untitled task')}</button>`}${t.deleted && t.title ? ' <span class="sub">(deleted)</span>' : ''}</td><td class="sp-wide">${esc(t.planner)}</td><td class="r sp-wide">${t.calls}</td><td class="r sp-wide">${spendTokens(t.in)} / ${spendTokens(t.out)}</td><td class="r">${usd(t.usd)}</td></tr>`).join('')
    }</tbody></table></div>`
    : '<div class="empty">No task used a cloud planner this month.</div>');

  // Nothing spent: one line instead of an empty chart and an empty table.
  const none = !max && !d.top.length;
  ['sp-chart-card', 'sp-top-h', 'sp-top'].forEach((id) => $(id).classList.toggle('hidden', none));
  $('sp-none').classList.toggle('hidden', !none || !cloud);

  renderEnergy(d.energy, d);
  boxShow($('sp-cap'), capOn ? String(d.cap_usd) : '');
}

$('sp-month').addEventListener('change', (e) => { spendMonth = e.target.value; loadSpending(); });
$('sp-top').addEventListener('click', (e) => {
  const row = e.target.closest('[data-act="sp-open"]');
  if (!row) return;
  // What is not a task is recorded with a word in front of the id of its chat or project.
  const m = row.dataset.id.match(/^(chat|opinion|projchat|prreview|projdraft)_([^@]+)/); // "@person" may follow (spendIDFor)
  location.hash = !m ? '#/tasks/' + row.dataset.id : (m[1] === 'chat' || m[1] === 'opinion' ? '#/chat/' : '#/projects/') + m[2];
});
$('sp-cap-save').addEventListener('click', async () => {
  const typed = $('sp-cap').value, raw = typed.trim(); // also empty when the box holds something that is not a number (badInput)
  const v = raw === '' ? 0 : Number(raw);
  const msg = $('sp-cap-msg');
  if ($('sp-cap').validity.badInput || !Number.isFinite(v) || v < 0) { msg.textContent = 'Enter a dollar amount, or leave it empty for no cap.'; return; }
  try {
    const got = await post('/api/spending/cap', { cap_usd: v });
    spendSaves++; spendData = got; boxSaved($('sp-cap'), typed);
    if (spendMonth && spendMonth !== spendData.month) await loadSpending(); else renderSpending();
    msg.textContent = v ? 'Saved. The cap is ' + usd(v) + ' a month.' : 'Saved. No monthly cap.';
  } catch (e) { msg.textContent = e.message; }
});
$('sp-cap').addEventListener('keydown', (e) => { if (e.key === 'Enter') $('sp-cap-save').click(); });

// localTile shows what your own nodes answered this month: free, but worth seeing next to the cloud numbers.
// A plain user is not sent these totals (hidden), which is not the same as none.
function localTile(l, hidden) {
  const k = (n) => n >= 1e6 ? (n / 1e6).toFixed(1) + 'M' : n >= 1e3 ? (n / 1e3).toFixed(1) + 'k' : String(n);
  if (hidden) return `<div class="tile"><span class="tile-k">Local models (free)</span><span class="tile-v">—</span><span class="sub">An admin sees what all nodes answered</span></div>`;
  if (!l || !l.calls) return `<div class="tile"><span class="tile-k">Local models (free)</span><span class="tile-v">0</span><span class="sub">No answers from your nodes this month yet</span></div>`;
  return `<div class="tile"><span class="tile-k">Local models (free)</span><span class="tile-v">${k(l.out + l.in)}</span><span class="sub">tokens in ${k(l.in)} (${k(l.cached)} cached), out ${k(l.out)}</span></div>
    <div class="tile"><span class="tile-k">Local answers</span><span class="tile-v">${k(l.calls)}</span><span class="sub">${[l.calls >= 1000 ? `${l.calls.toLocaleString()} answers` : '', l.avg_tps ? l.avg_tps.toFixed(1) + ' tok/s on average' : 'from your own nodes'].filter(Boolean).join(' · ')}</span></div>`;
}

// What each API token's apps used (token_usage.go). The last row is the rest of the local answers, so the rows add up to
// the tiles; a plain user has no cluster totals and sees only their own tokens.
const TOKEN_ROWS = 10;
let spTokensAll = false;
function tokenUseHTML(d) {
  const all = d.tokens || [];
  if (!all.length) return '';
  const shown = spTokensAll ? all : all.slice(0, TOKEN_ROWS);
  const owners = new Set(all.map((t) => t.owner_name || '')).size > 1;
  const sum = (k) => all.reduce((n, t) => n + (t[k] || 0), 0);
  const count = (n) => (n || 0).toLocaleString();
  const extra = (t) => [t.embeds ? `${count(t.embeds)} embedding request${t.embeds === 1 ? '' : 's'} (${spendTokens(t.embed_in)} tokens)` : '', t.pictures ? `${count(t.pictures)} picture${t.pictures === 1 ? '' : 's'}` : ''].filter(Boolean).join(' · ');
  const cells = (t) => t.calls ? `<td class="r">${count(t.calls)}</td><td class="r">${spendTokens(t.in)}${t.cached ? `<span class="sub sp-wide"> (${spendTokens(t.cached)} cached)</span>` : ''}</td><td class="r">${spendTokens(t.out)}</td>` : '<td class="r">0</td><td></td><td></td>';
  const rows = shown.map((t) => `<tr><td>${t.name ? esc(t.name) : '<span class="sub">Token of a deleted account</span>'}${t.revoked && t.name ? ' <span class="sub">(revoked)</span>' : ''}${extra(t) ? `<div class="sub">${extra(t)}</div>` : ''}</td>${owners ? `<td class="sp-wide">${esc(t.owner_name || '')}</td>` : ''}${cells(t)}</tr>`).join('');
  const l = d.local || {};
  const left = { calls: l.calls - sum('calls'), in: l.in - sum('in'), cached: l.cached - sum('cached'), out: l.out - sum('out') };
  const rest = left.calls > 0 ? `<tr class="sp-rest"><td>Everything else<div class="sub">Chats, projects and tasks${d.tokens_since ? ', and all use before the count per token began on ' + esc(dayLabel(d.tokens_since)) : ''}</div></td>${owners ? '<td class="sp-wide"></td>' : ''}${cells(left)}</tr>` : '';
  const more = all.length - shown.length;
  return `<div class="section-head"><h2>By API token</h2></div>
    <div class="table-wrap"><table><thead><tr><th>Name</th>${owners ? '<th class="sp-wide">Owner</th>' : ''}<th class="r">Answers</th><th class="r">Tokens in</th><th class="r">Tokens out</th></tr></thead><tbody>${rows}${rest}</tbody></table></div>
    ${more > 0 ? `<p class="sp-more"><button type="button" class="small" data-act="sp-tokens-all">Show ${more} more</button></p>` : ''}`;
}
function dayLabel(day) { return new Date(day + 'T12:00:00').toLocaleDateString(undefined, { month: 'long', day: 'numeric' }); }
$('sp-tokens').addEventListener('click', (e) => {
  if (e.target.closest('[data-act="sp-tokens-all"]')) { spTokensAll = true; renderSpending(); }
});

// Electricity estimate (energy.go): only the parts of each node that report power, so it is a floor, not the wall figure.
function renderEnergy(e, d) {
  $('sp-energy').classList.toggle('hidden', !e);
  if (!e) return;
  const fmt = (k) => (k >= 10 ? k.toFixed(1) : k.toFixed(2)) + ' kWh';
  const rows = e.nodes.map((n) => `<tr><td>${esc(n.name)}</td><td class="r">${fmt(n.kwh)}</td>${e.price_per_kwh ? `<td class="r">$${(n.kwh * e.price_per_kwh).toFixed(2)}</td>` : ''}</tr>`).join('');
  setHTML('sp-energy-body', `<p><b>${fmt(e.kwh)}</b>${e.price_per_kwh ? ` · about <b>$${e.cost.toFixed(2)}</b> at $${e.price_per_kwh} per kWh` : ''} <span class="sub">${esc(monthLabel(d.month))}, measured on the nodes that report power</span></p>
    ${rows ? `<div class="table-wrap"><table><thead><tr><th>Node</th><th class="r">Energy</th>${e.price_per_kwh ? '<th class="r">Cost</th>' : ''}</tr></thead><tbody>${rows}</tbody></table></div>` : '<p class="sub">Nothing measured yet. Nodes report power every few seconds where they can.</p>'}
    <p class="hint">An estimate and a floor: it counts graphics cards that report power (NVIDIA, and AMD or Intel on Linux) and the CPU on Linux, not the board, disks, fans or the power supply's losses.${d.current && e.no_sensor && e.no_sensor.length ? ` Not measured now: ${esc(e.no_sensor.join(', '))} (no power sensor readable).` : ''}</p>`);
  boxShow($('sp-kwh'), e.price_per_kwh ? String(e.price_per_kwh) : '');
}
$('sp-kwh-save').addEventListener('click', async () => {
  const typed = $('sp-kwh').value, raw = typed.trim();
  const v = raw === '' ? 0 : Number(raw);
  const msg = $('sp-kwh-msg');
  if ($('sp-kwh').validity.badInput || !Number.isFinite(v) || v < 0) { msg.textContent = 'Enter a price, or leave it empty.'; return; }
  try { await post('/api/spending/power-price', { price_per_kwh: v }); boxSaved($('sp-kwh'), typed); await loadSpending(); msg.textContent = v ? 'Saved.' : 'Saved. kWh only.'; } catch (e) { msg.textContent = e.message; }
});
