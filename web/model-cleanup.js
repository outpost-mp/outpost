'use strict';
// Models page: Clean up… for the whole cluster (model_use.go). Lists, per place, copies of models not
// loaded for the chosen number of days, and deletes the ticked ones through the existing routes: a node's
// models/cleanup and a model's unstore (the controller's copy of a Hugging Face model).
let cleanAllData = null, cleanAllSeq = 0;
async function openCleanAll() {
  $('clean-all-err').classList.add('hidden');
  setHTML('clean-all-list', '<p class="muted">Looking…</p>');
  openModal('modal-clean-all');
  await loadCleanAll();
}
async function loadCleanAll() {
  const days = $('clean-all-days').value, seq = ++cleanAllSeq;
  let data;
  try { data = await api(`/api/model-cleanup?days=${days}`); }
  catch (e) {
    if (seq !== cleanAllSeq) return; setHTML('clean-all-list', ''); $('clean-all-err').textContent = e.message; $('clean-all-err').classList.remove('hidden'); return; }
  if (seq !== cleanAllSeq) return; // the age was changed again while this one loaded
  cleanAllData = data;
  const since = new Date(cleanAllData.since), places = cleanAllData.places || [];
  const lastText = (it) => it.last ? `last used ${ago(it.last)}` : `not used since ${since.toLocaleDateString([], { day: 'numeric', month: 'short' })}`;
  const rows = places.map((p, pi) => `<div class="cl-place"><b>${esc(p.name)}</b> <span class="muted">· frees ${bytes(p.bytes)}</span></div>` + p.items.map((it, ii) =>
    `<label class="toggle cl-row"><input type="checkbox" class="clean-all-cb" data-p="${pi}" data-i="${ii}" checked><span class="cl-name">${esc(it.label || it.name)}</span><span class="muted cl-meta">${lastText(it)} · ${bytes(it.bytes)}</span></label>`).join('')).join('');
  const others = cleanAllData.others ? `<p class="muted">${cleanAllData.others} other node${cleanAllData.others > 1 ? 's' : ''}: nothing unused for ${days} days.</p>` : '';
  const young = Date.now() - since < days * 864e5 ? `<p class="hint">Outpost began keeping track on ${esc(since.toLocaleDateString())}, so a model counts as used then until ${days} days have passed.</p>` : '';
  setHTML('clean-all-list', (rows || `<p class="muted">Nothing has gone unused for ${days} days.</p>`) + others + young);
  document.querySelectorAll('.clean-all-cb').forEach((cb) => cb.addEventListener('change', updateCleanAll));
  updateCleanAll();
}
function cleanAllPicked() {
  return [...document.querySelectorAll('.clean-all-cb:checked')].map((cb) => [cleanAllData.places[+cb.dataset.p], cleanAllData.places[+cb.dataset.p].items[+cb.dataset.i]]);
}
function updateCleanAll() {
  const sel = cleanAllPicked(), total = sel.reduce((a, [, it]) => a + it.bytes, 0);
  $('clean-all-go').textContent = sel.length ? `Delete ${sel.length} cop${sel.length > 1 ? 'ies' : 'y'} (${bytes(total)})` : 'Delete';
  $('clean-all-go').disabled = !sel.length;
}
$('clean-all-open').onclick = openCleanAll;
$('clean-all-days').onchange = loadCleanAll;
$('clean-all-go').onclick = async () => {
  const byNode = {}, ctl = [], errs = [];
  cleanAllPicked().forEach(([p, it]) => { if (p.id) (byNode[p.id] = byNode[p.id] || []).push(it.name); else ctl.push(it.name); });
  $('clean-all-go').disabled = true;
  for (const [id, names] of Object.entries(byNode)) {
    try { await post(`/api/nodes/${encodeURIComponent(id)}/models/cleanup`, { names }); } catch (e) { errs.push(`${nodeName(nodeById(id) || { id })}: ${e.message}`); }
  }
  for (const name of ctl) {
    try { await post(`/api/models/${encodeURIComponent(name)}/unstore`); } catch (e) { errs.push(`${name}: ${e.message}`); }
  }
  if (errs.length) { $('clean-all-err').textContent = 'Some copies were not deleted. ' + errs.join('; '); $('clean-all-err').classList.remove('hidden'); updateCleanAll(); return; }
  closeModal('modal-clean-all'); toast('Cleaning up'); refresh();
};
