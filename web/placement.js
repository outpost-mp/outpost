'use strict';
// Ready models card on the Models page (hands-off model placement, see placement.go). Plain script, no modules.

let placement = null, placementAt = 0, placementBusy = false, placeFbEdit = '';
const PLACE_FB_MAX = 3; // roleMaxFallbacks in placement.go
const PLACE_FB_ROLES = ['coding', 'general', 'vision']; // roleTakesFallbacks: embeddings vectors don't mix, pictures don't use the lineup
const ROLE_NAMES = { coding: 'Coding', general: 'General', vision: 'Vision', embeddings: 'Embeddings', pictures: 'Images' };
const PLACE_ACTIONS = { load: 'Loaded', download: 'Downloaded and loaded', unload: 'Unloaded', remove: 'Removed' };

async function loadPlacement(force) {
  if (placementBusy || (!force && Date.now() - placementAt < 5000)) return;
  placementBusy = true;
  try { placement = await api('/api/placement'); placementAt = Date.now(); } catch (e) { /* older controller: the card stays hidden */ } finally { placementBusy = false; }
  renderPlacement();
}
async function savePlacement(body) {
  try { placement = await post('/api/placement', body); placementAt = Date.now(); renderPlacement(); } catch (e) { toast(e.message); $('placement-card')._h = null; loadPlacement(true); } // drawn again even though its HTML is unchanged, so no menu keeps the refused value
}
function placeRoleState(r) {
  if (r.state === 'fallback') return '<span class="pill st-ready" title="The first choice could not be placed or failed to load; a fallback model serves this role">On fallback</span>';
  if (r.state === 'ready') return pill('ready', r.nodes.length > 1 ? `Ready on ${r.nodes.length} nodes` : 'Ready');
  if (r.state === 'missing') return pill('loading', 'Not loaded yet');
  return pill('idle', 'Not loaded'); // Keep already says On demand; State says what is true now
}
// The fallback line under a role's model picker: tags plus "edit", "+ fallback", or the pickers while editing.
function placeFbLine(r, libs) {
  if (!PLACE_FB_ROLES.includes(r.role)) return '';
  const fbs = r.fallbacks || [];
  const name = ROLE_NAMES[r.role];
  if (placeFbEdit !== r.role) {
    if (!fbs.length) return `<div class="place-fb"><a href="#" data-act="place-fb-edit" data-role="${r.role}" title="Models to try in order when the ${name} model can't be placed on any node or fails to load">+ fallback</a></div>`;
    return `<div class="place-fb">If it can't load: ${fbs.map((m) => `<span class="tag">${esc(m)}</span>`).join(' ')} <a href="#" data-act="place-fb-edit" data-role="${r.role}">edit</a></div>`;
  }
  const choices = (cur) => (cur && !libs.includes(cur) ? [cur] : []).concat(libs.filter((m) => m !== r.model && (m === cur || !fbs.includes(m)))); // a fallback no longer in the library still shows as itself
  const pick = fbs.map((m, i) => `<select data-place-fb="${r.role}" data-i="${i}" aria-label="${name} fallback ${i + 1}">${choices(m).map((x) => `<option value="${esc(x)}" ${x === m ? 'selected' : ''}>${esc(x)}</option>`).join('')}<option value="">remove</option></select>`).join('');
  const add = fbs.length < PLACE_FB_MAX ? `<select data-place-fb="${r.role}" data-i="new" aria-label="Add a ${name} fallback"><option value="" selected>+ add</option>${choices('').map((x) => `<option value="${esc(x)}">${esc(x)}</option>`).join('')}</select>` : '';
  return `<div class="place-fb">If it can't load: ${pick}${add} <a href="#" data-act="place-fb-done">done</a></div>`;
}
function placeRolesBody() {
  return placement.roles.map((r) => ({ role: r.role, model: r.model || '', keep: r.keep, fallbacks: (r.fallbacks || []).slice() }));
}
function renderPlacement() {
  const host = $('placement-card');
  if (!host) return;
  if (!placement) { setHTML('placement-card', ''); return; }
  const wasOpen = !!document.querySelector('.place-set[open]');
  const p = placement; p.events = p.events || []; p.manual_nodes = p.manual_nodes || [];
  const ready = ((models && models.models) || []).filter((m) => m.status === 'ready');
  const libs = ready.map((m) => m.name);
  const chatLibs = ready.filter((m) => !(m.embedding || m.rerank || m.speech || m.decision)); // fallback choices: chat models only
  const modeText = { auto: 'Automatic', ask: 'Ask first', loaded: 'Loaded only' }[p.mode];
  const rows = p.roles.map((r) => {
    const where = r.nodes.map((n) => esc(n.name || n.model) + (n.fallback ? ` <span class="muted">(fallback ${esc(n.model)})</span>` : '')).join(', ') || '<span class="muted">nowhere yet</span>';
    const opts = ['<option value="">Auto (best fit)</option>'].concat(libs.map((m) => `<option value="${esc(m)}" ${r.model === m ? 'selected' : ''}>${esc(m)}</option>`)).join('');
    const modelCell = r.role === 'pictures' || r.role === 'embeddings' ? '<span class="muted">Auto</span>' : `<select data-place-model="${r.role}" aria-label="${ROLE_NAMES[r.role]} model">${opts}</select>${placeFbLine(r, r.role === 'vision' ? chatLibs.filter((m) => m.vision).map((m) => m.name) : chatLibs.map((m) => m.name))}`;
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
    const roles = placeRolesBody();
    const row = roles.find((r) => r.role === role);
    if (t.dataset.placeModel) row.model = t.value; else row.keep = t.value;
    savePlacement({ roles });
  } else if (t.matches('[data-place-fb]')) {
    const roles = placeRolesBody();
    const row = roles.find((r) => r.role === t.dataset.placeFb);
    if (t.dataset.i === 'new') { if (t.value) row.fallbacks.push(t.value); } else if (t.value) row.fallbacks[+t.dataset.i] = t.value; else row.fallbacks.splice(+t.dataset.i, 1);
    savePlacement({ roles });
  }
});
document.addEventListener('click', (e) => {
  const a = e.target.closest('[data-act="place-fb-edit"], [data-act="place-fb-done"]');
  if (!a) return;
  e.preventDefault();
  placeFbEdit = a.dataset.act === 'place-fb-edit' ? a.dataset.role : '';
  renderPlacement();
});
document.addEventListener('click', async (e) => {
  const a = e.target.closest('[data-act="place-undo"]');
  if (!a) return;
  e.preventDefault();
  try { await post('/api/placement/undo', { id: a.dataset.id }); toast('Undone'); } catch (err) { toast(err.message, 6000); }
  loadPlacement(true);
});
