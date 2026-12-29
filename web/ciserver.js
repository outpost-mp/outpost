'use strict';
// Project settings: "Workflows on another server" (projects_ci_server.go). Its own button saves it, apart
// from the dialog's Save, and only an admin who owns the project sees it.
async function pjCiServer(id) {
  const box = document.querySelector(`#modal-pj-settings [data-ci="${id}"]`);
  if (!box) return;
  const show = (v) => {
    if (!v.apis.length && !v.api) return; // nothing saved to pick: the section stays out of the way
    box.innerHTML = `<h4 class="pj-h4">Workflows on another server</h4>
      <p class="hint">For checks that run somewhere else than the code, such as a mirror on your own Gitea or Forgejo server. The project chat can then list its workflows, say how runs ended and, after you confirm on a card, start one. Pick an API saved under Settings → Connections → HTTP APIs.</p>
      <label>Server</label><select data-k="api"><option value="">None</option>${v.apis.map((a) => `<option value="${esc(a.id)}" ${a.id === v.api ? 'selected' : ''}>${esc(a.name)}</option>`).join('')}</select>
      <label>Repository there</label><input data-k="repo" value="${esc(v.repo)}" placeholder="owner/name" autocomplete="off" spellcheck="false">
      <p><button type="button" class="small">Save server</button></p>`;
    box.querySelector('button').onclick = async () => {
      try {
        show(await post(`/api/projects/${encodeURIComponent(id)}/ci-server`, { api: box.querySelector('[data-k=api]').value, repo: box.querySelector('[data-k=repo]').value.trim() }));
        toast('Server saved');
      } catch (e) { toast(e.message, 6000); }
    };
  };
  try { show(await api(`/api/projects/${encodeURIComponent(id)}/ci-server`)); } catch (e) { toast(e.message, 6000); }
}

// Project settings: what the project chat does without a card, because the owner chose "Always allow" on
// one (projects_always.go). Removing a line brings the card back. Nothing is shown when there is none.
async function pjAlways(id) {
  const box = document.querySelector(`#modal-pj-settings [data-always="${id}"]`);
  if (!box) return;
  const url = `/api/projects/${encodeURIComponent(id)}/always`;
  const show = (v) => {
    box.innerHTML = !v.grants.length ? '' : `<h4 class="pj-h4">Always allowed in this project's chat</h4>
      <p class="hint">Done without a card when your own message asks for it. Ask again brings the card back.</p>
      <div>${v.grants.map((g) => `<div class="mem-row"><span class="nv-grow">${esc(g.label)}</span><button type="button" class="small" data-grant="${esc(g.id)}">Ask again</button></div>`).join('')}</div>`;
    box.querySelectorAll('[data-grant]').forEach((b) => {
      b.onclick = async () => {
        try { show(await api(`${url}/${encodeURIComponent(b.dataset.grant)}`, { method: 'DELETE' })); } catch (e) { toast(e.message, 6000); }
      };
    });
  };
  try { show(await api(url)); } catch (e) { toast(e.message, 6000); }
}
