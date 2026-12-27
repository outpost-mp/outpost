'use strict';
// Message box helpers shared by every composer (Chat and project conversations, task follow-ups, the new-task box).
// composerAttach(textarea, send) wires the keys; send is null for a box that only needs the editing shortcuts.
// Lists: a new line after "1. x", "- x" or "* x" continues the list, a new line on an empty item ends it, Tab / Shift+Tab indent / outdent a list line.
// Also: ``` plus a new line adds the closing fence, typing ` * or _ over a selection wraps it, Ctrl+B / Ctrl+I make bold / italic,
// pasting a link over selected text makes a Markdown link, and the Up arrow in an empty box brings back the last text typed there.
const COMPOSER_LIST = /^(\s*)(?:([-*+])|(\d{1,9})([.)]))\s+(.*)$/;

// Replace [from, to) with text and select [selFrom, selTo). execCommand keeps the browser's undo stack; setRangeText is the fallback.
function composerReplace(ta, from, to, text, selFrom, selTo) {
  ta.focus(); ta.setSelectionRange(from, to);
  // Removing text goes through 'delete': Safari's insertText with '' also eats a line break that ends the box.
  const cmd = text ? 'insertText' : (from === to ? '' : 'delete');
  if (cmd && !(document.execCommand && document.execCommand(cmd, false, text))) { ta.setRangeText(text, from, to, 'end'); ta.dispatchEvent(new Event('input', { bubbles: true })); }
  ta.setSelectionRange(selFrom, selTo === undefined ? selFrom : selTo);
}
// Is position pos inside an open ``` code fence?
const composerInFence = (text, pos) => ((text.slice(0, pos).match(/^\s*```/gm) || []).length % 2) === 1;
const composerLineStart = (text, pos) => text.lastIndexOf('\n', pos - 1) + 1;

function composerWrap(ta, mark) {
  const a = ta.selectionStart, b = ta.selectionEnd, t = ta.value.slice(a, b);
  composerReplace(ta, a, b, mark + t + mark, a + mark.length, a + mark.length + t.length);
}

// Returns true when the key was handled (and default prevented).
function composerEdit(e) {
  const ta = e.target;
  if (!ta || composing(e)) return false;
  const a = ta.selectionStart, b = ta.selectionEnd, text = ta.value, mod = e.ctrlKey || e.metaKey;
  if (mod && !e.altKey && !e.shiftKey && (e.key === 'b' || e.key === 'i')) { e.preventDefault(); composerWrap(ta, e.key === 'b' ? '**' : '_'); return true; }
  if (mod || e.altKey) return false;
  if (e.key === 'Enter') {
    if (a !== b) return false;
    const ls = composerLineStart(text, a), line = text.slice(ls, a);
    if (/^\s*```[\w+-]*$/.test(line) && !composerInFence(text, ls) && !/^\s*```/m.test(text.slice(a))) {
      // An opening fence: add the closing one and put the caret between.
      e.preventDefault(); composerReplace(ta, a, a, '\n\n```', a + 1); return true;
    }
    const m = COMPOSER_LIST.exec(line);
    if (!m || composerInFence(text, ls)) return false;
    e.preventDefault();
    const le = text.indexOf('\n', a);
    if (!m[5].trim() && !text.slice(a, le < 0 ? undefined : le).trim()) composerReplace(ta, ls, a, '', ls);
    else { const ins = '\n' + m[1] + (m[2] ? m[2] : (+m[3] + 1) + m[4]) + ' '; composerReplace(ta, a, a, ins, a + ins.length); }
    return true;
  }
  if (e.key === 'Tab') {
    const ls = composerLineStart(text, a), le = text.indexOf('\n', ls) < 0 ? text.length : text.indexOf('\n', ls);
    if (b > le || !COMPOSER_LIST.test(text.slice(ls, le)) || composerInFence(text, ls)) return false;
    e.preventDefault();
    if (!e.shiftKey) { composerReplace(ta, ls, ls, '  ', a + 2, b + 2); return true; }
    const n = /^ {1,2}/.exec(text.slice(ls, le)); if (n) composerReplace(ta, ls, ls + n[0].length, '', Math.max(ls, a - n[0].length), Math.max(ls, b - n[0].length));
    return true;
  }
  if (e.key === 'ArrowUp' && !text && composerLast.get(ta.id)) {
    e.preventDefault(); const v = composerLast.get(ta.id); composerReplace(ta, 0, 0, v, v.length); return true;
  }
  if (a !== b && (e.key === '`' || e.key === '*' || e.key === '_') && !text.slice(a, b).includes('\n')) { e.preventDefault(); composerWrap(ta, e.key); return true; }
  return false;
}

// boxFit makes a message box as tall as its text, up to max pixels. A box can only be measured for a smaller height by
// letting go of the height it has, which lays the page out twice more. One more letter never needs less room, so while
// somebody types that is left out: on a slow device each letter showed late in a long chat.
function boxFit(el, max) {
  const n = el.value.length, was = el._fit;
  if (!was || n !== was.n + 1 || el.style.height !== was.h || el.clientWidth !== was.w) el.style.height = 'auto';
  const need = el.scrollHeight;
  if (need) { const h = Math.min(need, max) + 'px'; if (el.style.height !== h) el.style.height = h; } // a hidden box measures 0: leave it auto
  el._fit = need ? { n, h: el.style.height, w: el.clientWidth } : null;
}

// The last non-empty text typed in each box, for the Up arrow.
const composerLast = new Map();
function composerPaste(e) {
  const ta = e.target, a = ta.selectionStart, b = ta.selectionEnd;
  const url = ((e.clipboardData && e.clipboardData.getData('text/plain')) || '').trim();
  if (a === b || !/^https?:\/\/\S+$/.test(url) || ta.value.slice(a, b).includes('\n')) return;
  if (/^\s*https?:\/\/\S+\s*$/.test(ta.value.slice(a, b))) return; // one address in place of another
  e.preventDefault();
  const label = ta.value.slice(a, b), out = `[${label}](${url})`;
  composerReplace(ta, a, b, out, a + out.length);
}
function composerAttach(ta, send) {
  if (!ta) return;
  ta.addEventListener('keydown', (e) => {
    if (send && composerEnterSends(e)) { e.preventDefault(); if (!e.repeat) send(); } else composerEdit(e);
  });
  ta.addEventListener('paste', composerPaste);
  ta.addEventListener('input', () => { if (ta.value) composerLast.set(ta.id, ta.value); });
}
