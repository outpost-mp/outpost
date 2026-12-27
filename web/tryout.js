'use strict';
// Try a model on my chats (tryout.go): replay the questions of recent chats on a loaded model and read the answers beside the old ones. Plain script, no modules.

let tryId = null, tryTimer = null;
function tryNodes() {
  return (state ? state.nodes : []).filter((n) => n.online && n.heartbeat && n.heartbeat.inference_ready && n.heartbeat.loaded_model && !n.heartbeat.paused);
}
function tryOpen() {
  const nodes = tryNodes();
  if (!nodes.length && !tryId) { toast('Load the model you want to try on a node first. Then it shows here.', 5000); return; }
  const cur = $('try-node').value;
  setHTML('try-node', nodes.map((n) => `<option value="${esc(n.id)}">${esc(n.heartbeat.loaded_model)} on ${esc(nodeName(n))}</option>`).join(''));
  if (nodes.some((n) => n.id === cur)) $('try-node').value = cur;
  $('try-err').classList.add('hidden');
  if (!tryId) { setHTML('try-items', ''); $('try-sum').classList.add('hidden'); }
  openModal('modal-try');
  if (!nodes.length) $('try-run').disabled = true; // the answers can still be read
  if (tryId) tryPoll();
}
function tryAvg(items, side) {
  const v = items.map((i) => i[side].tok_s).filter((x) => x > 0);
  return v.length ? v.reduce((a, b) => a + b, 0) / v.length : 0;
}
function tryDraw(t) {
  const done = t.items.filter((i) => i.candidate.status === 'done').length;
  const a = tryAvg(t.items, 'original'), b = tryAvg(t.items, 'candidate');
  setHTML('try-sum', `${esc(t.model)} on ${esc(t.node)} · ${done} of ${t.items.length} answered${a && b ? ` · speed ${b.toFixed(1)} tok/s now against ${a.toFixed(1)} tok/s before (average)` : ''}`);
  $('try-sum').classList.remove('hidden');
  setHTML('try-items', t.items.map((it) => {
    const c = it.candidate, o = it.original;
    const stat = { waiting: 'waiting for its turn…', working: 'answering…', stopped: 'stopped', failed: 'failed' }[c.status] || '';
    const stats = (s) => [s.tok_s && `${s.tok_s.toFixed(1)} tok/s`, s.tokens && `${s.tokens} tokens`].filter(Boolean).join(' · ');
    return `<details class="try-item"><summary><b>${esc(it.title || 'Chat')}</b> <span class="sub">${esc(cut(it.prompt, 90))}</span> <span class="sub try-st">${c.status === 'done' ? (c.tok_s ? c.tok_s.toFixed(1) + ' tok/s' : 'done') : esc(stat)}</span></summary>
      <p class="sub wrap"><b>Question:</b> ${esc(it.prompt)}</p>
      <div class="cmp-cols"><div class="cmp-col"><div class="cmp-h"><b>Before</b> <span class="muted">${esc(o.model || 'earlier model')}</span></div><div class="chat-text md cmp-text">${md(o.text || '')}</div><div class="sub cmp-stats">${esc(stats(o))}</div></div>
      <div class="cmp-col ${c.status}"><div class="cmp-h"><b>Now</b> <span class="muted">${esc(c.model || t.model)}</span></div>${stat ? `<p class="muted cmp-st">${esc(stat)}</p>` : ''}${c.error && c.status !== 'stopped' ? `<p class="error-msg">${esc(c.error)}</p>` : ''}${c.text ? `<div class="chat-text md cmp-text">${md(c.text)}</div>` : ''}<div class="sub cmp-stats">${esc(stats(c))}</div></div></div></details>`;
  }).join(''));
}
async function tryPoll() {
  clearTimeout(tryTimer);
  const id = tryId;
  if (!id || $('modal-try').classList.contains('hidden')) return;
  try {
    const t = await api('/api/tryouts/' + id);
    if (tryId !== id) return; // stopped, or another one started, meanwhile
    $('try-err').classList.add('hidden');
    const openIdx = [...document.querySelectorAll('#try-items .try-item')].map((d) => d.open);
    tryDraw(t);
    document.querySelectorAll('#try-items .try-item').forEach((d, i) => { d.open = !!openIdx[i]; });
    $('try-run').disabled = !t.done || !$('try-node').options.length;
    $('try-stop').classList.toggle('hidden', t.done);
    if (!t.done) tryTimer = setTimeout(tryPoll, 1500);
  } catch (e) { if (tryId !== id) return; $('try-err').textContent = e.message; $('try-err').classList.remove('hidden'); if (/gone|no such/.test(e.message)) { tryId = null; $('try-run').disabled = false; $('try-stop').classList.add('hidden'); } else tryTimer = setTimeout(tryPoll, 3000); }
}
$('try-open').onclick = tryOpen;
$('try-run').onclick = async () => {
  $('try-err').classList.add('hidden'); $('try-run').disabled = true;
  try {
    tryId = (await post('/api/tryouts', { node: $('try-node').value, count: +$('try-count').value })).id;
    $('try-stop').classList.remove('hidden');
    tryPoll();
  } catch (e) { $('try-err').textContent = e.message; $('try-err').classList.remove('hidden'); $('try-run').disabled = false; }
};
$('try-stop').onclick = async () => {
  const id = tryId;
  if (!id) return;
  tryId = null; clearTimeout(tryTimer); // first, so an answer on its way draws nothing
  try { await api('/api/tryouts/' + id, { method: 'DELETE' }); } catch (e) { toast(e.message); }
  setHTML('try-items', ''); $('try-sum').classList.add('hidden'); $('try-stop').classList.add('hidden'); $('try-run').disabled = false;
};
