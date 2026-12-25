// Injected into the page by `outpost browse-driver`. Numbers every link, button and field in
// document order and reads the page as text. Nothing here talks to the network.
(function () {
  const MAXN = 400;
  const visible = (el) => {
    const s = getComputedStyle(el);
    // No box of its own, only what is in it (SvelteKit wraps its whole page in one).
    if (s.display === 'contents') return Array.from(el.childNodes).some((c) => c.nodeType === 1 ? visible(c) : c.nodeType === 3 && s.visibility !== 'hidden' && textShown(c));
    if (s.display === 'none' || s.visibility === 'hidden' || el.hidden) return false;
    const r = el.getBoundingClientRect();
    return r.width > 0 || r.height > 0;
  };
  const textShown = (t) => {
    const range = document.createRange();
    range.selectNodeContents(t);
    const r = range.getBoundingClientRect();
    return r.width > 0 || r.height > 0;
  };
  const clean = (s) => (s || '').replace(/\s+/g, ' ').trim();
  const isField = (el) => /^(INPUT|SELECT|TEXTAREA)$/.test(el.tagName) && el.type !== 'hidden';
  const isActive = (el) => el.tagName === 'A' && el.hasAttribute('href') || el.tagName === 'BUTTON' || isField(el) || el.getAttribute('role') === 'button';
  const numbered = () => {
    const out = [];
    document.querySelectorAll('a[href],button,input,select,textarea,[role=button]').forEach((el) => {
      if (out.length < MAXN && isActive(el) && visible(el)) out.push(el);
    });
    return out;
  };
  const describe = (el, n) => {
    if (el.tagName === 'A') return `[${n}] link: ${clean(el.innerText) || clean(el.getAttribute('aria-label'))} -> ${el.getAttribute('href')}`;
    if (el.tagName === 'SELECT') {
      const opts = Array.from(el.options).map((o) => clean(o.textContent)).slice(0, 12).join(' | ');
      return `[${n}] select name=${el.name || el.id || ''} value="${el.value}" options: ${opts}`;
    }
    if (el.tagName === 'TEXTAREA') return `[${n}] textarea name=${el.name || el.id || ''} value="${el.value}"`;
    if (el.tagName === 'INPUT') {
      const t = el.type || 'text';
      if (t === 'button' || t === 'submit' || t === 'reset') return `[${n}] button: ${el.value}`;
      if (t === 'checkbox' || t === 'radio') return `[${n}] ${t} name=${el.name || el.id || ''} ${el.checked ? 'checked' : 'unchecked'}`;
      return `[${n}] input(${t}) name=${el.name || el.id || ''} value="${t === 'password' ? '' : el.value}"`;
    }
    return `[${n}] button: ${clean(el.innerText) || clean(el.getAttribute('aria-label'))}`;
  };
  const snapshot = () => {
    const nums = new Map();
    numbered().forEach((el, i) => { el.setAttribute('data-outpost-n', String(i + 1)); nums.set(el, i + 1); });
    const lines = [];
    const walk = (node) => {
      if (node.nodeType === 3) { const t = clean(node.nodeValue); if (t) lines.push(t); return; }
      if (node.nodeType !== 1) return;
      const el = node, tag = el.tagName;
      if (/^(SCRIPT|STYLE|NOSCRIPT|TEMPLATE|HEAD)$/.test(tag) || !visible(el) && !/^(HTML|BODY)$/.test(tag)) return;
      if (nums.has(el)) { lines.push(describe(el, nums.get(el))); return; }
      if (/^H[1-6]$/.test(tag)) { lines.push('#'.repeat(+tag[1]) + ' ' + clean(el.innerText)); return; }
      el.childNodes.forEach(walk);
    };
    walk(document.body || document.documentElement);
    const text = lines.join('\n').split('\n').slice(0, 1500).join('\n');
    return { title: document.title, url: location.href, text };
  };
  const byN = (n) => document.querySelector(`[data-outpost-n="${n}"]`);
  const setValue = (el, v) => {
    const proto = el.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : el.tagName === 'SELECT' ? HTMLSelectElement.prototype : HTMLInputElement.prototype;
    Object.getOwnPropertyDescriptor(proto, 'value').set.call(el, v);
    el.dispatchEvent(new Event('input', { bubbles: true }));
    el.dispatchEvent(new Event('change', { bubbles: true }));
  };
  window.__op = {
    snapshot,
    click(n) { snapshot(); const el = byN(n); if (!el) return 'no element [' + n + ']'; el.click(); return ''; },
    type(n, text) { snapshot(); const el = byN(n); if (!el || !isField(el)) return 'no field [' + n + ']'; el.focus(); setValue(el, text); return ''; },
    select(n, value) { snapshot(); const el = byN(n); if (!el || el.tagName !== 'SELECT') return 'no select [' + n + ']'; setValue(el, value); return ''; },
    focus(n) { snapshot(); const el = byN(n); if (el) el.focus(); return ''; },
  };
})();
