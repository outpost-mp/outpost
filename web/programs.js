'use strict';
// Connectors that are a program on a node (server side: controller_mcp.go). Settings → Connections → Connectors:
// paste the setup text, read what it is and what it may do, install it, and look after it. connectors.js draws
// the list and calls in here for the program parts.

let cpOn = false;         // Settings: programs are allowed as connectors (off unless switched on)
let cp = { step: 'paste', text: '' }; // the add or update form: paste | busy | review | none
let cpEdit = null;        // the installed program whose sites are being edited: {id, sites}
let cpTimer = 0;
const cpHidden = new Set(); // blocked-site notes hidden in this page view
const CP_SHOWN = 8;       // nodes listed before "Show more"

const cpFrom = (r) => (r === 'npm' ? 'npm' : 'PyPI');
const cpSite = (s) => esc(s.host) + (s.port && s.port !== 443 ? ` <span class="muted">port ${s.port}</span>` : '') + ((s.inside || []).length ? ` <span class="muted">your network, ${s.inside.map(esc).join(', ')} only</span>` : '');
const cpDays = (n) => (n === 0 ? 'published today' : `${n} day${n === 1 ? '' : 's'} old`);
const cpAge = (at) => Math.max(0, Math.floor((srvNow() - new Date(at)) / 864e5));

// ---- the list ----
const cpWhere = (p) => `<span class="muted"><span class="tag">program</span> on ${esc(p.node_name)}</span>`;
function cpStatus(x) {
  const p = x.local, n = x.tools.length, tools = `${n} tool${n === 1 ? '' : 's'}`;
  if (p.state === 'installing') return '<span class="muted">· installing…</span>';
  if (p.state === 'failed') return '<span class="cn-bad">not installed; open to see why</span>';
  if (p.state === 'gave_up') return '<span class="cn-bad">did not work 3 times in a row; open to see why</span>';
  if (!cpOn) return `<span class="muted">· ${tools} · switched off above</span>`;
  return `<span class="muted">· ${tools} · ${p.state === 'running' ? 'running' : 'stopped, starts when used'}</span>`;
}
function cpOutput(text) { return text ? `<details><summary>What it printed</summary><pre class="cp-out">${esc(text)}</pre></details>` : ''; }
function cpFacts(x) {
  const p = x.local, id = esc(x.id), out = [];
  if (p.state === 'installing') out.push('<div class="cp-box" role="status">Fetching and checking the packages. This can take a few minutes; you can leave this page.</div>');
  else if (p.error || x.error) out.push(`<div class="cp-box warn"><b>${p.state === 'failed' ? 'It was not installed.' : 'Last problem:'}</b> ${esc(p.error || x.error)}${p.state === 'gave_up' ? '. It stays stopped until you select <b>Refresh tools</b>.' : ''}${cpOutput(p.detail)}${p.state === 'failed' ? `<div class="btns u3"><button type="button" class="small" data-cp-act="update" data-id="${id}">Try again…</button></div>` : ''}</div>`);
  const known = new Set((p.sites || []).map((s) => s.host));
  for (const b of (p.blocked || []).filter((y) => !known.has(y) && !cpHidden.has(x.id + y)).slice(0, 5)) {
    out.push(`<div class="cp-box warn">It tried to reach <code>${esc(b)}</code>. <b>Blocked.</b> Allow it only if the server's README says it is needed. <button type="button" class="small" data-cp-act="allow" data-id="${id}" data-site="${esc(b)}">Allow site…</button> <button type="button" class="small" data-cp-act="hide" data-id="${id}" data-site="${esc(b)}">Hide</button></div>`);
  }
  if (p.newer && p.state !== 'installing') out.push(`<div class="cp-box">Version ${esc(p.newer.version)} is out, ${cpDays(p.newer_days || 0)}. After an update every tool asks again. <button type="button" class="small" data-cp-act="update" data-id="${id}">Review update…</button></div>`);
  const ed = cpEdit && cpEdit.id === x.id;
  const sites = ed ? `<div>${cpSiteEditor(cpEdit.sites, x.id)}<div class="btns u3"><button type="button" class="small" data-cp-act="edit-cancel">Cancel</button><button type="button" class="small" data-cp-act="edit-save" data-id="${id}">Save sites</button></div></div>`
    : `<div class="cp-line"><span>${(p.sites || []).map((s) => `<code>${cpSite(s)}</code>`).join(', ') || '<span class="muted">No site at all</span>'}</span><span class="spacer"></span>${p.state === 'installing' ? '' : `<button type="button" class="small" data-cp-act="edit" data-id="${id}">Edit sites…</button>`}</div>`;
  const env = (p.env || []).map((e) => `<div class="cp-line"><code>${esc(e.name)}</code> <span class="muted">${e.set ? 'saved, hidden' : 'missing'}</span><span class="spacer"></span>${p.state === 'installing' ? '' : `<button type="button" class="small" data-cp-act="secret" data-id="${id}" data-name="${esc(e.name)}">Replace…</button>`}</div>`).join('');
  return `${out.join('')}<div class="cp-g">
    <b>Package</b><div><code>${esc(p.package)}</code> ${esc(p.version)} from ${cpFrom(p.registry)}${p.bytes ? `, ${bytes(p.bytes)}` : ''}${p.people ? ` · used by ${p.people} ${p.people === 1 ? 'person' : 'people'} right now, stops after 10 idle minutes` : ''}${p.state === 'running' || p.state === 'stopped' ? ` <button type="button" class="link-btn" data-cp-act="update" data-id="${id}">Look for a newer version</button>` : ''}</div>
    <b>Runs</b><div class="cp-cmd">${esc(p.runs)}</div>
    <b>May reach</b>${sites}
    ${env ? `<b>Secrets</b><div>${env}</div>` : ''}</div>`;
}
// While something installs, the list is read again every few seconds.
function cpWait() {
  clearTimeout(cpTimer);
  if (cnAdmin.some((x) => x.local && x.local.state === 'installing')) cpTimer = setTimeout(() => {
    const a = document.activeElement; // not while someone types or has a list open
    if (a && $('cn-list').contains(a) && a.matches('select, ' + FOCUS_TEXT)) cpWait(); else cnLoadAdmin();
  }, 2000);
}

// ---- the form ----
function cpHead() {
  if (!$('cp-on')) return;
  $('cp-on').checked = cpOn;
  $('cp-tabs').classList.toggle('hidden', !cpOn);
  if (!cpOn) cpTab('web');
}
function cpTab(which) {
  const prog = which === 'program';
  document.querySelectorAll('[data-cp-tab]').forEach((b) => b.setAttribute('aria-pressed', String((b.dataset.cpTab === 'program') === prog)));
  $('cp-pane').classList.toggle('hidden', !prog);
  $('cn-web').classList.toggle('hidden', prog);
  if (prog) cpDraw();
}
function cpSiteEditor(sites, id = '') {
  return `${sites.map((s, i) => `<div class="cp-line"><code>${cpSite(s)}</code><span class="spacer"></span><button type="button" class="small" data-cp-act="site-del" data-i="${i}" aria-label="Remove ${esc(s.host)}">Remove</button></div>`).join('')}
    <div class="cp-line"><input data-cp-site="${esc(id)}" value="${esc(id ? '' : cp.half || '')}" placeholder="For example: api.example.com" aria-label="Site to allow" autocomplete="off" spellcheck="false"><button type="button" class="small" data-cp-act="site-add">Allow site</button></div>
    <span class="cp-note">Nothing else, not even your own network. Its README should name the sites it needs. For another port than 443, write it behind a colon.</span>`;
}
function cpNodeRows(nodes, now) {
  const picked = cp.want || now, want = picked !== now && nodes.find((n) => n.id === picked);
  const list = cp.allNodes ? nodes : nodes.slice(0, CP_SHOWN), more = nodes.length - list.length;
  return `<div class="cp-pick">${list.map((n) => `<label class="${n.id === picked ? 'on' : n.ok ? '' : 'no'}"><input type="radio" name="cp-node" value="${esc(n.id)}"${n.id === picked ? ' checked' : ''}${n.ok ? '' : ' disabled'}><b>${esc(n.name)}</b> <span class="muted">${esc(n.about)}</span><span class="why">${n.ok ? 'Can run it' : esc(n.why)}</span></label>`).join('')}${more > 0 ? `<div><button type="button" class="small" data-cp-act="more-nodes">Show ${more} more</button></div>` : ''}${want ? `<div><button type="button" class="small" data-cp-act="use-node">Use ${esc(want.name)}</button> <span class="muted">It is looked up again for that node.</span></div>` : ''}</div>`;
}
function cpDraw() {
  const host = $('cp-pane');
  if (!host) return;
  const err = cp.error ? `<div class="cp-box warn" role="alert" tabindex="-1" data-cp-focus>${esc(cp.error)}${cpOutput(cp.detail)}${cp.tool ? `<div class="btns u3"><button type="button" class="small" data-cp-act="tool">${esc(`Install ${cp.tool} on ${cp.toolNode}`)}</button></div>` : ''}</div>` : '';
  if (cp.step === 'busy') { swapHTML(host, `<div class="cp-rev" role="status"><b>Looking it up…</b><div class="cp-note">The node works out which packages it needs, and each one is checked with ${cp.reg || 'npm or PyPI'}. Nothing of it runs. This can take a minute.</div></div>`); return; }
  if (cp.step === 'none') {
    const why = {};
    (cp.nodes || []).forEach((n) => { (why[n.why] = why[n.why] || []).push(n.name); });
    swapHTML(host, `<div class="cp-rev"><h3 tabindex="-1" data-cp-focus>No node can run programs yet</h3><p>A program needs a Linux node that can seal it off. ${cp.nodes.length ? `None of your ${cp.nodes.length} node${cp.nodes.length === 1 ? '' : 's'} can today:` : 'There is no node yet.'}</p>
      ${cp.nodes.length ? `<div class="cp-pick">${Object.entries(why).map(([w, ns]) => `<div><b>${ns.length === 1 ? esc(ns[0]) : ns.length + ' nodes'}</b> <span class="muted">${ns.length > 1 ? esc(ns.slice(0, 4).join(', ')) + (ns.length > 4 ? '…' : '') : ''}</span><span class="why">${esc(w)}</span></div>`).join('')}</div>` : ''}
      <p class="cp-note">The simplest fix is a small Debian virtual machine added as a node. If you would rather run the server yourself, start it behind a bridge and add its web address.</p>
      <div class="modal-foot"><a class="btn" href="https://github.com/outpost-mp/outpost/blob/main/docs/integrations.md#mcp-servers-that-run-as-a-program" target="_blank" rel="noopener">How to run a bridge</a><button type="button" data-cp-act="recheck">Check again</button></div></div>`);
    return;
  }
  if (cp.step !== 'review') {
    swapHTML(host, `${err}<label for="cp-text">Paste the setup text from the server's README</label><textarea id="cp-text" class="cp-paste" spellcheck="false" placeholder='For example: { "mcpServers": { "notes": { "command": "npx", "args": ["-y", "notes-mcp"] } } }'>${esc(cp.text)}</textarea>
      <p class="hint">The <code>mcpServers</code> block, or a line that starts with <code>npx</code> or <code>uvx</code>. Packages from npm and PyPI only. Nothing runs yet: you see what it is first.</p>
      <div class="modal-foot"><button type="button" class="primary" data-cp-act="look">Look it up</button></div>`);
    return;
  }
  const v = cp.look, node = cp.nodes.find((n) => n.id === v.node) || { name: 'the node', about: '' }, ok = cp.nodes.filter((n) => n.ok).length, same = v.now && v.now === v.main.version;
  const reg = cpFrom(v.registry);
  const newer = v.newest ? `<br><span class="muted">${esc(v.newest.version)} is ${cpDays(cpAge(v.newest.published))}. Outpost waits until a version is 14 days old.</span> <button type="button" class="link-btn" data-cp-act="young">Use the newest anyway</button>` : '';
  const env = v.env.map((e) => `<div class="cp-line"><code>${esc(e.name)}</code> ${e.set && !(e.name in cp.env) ? `<span class="muted">${v.connector ? 'saved, hidden' : 'from what you pasted, hidden'}</span><span class="spacer"></span><button type="button" class="small" data-cp-act="env" data-name="${esc(e.name)}">Replace…</button>`
    : `<input type="password" data-cp-env="${esc(e.name)}" value="${esc(cp.env[e.name] || '')}" placeholder="Type the value" aria-label="Value of ${esc(e.name)}" autocomplete="off">`}</div>`).join('');
  swapHTML(host, `${err}<div class="cp-rev"><h3 tabindex="-1" data-cp-focus>${esc(v.name)}</h3><div class="muted">${v.connector ? `${same ? 'This is the version you have. ' : v.now ? `Now ${esc(v.now)}. ` : 'It is not installed yet. '}After an update every tool asks again.` : 'Read this before you install it. It is a program written by someone else.'}</div>
    <div class="cp-g">
      ${v.connector ? '' : `<b>Name</b><div><input id="cp-name" value="${esc(cp.name)}" aria-label="Name" autocomplete="off"></div>`}
      <b>Package</b><div><code>${esc(v.main.name)}</code> ${esc(v.main.version)} from ${reg}, ${cpDays(v.age_days)} · brings ${v.deps || 'no'} other package${v.deps === 1 ? '' : 's'}${v.scripts ? `<br><span class="muted">${v.scripts} of them ${v.scripts === 1 ? 'has' : 'have'} an install script, which Outpost never runs.</span>` : ''}${v.young ? '<br><span class="cn-bad">You chose versions younger than 14 days. Bad releases are often found only after some days.</span> <button type="button" class="link-btn" data-cp-act="old">Go back to older ones</button>' : newer}</div>
      <b>Runs</b><div class="cp-cmd">${esc(v.runs)}</div>
      <b>On node</b><div>${esc(node.name)} <span class="muted">${esc(node.about)} · ${ok} of ${cp.nodes.length} node${cp.nodes.length === 1 ? '' : 's'} can run it</span> <button type="button" class="link-btn" data-cp-act="nodes" aria-expanded="${!!cp.pick}">${cp.pick ? 'Hide nodes' : 'Change'}</button>${cp.pick ? cpNodeRows(cp.nodes, v.node) : ''}</div>
      <b>May reach</b><div>${cpSiteEditor(cp.sites)}</div>
      ${env ? `<b>Secrets</b><div>${env}<span class="cp-note">Stored encrypted here, sent only to ${esc(node.name)} while it runs.</span></div>` : ''}
    </div>
    <div class="cp-box good"><b>It cannot</b> see files on the node, other programs, or other sites, and it keeps nothing when it stops.</div>
    <div class="cp-box warn"><b>It can</b> send what your chats give it${v.env.length ? ', and its secrets,' : ''} to the sites above${cp.sites.length ? '' : ' (none so far)'}.${v.env.length ? ' Use a token with only the rights it needs.' : ''}</div>
    <div class="modal-foot"><button type="button" data-cp-act="cancel">Cancel</button><button type="button" class="primary" data-cp-act="install"${same ? ' disabled' : ''}>${v.now ? 'Update' : 'Install'} on ${esc(node.name)}…</button></div></div>`);
}
function cpFail(e) { cp.error = e.message.charAt(0).toUpperCase() + e.message.slice(1); cp.detail = (e.body || {}).detail || ''; cp.tool = ''; if (e.body && e.body.tool) { const n = (cp.nodes || []).find((y) => y.id === e.body.node); cp.tool = e.body.tool; cp.toolId = e.body.tool_id; cp.toolOn = e.body.node; cp.toolNode = n ? n.name : 'the node'; } }
// cpLook asks what would be installed. req says from where: a text, an earlier look-up or an installed connector.
async function cpLook(req) {
  const back = cp.step === 'review' ? 'review' : 'paste';
  cp.error = cp.tool = ''; cp.step = 'busy'; cp.last = req; cpDraw();
  const mine = cp;
  try {
    const nodes = (await api('/api/mcp/nodes')).nodes || [];
    if (mine !== cp) return;
    cp.nodes = nodes;
    if (!nodes.some((n) => n.ok)) { cp.step = 'none'; cpDraw(); cpFocus(); return; }
    const v = await post('/api/mcp/look', req);
    if (mine !== cp) return; // cancelled meanwhile
    if (!cp.look) { cp.sites = v.sites || []; cp.env = {}; cp.name = v.name; }
    cp.look = v; cp.step = 'review'; cp.pick = false; cp.want = '';
  } catch (e) { if (mine !== cp) return; cpFail(e); cp.step = back; }
  cpDraw(); cpFocus();
}
// cpFocus moves the keyboard and a screen reader to what just appeared, unless the person went elsewhere.
function cpFocus() {
  const a = document.activeElement, to = $('cp-pane').querySelector('[data-cp-focus]');
  if (to && (cp.jump || !a || a === document.body || $('cp-pane').contains(a))) to.focus({ preventScroll: true });
}
// cpAsk runs f(sites), and asks about a site in the person's own network when the controller says it is one.
async function cpAsk(sites, f) {
  for (let i = 0; i < 25; i++) {
    try { return await f(sites); } catch (e) {
      const q = e.body && e.body.inside;
      if (!q) throw e;
      const s = sites.find((y) => y.host.toLowerCase().replace(/^\[|\]$/g, '') === q.host && (y.port || 443) === q.port);
      if (!s) throw e;
      if (!(await askConfirm(`Let it reach ${q.host} in your own network? It is ${q.addrs.join(', ')}. The program can then use everything that answers there on port ${q.port}. It is held to exactly ${q.addrs.length === 1 ? 'this address' : 'these addresses'}.`, { ok: 'Allow' }))) return null;
      s.inside = q.addrs;
    }
  }
  return null;
}
function cpReadSite(root) {
  const t = root.querySelector('[data-cp-site]').value.trim();
  if (!t) return null;
  const m = /^(\[[^\]]+\]|[^:]+)(?::(\d{1,5}))?$/.exec(t);
  if (m) return { host: m[1].toLowerCase(), port: Number(m[2] || 443) };
  return { host: t.toLowerCase(), port: 443 }; // the controller says what is wrong with it
}
function cpClose() { cp = { step: 'paste', text: '' }; cpDraw(); $('cn-addbox').open = false; }

const CP_ACTS = {
  look: () => { cp.text = $('cp-text').value; cp.look = null; return cpLook({ text: cp.text }); },
  recheck: () => cpLook(cp.last),
  young: () => cpLook({ draft: cp.look.draft, young: true }),
  old: () => cpLook({ draft: cp.look.draft }),
  nodes: () => { cp.pick = !cp.pick; cpDraw(); },
  'more-nodes': () => { cp.allNodes = true; cpDraw(); },
  env: (b) => { cp.env[b.dataset.name] = ''; cpDraw(); const i = document.querySelector(`[data-cp-env="${CSS.escape(b.dataset.name)}"]`); if (i) i.focus(); },
  'use-node': () => cpLook({ draft: cp.look.draft, node: cp.want, young: !!cp.look.young }),
  cancel: cpClose,
  tool: async () => {
    await post(`/api/nodes/${encodeURIComponent(cp.toolOn)}/toolchain`, { tool: cp.toolId });
    const mine = cp, what = cp.tool, id = cp.toolId, on = cp.toolOn;
    cp.error = `Installing ${what}. This takes a minute or two.`; cp.tool = ''; cpDraw();
    for (let i = 0; i < 90 && mine === cp; i++) {
      await new Promise((r) => setTimeout(r, 2000));
      const st = await api('/api/state'), n = (st.nodes || []).find((y) => y.id === on) || {}, op = (st.ops || {})[on] || {};
      if (op.op === 'toolchain' && op.target === id && op.state === 'failed') throw new Error(`${what} was not installed: ${op.error}`);
      if (((n.hello || {}).tools || []).some((t) => t.name === id && t.managed)) { if (mine === cp) await cpLook(cp.last); return; }
    }
    if (mine === cp) throw new Error(`${what} is not there yet. See the node on the Nodes page, then try again.`);
  },
  'site-add': (b) => {
    const form = b.closest('#cp-pane'), s = cpReadSite(form || b.closest('.cp-g')), list = form ? cp.sites : cpEdit.sites; // form is asked now: the button is gone once it is drawn again
    if (!s) return;
    if (!list.some((y) => y.host === s.host && (y.port || 443) === s.port)) list.push(s);
    if (form) cpDraw(); else cnRender();
    const i = (form || $('cn-list')).querySelector('[data-cp-site]'); if (i) { i.value = cp.half = ''; i.focus(); }
  },
  'site-del': (b) => { const inForm = b.closest('#cp-pane'); (inForm ? cp.sites : cpEdit.sites).splice(Number(b.dataset.i), 1); if (inForm) cpDraw(); else cnRender(); },
  install: async () => {
    const v = cp.look, node = cp.nodes.find((n) => n.id === v.node) || { name: 'the node' }, half = cpReadSite($('cp-pane'));
    if (half) { toast('You typed a site but did not allow it yet: select Allow site, or clear the box', 5000); return; }
    if (cp.want && cp.want !== v.node) { toast('You picked another node: select Use first, or pick the one shown again', 5000); return; }
    const miss = v.env.find((e) => !cp.env[e.name] && (!e.set || e.name in cp.env));
    if (miss) { toast(`Type a value for ${miss.name}`, 4000); return; }
    let sure = false; // for this one click: an error on the way means it is asked again
    const r = await cpAsk(cp.sites, async (sites) => {
      if (!sure && !(await askConfirm(`${v.now ? 'Update' : 'Install'} ${v.main.name} ${v.main.version} on ${node.name}? It then starts with: ${v.runs}`, { ok: v.now ? 'Update' : 'Install' }))) return null;
      sure = true;
      return post('/api/mcp/install', { draft: v.draft, name: v.connector ? v.name : cp.name, sites, env: cp.env });
    });
    if (!r) return;
    cpClose(); cnKeep(r.id, r); cpWait();
    toast(v.now ? 'Updating' : 'Installing. Its tools show in the list when it is ready, and each one asks first.', 5000);
  },
  update: (b) => {
    cp = { step: 'paste', text: '', jump: true }; // the page moves to the form, and the keyboard with it
    $('cn-addbox').open = true; cpTab('program'); $('cn-addbox').scrollIntoView({ block: 'start' });
    return cpLook({ connector: b.dataset.id });
  },
  stop: async (b) => { cnKeep(b.dataset.id, await post(`/api/mcp/${encodeURIComponent(b.dataset.id)}/stop`, {})); toast('Stopped. It starts again when a chat uses it.', 4000); },
  hide: (b) => { cpHidden.add(b.dataset.id + b.dataset.site); cnRender(); },
  allow: (b) => {
    const x = cnAdmin.find((y) => y.id === b.dataset.id);
    if (!x) return;
    if (!cpEdit || cpEdit.id !== x.id) cpEdit = { id: x.id, sites: (x.local.sites || []).map((s) => ({ ...s })) }; // else to what is being edited: another site may just have been allowed
    if (!cpEdit.sites.some((s) => s.host === b.dataset.site)) cpEdit.sites.push({ host: b.dataset.site, port: 443 });
    cnRender();
  },
  edit: (b) => { const x = cnAdmin.find((y) => y.id === b.dataset.id); if (!x) return; cpEdit = { id: x.id, sites: (x.local.sites || []).map((s) => ({ ...s })) }; cnRender(); },
  'edit-cancel': () => { cpEdit = null; cnRender(); },
  'edit-save': async (b) => {
    const half = cpReadSite(b.closest('.cp-g'));
    const list = half && !cpEdit.sites.some((y) => y.host === half.host && (y.port || 443) === half.port) ? [...cpEdit.sites, half] : cpEdit.sites;
    const r = await cpAsk(list, (sites) => post('/api/connectors/' + encodeURIComponent(b.dataset.id), { sites }));
    if (!r) return;
    if (cpEdit && cpEdit.id === b.dataset.id) cpEdit = null; // another program's sites may be open by now
    cnKeep(r.id, r); toast('Sites saved. The program starts again when it is used.', 4000);
  },
  secret: async (b) => {
    const v = await askText(`New value for ${b.dataset.name}`, '', { body: 'It replaces the saved one, which cannot be shown.', secret: true });
    if (!v) return;
    cnKeep(b.dataset.id, await post('/api/connectors/' + encodeURIComponent(b.dataset.id), { env: { [b.dataset.name]: v } })); toast('Saved. The program starts again when it is used.', 4000);
  },
};
if ($('cn-card')) {
  $('cn-card').addEventListener('click', async (e) => {
    const tab = e.target.closest('[data-cp-tab]'), b = e.target.closest('[data-cp-act]');
    if (tab) { cpTab(tab.dataset.cpTab); return; }
    if (!b || b.disabled) return;
    const slow = ['install', 'edit-save', 'stop', 'tool'].includes(b.dataset.cpAct);
    if (slow) b.disabled = true;
    try { await CP_ACTS[b.dataset.cpAct](b); }
    catch (err) { if (b.closest('#cp-pane')) { cpFail(err); cpDraw(); $('cp-pane').scrollIntoView({ block: 'nearest' }); } else toast(err.message, 6000); }
    finally { if (slow) b.disabled = false; }
  });
  $('cn-card').addEventListener('input', (e) => {
    if (e.target.id === 'cp-text') cp.text = e.target.value;
    else if (e.target.id === 'cp-name') cp.name = e.target.value;
    else if (e.target.dataset.cpSite === '') cp.half = e.target.value; // a site not allowed yet
    else if (e.target.dataset.cpEnv) cp.env[e.target.dataset.cpEnv] = e.target.value;
  });
  $('cn-card').addEventListener('keydown', (e) => { if (e.key === 'Enter' && e.target.matches('[data-cp-site]')) { e.preventDefault(); e.target.parentElement.querySelector('[data-cp-act="site-add"]').click(); } });
  $('cn-card').addEventListener('change', async (e) => {
    if (e.target.name === 'cp-node') { cp.want = e.target.value; cpDraw(); return; }
    if (e.target.id !== 'cp-on') return;
    const on = e.target.checked;
    try {
      if (!on && cnAdmin.some((x) => x.local) && !(await askConfirm('Switch programs off? Every running one stops now. They stay installed, and chats do not get their tools until you switch this on again.', { ok: 'Switch off' }))) { e.target.checked = true; return; }
      const st = await post('/api/settings', { connector_programs: on });
      if (typeof settings !== 'undefined') settings = st;
      Guard.settingsSaved(e.target); // as for the OAuth switch
      cpOn = !!st.connector_programs; if (!cpOn) cp = { step: 'paste', text: '' }; cnMine = null; cnRender();
      toast(cpOn ? 'Programs are allowed as connectors' : 'Programs as connectors are off', 4000);
    } catch (err) { toast(err.message, 5000); e.target.checked = cpOn; }
  });
  // Pasted text and typed secrets do not outlive the page.
  window.addEventListener('hashchange', () => { if (!location.hash.startsWith('#/settings')) { cp = { step: 'paste', text: '' }; cpEdit = null; cpDraw(); } });
}
