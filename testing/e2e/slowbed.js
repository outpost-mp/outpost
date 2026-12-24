// The test bed of slowdevice.py, put in the page before its own scripts: a busy cluster and years of data, made up in
// the browser. fetch and EventSource answer for the controller, as strings, so the page parses and draws what it would
// from a real one. Everything not made up here goes to the real controller. The script steers it through window.bed.
(() => {
  if (window.top !== window || window.bed) return;
  const NODES = 14, TASKS = 500, CHATS = 400, MSGS = 400, MODELS = 60;
  const NOW = Date.now(), at = (days) => new Date(NOW - days * 864e5).toISOString();
  const words = 'the node reads a model file and writes the answer while another task waits for memory on a faster machine so that every test can run again after the update of its settings'.split(' ');
  const say = (n, k) => { let s = ''; for (let i = 0; s.length < n; i++) s += words[(i * 7 + k * 3 + (i >> 3)) % words.length] + (i % 13 === 12 ? '. ' : ' '); return s.trim(); };
  // An answer as models write them: headings, bold, lists, a table and code.
  const answer = (k, paras) => { let s = `## Part ${k}\n\n`; for (let i = 0; i < paras; i++) s += [
    `${say(380, k + i)}\n\n`, `- **${say(20, i)}**: ${say(90, k)}\n- \`${say(12, i)}\` ${say(70, i)}\n- ${say(80, k + 2)}\n\n`,
    `\`\`\`python\ndef part_${i}(items):\n    for item in items:\n        print(item, ${k})\n    return len(items)\n\`\`\`\n\n`,
    `| Node | Speed | Notes |\n|---|--:|---|\n| node${i} | ${k} | ${say(30, i)} |\n| node${i + 1} | ${k + 9} | ${say(40, k)} |\n\n`][i % 4]; return s; };
  const task = (i) => ({ id: `task_s${i}`, title: `${say(28, i)} ${i}`, status: i === 3 ? 'running' : i % 9 === 4 ? 'failed' : 'done', planner: 'claude', cost_usd: 0.1, cap_usd: 1, done: 3, total: 3, test_status: 'passed',
    created: at(i / 3), updated: at(i / 3), result_bytes: 10, needs_you: i === 5, round: 1, resolved: i > 40, project_id: i % 3 ? '' : `proj_s${i % 24}` });
  const chat = (i) => ({ id: `chat_s${i}`, title: `${say(26, i + 5)} ${i}`, updated: at(i * 1.5 + 0.01), busy: '', messages: 4, group_id: '' });
  const project = (i) => ({ id: `proj_s${i}`, name: `Project ${i}`, created: at(200 - i), updated: at(i), tasks: 20 });
  const msg = (i) => (i % 2 ? { id: `m${i}`, role: 'assistant', text: answer(i, 5), node: 'rack-06', model: 'qwen3-coder-30b', tok_s: 31, at: at((MSGS - i) / 40) } : { id: `m${i}`, role: 'user', text: say(120, i), at: at((MSGS - i) / 40) });
  const seq = (n, f) => Array.from({ length: n }, (_, i) => f(i));
  const bed = window.bed = { busy: '', streams: [], calls: {}, redraws: {}, beat: 0, on: !window.bedOff };
  let lists = null;
  const all = () => lists || (lists = { tasks: seq(TASKS, task), chats: seq(CHATS, chat), projects: seq(24, project) });
  const NAMES = ['gpu-desk', 'win-gamer', 'bigram', 'mac-mini', 'test-vm', 'lab', 'rack', 'nuc', 'pi', 'studio'];
  function many(st) { // the rig's one node, copied
    const base = st.nodes[0]; if (!base) return st;
    st.nodes = seq(NODES, (i) => {
      const x = JSON.parse(JSON.stringify(base)); if (!i) return x;
      x.id += 'x' + i; x.name = x.hello.hostname = `${NAMES[i % 10]}-${String(i).padStart(2, '0')}`;
      x.online = i !== 9; if (i % 4 === 1) { x.hello.gpus = [{ name: 'AMD Radeon RX 9070 XT', vram_bytes: 16e9, backend: 'vulkan' }]; x.heartbeat.vram_used_bytes = [8e9]; x.heartbeat.gpu_util_pct = [40]; }
      if (i % 5 === 2) x.hello.loaded_model = x.heartbeat.loaded_model = '';
      return x;
    });
    const j = (st.jobs || [])[0] || { id: 'j0', status: 'succeeded', command: 'tests', created: at(1) };
    st.jobs = seq(40, (k) => ({ ...j, id: 'j' + k, node_id: st.nodes[k % NODES].id, node_name: st.nodes[k % NODES].name }));
    return st;
  }
  function moreModels(ms) {
    const list = Array.isArray(ms) ? ms : ms.models; const base = list && list[0]; if (!base) return ms;
    for (let i = 1; i < MODELS; i++) list.push({ ...base, name: `made-up-model-${i}-8b-q4`, title: `Made-up model ${i}` });
    return ms;
  }
  const longChat = () => ({ ...all().chats[0], node: 'auto', created: at(20), busy: bed.busy, messages: seq(MSGS, msg) });
  const real = window.fetch.bind(window);
  let base = null; // the state as last answered
  const json = (v) => new Response(JSON.stringify(v), { status: 200, headers: { 'Content-Type': 'application/json' } });
  window.fetch = async (url, opts) => {
    const u = String(url && url.url || url), m = (opts && opts.method) || 'GET';
    const k = m + ' ' + u.replace(/[?].*/, ''); bed.calls[k] = (bed.calls[k] || 0) + 1;
    if (!bed.on) return real(url, opts);
    if (m === 'POST' && u === '/api/chats/warm') return json({});
    if (m !== 'GET') return real(url, opts);
    if (u === '/api/tasks') return json(all().tasks);
    if (u === '/api/chats') return json(all().chats);
    if (u === '/api/projects') return json(all().projects);
    if (/^\/api\/nodes\/[^/]+x\d+\/events/.test(u)) return json({ events: [] });
    if (/^\/api\/chats\/chat_s0$/.test(u)) return json(longChat());
    if (u !== '/api/state' && u !== '/api/models') return real(url, opts);
    const r = await real(url, u === '/api/models' && opts ? { ...opts, headers: { 'Content-Type': 'application/json' } } : opts);
    if (r.status !== 200) return r;
    const v = await r.json();
    if (u === '/api/models') return json(moreModels(v));
    base = many(v); return json(base);
  };
  // The two streams. The state: one push a second in which three nodes report, as in a cluster of this size.
  const Real = window.EventSource;
  class Fake extends EventTarget {
    constructor(url) { super(); this.url = url; this.readyState = 1; bed.streams.push(this); setTimeout(() => { if (this.onopen) this.onopen(new Event('open')); }, 0); if (url.startsWith('/api/state/')) this.first(); }
    async first() { await new Promise((r) => setTimeout(r)); if (!base) await window.fetch('/api/state'); if (this.readyState === 1) this.send('state', { state: base, tasks: all().tasks, projects: all().projects, groups: [], chats: all().chats, notify_last: 0 }); }
    send(type, v) { const e = new MessageEvent(type, { data: JSON.stringify(v) }); if (type === 'message') { if (this.onmessage) this.onmessage(e); } else this.dispatchEvent(e); }
    close() { this.readyState = 2; bed.streams = bed.streams.filter((s) => s !== this); }
  }
  window.EventSource = function (url) { return bed.on && (url.startsWith('/api/state/') || /chat_s0\/events/.test(url)) ? new Fake(url) : new Real(url); };
  const stream = (part) => bed.streams.find((s) => s.url.includes(part));
  bed.push = () => { // one second of the cluster
    const s = stream('/api/state/'); if (!s || !base) return;
    const n = ++bed.beat, nodes = [0, 1, 2].map((k) => { const x = JSON.parse(JSON.stringify(base.nodes[(n * 3 + k) % NODES])); x.heartbeat.cpu_pct = (n * 13 + k * 31) % 100; x.last_seen = new Date().toISOString(); return x; });
    s.send('state', { patch: { nodes } });
  };
  bed.run = () => { bed.timer = setInterval(bed.push, 1000); };
  bed.stop = () => clearInterval(bed.timer);
  // An answer of n characters arrives in pieces, ten a second, at chars a piece.
  bed.write = (n, chars) => {
    const text = answer(1, Math.ceil(n / 250)).slice(0, n), s = stream('chat_s0'); let i = 0;
    s.send('message', { t: 'start', call: 'c1', node: 'rack-06' });
    return new Promise((done) => { const t = setInterval(() => {
      if (i >= n) { clearInterval(t); done(); return; }
      s.send('message', { t: 'delta', call: 'c1', text: text.slice(i, i + chars), tok: Math.round(i / 4), tps: 50 }); i += chars;
    }, 100); });
  };
  bed.end = () => { const s = stream('chat_s0'); s.send('message', { t: 'end', call: 'c1' }); };
  // What the page did with its time.
  bed.long = []; bed.keys = []; bed.gaps = [];
  try { new PerformanceObserver((l) => l.getEntries().forEach((e) => bed.long.push(e.duration))).observe({ type: 'longtask', buffered: true }); } catch (e) { /* Chromium only */ }
  try { new PerformanceObserver((l) => l.getEntries().forEach((e) => { if (e.name === 'keydown') bed.keys.push(e.duration); })).observe({ type: 'event', durationThreshold: 16 }); } catch (e) { /* Chromium only */ }
  bed.frames = (ms) => new Promise((done) => { const out = [], t0 = performance.now(); let was = t0; const f = (t) => { out.push(t - was); was = t; if (t - t0 < ms) requestAnimationFrame(f); else done(out.slice(1).sort((a, b) => a - b)); }; requestAnimationFrame(f); });
})();
