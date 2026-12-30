'use strict';
// The skills in a project's own files (.claude/skills), which the owner reads and approves in Project settings, Skills
// (repo_skills.go). Everything in them may be written by somebody else: it is shown as text, never as markup, and
// characters that would not be seen are written out.

let rk = { id: '', list: [], off: false, open: '', file: null, whole: false }; // file: the open skill with its texts
const RK_STATE = { new: ['Waits for you', 'st-warn'], changed: ['Changed', 'st-warn'], approved: ['In use', 'st-ready'], bad: ['Cannot be used', 'st-pending'] };
const RK_ORDER = Object.keys(RK_STATE); // what waits comes first

// Invisible and direction-changing characters, as ⟦U+200B⟧. Not the one that only makes an emoji colourful (U+FE0F).
const RK_ODD = /[\u0000-\u0008\u000b-\u001f\u007f-\u009f\u115f\u1160\u2800\u3164\uffa0\ufe00-\ufe0e\u{e0100}-\u{e01ef}\u034f\u17b4\u17b5\u180b-\u180d\u180f]|[\p{Cf}\p{Co}\p{Cn}\p{Zl}\p{Zp}]/gu;
const rkPlain = (t) => t.replace(/\r\n/g, '\n').replace(RK_ODD, (c) => `⟦U+${c.codePointAt(0).toString(16).toUpperCase().padStart(4, '0')}⟧`);
const rkMark = (html) => html.replace(/⟦U\+[0-9A-F]{4,6}⟧/g, '<mark class="rk-odd">$&</mark>');

const rkUrl = (id) => `/api/projects/${encodeURIComponent(id)}/repo-skills`;
const rkBox = () => document.querySelector(`#modal-pj-settings [data-rkskills="${CSS.escape(rk.id)}"]`);

// The line over the project chat while skills wait. "Not now" puts it away until the skills change again.
const rkLaterKey = (id) => 'outpost.skillsLater.' + id;
function rkBanner(p) {
  const el = $('pj-skills-wait'), n = (p && p.skills_waiting) || 0;
  let later = '';
  try { later = p ? localStorage.getItem(rkLaterKey(p.id)) : ''; } catch (e) { /* shown again on the next visit */ }
  const on = n > 0 && pjIsOwner(p) && later !== p.skills_key;
  el.classList.toggle('hidden', !on);
  setHTML('pj-skills-wait', !on ? '' : `<span aria-hidden="true">◆</span><span><b>${n === 1 ? 'A skill in this repository waits' : `${n} skills in this repository wait`} for your approval.</b> Threads don't use ${n === 1 ? 'it' : 'them'} before that.</span><span class="spacer"></span><button class="small" data-act="proj-skills-later" data-id="${esc(p.id)}" title="Hide this until the skills change">Not now</button><button class="small primary" data-act="proj-skills" data-id="${esc(p.id)}">Read ${n === 1 ? 'it' : 'them'}</button>`);
}
function rkLater(id) {
  const p = projectById(id);
  try { localStorage.setItem(rkLaterKey(id), p.skills_key); } catch (e) { /* only for this visit */ }
  $('pj-skills-wait').classList.add('hidden');
}

async function rkLoad(id) {
  if (rk.id !== id) rk = { id, list: [], off: false, open: '', file: null, whole: false };
  if (!rkBox()) return;
  try { const v = await api(rkUrl(id)); if (rk.id !== id) return; rk.list = v.skills.sort((a, b) => RK_ORDER.indexOf(a.state) - RK_ORDER.indexOf(b.state)); rk.off = v.chats_off; } catch (e) { toast(e.message, 6000); return; }
  rkDraw();
}

function rkFile(f) {
  const now = f.text === undefined ? null : rkPlain(f.text), was = f.was === undefined ? null : rkPlain(f.was), changed = rk.file.state === 'changed';
  const what = f.gone ? 'removed' : !changed ? '' : was === null ? 'new file' : f.was === f.text ? 'not changed' : was === now ? 'only its line endings changed' : 'changed';
  const odd = ((now || '').match(/⟦U\+/g) || []).length;
  const diff = changed && !rk.whole && now !== null && was !== null && was !== now;
  const body = f.gone ? '' : now === null ? `<p class="hint">Not a text file, so it can't be shown here. It counts as part of the skill: a change to it asks you again.</p>`
    : `<pre class="out${diff ? ' code diff' : ''}" tabindex="0">${rkMark(diff ? unified(was, now) : esc(now))}</pre>`;
  return `<details class="rk-file" ${f.path === 'SKILL.md' || (what && what !== 'not changed') ? 'open' : ''}><summary class="mono">${esc(rkPlain(f.path))} <span class="muted">${bytes(f.bytes)}${what ? ' · ' + what : ''}</span></summary>
    ${odd ? `<p class="hint rk-warn">${odd === 1 ? 'One character here is' : `${odd} characters here are`} normally invisible, and written out as <mark class="rk-odd">⟦U+…⟧</mark>. Text can be hidden that way.</p>` : ''}${body}</details>`;
}

function rkRow(s) {
  const [word, cls] = RK_STATE[s.state], open = rk.open === s.name, f = open && rk.file;
  const waits = s.state === 'new' || s.state === 'changed';
  const acts = f ? `<div class="rk-acts">${waits ? `<button type="button" class="small primary" data-rk="approve">${s.state === 'changed' ? 'Approve the change' : 'Approve'}</button>` : ''}
      ${s.state === 'changed' ? `<button type="button" class="small" data-rk="whole" aria-pressed="${rk.whole}">${rk.whole ? 'Show what changed' : 'Show the whole text'}</button>` : ''}</div>` : '';
  return `<div class="rk-row"><div class="rk-top"><div class="rk-what"><b>${esc(s.name)}</b> <span class="pill ${cls}">${word}</span>${s.manual ? ' <span class="muted">only when asked for by name</span>' : ''}
      <div class="hint">${esc(rkPlain(s.state === 'bad' ? s.why[0].toUpperCase() + s.why.slice(1) + '.' : s.description))}</div></div>
      ${s.state === 'bad' ? '' : `<button type="button" class="small" data-rk="open" data-name="${esc(s.name)}" aria-expanded="${open}">${open ? 'Close' : waits ? 'Read' : 'Show'}</button>`}
      ${s.state === 'approved' || s.state === 'changed' ? `<button type="button" class="small" data-rk="remove" data-name="${esc(s.name)}">Stop using</button>` : ''}</div>
    ${open ? (f ? acts + f.files.map(rkFile).join('') : '<p class="hint">Loading…</p>') : ''}</div>`;
}

function rkDraw() {
  const box = rkBox();
  if (!box) return;
  const waits = rk.list.filter((s) => s.state === 'new' || s.state === 'changed');
  box.innerHTML = `<p class="hint pset-top">Skills are how-to texts in the files, in <code>.claude/skills</code>, the same ones Claude Code uses. Anyone who can change the files can change them, so threads use a skill only after you approve it, and any change to it asks you again.</p>
    ${rk.off ? '<p class="hint rk-warn">"Let chats use skills" is off in Settings → Chat, so only tasks use them.</p>' : ''}
    ${rk.list.length ? '' : '<p class="muted">There are none in this project\'s files.</p>'}
    ${waits.length > 1 ? `<p><button type="button" class="small" data-rk="all">Approve all ${waits.length}…</button></p>` : ''}
    <div class="rk-list">${rk.list.map(rkRow).join('')}</div>`;
}

async function rkSend(body, said) {
  const id = rk.id;
  try { await post(rkUrl(id), body); toast(said); } catch (e) { toast(e.message, 6000); }
  if (rk.id !== id) return;
  rk.open = ''; rk.file = null; // after a refusal too: what was read is no longer what is there
  await rkLoad(id);
  await refresh();
  renderProjects();
}

document.addEventListener('click', async (e) => {
  const b = e.target.closest('[data-rk]');
  if (!b || !b.closest('[data-rkskills]')) return;
  const id = rk.id, name = b.dataset.name;
  switch (b.dataset.rk) {
    case 'open': {
      rk.file = null; rk.whole = false;
      rk.open = rk.open === name ? '' : name;
      rkDraw();
      const again = rkBox().querySelector(`[data-rk=open][data-name="${CSS.escape(name)}"]`);
      if (again) again.focus();
      if (!rk.open) return;
      try {
        const f = await api(`${rkUrl(id)}?name=${encodeURIComponent(name)}`);
        if (rk.id !== id || rk.open !== name) return;
        rk.file = f;
        rk.list = rk.list.map((s) => (s.name === name ? { ...f, files: undefined } : s)); // the state that goes with the text shown
      } catch (err) { toast(err.message, 6000); rk.open = ''; }
      rkDraw();
      return;
    }
    case 'whole': rk.whole = !rk.whole; rkDraw(); return;
    case 'approve': b.disabled = true; await rkSend({ approve: { [rk.file.name]: rk.file.hash } }, `Threads can use ${rk.file.name} now`); return;
    case 'remove': b.disabled = true; await rkSend({ remove: [name] }, `Threads don't use ${name} any more`); return;
    case 'all': {
      const w = rk.list.filter((s) => s.state === 'new' || s.state === 'changed');
      if (!await askConfirm(`Approve all ${w.length} skills? Threads will follow them: ${w.map((s) => s.name).join(', ')}. Read the ones you did not write first.`, { ok: 'Approve all' })) return;
      if (rk.id === id) await rkSend({ approve: Object.fromEntries(w.map((s) => [s.name, s.hash])) }, 'Approved');
    }
  }
});
