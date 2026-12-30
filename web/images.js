// New image page and the Images card in Settings. Loaded after app.js (uses its helpers).
// No inline styles anywhere (the CSP forbids them): sizes and progress use the w0..w100 classes.
let imgQuery = '', imgModels = null, imgGens = [], imgTimer = null, imgBusyNow = false, imgSet = null, imgKind = 'image', imgSeq = 0;
const imgSizes = { image: [['512x512', '512 × 512'], ['768x768', '768 × 768'], ['1024x1024', '1024 × 1024'], ['1024x768', '1024 × 768 wide'], ['768x1024', '768 × 1024 tall']],
  video: [['832x480', '832 × 480 wide'], ['480x832', '480 × 832 tall'], ['640x360', '640 × 360 small']] };
const imgCounts = { image: [[1, '1 image'], [2, '2 images'], [4, '4 images'], [8, '8 images']], video: [[1, '1 clip'], [2, '2 clips']] };
const imgIsVideo = (g) => g.kind === 'video';

function imgRoute(p) {
  clearTimeout(imgTimer);
  if (p === 'settings') imgLoadSettings();
  if (p !== 'image') return;
  imgPoll();
  setTimeout(() => { const t = $('img-prompt'); if (t) t.focus(); }, 0);
}

async function imgPoll() {
  clearTimeout(imgTimer);
  if (page !== 'image') return;
  const seq = ++imgSeq;
  try {
    const [m, g] = await Promise.all([api('/api/images/models'), api('/api/images?limit=60' + (imgQuery ? '&q=' + encodeURIComponent(imgQuery) : ''))]);
    if (seq !== imgSeq) return; // asked again meanwhile, perhaps for another search
    imgModels = m.models; imgStoreIn = m.store_in || ''; imgGens = g.generations || [];
    imgRender();
  } catch (e) { if (seq !== imgSeq) return; /* the login screen or a hiccup: try again below */ }
  const live = (imgModels || []).some((x) => x.stored && x.stored.status === 'downloading') || imgGens.some((x) => x.status === 'queued' || x.status === 'running') || (state && Object.values(state.ops || {}).some((o) => o.target && String(o.target).startsWith('img-') && !['done', 'ready', 'failed'].includes(o.state)));
  imgTimer = pollLater(imgPoll, live ? 1500 : 6000);
}

let imgStoreIn = ''; // the network folder that kept models go to; empty: the controller's own disk
let imgFor = ''; // the model the size and length lists were last set for
const imgSizeList = (k) => imgSizes[k].map(([v, l]) => `<option value="${v}">${l}</option>`).join('');
let imgInput = null; // the picture to start from: { name, data } (tools.js, readImage)
let imgInputTurn = 0; // counts choices of a picture, so that one that is still being read cannot replace a later one
// The picture, and the button for it: only with a model that can use one.
function imgInputRender(m) {
  const on = !!(m && m.input);
  $('img-add').classList.toggle('hidden', !on);
  $('img-add').title = imgKind === 'video' ? 'The clip starts from this picture' : 'The model changes this picture, or draws after it';
  $('img-add-n').textContent = imgInput ? 'Change picture' : on && m.input === 'required' ? 'Add a picture (needed)' : 'Add a picture';
  setHTML('img-input', on && imgInput ? `<span class="img-chip"><img src="${esc(imgInput.data)}" alt="The picture to start from"><button type="button" id="img-input-x" aria-label="Remove the picture">×</button></span>` : '');
}
async function imgTakePicture(file) {
  const err = $('img-err'); err.classList.add('hidden');
  try {
    if (!file || !/^image\//.test(file.type) || file.type === 'image/gif') throw new Error('Choose a PNG, JPEG, WebP, BMP or TIFF picture.');
    const turn = ++imgInputTurn, got = await imgSmaller(await readImage(file)); if (turn !== imgInputTurn) return;
    imgInput = got; imgInputRender(imgSel()); imgSizeLike();
  } catch (x) { err.textContent = x.message; err.classList.remove('hidden'); }
}
// A photo with more pixels than a model looks at, or a kind that grows when the controller turns it into PNG, becomes a JPEG of at most 2048.
function imgSmaller(p) {
  return new Promise((resolve) => {
    const im = new Image();
    im.onerror = () => resolve(p); // not a kind this browser shows, such as TIFF: the controller reads it
    im.onload = () => {
      const k = Math.min(1, 2048 / Math.max(im.width, im.height));
      if (k === 1 && /^data:image\/(png|jpeg)/.test(p.data)) return resolve(p);
      const c = document.createElement('canvas'), g = c.getContext('2d');
      c.width = Math.max(1, Math.round(im.width * k)); c.height = Math.max(1, Math.round(im.height * k));
      g.fillStyle = '#fff'; g.fillRect(0, 0, c.width, c.height); g.drawImage(im, 0, 0, c.width, c.height);
      resolve({ name: p.name, data: c.toDataURL('image/jpeg', 0.92) });
    };
    im.src = p.data;
  });
}
// A result has the shape of the picture it starts from, with about as many pixels as the model is made for.
function imgSizeLike() {
  const m = imgSel(); if (!m || !m.input || !imgInput || !m.size) return;
  const im = new Image();
  im.onload = () => {
    if (imgSel() !== m && (imgSel() || {}).id !== m.id || !im.width || !im.height) return;
    const k = Math.sqrt(m.size * (m.height || m.size) / (im.width * im.height)), most = m.kind === 'video' ? 1280 : 2048;
    const [w, h] = [im.width, im.height].map((n) => Math.min(most, Math.max(256, Math.round(n * k / 16) * 16)));
    imgPickOr('img-size', w + 'x' + h, `${w} × ${h} like the picture`);
  };
  im.src = imgInput.data;
}
$('img-file').addEventListener('change', () => { const f = $('img-file').files[0]; $('img-file').value = ''; if (f) imgTakePicture(f); });
$('img-input').addEventListener('click', (e) => { if (!e.target.closest('#img-input-x')) return; imgInputTurn++; imgInput = null; const m = imgSel(); imgInputRender(m); if (m) imgDefaults(m); $('img-prompt').focus(); });
$('img-prompt').addEventListener('paste', (e) => {
  const f = [...(e.clipboardData && e.clipboardData.files) || []].find((x) => /^image\//.test(x.type)), m = imgSel();
  if (f && m && m.input) { e.preventDefault(); imgTakePicture(f); }
});
// The picture an earlier request started from, for Variations and Use prompt.
async function imgInputOf(g) {
  if (!g.input) return null;
  const r = await fetch(`/api/images/${encodeURIComponent(g.id)}/input`);
  if (!r.ok) throw new Error(r.status === 404 ? 'The picture this started from is gone.' : 'The picture this started from could not be read. Reload the page and try again.');
  const b = await r.blob(); // as it was stored: another round of JPEG would change it
  return new Promise((resolve, reject) => {
    const fr = new FileReader();
    fr.onerror = () => reject(new Error('The picture this started from could not be read.')); fr.onload = () => resolve({ name: g.input, data: fr.result });
    fr.readAsDataURL(b);
  });
}
const imgPickOr = (id, v, text) => { const l = $(id); if (![...l.options].some((o) => o.value === v)) l.add(new Option(text, v)); l.value = v; };
// A model draws well only near the size it was trained at, and clips differ in frames a second: start from its own numbers.
function imgDefaults(m) {
  const h = m.height || m.size;
  imgFor = m.id;
  if (!m.size) return;
  $('img-size').innerHTML = imgSizeList(m.kind); $('img-size')._h = undefined; // without the last model's own size
  imgPickOr('img-size', m.size + 'x' + h, `${m.size} × ${h}`);
  if (m.kind !== 'video') return;
  const l = $('img-len'), sec = l.selectedIndex < 0 ? 2 : [1, 2, 4, 5][l.selectedIndex] || 2;
  l.innerHTML = [1, 2, 4, 5].map((n) => `<option value="${n * (m.fps || 16) + 1}">${n} second${n > 1 ? 's' : ''}</option>`).join('');
  l._h = undefined;
  l.value = String(sec * (m.fps || 16) + 1);
}
const imgSel = () => (imgModels || []).find((m) => m.id === $('img-model').value);
const imgGenPct = (g) => {
  const its = g.items || [];
  if (!its.length) return 0;
  return its.reduce((a, it) => a + (it.status === 'done' ? 100 : it.status === 'running' && it.steps ? Math.min(99, 100 * it.step / it.steps) : 0), 0) / its.length;
};

function imgRender() {
  if (!imgModels) return;
  // Model picker: keep the choice across refreshes.
  const sel = $('img-model'), cur = sel.value;
  const opts = imgModels.filter((m) => m.kind === imgKind).map((m) => {
    const ready = m.nodes.some((n) => n.has_model);
    return `<option value="${esc(m.id)}">${esc(m.label)}${ready ? '' : ' · not downloaded'}</option>`;
  }).join('');
  const was = imgFor;
  setHTML(sel, opts);
  if (cur && imgModels.some((m) => m.id === cur && m.kind === imgKind)) sel.value = cur;
  else {
    // First visit: start on a model that can run now, else one already downloaded, else one that fits an online node,
    // so the default choice does not end in "no online node can run ..." when a smaller model would work.
    const ofKind = imgModels.filter((m) => m.kind === imgKind);
    const free = ofKind.filter((m) => m.input !== 'required'); // one that needs a picture is no place to start
    const pick = free.find((m) => m.nodes.some((n) => n.online && n.can_run)) || free.find((m) => m.nodes.some((n) => n.has_model))
      || free.find((m) => m.nodes.some((n) => n.online && n.fit && n.fit !== 'no'));
    if (pick) sel.value = pick.id;
  }
  const m = imgSel();
  if (m && m.id !== was) { imgDefaults(m); imgSizeLike(); }
  imgInputRender(m);

  const nodes = (m ? m.nodes : []).filter((n) => n.online);
  const can = nodes.filter((n) => n.can_run).length;
  $('img-sub').textContent = !m ? '' : can ? `${can} of ${nodes.length} online node${nodes.length === 1 ? '' : 's'} can ${imgKind === 'video' ? 'film' : 'draw'} with ${m.label} right now.`
    : nodes.length ? `No online node can draw with ${m.label} yet. Download it to a node below.` : 'No node is online.';
  $('img-optline').textContent = m ? `${m.label} · default ${m.steps} steps${m.cfg ? ', cfg ' + m.cfg : ''}${imgKind === 'video' ? ' · clips take minutes' : ''}` : '';
  $('img-neg').classList.toggle('hidden', !(m && m.negative));

  // Licence gate.
  setHTML('img-accept', m && !m.accepted
    ? `<div class="card gen-accept"><b>${esc(m.label)}</b> is released under <b>${esc(m.license)}</b>, which limits how you may use the pictures. <a href="${esc(m.license_url)}" target="_blank" rel="noopener">Read the license</a>.
       ${me.role === 'admin' ? `<div class="card-actions"><button type="button" class="primary" data-act="accept" data-id="${esc(m.id)}">I have read it and accept</button></div>` : '<p class="sub">An admin has to accept it first.</p>'}</div>` : '');

  // Running generations.
  const busy = imgGens.filter((g) => g.status === 'queued' || g.status === 'running');
  imgBusyNow = busy.length > 0;
  setHTML('img-busy', busy.length ? `<div class="section-head"><h2>Now generating</h2></div>` + busy.map((g) => {
    const its = g.items || [], done = its.filter((i) => i.status === 'done').length;
    const run = its.find((i) => i.status === 'running'), prep = its.find((i) => i.status === 'preparing');
    const secs = run && run.started ? Math.max(0, Math.round((srvNow() - new Date(run.started)) / 1000)) : 0;
    const where = run ? (imgIsVideo(g) ? `${esc(run.node_name || 'a node')} · working for ${Math.floor(secs / 60)}m ${secs % 60}s (a clip takes minutes)` : `${esc(run.node_name || 'a node')} · step ${run.step || 0} of ${run.steps || '?'}`) : prep ? `Getting ${esc(prep.node_name || 'a node')} ready (download or load)…` : 'Waiting for a free node…';
    return `<div class="card gen-card"><div class="rowline"><b class="gen-prompt" dir="auto">${esc(g.prompt)}</b><span class="spacer"></span><button type="button" class="small" data-act="cancel" data-id="${esc(g.id)}">Stop</button></div>
      <div class="sub">${esc(g.label)} · ${g.width}×${g.height}${imgIsVideo(g) ? ' · ' + g.frames + ' frames' : ''} · ${done} of ${its.length} done · ${where}</div>${imgIsVideo(g) ? '' : bar(imgGenPct(g), 'good')}</div>`;
  }).join('') : '');

  // Finished generations: newest three big, the rest as a compact grid.
  const fin = imgGens.filter((g) => !(g.status === 'queued' || g.status === 'running'));
  // In pieces, and with the age filled in afterwards: a card drawn again would stop the video playing in it.
  const res = fin.length ? ['<div class="section-head"><h2>Results</h2></div>', ...fin.slice(0, 3).map(imgCard)] : [];
  setHTML('img-results', res.join(''), res);
  document.querySelectorAll('#img-results [data-ago]').forEach((e) => { const t = ago(e.dataset.ago); if (e.textContent !== t) e.textContent = t; });
  setHTML('img-earlier', fin.length > 3 ? `<div class="section-head"><h2>Earlier images</h2></div><div class="gen-grid small">` + fin.slice(3).map((g) =>
    (g.items || []).filter((i) => i.status === 'done').map((i) => imgIsVideo(g)
      ? `<a class="gen-shot" href="/api/images/${esc(g.id)}/files/${i.index}" target="_blank" rel="noopener" title="${esc(g.prompt)}"><video src="/api/images/${esc(g.id)}/files/${i.index}#t=0.1" muted preload="metadata"></video></a>`
      : `<a class="gen-shot" href="/api/images/${esc(g.id)}/files/${i.index}" target="_blank" rel="noopener" title="${esc(g.prompt)}"><img src="/api/images/${esc(g.id)}/files/${i.index}" alt="${esc(g.prompt)}" loading="lazy"></a>`).join('')).join('') + '</div>' : '');

  $('img-search').classList.toggle('hidden', !imgGens.length && !imgQuery);
  if (!fin.length && imgQuery) setHTML('img-results', '<p class="muted">No images match.</p>');
  imgModelsCard();
}

function imgCard(g) {
  const its = g.items || [];
  const shots = its.map((i) => {
    if (i.status === 'done' && imgIsVideo(g)) return `<figure class="gen-shot"><video src="/api/images/${esc(g.id)}/files/${i.index}" controls loop muted preload="metadata"></video>
      <figcaption><span>seed ${i.seed}${i.seconds ? ' · made in ' + Math.round(i.seconds / 6) / 10 + ' min' : ''}</span><a href="/api/images/${esc(g.id)}/files/${i.index}?download=1" download>Download</a></figcaption></figure>`;
    if (i.status === 'done') return `<figure class="gen-shot"><a href="/api/images/${esc(g.id)}/files/${i.index}" target="_blank" rel="noopener"><img src="/api/images/${esc(g.id)}/files/${i.index}" alt="${esc(g.prompt)}" loading="lazy"></a>
      <figcaption><span>seed ${i.seed}${i.seconds ? ' · ' + Math.round(i.seconds) + 's' : ''}</span><a href="/api/images/${esc(g.id)}/files/${i.index}?download=1" download>Download</a></figcaption></figure>`;
    return `<figure class="gen-shot wait"><div class="gen-fail">${i.status === 'failed' ? esc(i.error || 'failed') : esc(i.status)}</div></figure>`;
  }).join('');
  const failed = its.some((i) => i.status === 'failed' || i.status === 'cancelled');
  return `<div class="card gen-card"><div class="rowline"><b class="gen-prompt" dir="auto">${esc(g.prompt)}</b></div>
    <div class="sub">${esc(g.label)} · ${g.width}×${g.height}${imgIsVideo(g) ? ' · ' + g.frames + ' frames at ' + g.fps + ' fps' : ''} · ${g.steps} steps · <span data-ago="${esc(g.created)}"></span>${g.source && g.source !== 'web' ? ' · ' + esc(g.source) : ''}</div>
    <div class="gen-grid${imgIsVideo(g) ? ' clips' : ''}">${shots}</div>
    <div class="card-actions">
      <button type="button" class="small" data-act="again" data-id="${esc(g.id)}" title="Same settings, new random seeds">Variations</button>
      <button type="button" class="small" data-act="reuse" data-id="${esc(g.id)}" title="Put this prompt and these settings back in the box">Use prompt</button>
      ${failed ? `<button type="button" class="small" data-act="retry" data-id="${esc(g.id)}">Retry failed</button>` : ''}
      <button type="button" class="small" data-act="keep" data-id="${esc(g.id)}" data-keep="${g.keep ? '' : '1'}" title="Kept images are never deleted automatically">${g.keep ? '★ Kept' : '☆ Keep'}</button>
      <button type="button" class="small" data-act="del" data-id="${esc(g.id)}">Delete</button>
    </div></div>`;
}

// The library's copy of a model, which nodes get it from instead of Hugging Face (picture_models.go).
function imgStoredHTML(m) {
  const s = m.stored, admin = me.role === 'admin', where = s && s.folder ? 'network folder ' + esc(s.folder) : 'the controller';
  const btn = (text, title) => (admin ? `<button type="button" class="small" data-act="store" data-id="${esc(m.id)}" title="${title}">${text}</button>` : '');
  if (!s) return { line: '', btn: btn(imgStoreIn ? 'Keep a copy in ' + esc(imgStoreIn) : 'Keep a copy on the controller', 'Download it once there, so that nodes copy it over your network') };
  if (s.status === 'downloading') return { line: `<div class="prog"><span>To ${where}: ${bytes(s.bytes_done)} of ${bytes(s.bytes_total)}</span>${bar(s.bytes_total ? 100 * s.bytes_done / s.bytes_total : 0, 'good')}</div>`, btn: '' };
  if (s.status === 'ready') return { line: `<div class="sub">Kept in ${where}${s.offline ? ', which is not responding: nodes download it themselves' : ''}</div>`, btn: '' };
  return { line: `<div class="note ${s.status === 'failed' ? 'bad' : ''}">The copy in ${where} is ${s.status === 'paused' ? 'paused' : 'not complete'}${s.error ? ': ' + esc(s.error) : ''}. Nodes download it themselves.</div>`, btn: btn(s.status === 'paused' ? 'Resume the copy' : 'Retry the copy', 'Goes on from what has arrived') };
}
const imgPick = {}; // model -> node picked to download to: the list is drawn again as a download moves on
document.addEventListener('change', (e) => { const s = e.target.closest && e.target.closest('[data-nodesel]'); if (s) imgPick[s.dataset.nodesel] = s.value; });
function imgModelsCard() {
  const ops = (state && state.ops) || {};
  setHTML('img-models', (imgModels || []).filter((m) => m.kind === imgKind).map((m) => {
    const online = m.nodes.filter((n) => n.online);
    const have = online.filter((n) => n.has_model);
    const best = online.find((n) => n.can_run) || online.find((n) => n.fit && n.fit !== 'no');
    const fitTxt = best ? `fits ${esc(best.name)}${best.offload ? ' (with CPU offload, slower)' : ''}` : 'fits no online node';
    const targets = online.filter((n) => !n.has_model);
    const progress = online.map((n) => {
      const o = ops[n.id];
      if (!o || o.target !== 'img-' + m.id || ['done', 'ready'].includes(o.state)) return '';
      if (o.state === 'failed') return `<div class="note bad">${esc(n.name)}: ${esc(o.error || 'failed')}</div>`;
      const pct = o.bytes_total ? 100 * o.bytes_done / o.bytes_total : 0;
      return `<div class="prog"><span>${esc(n.name)}: ${esc(o.state)}${o.bytes_total ? ` ${bytes(o.bytes_done)} of ${bytes(o.bytes_total)}` : '…'}</span>${bar(pct, 'good')}</div>`;
    }).join('');
    const kept = imgStoredHTML(m), toNode = targets.length && me.role === 'admin';
    return `<div class="card gen-model"><div class="rowline"><b>${esc(m.label)}</b> <span class="pill ${m.restricted ? 'st-warn' : 'st-pending'}" title="${m.restricted ? 'Limits how you may use the pictures' : 'Open license'}">${esc(m.license)}</span>${m.input ? `<span class="pill st-pending" title="${m.input === 'required' ? 'Add a picture for it to change or to bring to life' : 'You can add a picture for it to start from'}">${m.input === 'required' ? 'Needs a picture' : 'Can use a picture'}</span>` : ''}${m.untried ? '<span class="pill st-warn" title="Outpost has the files and settings for it, but nobody has made anything with it yet">Not tried yet</span>' : ''}
        <span class="spacer"></span><span class="sub">${bytes(m.bytes)}</span></div>
      <div class="sub">${esc(m.about)}</div>
      <div class="sub">${fitTxt}${have.length ? ' · downloaded on ' + have.map((n) => esc(n.name)).join(', ') : ''}</div>${kept.line}${progress}
      ${toNode || kept.btn ? `<div class="card-actions">${toNode ? `<select class="small" data-nodesel="${esc(m.id)}" aria-label="Node to download to">${targets.map((n) => `<option value="${esc(n.id)}"${imgPick[m.id] === n.id ? ' selected' : ''}>${esc(n.name)}${n.fit === 'no' ? ' (too small)' : ''}</option>`).join('')}</select>
        <button type="button" class="small" data-act="install" data-id="${esc(m.id)}">Download to node</button>` : ''}${kept.btn}</div>` : ''}</div>`;
  }).join(''));
}

// Buttons on the page.
document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-act]');
  if (!b || page !== 'image') return;
  const id = b.dataset.id, g = imgGens.find((x) => x.id === id);
  try {
    switch (b.dataset.act) {
      case 'accept': await post(`/api/images/models/${id}/accept`); break;
      case 'cancel': await post(`/api/images/${id}/cancel`); break;
      case 'retry': await post(`/api/images/${id}/retry`); break;
      case 'keep': await post(`/api/images/${id}/keep`, { keep: !!b.dataset.keep }); break;
      case 'del': if (!await askConfirm('Delete these images?')) return; await api(`/api/images/${id}`, { method: 'DELETE' }); break;
      case 'again': if (g) { const from = await imgInputOf(g); await post('/api/images', { image: from ? from.data : undefined, model: g.model, prompt: g.prompt, negative: g.negative, width: g.width, height: g.height, steps: g.steps, cfg: g.cfg, sampler: g.sampler, count: g.count, frames: g.frames, fps: g.fps }); toast('Queued'); } break;
      case 'reuse': if (g) {
        const turn = ++imgInputTurn; let from = null;
        try { from = await imgInputOf(g); } catch (x) { toast(x.message); }
        if (turn !== imgInputTurn) break; // another one was chosen meanwhile
        imgInput = from;
        $('img-prompt').value = g.prompt; $('img-neg').value = g.negative || '';
        imgSetKind(g.kind === 'video' ? 'video' : 'image');
        if (imgModels.some((m) => m.id === g.model)) $('img-model').value = g.model;
        const its = imgSel(); if (its) { imgDefaults(its); imgInputRender(its); } // first, or the next redraw would put the size back
        // Made through the API: a size that is not in the list.
        imgPickOr('img-size', g.width + 'x' + g.height, `${g.width} × ${g.height}`); if (g.frames) imgPickOr('img-len', String(g.frames), `${g.frames} frames`);
        // A number that is only the model's own default stays out of the box, or it would follow to the next model chosen.
        const m = imgSel() || {};
        $('img-steps').value = g.steps && g.steps !== m.steps ? g.steps : ''; $('img-cfg').value = g.cfg && g.cfg !== m.cfg ? g.cfg : '';
        if ([...$('img-count').options].some((o) => +o.value === g.count)) $('img-count').value = String(g.count);
        $('img-prompt').focus();
      } break;
      case 'store': await post(`/api/images/models/${id}/store`); toast('Download started. It is on the Models page too.'); break;
      case 'install': {
        const node = document.querySelector(`[data-nodesel="${id}"]`).value;
        await post(`/api/images/models/${id}/install`, { node }); toast('Download started');
        break;
      }
    }
  } catch (x) { toast(x.message); }
  imgPoll();
});

$('img-opt-toggle').onclick = () => {
  const open = $('img-opts').classList.toggle('hidden') === false;
  $('img-opt-toggle').setAttribute('aria-expanded', open ? 'true' : 'false');
};

$('img-go').onclick = async () => {
  const err = $('img-err'); err.classList.add('hidden');
  const prompt = $('img-prompt').value.trim();
  if (!prompt) { $('img-prompt').focus(); return; }
  const odd = [['img-steps', 'steps'], ['img-cfg', 'cfg'], ['img-seed', 'seed']].find(([id]) => $(id).validity.badInput); // its value reads as empty
  if (odd) { err.textContent = `What is typed under ${odd[1]} is not a number. Change it, or leave it empty.`; err.classList.remove('hidden'); $(odd[0]).focus(); return; }
  const [w, h] = $('img-size').value.split('x').map(Number);
  const body = { model: $('img-model').value, prompt, negative: $('img-neg').value.trim(), width: w, height: h, count: +$('img-count').value };
  if (imgKind === 'video') { body.frames = +$('img-len').value; const m = imgSel(); if (m && m.fps) body.fps = m.fps; }
  if ($('img-steps').value) body.steps = +$('img-steps').value;
  if ($('img-cfg').value) body.cfg = +$('img-cfg').value;
  if ($('img-seed').value) body.seed = +$('img-seed').value;
  const im = imgSel();
  if (im && im.input === 'required' && !imgInput) { err.textContent = `${im.label} works from a picture: add one.`; err.classList.remove('hidden'); return; }
  if (im && im.input && imgInput) body.image = imgInput.data;
  $('img-go').disabled = true;
  try { await post('/api/images', body); imgPoll(); }
  catch (x) { err.textContent = x.message; err.classList.remove('hidden'); }
  $('img-go').disabled = false;
};
$('img-prompt').addEventListener('keydown', (e) => { if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); $('img-go').click(); } });
$('img-model').addEventListener('change', imgRender);

// Settings: how long and how much to keep.
async function imgLoadSettings() {
  let got; try { got = await api('/api/images/settings'); } catch (e) { return; }
  if (!got) return; // Safari cuts an answer off when the page is left: an empty one
  imgSet = got;
  const unsaved = SaveBar.unsaved();
  if (document.activeElement !== $('set-img-days')) $('set-img-days').value = imgSet.retention_days;
  if (document.activeElement !== $('set-img-gb')) $('set-img-gb').value = imgSet.max_gb;
  if (document.activeElement !== $('set-img-pause')) $('set-img-pause').checked = !!imgSet.pause_for_tasks;
  if (document.activeElement !== $('set-img-api')) $('set-img-api').checked = !!imgSet.api_enabled;
  SaveBar.putBack(unsaved);
  $('set-img-used').textContent = `Using ${bytes(imgSet.used_bytes)} now.`;
}
$('set-img-save').onclick = async () => {
  if ($('set-img-days').validity.badInput || $('set-img-gb').validity.badInput) { toast('Days and GB are numbers. 0 means no limit.', 4000); return; } // it would be saved as 0
  try {
    imgSet = await post('/api/images/settings', { retention_days: +$('set-img-days').value || 0, max_gb: +$('set-img-gb').value || 0, api_enabled: $('set-img-api').checked, pause_for_tasks: $('set-img-pause').checked });
    toast('Image limits saved'); imgLoadSettings();
    return true;
  } catch (e) { toast(e.message); }
};

// Image | Video: the model, size, count and length lists follow the choice.
function imgSetKind(k) {
  imgKind = k;
  $('img-k-image').classList.toggle('on', k === 'image'); $('img-k-image').setAttribute('aria-pressed', k === 'image' ? 'true' : 'false');
  $('img-k-video').classList.toggle('on', k === 'video'); $('img-k-video').setAttribute('aria-pressed', k === 'video' ? 'true' : 'false');
  $('img-size').innerHTML = imgSizeList(k);
  $('img-size').value = k === 'video' ? '832x480' : '1024x1024';
  $('img-count').innerHTML = imgCounts[k].map(([v, l]) => `<option value="${v}">${l}</option>`).join('');
  $('img-count')._h = $('img-size')._h = undefined;
  $('img-len').classList.toggle('hidden', k !== 'video');
  $('img-title').textContent = k === 'video' ? 'Describe a short clip for the cluster to film' : 'Describe a picture for the cluster to draw';
  $('img-prompt').placeholder = k === 'video' ? 'Describe the clip. For example: waves rolling onto a beach at sunrise, slow camera pan.' : 'Describe the picture. For example: a lighthouse on a cliff at dusk, oil painting.';
  $('img-model').value = ''; imgFor = '';
  imgRender();
}
// Pressing the one that is on already keeps the model, size and count chosen.
$('img-k-image').onclick = () => { if (imgKind !== 'image') imgSetKind('image'); };
$('img-k-video').onclick = () => { if (imgKind !== 'video') imgSetKind('video'); };
imgSetKind('image');

let imgSearchTimer = null;
$('img-search').addEventListener('input', () => {
  clearTimeout(imgSearchTimer);
  imgSearchTimer = setTimeout(() => { imgQuery = $('img-search').value.trim(); imgPoll(); }, 300);
});
