'use strict';
// Ready models card on the Models page (hands-off model placement, see placement.go). Plain script, no modules.

let placement = null, placementAt = 0, placementBusy = false;
const ROLE_NAMES = { coding: 'Coding', general: 'General', vision: 'Vision', embeddings: 'Embeddings', pictures: 'Pictures' };
const PLACE_ACTIONS = { load: 'Loaded', download: 'Downloaded and loaded', unload: 'Unloaded', remove: 'Removed' };

async function loadPlacement(force) {
  if (placementBusy || (!force && Date.now() - placementAt < 5000)) return;
  placementBusy = true;
  try { placement = await api('/api/placement'); placementAt = Date.now(); } catch (e) { /* older controller: the card stays hidden */ } finally { placementBusy = false; }
  renderPlacement();
}
async function savePlacement(body) {
  try { placement = await post('/api/placement', body); placementAt = Date.now(); renderPlacement(); } catch (e) { toast(e.message); loadPlacement(true); }
}
function placeRoleState(r) {
  if (r.state === 'ready') return pill('ready', r.nodes.length > 1 ? `Ready on ${r.nodes.length} nodes` : 'Ready');
  if (r.state === 'missing') return pill('loading', 'Not loaded yet');
  return pill('idle', r.role === 'embeddings' || r.role === 'pictures' ? 'On demand' : 'Loads when asked');
}
function renderPlacement() {
  const host = $('placement-card');
  if (!host) return;
  if (!placement) { setHTML('placement-card', ''); return; }
  const wasOpen = !!document.querySelector('.place-set[open]');
  const p = placement; p.events = p.events || []; p.manual_nodes = p.manual_nodes || [];
  const libs = ((models && models.models) || []).filter((m) => m.status === 'ready').map((m) => m.name);
  const modeText = { auto: 'Automatic', ask: 'Ask first', loaded: 'Loaded only' }[p.mode];
  const rows = p.roles.map((r) => {
    const where = r.nodes.map((n) => esc(n.name || n.model)).join(', ') || '<span class="muted">nowhere yet</span>';
    const opts = ['<option value="">Auto (best fit)</option>'].concat(libs.map((m) => `<option value="${esc(m)}" ${r.model === m ? 'selected' : ''}>${esc(m)}</option>`)).join('');
    const modelCell = r.role === 'pictures' || r.role === 'embeddings' ? '<span class="muted">Auto</span>' : `<select data-place-model="${r.role}" aria-label="${ROLE_NAMES[r.role]} model">${opts}</select>`;
    return `<tr><td><b>${ROLE_NAMES[r.role]}</b></td><td>${modelCell}</td><td>${where}</td>
      <td>${r.role === 'pictures' || r.role === 'embeddings' ? '<span class="muted">On demand</span>' : `<select data-place-keep="${r.role}" aria-label="${ROLE_NAMES[r.role]} keep"><option value="always" ${r.keep === 'always' ? 'selected' : ''}>Always ready</option><option value="demand" ${r.keep === 'demand' ? 'selected' : ''}>On demand</option></select>`}</td>
      <td>${placeRoleState(r)}</td></tr>`;
  }).join('');
  const ev = p.events.slice(0, 6).map((e) => `<li><span class="t">${esc(clock(e.at))}</span><span class="sp">${esc(PLACE_ACTIONS[e.action] || e.action)} <b>${esc(e.label || e.model)}</b> on ${esc(e.node_name || e.node)}: ${esc(e.why)}</span>${e.undone ? '<span class="muted">undone</span>' : (e.action === 'load' || e.action === 'download' || e.action === 'unload') ? `<a href="#" data-act="place-undo" data-id="${esc(e.id)}">Undo</a>` : ''}</li>`).join('');
  const manual = p.manual_nodes.length ? `<p class="sub wrap">${p.manual_nodes.length} node${p.manual_nodes.length > 1 ? 's are' : ' is'} on <b>Manual</b> model control (Outpost never changes ${p.manual_nodes.length > 1 ? 'their' : 'its'} model): ${esc(p.manual_nodes.join(', '))}. Change it in a node's details.</p>` : '';
  setHTML('placement-card', `<div class="card place-card">
    <div class="place-head"><h3>Ready models</h3><span class="pill ${p.mode === 'auto' ? 'st-ready' : 'st-idle'}">${modeText}</span><span class="spacer"></span>
      <details class="place-set"${wasOpen ? ' open' : ''}><summary class="small-btn">Settings</summary><div class="place-pop">
        <label>When a chat or the API needs a model that isn't loaded</label>
        <select data-place-mode aria-label="Placement mode"><option value="auto" ${p.mode === 'auto' ? 'selected' : ''}>Load it automatically (recommended)</option><option value="ask" ${p.mode === 'ask' ? 'selected' : ''}>Ask first, with a countdown</option><option value="loaded" ${p.mode === 'loaded' ? 'selected' : ''}>Only use what is loaded</option></select>
        <label>Start downloads by itself up to</label>
        <select data-place-gb aria-label="Automatic download limit">${[5, 10, 20, 50, 100].map((g) => `<option value="${g}" ${p.auto_gb === g ? 'selected' : ''}>${g} GB</option>`).join('')}${[5, 10, 20, 50, 100].includes(p.auto_gb) ? '' : `<option selected>${p.auto_gb} GB</option>`}</select>
        <p class="hint">Bigger downloads still ask. Models are removed only by the safe rules (one of each kind is kept; nothing used in the last 24 hours).</p>
      </div></details></div>
    <p class="hint place-hint">Outpost keeps these loaded and puts them on the best nodes by itself. Chats, tasks, projects and the API ask for a kind of model, not a node.</p>
    <div class="table-wrap"><table class="place-t"><thead><tr><th>Role</th><th>Model</th><th>Where now</th><th>Keep</th><th>State</th></tr></thead><tbody>${rows}</tbody></table></div>
    ${manual}
    ${ev ? `<h4 class="place-sub">Recent model changes</h4><ul class="place-log">${ev}</ul>` : ''}
  </div>`);
}
document.addEventListener('change', (e) => {
  const t = e.target;
  if (t.matches('[data-place-mode]')) savePlacement({ mode: t.value });
  else if (t.matches('[data-place-gb]')) savePlacement({ auto_gb: parseInt(t.value, 10) });
  else if (t.matches('[data-place-model], [data-place-keep]')) {
    const role = t.dataset.placeModel || t.dataset.placeKeep;
    const roles = placement.roles.map((r) => ({ role: r.role, model: r.model || '', keep: r.keep }));
    const row = roles.find((r) => r.role === role);
    if (t.dataset.placeModel) row.model = t.value; else row.keep = t.value;
    savePlacement({ roles });
  }
});
document.addEventListener('click', async (e) => {
  const a = e.target.closest('[data-act="place-undo"]');
  if (!a) return;
  e.preventDefault();
  try { await post('/api/placement/undo', { id: a.dataset.id }); toast('Undone'); } catch (err) { toast(err.message, 6000); }
  loadPlacement(true);
});
