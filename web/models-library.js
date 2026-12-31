'use strict';
// Models page: the storage box and the model library (search, filters, sorting, pages). Plain script, shares
// globals with app.js and models.js.

const LIB_PAGE = 25;
let libQuery = '', libFilter = 'all', libType = '', libPage = 0;
let libSort = { key: 'name', desc: false };
try { const s = JSON.parse(localStorage.getItem('outpost.libsort')); if (s && s.key) libSort = { key: s.key, desc: !!s.desc }; } catch (e) { /* the default */ }

const LIB_COLS = [['name', 'Model'], ['runs', 'Runs'], ['size', 'Size'], ['where', 'Where'], ['used', 'Last used']];
const LIB_DESC_FIRST = { runs: true, size: true, used: true };
const libBusy = (m) => ['downloading', 'paused', 'uploading', 'resolving'].includes(m.status);
const libProblem = (m) => m.status === 'failed' || !!m.offline || !!(m.check && m.check.warnings && m.check.warnings.length);
const LIB_FILTERS = [['all', 'All', () => true], ['busy', 'Downloading', libBusy], ['share', 'Network folder', (m) => !!m.share],
  ['controller', 'Controller', (m) => !m.share && !isDirect(m)], ['direct', 'Nodes download', (m) => !m.share && isDirect(m)], ['problem', 'Problems', libProblem]];
const libTypeOf = (m) => m.picture ? 'Pictures' : m.embedding ? 'Embedding' : m.rerank ? 'Reranker' : m.speech ? 'Speech to text' : m.decision ? 'Routing' : 'Chat';

// What a column sorts by. Numbers sort as numbers; text as people read it.
function libValue(m, key) {
  if (key === 'size') return m.bytes_total || 0;
  if (key === 'runs') {
    const fits = (models.fits || {})[m.name] || [], on = fits.filter((f) => f.online);
    const top = [...(on.length ? on : fits)].sort(bestFirst)[0];
    return top ? top.rating * 1e6 + (top.tps || 0) : -1;
  }
  if (key === 'used') {
    if (state.nodes.some((n) => n.online && n.heartbeat && n.heartbeat.loaded_model === m.name)) return Infinity;
    const t = (models.last_used || {})[m.name];
    return t ? new Date(t).getTime() : 0;
  }
  if (key === 'where') return m.share ? 'Network folder ' + ((models.share_names || {})[m.share] || '') : isDirect(m) && !m.source ? 'Nodes download' : 'On controller';
  return m.label || m.name;
}
function libOrder(list) {
  const { key, desc } = libSort;
  const text = (a, b) => String(a).localeCompare(String(b), undefined, { numeric: true, sensitivity: 'base' });
  return list.map((m) => ({ m, v: libValue(m, key), name: m.label || m.name, top: key === 'name' && (libBusy(m) || m.status === 'failed') ? 0 : 1 }))
    .sort((a, b) => a.top - b.top || (typeof a.v === 'number' ? (a.v > b.v ? 1 : a.v < b.v ? -1 : 0) : text(a.v, b.v)) * (desc ? -1 : 1) || text(a.name, b.name))
    .map((x) => x.m);
}

function setLibSort(key, desc) {
  libSort = { key, desc }; libPage = 0;
  try { localStorage.setItem('outpost.libsort', JSON.stringify(libSort)); } catch (e) { /* kept until reload */ }
  renderLibrary();
}

function libRow(m, holders) {
      const pct = m.bytes_total ? 100 * m.bytes_done / m.bytes_total : 0;
      const status = m.status === 'downloading' ? `<div class="prog"><span>downloading to ${m.share ? 'network folder' : 'controller'} ${bytes(m.bytes_done)} of ${bytes(m.bytes_total)}${(models.speeds || {})[m.name] !== undefined ? ` · ${bytes(models.speeds[m.name])}/s` : ''}</span>${bar(pct, 'good')}</div>`
        : m.status === 'paused' ? `<div class="prog"><span>${pill('paused', 'paused')} at ${bytes(m.bytes_done)} of ${bytes(m.bytes_total)}</span>${bar(pct, 'good')}${m.error ? `<span class="muted">${esc(m.error)}</span>` : ''}</div>`
        : m.status === 'uploading' && m.source === 'disk' ? pill('loading', 'checking files')
        : m.status === 'uploading' && m.source === 'share' ? `<div class="prog"><span>${pill('loading', 'checking files')} ${m.hashing && m.bytes_done ? bytes(m.bytes_done) + ' of ' + bytes(m.bytes_total) : '<span class="muted">waiting for its turn</span>'}</span>${bar(pct, 'good')}</div>`
        : m.status === 'uploading' ? `<div class="prog"><span>${pill('uploading', 'uploading')} ${bytes(m.bytes_done)} of ${bytes(m.bytes_total)}${m.hashing ? ' <span class="muted">· checking the file…</span>' : uploadRunning === m.name ? '' : ' <span class="muted">· not running: choose the same file again under Add a model, Upload, to continue</span>'}</span>${bar(pct, 'good')}</div>`
        : m.status === 'resolving' ? pill('loading', 'checking Hugging Face')
        : m.status === 'failed' ? `${pill('failed')} <span class="muted">${esc(m.error)}</span>`
        : m.offline ? `<span class="st-warn" title="The network folder that holds it is not responding. Nodes that already have a copy keep running it.">folder not responding</span>` : pill('ready');
      const h = holders, nm = esc(m.name);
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
      const on = !h.length ? '' : h.length === 1 ? ` <span class="holder1 muted" title="A copy is on ${esc(h[0])}">· ${esc(h[0])}</span>` : ` <details class="holders" data-keep="holders:${nm}"><summary title="Nodes that have a copy">${h.length} nodes</summary><div class="holders-list">${h.map(esc).join('<br>')}</div></details>`;
      return `<tr><td><b title="${esc(m.repo || '')}">${esc(m.label || m.name)}</b>${tags}${checkBadge(m)}${under ? `<div class="mstat">${under}</div>` : ''}</td><td class="mrate">${m.status === 'ready' && chat ? rateCell((models.fits || {})[m.name], { key: 'rate:' + m.name, model: m.name, load: !hf, title: m.label || m.name }) : '<span class="muted">—</span>'}</td><td class="msize">${m.bytes_total ? bytes(m.bytes_total) : '—'}</td><td class="mwhere"><span class="mstore">${storageLabel(m)}</span>${on}</td><td class="mlu">${lastUsedCell(m)}</td><td class="r"><div class="btns u24 macts">${rowActs(main, rest, 'menu:' + nm)}</div></td></tr>`;
}

function renderLibrary() {
  const list = models.models;
  const toStore = storeAllList(), dl = models.download_share ? ((models.share_names || {})[models.download_share] || 'a network folder') : '';
  $('store-all').classList.toggle('hidden', !toStore.length);
  $('store-all').title = toStore.length ? `Download the ${toStore.length} model${toStore.length > 1 ? 's' : ''} that nodes now fetch from Hugging Face ${dl ? 'into ' + dl : 'to the controller'} once, so nodes copy them over your network` : '';
  $('lib-tools').classList.toggle('hidden', !list.length);
  const chips = LIB_FILTERS.map(([id, label, test]) => ({ id, label, n: list.filter(test).length })).filter((c) => c.id === 'all' || c.n || c.id === libFilter);
  setHTML('lib-chips', chips.map((c) => `<button type="button" class="chip${c.id === libFilter ? ' on' : ''}" aria-pressed="${c.id === libFilter}" data-lib-filter="${c.id}">${c.label} <b>${c.n}</b></button>`).join(''));
  const types = [...new Set(list.map(libTypeOf))].sort();
  if (libType && !types.includes(libType)) libType = '';
  setHTML('lib-type', ['', ...types].map((t) => `<option value="${t}">${t || 'All types'}</option>`).join(''));
  $('lib-type').value = libType; $('lib-type').classList.toggle('hidden', types.length < 2);
  setHTML('lib-sort', LIB_COLS.flatMap(([k, l]) => [false, true].map((d) => `<option value="${k}:${d ? 1 : 0}">Sort: ${l}${d ? ', reversed' : ''}</option>`)).join(''));
  $('lib-sort').value = `${libSort.key}:${libSort.desc ? 1 : 0}`;
  const q = libQuery.trim().toLowerCase(), test = (LIB_FILTERS.find((f) => f[0] === libFilter) || LIB_FILTERS[0])[2];
  const shown = libOrder(list.filter((m) => test(m) && (!libType || libTypeOf(m) === libType) && (!q || `${m.label || ''} ${m.name} ${m.repo || ''}`.toLowerCase().includes(q))));
  const pages = Math.max(1, Math.ceil(shown.length / LIB_PAGE));
  libPage = Math.min(libPage, pages - 1);
  const page = shown.slice(libPage * LIB_PAGE, (libPage + 1) * LIB_PAGE);
  const have = new Map();
  state.nodes.forEach((n) => ((n.hello && n.hello.models) || []).forEach((m) => { if (!have.has(m.name)) have.set(m.name, []); have.get(m.name).push(nodeName(n)); }));
  const th = LIB_COLS.map(([k, l]) => { const on = libSort.key === k; return `<th aria-sort="${on ? (libSort.desc ? 'descending' : 'ascending') : 'none'}"><button type="button" class="th-sort${on ? ' on' : ''}" data-lib-sort="${k}">${l}${on ? (libSort.desc ? ' ▾' : ' ▴') : ''}</button></th>`; }).join('');
  setHTML('models-list', !list.length ? `<div class="empty">No models yet. Pick one below.</div>`
    : !shown.length ? `<div class="empty">No model in the library matches.</div>`
    : `<div class="table-wrap"><table class="lib" data-resize="models"><thead><tr>${th}<th><span class="sr-only">Actions</span></th></tr></thead><tbody>${page.map((m) => libRow(m, have.get(m.name) || [])).join('')}</tbody></table></div>`);
  setHTML('lib-pager', shown.length > LIB_PAGE ? `<span class="sub">${libPage * LIB_PAGE + 1}–${libPage * LIB_PAGE + page.length} of ${shown.length}</span><button type="button" class="small" data-lib-page="-1"${libPage ? '' : ' disabled'}>‹ Previous</button><button type="button" class="small" data-lib-page="1"${libPage < pages - 1 ? '' : ' disabled'}>Next ›</button>` : '');
}

// The speed of all downloads together, remembered for the small history bars.
let libSpeeds = [], libSpeedsOf = null;
function storeLine(name, mine, st, extra) {
  const size = mine.reduce((n, m) => n + (m.status === 'ready' ? m.bytes_total || 0 : m.bytes_done || 0), 0);
  let meter = '<span></span>', room = '';
  if (st && st.state !== 'ok') room = st.state === 'checking' ? ' · checking' : ' · <span class="st-warn">folder not responding</span>';
  else if (st && st.total) {
    const own = Math.min(100, 100 * size / st.total), used = Math.max(own, 100 - 100 * st.free / st.total);
    meter = `<span class="stbar" role="img" aria-label="${Math.round(used)}% of the disk is used, ${Math.round(own)}% by these models" title="Blue: these models. Gray: other files."><i class="w${Math.round(own)}"></i><u class="w${Math.round(used - own)}"></u></span>`;
    room = ` · ${bytes(st.free)} free of ${bytes(st.total)}`;
  }
  return `<div class="stline"><b>${name}</b>${extra || meter}<span class="muted">${countOf(mine.length, 'model')} · ${bytes(size)}${room}</span></div>`;
}
function renderModelStores() {
  const list = models.models, stores = models.stores || [];
  const lines = stores.map((st) => storeLine(st.id ? `Network folder ${esc(st.name)}` : 'Controller disk', list.filter((m) => st.id ? m.share === st.id : !m.share && !isDirect(m)), st));
  const direct = list.filter((m) => !m.share && isDirect(m));
  if (direct.length) lines.push(storeLine('Nodes download', direct, null, '<span class="muted">Not stored here</span>'));
  const going = list.filter((m) => m.status === 'downloading'), speed = going.reduce((n, m) => n + ((models.speeds || {})[m.name] || 0), 0);
  if (libSpeedsOf !== models) { libSpeedsOf = models; libSpeeds = going.length ? [...libSpeeds, speed].slice(-32) : []; }
  if (going.length) {
    const left = going.reduce((n, m) => n + Math.max(0, (m.bytes_total || 0) - (m.bytes_done || 0)), 0), max = Math.max(1, ...libSpeeds);
    const measured = going.some((m) => (models.speeds || {})[m.name] !== undefined);
    const mins = speed ? Math.ceil(left / speed / 60) : 0;
    const eta = !mins ? '' : ` · about ${mins < 90 ? `${mins} min` : mins < 2880 ? `${Math.round(mins / 60)} h` : `${Math.round(mins / 1440)} days`}`;
    lines.push(`<div class="stline"><b>Downloading ${going.length}</b><span class="dlspeed"><span class="dlbars" aria-hidden="true">${libSpeeds.map((v) => `<i class="h${Math.max(1, Math.round(9 * v / max))}"></i>`).join('')}</span><b>${measured ? `${bytes(speed)}/s` : 'measuring…'}</b></span><span class="muted">${bytes(left)} left${eta}</span></div>`);
  }
  if (models.hf_note) lines.push(`<div class="stnote st-warn">${esc(models.hf_note)}</div>`);
  setHTML('models-storage', lines.length ? `<div class="card stbox">${lines.join('')}</div>` : '');
}

$('lib-search').addEventListener('input', (e) => { libQuery = e.target.value; libPage = 0; renderLibrary(); });
$('lib-type').addEventListener('change', (e) => { libType = e.target.value; libPage = 0; renderLibrary(); });
$('lib-sort').addEventListener('change', (e) => { const [k, d] = e.target.value.split(':'); setLibSort(k, d === '1'); });
document.addEventListener('click', (e) => {
  const b = e.target.closest && e.target.closest('[data-lib-filter], [data-lib-sort], [data-lib-page]');
  if (!b || b.disabled) return;
  if (b.dataset.libSort) { const k = b.dataset.libSort; setLibSort(k, libSort.key === k ? !libSort.desc : !!LIB_DESC_FIRST[k]); }
  else if (b.dataset.libFilter) { libFilter = b.dataset.libFilter; libPage = 0; renderLibrary(); }
  else { libPage += +b.dataset.libPage; renderLibrary(); }
});
