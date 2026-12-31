'use strict';
// Unsaved-changes guard and text drafts. Loaded before app.js; it reads app.js globals
// (page, pageArg, planEdit, editing, taskDetail) only when called, never at load time.

// ---------- reload ----------
// Firefox puts back what every box, menu and tick box held before a reload, without an event. The page then showed one
// thing and did another: the job list's filter said "failed" above all jobs, and options picked in a dialog came back
// unseen. Every field starts as the page has it; what should last is kept on purpose (drafts, settings).
for (const el of document.querySelectorAll('input, select, textarea')) {
  if (el.type === 'file') continue;
  if (el.type === 'checkbox' || el.type === 'radio') el.checked = el.defaultChecked;
  else if (el.tagName !== 'SELECT') el.value = el.defaultValue;
  else if (el.options.length) el.selectedIndex = Math.max(0, [...el.options].findIndex((o) => o.defaultSelected));
}

// ---------- drafts ----------
// Typed text in the new-task box, the reply box and answer boxes is kept in this browser's
// localStorage (nothing goes to the controller or the nodes) until that person signs out. Never used for key or token fields.
const Drafts = (() => {
  const P = 'outpost.draft.', MAX_CHARS = 200000, MAX_KEEP = 60, MAX_AGE = 30 * 864e5;
  const bound = [];
  let on = true;
  const ok = (fn, dflt) => { try { return fn(); } catch (e) { return dflt; } };
  const keys = () => ok(() => Object.keys(localStorage).filter((k) => k.startsWith(P)), []);
  const read = (k) => ok(() => JSON.parse(localStorage.getItem(P + k) || 'null'), null);
  function get(k) { const o = read(k); return o && typeof o.v === 'string' ? o.v : ''; }
  function clear(k) { ok(() => localStorage.removeItem(P + k)); }
  function clearPrefix(pre) { keys().filter((k) => k.startsWith(P + pre)).forEach((k) => ok(() => localStorage.removeItem(k))); }
  function set(k, v) {
    if (!on) return;
    if (!v || !v.trim()) { clear(k); return; }
    const raw = JSON.stringify({ t: Date.now(), v: v.slice(0, MAX_CHARS), cut: v.length > MAX_CHARS || undefined });
    // The browser's storage is full: the oldest of the other drafts make room.
    const others = () => byAge().filter((d) => d.k !== P + k);
    while (!ok(() => { localStorage.setItem(P + k, raw); return true; }, false)) { const old = others().pop(); if (!old) return; clear(old.k.slice(P.length)); }
  }
  const byAge = () => keys().map((k) => ({ k, t: ok(() => JSON.parse(localStorage.getItem(k)).t, 0) || 0 })).sort((a, b) => b.t - a.t);
  function prune() {
    byAge().forEach((d, i) => { if (i >= MAX_KEEP || Date.now() - d.t > MAX_AGE) ok(() => localStorage.removeItem(d.k)); });
  }
  prune();
  // Bind a text box to a draft key. Returns { restore(key), discard() }.
  function bind(box, note) {
    // known is what the box held when it was last filled or saved. Another tab can have the same box open, so a box that
    // nobody typed in here saves nothing: an empty one used to wipe the other tab's draft.
    let key = null, timer = 0, known = '';
    const save = () => { if (key && box.value !== known) { known = box.value; set(key, known); } };
    addEventListener('storage', (e) => {
      if (!key || e.key !== P + key || box.value !== known || document.activeElement === box) return;
      known = box.value = get(key); note.classList.add('hidden'); box.dispatchEvent(new Event('input'));
    });
    box.addEventListener('input', () => {
      clearTimeout(timer); timer = setTimeout(save, 250);
      if (!box.value.trim()) note.classList.add('hidden');
    });
    box.addEventListener('blur', () => { clearTimeout(timer); save(); });
    addEventListener('pagehide', () => { clearTimeout(timer); save(); });
    const discard = () => { clearTimeout(timer); if (key) clear(key); known = box.value = ''; note.classList.add('hidden'); box.dispatchEvent(new Event('input')); box.focus(); };
    note.querySelector('button').onclick = discard;
    const words = note.firstChild;
    bound.push(() => { clearTimeout(timer); if (key && box.value === known) { known = box.value = ''; note.classList.add('hidden'); } });
    return {
      // Point the box at a draft key; a saved draft fills it when it is empty.
      restore(k) {
        clearTimeout(timer);
        key = k;
        const d = known = get(k);
        if (d && !box.value) { box.value = d; words.nodeValue = `Draft restored${(read(k) || {}).cut ? `, but only its first ${MAX_CHARS.toLocaleString()} characters` : ''} · `; box.dispatchEvent(new Event('input')); note.classList.remove('hidden'); }
        else note.classList.add('hidden');
      },
      flush() { clearTimeout(timer); save(); },   // call before the box is reused for another key
      done() { clearTimeout(timer); if (key) clear(key); known = box.value; note.classList.add('hidden'); },
    };
  }
  // forget: the drafts belong to somebody who is not here any more, and so does one that was just put in a box.
  function forget() { clearPrefix(''); bound.forEach((f) => f()); }
  return { get, set, clear, clearPrefix, bind, forget, off() { on = false; } };
})();

// ---------- unsaved changes ----------
const Guard = (() => {
  const SECRET = new Set(['tls-key', 'tls-names', 'set-q', 'set-theme', 'set-chatkey']);   // never counted, never stored: a pasted private key; the names for a certificate, which has its own button; the search box and what this browser keeps by itself have nothing to save
  const fieldKey = (el) => el.id || (el.dataset && el.dataset.nf ? 'nf-' + el.dataset.nf : '');
  const trackable = (el) => el.matches('input, textarea, select') && el.type !== 'password' && el.type !== 'file' && el.type !== 'button' && fieldKey(el) && !SECRET.has(el.id);
  const settingsRoot = () => document.querySelector('section[data-page="settings"]');
  const val = (el) => (el.type === 'checkbox' || el.type === 'radio' ? el.checked : el.value);

  // Settings: remember the value a field had when the person first touched it.
  let touched = new Map();   // key -> { el, orig }
  const note = (el, orig) => {
    const root = settingsRoot();
    if (!root || !root.contains(el) || !trackable(el)) return;
    const k = fieldKey(el);
    if (!touched.has(k)) touched.set(k, { el, orig: orig === undefined ? val(el) : orig });
  };
  document.addEventListener('focusin', (e) => note(e.target), true);
  // Safari gives no focus to a box, a list or a round button picked with the mouse, so its change is the first sign.
  // What a list held before is not known then: an own Symbol never equals it, so it counts as changed until saved.
  document.addEventListener('change', (e) => {
    if (!e.isTrusted) return;
    if (e.target.type === 'checkbox') note(e.target, !e.target.checked);
    else if (e.target.type === 'radio' || e.target.type === 'select-one') note(e.target, Symbol('before'));
  }, true);
  // Remember which card a button belongs to, so a successful save resets only that card.
  let lastCard = null, lastClick = 0;
  document.addEventListener('click', (e) => {
    const b = e.target.closest('button');
    const root = settingsRoot();
    if (b && root && root.contains(b)) { lastCard = b.closest('.card') || root; lastClick = Date.now(); }
  }, true);
  function settingsSaved(card) {   // call after a settings save went through; card: the one saved, when known
    if (card) { for (const [k, t] of touched) if (card.contains(t.el)) touched.delete(k); return; }
    if (!lastCard || Date.now() - lastClick > 15000) return;
    for (const [k, t] of touched) if (lastCard.contains(t.el)) touched.delete(k);
  }
  const settingsReset = () => touched.clear();   // fields were reloaded from the server
  function settingsDirty() {
    const out = [];
    for (const [k, t] of touched) {
      if (!t.el.isConnected) { touched.delete(k); continue; }
      if (val(t.el) !== t.orig) {
        const sec = t.el.closest('.set-sec');
        const title = sec && sec.querySelector('.set-sec-title');
        const name = title ? title.textContent.trim() : 'Settings';
        if (!out.includes(name)) out.push(name);
      }
    }
    return out;
  }

  let gone = false; // the person has signed out: the page leaves without a question
  // What is unsaved right now? { what: [...], save?: async fn, drop: fn } or null.
  function pending() {
    // A document that is still loading (an embedded thread whose frame is pointed elsewhere, which
    // Firefox unloads at once) can get here before app.js has run: nothing is unsaved yet.
    if (typeof page === 'undefined' || gone) return null;
    if (page === 'settings') {
      const s = settingsDirty();
      if (s.length) return { what: 'Settings (' + s.join(', ') + ')', drop: settingsDrop }; // settings.js: also puts the saved values back
    }
    if (onTask() && planEdit && $('plan-edit')) {
      const plan = planFromEditor();
      if (JSON.stringify(plan) !== planEdit.orig) {
        const id = curTask();
        return { what: 'your edits to the plan', drop: () => { planEdit = null; },
          save: async () => { await post(`/api/tasks/${id}/plan/edit`, { plan, run: false, cap_usd: 0, seen: planEdit.id }); planEdit = null; } };
      }
    }
    if (onTask() && editing && $('msg-edit-text')) {
      const text = $('msg-edit-text').value;
      if (text !== editing.text) {
        const id = curTask(), mid = editing.id;
        return { what: 'your edit to this message', drop: () => { editing = null; },
          save: async () => {
            if (!text.trim()) throw new Error('Write a message first');
            await post(`/api/tasks/${id}/messages/${encodeURIComponent(mid)}/edit`, { text }); editing = null;
          } };
      }
    }
    if (typeof fbDirty === 'function' && fbDirty()) return { what: 'your edits to ' + fbEdit.path, save: fbSaveEdit, drop: fbClear };
    if (page === 'skills' && typeof skDirty === 'function' && skDirty()) return { what: 'your skill edits', drop: skDropEdit };
    if (page === 'projects') {
      const filled = ['np-name', 'np-url', 'np-branch', 'np-test'].some((i) => $(i) && $(i).value.trim());
      if (filled) return { what: 'the new project form', drop: () => { ['np-name', 'np-url', 'np-branch', 'np-test', 'np-token', 'np-key'].forEach((i) => { $(i).value = ''; }); } };
    }
    return null;
  }

  // ---- the prompt ----
  let asking = false;
  function ask(p) {
    return new Promise((resolve) => {
      const m = $('modal-leave'), stay = $('leave-stay'), drop = $('leave-discard'), save = $('leave-save');
      $('leave-what').textContent = 'You have unsaved changes in ' + p.what + '.';
      save.classList.toggle('hidden', !p.save);
      m.classList.remove('hidden'); asking = true;
      const prevFocus = document.activeElement;
      const done = (r) => { m.classList.add('hidden'); asking = false; m.onkeydown = null; stay.onclick = drop.onclick = save.onclick = null; if (prevFocus && prevFocus.focus) prevFocus.focus(); resolve(r); };
      stay.onclick = () => done('stay');
      drop.onclick = () => done('discard');
      save.onclick = async () => {
        save.disabled = true;
        try { await p.save(); done('saved'); } catch (e) { toast(e.message, 4000); }
        save.disabled = false;
      };
      m.onkeydown = (e) => {
        if (e.key === 'Escape') { e.preventDefault(); done('stay'); }
        if (e.key === 'Tab') {   // keep focus inside the dialog
          const bs = [...m.querySelectorAll('button:not(.hidden):not(:disabled)')];
          const i = bs.indexOf(document.activeElement);
          if (e.shiftKey && i <= 0) { e.preventDefault(); bs[bs.length - 1].focus(); }
          else if (!e.shiftKey && i === bs.length - 1) { e.preventDefault(); bs[0].focus(); }
        }
      };
      stay.focus();
    });
  }

  // ---- hash router hook ----
  // Each history entry is stamped with an index in history.state, so a back or forward press
  // can be undone with history.go(): no extra entries, no loop.
  let cur = 0, ignore = 0;
  function stamp() {
    const s = history.state;
    if (s && typeof s.oi === 'number') { cur = s.oi; return; }
    cur = 0; history.replaceState({ oi: 0 }, '');
  }
  // A page opened by a link starts at its top; Back and Forward keep the place the browser puts back. Without this
  // the next page opened as far down as the last one was scrolled.
  function go(isNew) {
    const place = () => page + (page === 'stash' ? '/' + pageArg : ''), was = place(), at = page + '/' + pageArg;
    route();
    // Back and Forward work while a dialog is open. It belongs to the page that went away: its buttons would act on a
    // task or folder that is no longer open.
    if (!isNew && page + '/' + pageArg !== at) for (const o of [...document.querySelectorAll('.overlay:not(.hidden):not(#modal-nset)')].reverse()) { if (o.id === 'modal-ask') askFinish(false); else closeModal(o.id); }
    // A task's Files window can be left open on the way to another page (Ctrl+K goes there with a new entry). Its
    // task is not the open one any more, so a file picked in it would ask for no task at all.
    if (fbCtx.kind === 'task' && !$('modal-files').classList.contains('hidden') && curTask() !== fbTask) closeModal('modal-files');
    if (isNew && place() !== was) scrollTo(0, 0);
  }
  async function onHashChange() {
    if (ignore > 0) { ignore--; return; }
    const s = history.state;
    const isNew = !(s && typeof s.oi === 'number');
    const idx = isNew ? cur + 1 : s.oi;
    const p = asking ? { what: 'this page', drop() {} } : pending();
    if (!p) { if (isNew) history.replaceState({ oi: idx }, ''); cur = idx; go(isNew); return; }
    // Put the old page back first, then ask.
    if (isNew) history.replaceState({ oi: idx }, '');
    if (idx !== cur) { ignore++; history.go(cur - idx); setTimeout(() => { ignore = 0; }, 600); }
    if (asking) return;
    const r = await ask(p);
    if (r === 'stay') return;
    p.drop();
    if (r === 'discard' || r === 'saved') {
      // history.go is not instant: drawing now would draw the page being left. The hashchange that
      // follows takes the normal path above (nothing is unsaved any more) and draws the new page.
      if (idx !== cur) { ignore = 0; history.go(idx - cur); return; }
      go(isNew);
    }
  }
  // Links in the page: ask before the hash changes at all (no history entry is made).
  document.addEventListener('click', async (e) => {
    const a = e.target.closest('a[href^="#/"]');
    if (!a || e.defaultPrevented || e.button || e.metaKey || e.ctrlKey || e.shiftKey || a.target) return;
    const p = pending();
    if (!p) return;
    e.preventDefault();
    if (asking) return;
    const target = a.getAttribute('href');
    const r = await ask(p);
    if (r === 'stay') return;
    p.drop(); location.hash = target;
  }, true);

  addEventListener('beforeunload', (e) => {
    if (pending()) { e.preventDefault(); e.returnValue = ''; }
  });

  return { stamp, onHashChange, settingsSaved, settingsReset, pending, off() { gone = true; } };
})();
