'use strict';
// Models page. Plain script, no modules: shares globals with app.js and loads after it (see index.html).

// ---------- models ----------
const recommendedAnywhere = (name) => Object.entries((models && models.recommended) || {}).some(([id, r]) => r.name === name && nodeById(id));
async function waitModelReady(name) {
  for (let i = 0; i < 90; i++) {
    const m = (await api('/api/models')).models.find((x) => x.name === name);
    if (m && m.status === 'ready') return;
    if (m && m.status === 'failed') throw new Error(`${name} could not be added: ${m.error}`);
    await new Promise((r) => setTimeout(r, 1000));
  }
  throw new Error(`Timed out adding ${name} to the library`);
}
// Load a model on a node; adds it to the library first (nodes download it) when it is only in the catalog.
async function loadOnNode(nodeId, name, addFirst) {
  try {
    if (addFirst) { toast('Adding to the library…'); await post('/api/models', { catalog_id: name, storage: 'direct' }).catch((e) => { if (!/already in the library/.test(e.message)) throw e; }); await waitModelReady(name); }
    await post(`/api/nodes/${nodeId}/load`, { name });
    toast('Setting up the model; progress shows in the node\'s details');
  } catch (e) { toast(e.message, 6000); throw e; }
  refresh();
}
let pickSeq = 0; // which opening of the dialog an answer belongs to: adding to the library can take over a minute
function openPick(name, isCatalog) {
  const seq = ++pickSeq;
  const entry = isCatalog ? models.catalog.find((c) => c.id === name) : models.models.find((m) => m.name === name);
  $('pick-model').textContent = entry ? (entry.label || entry.name) : name;
  $('pick-err').classList.add('hidden');
  const fits = ((isCatalog ? models.catalog_fits : models.fits) || {})[name] || [];
  setHTML('pick-list', fits.length ? [...fits].sort(bestFirst).map((f) => {
    const n = state.nodes.find((x) => x.id === f.node_id), cur = n && n.heartbeat && n.heartbeat.loaded_model;
    const rec = (models.recommended || {})[f.node_id];
    const old = f.fit === 'no' && f.build_note;
    const why = old ? f.build_note : !f.online ? 'offline' : !f.can_load ? 'busy' : f.fit === 'no' ? 'too big for this node' : '';
    return `<div class="pick-row"><div class="grow"><b>${esc(f.name)}</b> <span class="rate-mark">${rateMark(f.rating)}</span>${rec && rec.name === name ? ' <span class="pill st-ready">Recommended</span>' : ''}
      <div class="sub wrap u22">${old ? '' : `${FIT_TEXT[f.fit]} · `}needs about ${bytes(f.need_bytes)}${cur && cur !== name ? ` · replaces ${esc(cur)}` : ''}${why ? ' · ' + esc(why) : ''}${f.build_note && !old ? ' · ' + esc(f.build_note) : ''}</div></div>
      <button class="small primary" data-pick-node="${f.node_id}" ${why ? 'disabled' : ''}>Load</button></div>`;
  }).join('') : '<div class="empty">No nodes yet.</div>');
  $('pick-list').onclick = async (e) => {
    const b = e.target.closest('[data-pick-node]'); if (!b || b.disabled) return;
    b.disabled = true; b.textContent = 'Working…';
    try { await loadOnNode(b.dataset.pickNode, name, isCatalog); if (seq === pickSeq) closeModal('modal-pick'); }
    catch (err) { if (seq === pickSeq) { $('pick-err').textContent = err.message; $('pick-err').classList.remove('hidden'); } } // loadOnNode said it in a toast too
    b.disabled = false; b.textContent = 'Load';
  };
  openModal('modal-pick');
}
const isDirect = (m) => m.storage === 'direct';
// Models that Store all on controller would download: the same ones that show a Store on controller item.
const storeAllList = () => ((models && models.models) || []).filter((m) => isDirect(m) && m.status === 'ready' && !m.format && !m.source);
function storageLabel(m) {
  if (m.share) {
    const where = esc(((models && models.share_names) || {})[m.share] || 'a removed folder');
    return `<span title="${m.source === 'share' ? 'Kept in this network folder' : 'Downloaded into this network folder'}; nodes copy it from the controller, which reads it from there">Network folder ${where}</span>`;
  }
  if (m.source === 'url') return '<span title="Downloaded from a web address to the controller; nodes copy it from there">On controller</span>';
  if (m.source === 'upload') return '<span title="Uploaded through this page; nodes copy it from the controller">On controller</span>';
  return isDirect(m) ? '<span title="Each node downloads it from Hugging Face when you load it">Nodes download</span>'
    : '<span title="Downloaded once to the controller and copied to nodes over your network">On controller</span>';
}
const FIT_TEXT = { vram: 'fits in graphics memory', split: 'partly in system memory', ram: 'processor or shared memory', no: 'does not fit' };
// The controller's rating of a model on a node (model_rating.go): 0 does not fit, 5 is best.
const RATE_WORD = ['Too big', 'Very slow', 'Slow', 'Usable', 'Good', 'Fast'];
const rateBars = (r) => `<span class="rate r${r}" aria-hidden="true">${'<i></i>'.repeat(5)}</span>`;
const rateMark = (r) => `${rateBars(r)}<span>${RATE_WORD[r]}</span>`;
const bestFirst = (a, b) => b.rating - a.rating || (b.tps || 0) - (a.tps || 0) || a.name.localeCompare(b.name);
// rateCell is a model's rating on the best online node; pressing it lists every node, each with a Load button.
// opts: key names the list so it stays open across redraws; model (with catalog) adds the Load buttons.
function rateCell(fits, opts = {}) {
  if (!fits || !fits.length) return '<span class="muted">—</span>';
  const online = fits.filter((f) => f.online), pool = [...(online.length ? online : fits)].sort(bestFirst);
  const top = pool[0], fast = pool.filter((f) => f.rating === 5).length;
  const old = fits.filter((f) => f.fit === 'no' && f.build_note); // its llama.cpp cannot load it, whatever its memory
  let where = !online.length ? 'no nodes online' : !top.rating ? (pool.every((f) => old.includes(f)) ? 'needs a newer llama.cpp' : 'fits no node') : fast > 1 ? `fast on ${fast} of ${online.length} nodes` : pool.length > 1 ? `best on ${top.name}` : `on ${top.name}`;
  if (top.rating && top.build_note) where += ' · no pictures there';
  const fit = [...fits].sort(bestFirst).filter((f) => f.rating), big = fits.filter((f) => !f.rating && !old.includes(f));
  const rec = (models && models.recommended) || {};
  const rows = fit.map((f) => {
    const why = !f.online ? 'offline' : !f.can_load ? 'busy' : '';
    const best = opts.model && rec[f.node_id] && rec[f.node_id].name === opts.model ? ' · recommended for it' : '';
    const load = opts.model && opts.load !== false ? `<button class="small" data-act="rate-load" data-node="${esc(f.node_id)}" data-name="${esc(opts.model)}"${opts.catalog ? ' data-catalog="1"' : ''} aria-label="Load on ${esc(f.name)}" ${why ? 'disabled' : ''}>Load</button>` : '';
    return `<div class="rate-row"><b>${esc(f.name)}</b><span class="rate-mark">${rateMark(f.rating)}</span><span class="rate-how">${f.tps ? `${f.tps > 200 ? 'over 200' : `about ${Math.max(1, Math.round(f.tps))}`} tokens/s · ` : ''}${FIT_TEXT[f.fit]}${why ? ' · ' + why : ''}${best}${f.build_note ? ' · ' + esc(f.build_note) : ''}</span>${load}</div>`;
  }).join('');
  const tooBig = big.length ? `<div class="rate-none">Too big for ${countOf(big.length, 'node')}: ${esc(big.map((f) => f.name).join(', '))}</div>` : '';
  const tooOld = old.map((f) => `<div class="rate-none">${esc(f.name)}: ${esc(f.build_note)}</div>`).join('');
  return `<details class="rate-pop" data-keep="${esc(opts.key || '')}"><summary title="How well it runs on each node">${rateMark(top.rating)}</summary><div class="rate-list">${opts.title ? `<div class="rate-title">${esc(opts.title)} <span class="muted">needs about ${bytes(fits[0].need_bytes)}</span></div>` : ''}${rows}${tooBig}${tooOld}</div></details><div class="rate-where">${esc(where)}</div>`;
}
// lastUsedCell is when a node last had the model loaded (model_use.go): "now" while one has, grey once it is a week old.
function lastUsedCell(m) {
  const on = state.nodes.filter((n) => n.online && n.heartbeat && n.heartbeat.loaded_model === m.name).length;
  if (on) return `<span title="Loaded now">now${on > 1 ? ` · on ${on} nodes` : ''}</span>`;
  const t = (models.last_used || {})[m.name];
  const since = models.use_since ? new Date(models.use_since).toLocaleDateString([], { day: 'numeric', month: 'short' }) : '';
  if (!t) return `<span class="muted" title="No node has loaded it since Outpost began keeping track${since ? ' on ' + esc(since) : ''}">never</span>`;
  const old = srvNow() - new Date(t) > 7 * 864e5;
  return `<span class="${old ? 'muted' : ''}" title="Last loaded on a node ${esc(new Date(t).toLocaleString())}">${ago(t)}</span>`;
}
// checkBadge shows what the background check of a model's files found (model_check.go). It only warns:
// the model works as before. A details fold so the list opens on a phone too, where there is no hover.
function checkBadge(m) {
  const w = (m.check && m.check.warnings) || [];
  if (!w.length) return '';
  return ` <details class="holders chk" data-keep="chk:${esc(m.name)}"><summary class="st-warn" title="A check of its files found something odd. The model still works; open to read." aria-label="${w.length > 1 ? w.length + ' file warnings' : 'File warning'}">⚠</summary><div class="holders-list"><b>${w.length > 1 ? w.length + ' file warnings' : 'File warning'}</b><br>${w.map(esc).join('<br>')}<br><span class="muted">Checked ${esc(new Date(m.check.at).toLocaleString())}. The model can still be used.</span></div></details>`;
}
// Library row buttons: the one that matters now stays visible (Load…, or Pause, Resume, Retry); the rest is in ⋯.
// key names the ⋯ menu so it stays open when the table is redrawn (setHTML keeps details with data-keep open).
function rowActs(main, rest, key) {
  return main.join('') + `<details class="menu" data-keep="${key}"><summary class="small" aria-label="More actions">⋯</summary><div class="menu-list">${rest.join('')}</div></details>`;
}
// The type of a model that is not in the catalog. "" leaves it to the name, which is right for most.
const KINDS = [['chat', 'Chat'], ['embedding', 'Embedding'], ['rerank', 'Reranker'], ['speech', 'Speech to text'], ['decision', 'Routing']];
const kindOptions = (chosen, auto) => [['', auto], ...KINDS].map(([v, l]) => `<option value="${v}" ${(chosen || '') === v ? 'selected' : ''}>${l}</option>`).join('');
const kindPick = (id) => `<label class="muted">Type <select id="${id}">${kindOptions('', 'Auto (from the name)')}</select></label>`;
function renderModels() {
  if (!models) return;
  if (typeof loadPlacement === 'function') loadPlacement();
  setHTML('models-disk', `${bytes(models.disk_free)} free on the controller`);
  const holders = (name) => state.nodes.filter((n) => n.hello && (n.hello.models || []).some((m) => m.name === name)).map(nodeName);
  const list = models.models;
  const toStore = storeAllList(), dl = models.download_share ? ((models.share_names || {})[models.download_share] || 'a network folder') : '';
  $('store-all').classList.toggle('hidden', !toStore.length);
  $('store-all').title = toStore.length ? `Download the ${toStore.length} model${toStore.length > 1 ? 's' : ''} that nodes now fetch from Hugging Face ${dl ? 'into ' + dl : 'to the controller'} once, so nodes copy them over your network` : '';
  setHTML('models-list', !list.length ? `<div class="empty">No models yet. Pick one below.</div>` :
    `<div class="table-wrap"><table class="lib" data-resize="models"><thead><tr><th>Model</th><th>Runs</th><th>Size</th><th>Last used</th><th><span class="sr-only">Actions</span></th></tr></thead><tbody>${list.map((m) => {
      const pct = m.bytes_total ? 100 * m.bytes_done / m.bytes_total : 0;
      const status = m.status === 'downloading' ? `<div class="prog"><span>downloading to ${m.share ? 'network folder' : 'controller'} ${bytes(m.bytes_done)} of ${bytes(m.bytes_total)}</span>${bar(pct, 'good')}</div>`
        : m.status === 'paused' ? `<div class="prog"><span>${pill('paused', 'paused')} at ${bytes(m.bytes_done)} of ${bytes(m.bytes_total)}</span>${bar(pct, 'good')}${m.error ? `<span class="muted">${esc(m.error)}</span>` : ''}</div>`
        : m.status === 'uploading' && m.source === 'disk' ? pill('loading', 'checking files')
        : m.status === 'uploading' && m.source === 'share' ? `<div class="prog"><span>${pill('loading', 'checking files')} ${m.hashing && m.bytes_done ? bytes(m.bytes_done) + ' of ' + bytes(m.bytes_total) : '<span class="muted">waiting for its turn</span>'}</span>${bar(pct, 'good')}</div>`
        : m.status === 'uploading' ? `<div class="prog"><span>${pill('uploading', 'uploading')} ${bytes(m.bytes_done)} of ${bytes(m.bytes_total)}${m.hashing ? ' <span class="muted">· checking the file…</span>' : uploadRunning === m.name ? '' : ' <span class="muted">· not running: choose the same file again under Add a model, Upload, to continue</span>'}</span>${bar(pct, 'good')}</div>`
        : m.status === 'resolving' ? pill('loading', 'checking Hugging Face')
        : m.status === 'failed' ? `${pill('failed')} <span class="muted">${esc(m.error)}</span>`
        : m.offline ? `<span class="st-warn" title="The network folder that holds it is not responding. Nodes that already have a copy keep running it.">folder not responding</span>` : pill('ready');
      const h = holders(m.name), nm = esc(m.name);
      const main = [], rest = [], hf = !!m.format; // hf: a Hugging Face folder model, run by vLLM and loaded from a node's Change… dialog
      const chat = !(m.embedding || m.rerank || m.decision || m.speech || m.picture);
      if (m.status === 'downloading') main.push(`<button class="small" data-act="model-pause" data-name="${nm}" title="Stop downloading and keep what has arrived; Resume continues from there">Pause</button>`);
      if (m.status === 'paused') main.push(`<button class="small primary" data-act="model-resume" data-name="${nm}">Resume</button>`);
      if (m.status === 'failed' && m.source === 'share') main.push(`<button class="small primary" data-act="model-retry" data-name="${nm}" title="Read the files in the network folder again and check them">Check again</button>`);
      else if (m.status === 'failed' && m.source !== 'upload') main.push(`<button class="small" data-act="model-retry" data-name="${nm}">Retry</button>`);
      if (m.status === 'ready' && chat && !hf) main.push(`<button class="small" data-act="pick-model" data-name="${nm}">Load…</button>`);
      const vf = ((models.fits || {})[m.name] || []).filter((f) => f.fit === 'vram' && f.can_load);
      if (m.status === 'ready' && vf.length && chat && !hf) rest.push(`<button class="small" data-act="model-load-fit" data-name="${nm}" title="Loads it on: ${esc(vf.map((f) => f.name).join(', '))}. Replaces any model those nodes have loaded.">Load on ${vf.length} node${vf.length > 1 ? 's' : ''} it fits</button>`);
      if (isDirect(m) && m.status === 'ready' && !hf) rest.push(`<button class="small" data-act="model-store" data-name="${nm}" title="Download it to the controller too, so nodes copy it over your network instead of from the internet">Store on controller</button>`);
      // The controller's copy stays while a node copies it or a release of it runs (model_release_guard.go): the buttons say why.
      const held = (models.transfers || {})[m.name], relTo = (models.releasing || {})[m.name], heldDis = held ? ` disabled title="${esc(held.charAt(0).toUpperCase() + held.slice(1))}"` : '';
      if (!isDirect(m) && !m.source && !m.share && m.status === 'ready') rest.push(`<button class="small" data-act="model-release" data-name="${nm}"${heldDis || ` title="Copy it to the node with the most free disk, then free ${bytes(m.bytes_total)} on the controller. Other nodes copy it from that node."`}>Release to a node</button>`);
      if (!isDirect(m) && !m.source && !m.share && m.status !== 'failed') rest.push(`<button class="small" data-act="model-unstore" data-name="${nm}"${heldDis || ` title="Free ${bytes(m.bytes_total)} on the controller; nodes download it from Hugging Face instead"`}>Free controller space</button>`);
      const ce = models.catalog.find((c) => c.id === m.name);
      if (!ce && !hf && !m.picture) rest.push(`<label class="menu-field" title="What the model does. Only chat models can be picked for chats and tasks">Type <select class="small" data-kind="${nm}" aria-label="Model type">${kindOptions(m.kind, 'Auto (' + ((KINDS.find((k) => k[0] === m.kind_guess) || KINDS[0])[1]) + ')')}</select></label>`);
      if ((chat || m.sampling) && !hf && !m.picture) rest.push(`<button class="small" data-act="model-sampling" data-name="${nm}" title="Temperature, top-p, top-k and min-p used when a request sends none">Sampler settings…</button>`);
      if (!m.embedding && !m.picture) rest.push(`<label class="menu-field" title="Used to route hard subtasks to the strongest model">Strength <select class="small" data-tier="${nm}" aria-label="Model strength">${[['', 'auto (' + (m.tier_guess || 'medium') + ')'], ['small', 'Small'], ['medium', 'Medium'], ['large', 'Large']].map(([v, l]) => `<option value="${v}" ${(m.tier || '') === v ? 'selected' : ''}>${l}</option>`).join('')}</select></label>`);
      if (chat) rest.push(`<label class="menu-field" title="On: Outpost never loads or chooses this model by itself. It answers when somebody loads it and picks it by name. On from the start for abliterated and uncensored models">Only load manually <input type="checkbox" data-manual="${nm}" ${m.manual_only ? 'checked' : ''}></label>`);
      rest.push(`<button class="small" data-act="model-pin" data-name="${nm}" data-pinned="${m.pinned ? '' : '1'}" title="${m.pinned ? 'Unpin: a node may remove it to make room when its disk is full' : 'Pin: never removed from a node to make room'}">${m.pinned ? 'Unpin' : 'Pin'}</button>`);
      rest.push(`<button class="small danger" data-act="model-delete" data-name="${nm}">${['downloading', 'paused', 'uploading'].includes(m.status) ? 'Cancel' : 'Remove'}</button>`);
      if (m.repo) rest.push(`<div class="menu-note">${esc(m.repo)}</div>`);
      if (ce && ce.license) rest.push(`<div class="menu-note">License: ${esc(ce.license)}</div>`);
      const tag = (text, title) => ` <span class="mtag" title="${title}">${text}</span>`;
      const tags = (m.vision ? tag('Vision', 'Reads images: loaded with its vision projector') : '')
        + (hf ? tag('vLLM', 'A Hugging Face folder model. vLLM runs it, on nodes where vLLM is installed. Load it from such a node\'s Change… dialog on the Nodes page.') : '')
        + (m.embedding ? tag('Embedding', 'Turns text into vectors for search; not a chat model. Used by /v1/embeddings and knowledge bases') : '')
        + (m.rerank ? tag('Reranker', 'Re-orders search results by how well they answer the question; not a chat model. Used automatically once a node has it') : '')
        + (m.decision ? tag('Routing', 'Checks which thread a project chat message belongs to; not a chat model. Used automatically once a node has it') : '')
        + (m.speech ? tag('Speech', 'Turns speech into text; not a chat model. Used by the microphone button and for audio files') : '')
        + (m.picture ? tag('Pictures', 'Makes pictures or video; not a chat model. Used on the New image page, where nodes copy it from here') : '')
        + (chat && m.manual_only ? tag('Manual', 'Only loaded manually: Outpost never loads or chooses it by itself. Change it in the ⋯ menu.') : '')
        + (m.pinned ? tag('Pinned', 'Never removed from a node to make room. Unpin it from the ⋯ menu.') : '')
        + (m.source === 'url' ? tag('From URL', 'Downloaded from a web address') : m.source === 'upload' ? tag('Uploaded', 'Uploaded from your computer') : '')
        + (m.sampling ? tag('Custom sampling', 'Custom sampler settings are set for this model') : '')
        + (m.offline ? ' <span class="mtag st-failed" title="The network folder is not responding">Folder offline</span>' : '');
      const note = relTo ? `releasing to ${esc(relTo)}; the controller's copy is freed when it arrives` : held ? esc(held.split(';')[0]) : '';
      const under = (m.status !== 'ready' || m.offline ? status : '') + (note ? ` <span class="muted">${note}</span>` : '');
      const on = !h.length ? '<span class="muted">no copy on a node</span>' : h.length === 1 ? `<span class="holder1" title="${esc(h[0])}">copy on ${esc(h[0])}</span>` : `<details class="holders" data-keep="holders:${nm}"><summary>copies on ${h.length} nodes</summary><div class="holders-list">${h.map(esc).join('<br>')}</div></details>`;
      return `<tr><td><b title="${esc(m.repo || '')}">${esc(m.label || m.name)}</b>${tags}${checkBadge(m)}${under ? `<div class="mstat">${under}</div>` : ''}</td><td class="mrate">${m.status === 'ready' && chat ? rateCell((models.fits || {})[m.name], { key: 'rate:' + m.name, model: m.name, load: !hf, title: m.label || m.name }) : '<span class="muted">—</span>'}</td><td class="msize">${m.bytes_total ? bytes(m.bytes_total) : '—'}<div class="mstore">${storageLabel(m)}</div></td><td class="mlu">${lastUsedCell(m)}<div class="mon">${on}</div></td><td class="r"><div class="btns u24 macts">${rowActs(main, rest, 'menu:' + nm)}</div></td></tr>`;
    }).join('')}</tbody></table></div>`);
  const found = models.found || [];
  const shareFinds = {}; found.filter((f) => f.where === 'share').forEach((f) => { (shareFinds[f.share] = shareFinds[f.share] || []).push(f); });
  const whereText = (f) => f.where === 'controller' ? 'On the controller' : f.where === 'share' ? `In network folder ${esc(f.share_name)}${f.dir ? ` <span class="muted">· ${esc(f.dir)}/</span>` : ''}` : 'On ' + esc(f.node_name);
  setHTML('found-models', !found.length ? '' : `<details class="card" open><summary><b>Found on a disk, not in the library</b> <span class="sub">${found.length} model${found.length > 1 ? 's' : ''}</span></summary>
    <p class="hint">GGUF files in the controller's or a node's models folder, or in a network folder from Settings → Models. <b>Add to library</b> checks the files once (a large model in a network folder takes a few minutes). Nothing is copied or deleted: a model in a network folder stays there, and nodes copy it when they need it. Models found on the controller or a node are kept pinned, so they are never removed to make room.</p>
    ${Object.values(shareFinds).filter((l) => l.length > 1).map((l) => `<button class="small" data-act="model-adopt-all" data-share="${esc(l[0].share)}">Add all ${l.length} from ${esc(l[0].share_name)}</button>`).join(' ')}
    <div class="table-wrap"><table><tbody>${found.map((f) => `<tr><td class="mono">${esc(f.name)}${f.files.length > 1 ? ` <span class="muted">(${f.files.length} files)</span>` : ''}</td><td>${whereText(f)}</td><td>${bytes(f.bytes)}</td><td class="r"><button class="small primary" data-act="model-adopt" data-where="${esc(f.where)}" data-node="${esc(f.node || '')}" data-share="${esc(f.share || '')}" data-dir="${esc(f.dir || '')}" data-name="${esc(f.name)}">Add to library</button></td></tr>`).join('')}</tbody></table></div></details>`);
  const have = {}; list.forEach((m) => { have[m.name] = m; });
  // Discover: one compact row per catalog model; suggested ones first. Per-node fit
  // lives in the "Add and load on…" picker; the row says how many online nodes it fits.
  const onlineN = state.nodes.filter((n) => n.online).length;
  const catFits = (id) => ((models.catalog_fits || {})[id] || []).filter((f) => f.online);
  const sugg = (models.suggested || []).map((sg) => sg.id);
  const order = [...models.catalog].sort((a, b) => {
    const ia = sugg.indexOf(a.id), ib = sugg.indexOf(b.id);
    if ((ia < 0) !== (ib < 0) || ia >= 0) return (ia < 0 ? 1e9 : ia) - (ib < 0 ? 1e9 : ib);
    // not suggested: what fits an online node first
    return (catFits(b.id).some((f) => f.fit !== 'no') ? 1 : 0) - (catFits(a.id).some((f) => f.fit !== 'no') ? 1 : 0);
  });
  // The default view is what fits the online nodes; with none online there is nothing to size against, so it shows everything.
  const cf = catFilter === 'fits' && !onlineN ? 'all' : catFilter;
  const q = catQuery.trim().toLowerCase();
  const shown = order.filter((c) => {
    const fits = catFits(c.id);
    if (cf === 'fits' && !fits.some((f) => f.fit !== 'no')) return false;
    if (cf === 'vram' && !fits.some((f) => f.fit === 'vram')) return false;
    if (cf === 'vision' && !c.mmproj) return false;
    return !q || `${c.label} ${c.for} ${c.notes}`.toLowerCase().includes(q);
  });
  document.querySelectorAll('[data-cat-filter]').forEach((b) => b.classList.toggle('on', b.dataset.catFilter === cf));
  const catRow = (c) => {
    const m = have[c.id];
    const fits = catFits(c.id), ok = fits.filter((f) => f.fit !== 'no');
    const noFit = onlineN > 0 && !ok.length, pc = !noFit && recommendedAnywhere(c.id) ? ' primary' : ''; // blue only on the pick for this cluster: 40 blue buttons mean no call to action
    const embAct = (c.embedding || c.rerank || c.decision) ? (m ? '<button class="small" disabled title="Nodes download it the first time it is used">In library</button>' : `<button class="small${pc}" data-act="catalog-add" data-id="${esc(c.id)}" data-storage="direct" title="Adds it to the library. A node downloads it the first time it is needed; it is never loaded as a chat model.">Add to library</button>`) : '';
    const act = (c.embedding || c.rerank || c.decision) ? embAct : m ? (m.status === 'downloading' ? `<button class="small" disabled>Downloading ${m.bytes_total ? Math.floor(100 * m.bytes_done / m.bytes_total) : 0}%</button>`
        : m.status === 'paused' ? `<button class="small primary" data-act="model-resume" data-name="${esc(c.id)}">Resume ${m.bytes_total ? Math.floor(100 * m.bytes_done / m.bytes_total) : 0}%</button>`
        : m.status === 'failed' ? `<button class="small" data-act="model-retry" data-name="${esc(c.id)}">Retry</button>`
        : `<div class="btns"><button class="small" data-act="pick-model" data-name="${esc(c.id)}" title="In the library (${isDirect(m) ? 'nodes download' : 'on the controller'})">Load…</button></div>`)
      : `<div class="btns"><div class="split-btn"><button class="small${pc}" data-act="pick-model" data-name="${esc(c.id)}" data-catalog="1" title="${noFit ? 'Fits none of the online nodes now. ' : ''}Adds it to the library (nodes download it) and loads it on the node you pick">Add and load…</button><details class="split-more" data-keep="split:${esc(c.id)}"><summary class="small${pc}" aria-label="More ways to add">▾</summary><div class="split-menu">
          <button data-act="catalog-add" data-id="${esc(c.id)}" data-storage="direct"><b>Add · nodes download</b><span class="sub">Each node fetches it from Hugging Face when you load it. Uses no controller space.</span></button>
          <button data-act="catalog-add" data-id="${esc(c.id)}" data-storage="controller"><b>Store on controller</b><span class="sub">Download once (${bytes(c.bytes)}), then copy to nodes over your network.</span></button></div></details></div></div>`;
    const about = [c.for, c.license && 'License: ' + c.license, c.notes].filter(Boolean).join(' · ');
    return `<div class="cat-row"><div class="nv-min"><b>${esc(c.label)}</b>${c.needs_build ? ` <span class="pill st-failed" title="A stock llama.cpp may not load this model. It needs: ${esc(c.needs_build)}">Special build</span>` : ''}${c.mmproj ? ' <span class="pill st-ready" title="Reads images">Vision</span>' : ''}${c.embedding ? ' <span class="pill st-pending" title="Turns text into vectors for search; not a chat model">Embedding</span>' : ''}${c.rerank ? ' <span class="pill st-pending" title="Re-orders search results; not a chat model. Used automatically once a node has it">Reranker</span>' : ''}${c.decision ? ' <span class="pill st-pending" title="Checks which thread a project chat message belongs to; not a chat model. Used automatically once a node has it">Routing</span>' : ''}${m ? ' <span class="mtag">In library</span>' : ''}
      <div class="sub nv-wrap clamp1" title="${esc(about)}">${esc(about)}</div></div>
      <div class="cat-rate">${(c.embedding || c.rerank || c.decision) ? '' : !onlineN ? '<span class="muted">no nodes online</span>' : rateCell(fits, { key: 'rate:cat:' + c.id, model: c.id, catalog: !m, load: !m || m.status === 'ready', title: c.label })}</div><span class="sub" title="needs about ${c.min_ram_gb} GB RAM+VRAM">${bytes(c.bytes)}</span><div class="cat-act">${act}</div></div>`;
  };
  // A long catalog (40 models) made this page over 4,000 px tall: the best ten show, the rest are one click away.
  // So does Fits, the view the page opens on. A search or another filter always shows everything it matches.
  const cut = !catAll && !q && (cf === 'all' || cf === 'fits') && shown.length > CAT_FIRST ? shown.length - CAT_FIRST : 0;
  const more = cut ? `<div class="cat-more"><button class="small" data-act="cat-all">Show all ${shown.length} models</button><span class="sub">${cut} more, sorted by what fits your nodes</span></div>` : '';
  setHTML('catalog', shown.length ? `<div class="cat-rows">${(cut ? shown.slice(0, CAT_FIRST) : shown).map(catRow).join('')}</div>${more}` : `<div class="empty">${cf === 'fits' ? 'Nothing in the catalog fits your online nodes. Pick <b>All</b> to see every model.' : onlineN || cf === 'all' || cf === 'vision' ? 'No models match.' : 'No nodes are online, so nothing can be sized.'}</div>`);
  // Hardware advisor: bigger models the cluster cannot run well yet and what would change that (advisor.go).
  const adv = models.advice || [];
  setHTML('advisor-card', !adv.length ? '' : `<details class="card advisor"><summary><b>What would unlock more</b> <span class="sub">${adv.length} bigger model${adv.length > 1 ? 's' : ''} your nodes cannot run well yet</span></summary>
    <p class="hint">Estimates from the model's size and each node's memory, not measured speeds. Nothing here changes anything.</p>
    <ul class="advisor-list">${adv.map((a) => `<li><b>${esc(a.label)}</b> <span class="sub">${bytes(a.bytes)}</span><div class="sub wrap">${esc(a.text)}</div></li>`).join('')}</ul></details>`);
  const rts = models.runtimes || [];
  setHTML('runtimes', !rts.length ? `<div class="empty">None downloaded yet.</div>` :
    `<div class="table-wrap"><table><thead><tr><th>Build</th><th>For</th><th>Size</th><th>Downloaded</th></tr></thead><tbody>${rts.map((r) => `<tr><td>${esc(r.build)}</td><td>${esc(r.variant)}</td><td>${bytes(r.bytes)}</td><td>${ago(r.downloaded)}</td></tr>`).join('')}</tbody></table></div>`);
}
let hfRepo = '', hfGroups = [];
let catFilter = 'fits', catQuery = '', catAll = false;
const CAT_FIRST = 10;
// Add a model: one section with four ways in. Only the chosen one is drawn, so the library stays near the top
// of the page; ＋ Add model in the page heading jumps here.
let modelAddTab = 'cat';
function showModelAddTab(t) {
  modelAddTab = t;
  document.querySelectorAll('#model-add-tabs [data-madd]').forEach((b) => {
    b.classList.toggle('on', b.dataset.madd === t); b.setAttribute('aria-selected', b.dataset.madd === t ? 'true' : 'false'); b.tabIndex = b.dataset.madd === t ? 0 : -1;
    $('madd-' + b.dataset.madd).classList.toggle('hidden', b.dataset.madd !== t);
  });
}
$('model-add-tabs').addEventListener('click', (e) => {
  const b = e.target.closest('[data-madd]'); if (!b) return;
  showModelAddTab(b.dataset.madd);
  const first = { cat: 'cat-search', hf: 'hf-repo', url: 'url-link' }[b.dataset.madd];
  if (first) $(first).focus({ preventScroll: true });
});
tabKeys($('model-add-tabs'), (b) => showModelAddTab(b.dataset.madd));
$('model-add-btn').onclick = () => {
  $('model-add').scrollIntoView({ behavior: matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth', block: 'start' });
  const first = { cat: 'cat-search', hf: 'hf-repo', url: 'url-link' }[modelAddTab];
  if (first) $(first).focus({ preventScroll: true });
};
showModelAddTab(modelAddTab);
$('cat-search').addEventListener('input', (e) => { catQuery = e.target.value; renderModels(); });
// A repo with no GGUF files but a model folder (config, tokenizer, safetensors weights): vLLM can
// serve it. Offered only once a node has vLLM, because nothing else can run it.
function hfFolderRow(r) {
  const f = r.folder, any = f.fits && f.fits.length;
  return `<div class="table-wrap"><table><tbody><tr><td><b>${esc(r.repo)}</b> <span class="pill st-pending">vLLM</span><div class="sub u22">A Hugging Face folder model (${f.files} files), not GGUF: vLLM runs it, llama.cpp cannot.</div>${any ? `<div class="rate-inline">${rateCell(f.fits, { key: 'rate:hffolder' })}</div>` : ''}</td><td>${bytes(f.bytes)}</td>
    <td class="r">${any ? '<button class="primary small" id="hf-folder-add">Add for vLLM</button>' : '<span class="muted">No node has vLLM installed. Install it from a node\'s details on the Nodes page (Linux with an NVIDIA card of 16 GB or more).</span>'}</td></tr></tbody></table></div>`;
}
$('hf-files').addEventListener('click', async (e) => {
  if (e.target.id !== 'hf-folder-add') return;
  try {
    await post('/api/models', { repo: hfRepo, format: 'hf' });
    toast('Added. Load it from a node that has vLLM: Nodes, the node, Change…', 7000);
    setHTML('hf-files', ''); models = await api('/api/models'); renderModels();
  } catch (err) { toast(err.message); }
});
let hfSeq = 0, urlSeq = 0; // which press of List files and of Check an answer belongs to: a slow one must not replace a newer one
$('hf-list').onclick = async () => {
  const seq = ++hfSeq;
  if (!$('hf-repo').value.trim()) { setHTML('hf-files', '<span class="error-msg">Type a Hugging Face repo first, like owner/name.</span>'); $('hf-repo').focus(); return; }
  setHTML('hf-files', '<span class="muted">Loading…</span>');
  try {
    const r = await api('/api/hf/files?repo=' + encodeURIComponent($('hf-repo').value.trim()));
    if (seq !== hfSeq) return;
    hfRepo = r.repo; hfGroups = r.groups;
    setHTML('hf-files', !r.groups.length && r.folder ? hfFolderRow(r) : !r.groups.length ? '<span class="muted">No .gguf files in that repo.</span>' :
      `<p>${kindPick('hf-kind')}</p><div class="table-wrap"><table><tbody>${r.mmproj && r.mmproj.length ? `<tr><td colspan="3"><label class="muted">Vision projector (optional, makes the model read images) <select id="hf-mmproj"><option value="">none</option>${r.mmproj.map((f) => `<option value="${esc(f)}">${esc(f)}</option>`).join('')}</select></label></td></tr>` : ''}${r.groups.map((g, i) => `<tr><td class="mono">${esc(g.name)}${g.files.length > 1 ? ` <span class="muted">(${g.files.length} parts)</span>` : ''}<div class="rate-inline">${rateCell(g.fits, { key: 'rate:hf:' + i, title: g.name })}</div></td><td>${bytes(g.bytes)}</td><td class="r"><div class="btns u24"><button class="small primary" data-act="hf-add" data-i="${i}" data-storage="direct">Add · nodes download</button><button class="small" data-act="hf-add" data-i="${i}" data-storage="controller">Store on controller</button></div></td></tr>`).join('')}</tbody></table></div>`);
  } catch (e) { if (seq === hfSeq) setHTML('hf-files', `<span class="error-msg">${esc(e.message)}</span>`); }
};
$('hf-repo').addEventListener('keydown', (e) => { if (e.key === 'Enter') $('hf-list').click(); });
$('rt-check').onclick = async () => {
  try { const r = await post('/api/runtime/check'); toast(`Newest llama.cpp with binaries: ${r.latest}.${r.settled && r.settled.build && !r.settled.pin ? ` Nodes stay on ${r.settled.build} until it is about a week old; Update llama.cpp (Nodes, Updates, Details) tries the newest sooner.` : ' Nodes pick it up the next time a model loads.'}`, 7000); }
  catch (e) { toast(e.message); }
};
// Sampler settings dialog: empty boxes are "not set"; Reset clears all four.
async function saveSampling(clear) {
  // Text the browser cannot read as a number reads as an empty box, which would clear the setting.
  const odd = clear ? null : ['temperature', 'top-p', 'top-k', 'min-p'].map((id) => $('smp-' + id)).find((b) => b.validity.badInput);
  if (odd) { $('smp-err').textContent = 'That is not a number: write it like 0.7, or leave the box empty.'; $('smp-err').classList.remove('hidden'); odd.focus(); return; }
  const num = (id) => { const v = $('smp-' + id).value.trim(); return clear || v === '' ? undefined : Number(v); };
  const body = { temperature: num('temperature'), top_p: num('top-p'), top_k: num('top-k'), min_p: num('min-p') };
  const name = $('smp-model').dataset.name;
  const here = () => $('smp-model').dataset.name === name && !$('modal-sampling').classList.contains('hidden'); // not closed, or open for another model by now
  try {
    await post(`/api/models/${encodeURIComponent(name)}/sampling`, body);
  } catch (e) {
    if (here()) { $('smp-err').textContent = e.message; $('smp-err').classList.remove('hidden'); } else toast(`${name}: ${e.message}`, 6000);
    return;
  }
  if (here()) closeModal('modal-sampling');
  toast(clear ? 'Sampler settings cleared' : 'Sampler settings saved');
  try { models = await api('/api/models'); renderModels(); } catch (e) { /* saved; the list follows at the next poll */ }
}
$('smp-save').onclick = () => saveSampling(false);
$('smp-reset').onclick = () => saveSampling(true);

// Add from a web address: Check shows what the link holds, then the controller downloads it.
let urlProbe = null;
$('url-check').onclick = async () => {
  const link = $('url-link').value.trim();
  if (!link) return;
  const seq = ++urlSeq;
  setHTML('url-result', '<span class="muted">Checking…</span>'); urlProbe = null;
  try {
    const r = await post('/api/models/url-check', { url: link, allow_local: $('url-local').checked });
    if (seq !== urlSeq) return;
    urlProbe = r;
    const fits = r.fits && r.fits.length ? `<div class="rate-inline">${rateCell(r.fits, { key: 'rate:url', title: r.file })}</div>` : '';
    setHTML('url-result', `<div class="table-wrap"><table><tbody>
      <tr><td class="mono">${esc(r.file)}${r.parts.length > 1 ? ` <span class="muted">(${r.parts.length} parts)</span>` : ''}<div class="sub u22">from ${esc(r.host)}</div>${fits}</td><td>${bytes(r.bytes)}</td><td class="muted">${bytes(r.disk_free)} free</td></tr>
      <tr><td colspan="3"><div class="btns u3"><input id="url-name" aria-label="Name in the library" value="${esc(r.name)}" autocomplete="off" spellcheck="false">${r.parts.length === 1 ? '<input id="url-sha" aria-label="SHA-256 (optional)" placeholder="SHA-256 (optional): the download is checked against it" autocomplete="off" spellcheck="false">' : ''}${kindPick('url-kind')}<button class="primary" id="url-go">Download to controller</button></div></td></tr>
      </tbody></table></div>`);
    $('url-go').onclick = async (ev) => {
      const b = ev.currentTarget; b.disabled = true; // the controller asks the website again first, which takes a moment
      try {
        await post('/api/models', { url: link, kind: $('url-kind').value, name: $('url-name').value.trim(), sha256: ($('url-sha') || {}).value || '', allow_local: $('url-local').checked });
        toast('Downloading to the controller'); refresh();
        if (seq === urlSeq) setHTML('url-result', '');
        if ($('url-link').value.trim() === link) $('url-link').value = ''; // else the next one is typed there already
      } catch (e) { b.disabled = false; toast(e.message, 6000); }
    };
  } catch (e) { if (seq === urlSeq) setHTML('url-result', `<span class="error-msg">${esc(e.message)}</span>`); }
};
$('url-link').addEventListener('keydown', (e) => { if (e.key === 'Enter') $('url-check').click(); });

// Upload a model: files go in chunks; the controller keeps the part it has, so choosing the same file again continues.
let uploadRunning = '', uploadAbort = null;
function upStatus(html) { setHTML('up-status', html); }
async function uploadModel() {
  const files = [...$('up-files').files];
  if (!files.length) { upStatus('<span class="error-msg">Choose one or more .gguf files first.</span>'); return; }
  const typed = $('up-name').value;
  uploadAbort = new AbortController();
  $('up-start').disabled = true; $('up-cancel').classList.remove('hidden');
  try {
    const start = await post('/api/models/upload', { name: typed.trim(), kind: $('up-kind').value, files: files.map((f) => ({ name: f.name, size: f.size })) });
    uploadRunning = start.name;
    const byName = Object.fromEntries(files.map((f) => [f.name, f]));
    const total = files.reduce((a, f) => a + f.size, 0);
    const have = [...start.have];
    const t0 = Date.now(), had0 = have.reduce((a, b) => a + b, 0);
    for (let i = 0; i < start.files.length; i++) {
      const f = byName[start.files[i]];
      while (have[i] < f.size) {
        const end = Math.min(f.size, have[i] + start.chunk);
        let res;
        try {
          res = await fetch(`/api/models/${encodeURIComponent(start.name)}/upload/${i}?offset=${have[i]}`, { method: 'PUT', credentials: 'same-origin', body: f.slice(have[i], end), signal: uploadAbort.signal, headers: { 'Content-Type': 'application/octet-stream' } });
        } catch (e) { if (e.name === 'AbortError') throw e; throw new Error('The connection dropped. Choose the same file again to continue from where it stopped.'); }
        const body = await res.json().catch(() => ({}));
        if (res.status === 409 && typeof body.have === 'number') { have[i] = body.have; continue; } // the controller has a different amount: continue from there
        if (!res.ok) throw new Error(failText(res, body));
        have[i] = body.have;
        const done = have.reduce((a, b) => a + b, 0), rate = (done - had0) / Math.max(1, (Date.now() - t0) / 1000);
        upStatus(`<div class="prog"><span>Uploading ${esc(f.name)}: ${bytes(done)} of ${bytes(total)} · ${bytes(rate)}/s</span>${bar(100 * done / total, 'good')}</div>`);
      }
    }
    upStatus(`<span class="muted">Uploaded ${esc(start.name)}. It is in the library above.</span>`);
    // The next files may be chosen by now: those stay.
    if ($('up-files').files.length === files.length && files.every((f, i) => $('up-files').files[i] === f)) $('up-files').value = '';
    if ($('up-name').value === typed) $('up-name').value = '';
  } catch (e) {
    upStatus(e.name === 'AbortError' ? '<span class="muted">Stopped. Choose the same file again to continue.</span>' : `<span class="error-msg">${esc(e.message)}</span>`);
  } finally {
    uploadRunning = ''; uploadAbort = null; $('up-start').disabled = false; $('up-cancel').classList.add('hidden');
    api('/api/models').then((m) => { models = m; renderModels(); }).catch(() => {});
  }
}
$('up-start').onclick = uploadModel;
$('up-cancel').onclick = () => { if (uploadAbort) uploadAbort.abort(); };
