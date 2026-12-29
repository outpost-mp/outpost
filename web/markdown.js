'use strict';
// Markdown for model answers. Plain script, no modules: loads after app.js and uses its esc().
//
// md(text) returns HTML that is safe to put in the page: every piece of the model's text goes
// through esc() before it is joined into a tag, the only tags are the ones written in this file,
// and the only attribute that carries model text is a link's href, which must be http, https or
// mailto. Raw HTML in an answer is shown as text. Nothing is fetched: an image becomes a link.
// There are no inline styles or scripts, so the page's Content-Security-Policy is untouched.
//
// It covers what chat models write: headings, bold, italic, strikethrough, inline code, fenced
// code, lists (nested, numbered, task boxes), block quotes, rules, tables and links. A single
// line break stays a line break, as it did when answers were shown as plain text.

const MD_MAX = 400000; // longer than this is shown as plain text, to keep typing smooth
const MD_DEPTH = 8; // lists and quotes nested deeper than this are shown as plain text

// The language after a fence, and the #s that close a heading, are cut in a second step: one pattern for both ran for
// seconds on a long run of spaces.
const mdFence = (l) => { const m = /^ {0,3}(`{3,}|~{3,})([^`]*)$/.exec(l); if (m) m[2] = /^\S*/.exec(m[2].trimStart())[0]; return m; };
const mdHeading = (l) => { const m = /^ {0,3}(#{1,6})[ \t]+(.*)$/.exec(l); if (m) m[2] = m[2].trimEnd().replace(/(^|[ \t])#+$/, '').trimEnd(); return m; };
const mdRule = (l) => /^ {0,3}([-*_])(?:[ \t]*\1){2,}[ \t]*$/.test(l);
const mdQuote = (l) => /^ {0,3}>/.test(l);
const mdItem = (l) => /^( *)([-*+]|\d{1,9}[.)])(?:[ \t]+(.*)|[ \t]*)$/.exec(l);
// Cell by cell: one pattern for the whole line ran for seconds on a long run of spaces.
const mdTableRule = (l) => l.includes('|') && l.trim().replace(/^\|/, '').replace(/\|$/, '').split('|').every((c) => /^:?-+:?$/.test(c.trim()));
const mdIndent = (l) => l.length - l.replace(/^ +/, '').length;
// mdCut takes n columns off the start of a line as it was written, where a tab is four columns.
function mdCut(raw, n) {
  if (!raw.includes('\t')) return raw.slice(n);
  let k = 0;
  for (; k < raw.length && n > 0; k++) n -= raw[k] === '\t' ? 4 : 1;
  return ' '.repeat(Math.max(0, -n)) + raw.slice(k);
}

function mdSafeUrl(u) {
  u = String(u).trim();
  return /^(https?:\/\/|mailto:)[^\s\u0000-\u001f]+$/i.test(u) ? u : '';
}
function mdLink(url, labelHtml) {
  return `<a href="${esc(url)}" target="_blank" rel="noopener noreferrer nofollow">${labelHtml}</a>`;
}

// Bold, italic and strikethrough on text that is already escaped.
function mdEmphasis(s) {
  if (s.length > 20000) return s; // these patterns are quadratic on one long line of unclosed markers
  return s
    .replace(/\*\*\*(?=\S)(\S|[^]+?\S)\*\*\*/g, '<strong><em>$1</em></strong>')
    .replace(/\*\*(?=\S)(\S|[^]+?\S)\*\*/g, '<strong>$1</strong>')
    .replace(/(^|[^\p{L}\p{M}\p{N}_])__(?=\S)(.+?\S|\S)__(?![\p{L}\p{M}\p{N}_])/gu, '$1<strong>$2</strong>')
    .replace(/\*(?=[^\s*])([^*]*?[^\s*]|[^\s*])\*/g, '<em>$1</em>')
    .replace(/(^|[^\p{L}\p{M}\p{N}_])_(?=[^\s_])([^_]*?[^\s_]|[^\s_])_(?![\p{L}\p{M}\p{N}_])/gu, '$1<em>$2</em>')
    .replace(/~~(?=\S)(.+?\S|\S)~~/g, '<del>$1</del>');
}

// A link or an image: [label](address "title"). The label may hold an image (a badge) or one more pair of brackets, as in
// [[1]](address), but not another link. The runs of spaces have a limit because each was tried at every length.
const MD_LINK = /^!?\[((?:[^\[\]\n\\!]|!(?!\[)|\\.|!\[(?:[^\[\]\n\\]|\\.)*\]|\[(?:[^\[\]\n\\]|\\.)*\](?!\())*)\]\(\s{0,20}<?([^\s()<>]*(?:\([^\s()<>]*\)[^\s()<>]*)*)>?(?:\s{1,20}(?:"[^"\n]*"|'[^'\n]*'))?\s{0,20}\)/;

// One line (or a few joined lines) of running text.
function mdInline(src, noLinks) {
  const keep = [];
  const stash = (html) => { keep.push(html); return `\u0000${keep.length - 1}\u0000`; };
  let s = String(src).replace(/\u0000/g, ''), out = '', i = 0;
  // First pass, on the raw text: take out code, escaped characters and links, so that nothing
  // inside them is read as emphasis and nothing in them can be changed by the passes below.
  while (i < s.length) {
    const c = s[i];
    if (c === '\\' && i + 1 < s.length && /[\\`*_{}[\]()#+\-.!|~>]/.test(s[i + 1])) { out += stash(esc(s[i + 1])); i += 2; continue; }
    if (c === '`') {
      let n = 1; while (s[i + n] === '`') n++;
      const ticks = '`'.repeat(n);
      let j = s.indexOf(ticks, i + n);
      while (j >= 0 && s[j + n] === '`') { let k = j; while (s[k] === '`') k++; j = s.indexOf(ticks, k); }
      if (j >= 0) {
        let body = s.slice(i + n, j).replace(/\n/g, ' ');
        if (body.length > 1 && body[0] === ' ' && body[body.length - 1] === ' ' && body.trim()) body = body.slice(1, -1);
        out += stash(`<code>${esc(body)}</code>`); i = j + n; continue;
      }
      out += stash(esc(ticks)); i += n; continue;
    }
    if ((!noLinks && c === '[') || (c === '!' && s[i + 1] === '[')) {
      const m = MD_LINK.exec(s.slice(i));
      const url = m ? mdSafeUrl(m[2]) : '';
      if (m && (url || !/[[\]]/.test(m[1].replace(/\\./g, '')))) { // a[b[0]](x) is code, not a link: nothing of it may go missing
        const label = mdInline(m[1] || m[2], true);
        out += stash(url && !noLinks ? mdLink(url, label) : label); i += m[0].length; continue; // an image in a link's label is its name
      }
    }
    if (!noLinks && (c === 'h' || c === 'H') && (i === 0 || !/[\w/]/.test(s[i - 1]))) {
      // Curly quotes and Chinese or Japanese punctuation end an address too: no space stands between them and it.
      const m = /^https?:\/\/[^\s<>"`\u0000“”«»\u3001\u3002\u3008-\u301f\uff01-\uff0f\uff1a-\uff20\uff3b-\uff40\uff5b-\uff65]+/i.exec(s.slice(i));
      if (m) {
        let u = m[0], n = u.length;
        while (".,;:!?'‘’*_~".includes(u[n - 1])) n--; // it starts with http, so this ends
        u = u.slice(0, n);
        let extra = u.split(')').length - u.split('(').length; // closing brackets without an opening one
        for (; extra > 0 && u[n - 1] === ')'; extra--) n--;
        u = u.slice(0, n);
        if (mdSafeUrl(u)) { out += stash(mdLink(u, esc(u))); i += u.length; continue; }
      }
    }
    out += c; i++;
  }
  out = mdEmphasis(esc(out)).replace(/\n/g, '<br>');
  // Put the stashed pieces back. A stashed link label can hold stashes of its own, so repeat.
  for (let n = 0; n < 4 && out.includes('\u0000'); n++) out = out.replace(/\u0000(\d+)\u0000/g, (_, k) => keep[Number(k)] ?? '');
  return out.replace(/\u0000/g, '');
}

function mdCells(line) {
  let s = line.trim();
  if (s.startsWith('|')) s = s.slice(1);
  if (s.endsWith('|') && !s.endsWith('\\|')) s = s.slice(0, -1);
  const cells = []; let cur = '', code = false;
  for (let i = 0; i < s.length; i++) {
    if (s[i] === '\\' && s[i + 1] === '|') { cur += '|'; i++; continue; }
    if (s[i] === '`') code = !code;
    if (s[i] === '|' && !code) { cells.push(cur.trim()); cur = ''; continue; }
    cur += s[i];
  }
  cells.push(cur.trim());
  return cells;
}

// A line that starts something new, so it ends the paragraph above it without a blank line.
function mdStartsBlock(lines, i) {
  const l = lines[i];
  if (mdFence(l) || mdHeading(l) || mdRule(l) || mdQuote(l)) return true;
  const it = mdItem(l);
  if (it && it[3] !== undefined && it[1].length <= 3 && (/^[-*+]$/.test(it[2]) || /^1[.)]$/.test(it[2]))) return true;
  return l.includes('|') && i + 1 < lines.length && mdTableRule(lines[i + 1]) && mdCells(lines[i + 1]).length === mdCells(l).length;
}

// Blocks. Returns a list of {p: is a plain paragraph, html}. In lines each tab is four spaces; raw has the same lines as they
// were written, for the body of a code block: a copied Makefile must keep its tabs.
function mdBlocks(lines, depth, raw) {
  const out = [];
  if (depth > MD_DEPTH) { out.push({ p: true, html: `<p>${esc(lines.join('\n')).replace(/\n/g, '<br>')}</p>` }); return out; }
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];
    if (!line.trim()) { i++; continue; }

    const f = mdFence(line);
    if (f) {
      const ch = f[1][0], len = f[1].length, pad = mdIndent(line), body = [];
      i++;
      // An answer that is still being written has no closing fence yet: the code runs to the end.
      for (; i < lines.length; i++) {
        const c = /^ {0,3}(`{3,}|~{3,})[ \t]*$/.exec(lines[i]);
        if (c && c[1][0] === ch && c[1].length >= len) { i++; break; }
        body.push(mdCut(raw[i], Math.min(pad, mdIndent(lines[i]))));
      }
      const lang = f[2].replace(/[^\w+#.-]/g, '').slice(0, 24);
      out.push({ html: `<div class="md-code"><div class="md-code-bar"><span>${esc(lang || 'code')}</span><button type="button" class="md-copy" data-md-copy>Copy</button></div><pre><code>${esc(body.join('\n'))}</code></pre></div>` });
      continue;
    }

    const h = mdHeading(line);
    if (h) { const n = h[1].length; out.push({ html: `<h${n} class="md-h md-h${n}">${mdInline(h[2])}</h${n}>` }); i++; continue; }

    if (mdRule(line)) { out.push({ html: '<hr>' }); i++; continue; }

    if (mdQuote(line)) {
      const body = [], rawBody = [];
      for (; i < lines.length; i++) {
        if (mdQuote(lines[i])) body.push(lines[i].replace(/^ {0,3}> ?/, ''));
        else if (lines[i].trim() && !mdStartsBlock(lines, i)) body.push(lines[i]);
        else break;
        rawBody.push(mdCut(raw[i], lines[i].length - body[body.length - 1].length));
      }
      out.push({ html: `<blockquote dir="auto">${mdJoin(mdBlocks(body, depth + 1, rawBody))}</blockquote>` });
      continue;
    }

    if (line.includes('|') && i + 1 < lines.length && mdTableRule(lines[i + 1])) {
      const head = mdCells(line), rule = mdCells(lines[i + 1]);
      if (head.length === rule.length) {
        const al = rule.map((c) => (/^:-+:$/.test(c) ? ' class="md-c"' : /-:$/.test(c) ? ' class="md-r"' : ''));
        let html = `<div class="md-table"><table dir="auto"><thead><tr>${head.map((c, k) => `<th${al[k]}>${mdInline(c)}</th>`).join('')}</tr></thead><tbody>`;
        for (i += 2; i < lines.length && lines[i].trim() && lines[i].includes('|'); i++) {
          const row = mdCells(lines[i]);
          html += `<tr>${head.map((_, k) => `<td${al[k]}>${mdInline(row[k] || '')}</td>`).join('')}</tr>`;
        }
        out.push({ html: html + '</tbody></table></div>' });
        continue;
      }
    }

    const first = mdItem(line);
    if (first && first[1].length <= 3) {
      const base = first[1].length, ordered = /\d/.test(first[2]);
      const same = (m) => m && m[1].length >= base && m[1].length <= base + 1 && /\d/.test(m[2]) === ordered;
      const items = []; let cur = null, loose = false;
      for (; i < lines.length; i++) {
        const l = lines[i], m = mdItem(l);
        if (!l.trim()) {
          // A blank line stays in the list only if the list goes on after it.
          let j = i + 1; while (j < lines.length && !lines[j].trim()) j++;
          if (j >= lines.length) break;
          const nm = mdItem(lines[j]);
          if (mdIndent(lines[j]) > base || (same(nm) && !mdRule(lines[j]))) { for (; i < j; i++) { cur.lines.push(''); cur.raw.push(''); } i--; if (same(nm)) loose = true; continue; } // the whole run at once: looking ahead from each line took seconds
          break;
        }
        if (same(m) && !mdRule(l)) {
          const width = m[1].length + m[2].length + 1;
          cur = { lines: [m[3] || ''], raw: [mdCut(raw[i], l.length - (m[3] || '').length)], width, num: m[2] };
          items.push(cur);
          continue;
        }
        if (mdIndent(l) > base) { const n = Math.min(mdIndent(l), cur.width); cur.lines.push(l.slice(n)); cur.raw.push(mdCut(raw[i], n)); continue; }
        // Not indented and not an item: it belongs to the item only as the next line of its text.
        if (cur.lines[cur.lines.length - 1] !== '' && !mdStartsBlock(lines, i) && !m) { cur.lines.push(l.trim()); cur.raw.push(raw[i].trim()); continue; }
        break;
      }
      const lis = items.map((it) => {
        let box = '';
        const t = /^\[([ xX])\][ \t]+/.exec(it.lines[0]);
        if (t) { box = `<span class="md-box" aria-hidden="true">${t[1] === ' ' ? '☐' : '☑'}</span> `; it.lines[0] = it.lines[0].slice(t[0].length); it.raw[0] = mdCut(it.raw[0], t[0].length); }
        const blocks = mdBlocks(it.lines, depth + 1, it.raw);
        // A short item is shown without paragraph spacing.
        if (blocks.length && blocks[0].p && !(loose && blocks.filter((b) => b.p).length > 1)) blocks[0] = { html: box + blocks[0].html.slice(3, -4) };
        else if (box && blocks.length) blocks[0] = { html: box + blocks[0].html };
        return `<li${t ? ' class="md-task"' : ''}>${mdJoin(blocks)}</li>`;
      }).join('');
      const start = ordered ? parseInt(items[0].num, 10) : 1;
      out.push({ html: ordered ? `<ol dir="auto"${start !== 1 ? ` start="${start}"` : ''}>${lis}</ol>` : `<ul dir="auto">${lis}</ul>` });
      continue;
    }

    const para = [line.trim()];
    for (i++; i < lines.length && lines[i].trim() && !mdStartsBlock(lines, i); i++) para.push(lines[i].trim());
    out.push({ p: true, html: `<p>${mdInline(para.join('\n'))}</p>` });
  }
  return out;
}
const mdJoin = (blocks) => blocks.map((b) => b.html).join('');

// md turns a model's answer into safe HTML. Wrap the result in an element with class "md".
const md = (text) => mdParts(text).join('');
// mdParts is md in pieces: the HTML of each block, and each block is one element.
function mdParts(text) {
  const raw = String(text ?? '').replace(/\r\n?/g, '\n').replace(/\u0000/g, '');
  text = raw.replace(/\t/g, '    ');
  if (!text.trim()) return [];
  if (text.length > MD_MAX) return [`<p class="md-plain">${esc(text)}</p>`];
  try { return mdBlocks(text.split('\n'), 0, raw.split('\n')).map((b) => b.html); } catch (e) { return [`<p class="md-plain">${esc(text)}</p>`]; }
}
// mdGrow shows a text that is still being written in el: only the blocks that are different from the last time are
// drawn, which are the last one or two. Drawing all of a long answer ten times a second is too much for a slow device.
function mdGrow(el, text) {
  const now = mdParts(text), was = el._md && el.children.length === el._md.length ? el._md : [];
  let k = 0; while (k < now.length && k < was.length && now[k] === was[k]) k++;
  if (k === now.length && k === was.length && was.length) return false;
  if (!k) el.textContent = ''; else while (el.children.length > k) el.lastElementChild.remove();
  el.insertAdjacentHTML('beforeend', now.slice(k).join(''));
  el._md = now;
  return true;
}

// mdTyped shows text a person typed, or a plan's wording, as written but easier to read: fenced code, `code`, **bold**
// and "- " or "1." lists. Unlike md it drops nothing else: # _ * < > and line breaks stay as typed, and anything in
// doubt (a diff, an open fence, numbers out of order) is shown as it was written. Copy and Edit use the text itself.
// Wrap the result in an element with "white-space: pre-wrap".
const MD_TYPED_ITEM = /^( {0,12})([-*]|(?:0|[1-9]\d{0,8})\.) +(\S.*)$/;
function mdTypedLine(l) {
  if (l.length > 20000 || /^( {4}|\t)/.test(l)) return esc(l); // indented: most likely pasted code
  const keep = [];
  const s = l.replace(/\u0000/g, '').replace(/(^|[^\\`\p{L}\p{M}\p{N}])`([^\s`](?:[^`]*[^\s`])?)`(?![`\p{L}\p{M}\p{N}])/gu,
    (_, before, code) => `${before}\u0000${keep.push(`<code class="um-c">${esc(code)}</code>`) - 1}\u0000`);
  return esc(s).replace(/(^|\s)\*\*([^\s*](?:[^*]*[^\s*])?)\*\*(?=$|[\s.,:;!?)])/g, '$1<strong>$2</strong>')
    .replace(/\u0000(\d+)\u0000/g, (_, k) => keep[Number(k)]);
}
// The list that starts at lines[i]: where it ends, and its HTML, or html null when those lines are better left as typed.
function mdTypedList(lines, i) {
  const items = [];
  let j = i;
  for (; j < lines.length; j++) {
    const m = MD_TYPED_ITEM.exec(lines[j]);
    if (m) items.push({ indent: m[1].length, num: /\d/.test(m[2]) ? parseInt(m[2], 10) : null, lines: [m[3]] });
    else if (items.length && lines[j].trim() && mdIndent(lines[j]) > items[items.length - 1].indent) {
      const it = items[items.length - 1];
      it.lines.push(lines[j]);
      if (/^ *`{3}/.test(lines[j])) it.fence = true;
    }
    else break;
  }
  const asTyped = { html: null, end: j };
  if (items[0].indent > 3 || items.some((it) => it.fence)) return asTyped;
  if (/^(\+|@@)/.test(lines[i - 1] || '') || /^\+/.test(lines[j] || '')) return asTyped; // a diff
  if (lines.slice(Math.max(0, i - 8), i).some((l) => l.startsWith('@@'))) return asTyped;
  let ok = true, k = 0;
  const build = (depth) => {
    const { indent, num } = items[k];
    let lis = '', n = num;
    while (ok && k < items.length && items[k].indent >= indent) {
      const it = items[k];
      // Under an item, what is indented past its text keeps that indentation; code there is as typed.
      const text = it.lines.map((l, x) => (x ? l.slice(Math.min(mdIndent(l), it.indent + (num === null ? 2 : 3))) : l));
      if ((it.num === null) !== (num === null) || (num !== null && it.num !== n++) || it.indent > indent + 1) { ok = false; break; }
      k++;
      let sub = '';
      while (ok && k < items.length && items[k].indent > indent + 1) { if (depth >= MD_DEPTH) ok = false; else sub += build(depth + 1); }
      lis += `<li>${text.map(mdTypedLine).join('\n')}${sub}</li>`;
    }
    const tag = num === null ? 'ul' : 'ol';
    return `<${tag} class="um-list" dir="auto"${num !== null && num !== 1 ? ` start="${num}"` : ''}>${lis}</${tag}>`;
  };
  const html = build(0);
  return ok && k === items.length ? { html, end: j } : asTyped;
}
function mdTyped(text) {
  const src = String(text ?? '').replace(/\r\n?/g, '\n');
  if (src.length > MD_MAX) return esc(src);
  const lines = src.split('\n'), out = [];
  let plain = [], blocks = 0;
  const flush = () => {
    if (plain.length) out.push({ text: plain.join('\n') + (blocks && plain[plain.length - 1] === '' ? '\n' : '') });
    plain = [];
  };
  const block = (html) => { blocks++; flush(); out.push({ html }); };
  for (let i = 0; i < lines.length;) {
    const f = /^( {0,3})(`{3,})([^`]*)$/.exec(lines[i]);
    if (f) {
      let j = i + 1;
      while (j < lines.length && !(/^ {0,3}`{3,}[ \t]*$/.test(lines[j]) && lines[j].trim().length >= f[2].length)) j++;
      if (j < lines.length && /^[\w+#.-]*[ \t]*$/.test(f[3])) {
        const body = lines.slice(i + 1, j).map((l) => l.slice(Math.min(f[1].length, mdIndent(l)))).join('\n');
        block(`<div class="md um-code"><div class="md-code"><div class="md-code-bar"><span>${esc(f[3].trim() || 'code')}</span><button type="button" class="md-copy" data-md-copy>Copy</button></div><pre><code>${esc(body)}</code></pre></div></div>`);
        i = j + 1;
        continue;
      }
      // Never closed, or a fence with more than a language on it: it, and what it holds, is as typed.
      for (const end = Math.min(j + 1, lines.length); i < end; i++) plain.push(esc(lines[i]));
      continue;
    }
    if (MD_TYPED_ITEM.test(lines[i])) {
      const list = mdTypedList(lines, i);
      if (list.html) { block(list.html); i = list.end; } else while (i < list.end) plain.push(esc(lines[i++]));
      continue;
    }
    plain.push(mdTypedLine(lines[i++]));
  }
  flush();
  if (!blocks) return out.map((o) => o.text).join('\n');
  // The newline before a block is the block's own line break.
  return out.map((o) => o.html ?? `<div class="um-t">${o.text}</div>`).join('');
}

// Copy button on a code block.
if (typeof document !== 'undefined') {
  document.addEventListener('click', async (e) => {
    const b = e.target.closest && e.target.closest('[data-md-copy]');
    if (!b) return;
    const code = b.closest('.md-code').querySelector('pre');
    try { await navigator.clipboard.writeText(code.textContent); b.textContent = 'Copied'; }
    catch (err) { const r = document.createRange(); r.selectNodeContents(code); const s = getSelection(); s.removeAllRanges(); s.addRange(r); b.textContent = 'Press Ctrl+C'; }
    setTimeout(() => { b.textContent = 'Copy'; }, 1500);
  });
}
