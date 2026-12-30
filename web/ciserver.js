'use strict';
// Project settings, Repository: "Checks on another server" (projects_ci_server.go). The dialog's Save sends it
// to its own route, and only an admin who owns the project sees it.
async function pjCiServer(id) {
  const box = document.querySelector(`#modal-pj-settings [data-ci="${id}"]`);
  if (!box) return;
  let v;
  try { v = await api(`/api/projects/${encodeURIComponent(id)}/ci-server`); } catch (e) { toast(e.message, 6000); return; }
  if (!box.isConnected || (!v.apis.length && !v.api)) return; // nothing saved to pick: the section stays out of the way
  box.innerHTML = `<h4>Checks on another server</h4>
    <p class="hint">For workflows that run somewhere else than the code, such as a mirror on your own Gitea or Forgejo server. The project chat can then list them, say how runs ended and, after you confirm on a card, start one. Pick an API saved under Settings → Connections → HTTP APIs.</p>
    <div class="row2"><div><label for="pj-set-ci-api">Server</label><select id="pj-set-ci-api" data-pf="ci_api"><option value="">None</option>${v.apis.map((a) => `<option value="${esc(a.id)}" ${a.id === v.api ? 'selected' : ''}>${esc(a.name)}</option>`).join('')}</select></div>
    <div><label for="pj-set-ci-repo">Repository there</label><input id="pj-set-ci-repo" data-pf="ci_repo" value="${esc(v.repo)}" placeholder="owner/name" autocomplete="off" spellcheck="false"></div></div>`;
  if (pjSetWas && pjSetWas.id === id) { const now = pjSetFields(id); Object.assign(pjSetWas, { ci_api: now.ci_api, ci_repo: now.ci_repo }); }
}

// Project settings: what the project chat does without a card, because the owner chose "Always allow" on
// one (projects_always.go). Removing a line brings the card back. Nothing is shown when there is none.
async function pjAlways(id) {
  const box = document.querySelector(`#modal-pj-settings [data-always="${id}"]`);
  if (!box) return;
  const url = `/api/projects/${encodeURIComponent(id)}/always`;
  const show = (v) => {
    box.innerHTML = !v.grants.length ? '' : `<h4>Always allowed in this project's chat</h4>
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
