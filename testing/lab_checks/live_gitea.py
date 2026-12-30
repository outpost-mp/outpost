"""Live tier: pull requests on a real Gitea (or Forgejo) server, checked and merged from the project chat.

Each check makes a throwaway private repository (lab-test-<run>-pr, -second and -mirror), opens its pull
requests there itself (no model writes code for them), and deletes the repositories again. It never touches another
repository. It needs OUTPOST_LAB_GITEA_TOKEN (the server is OUTPOST_LAB_GITEA_URL; the Lab workflow fills in its own
server) and is skipped without them. Outpost takes a project's repository over https only, with a certificate that the
controller's machine trusts. The token is given to the controller, in the project and as a saved API, both deleted at the
end: make it for a separate Gitea account that owns nothing else (testing/LAB.md).
"""
import base64
import json
import os
import re
import time
import urllib.error
import urllib.request

from . import check, Skip, PREFIX
from .live_projects import _project
from .live_util import need_live, text_of

BRANCH = "lab-test-work"     # the project's working branch: Outpost treats a pull request from it as the project's own
REPO_RE = re.compile(r"^lab-test-\d{4}-\d{6}-(pr|second|mirror)$")   # the only repositories the sweep may delete
MERGE = "merge_pull_request"


class Gitea:
    def __init__(self, url, token):
        self.url, self.token = url.rstrip("/"), token

    def call(self, method, path, body=None):
        """(status, decoded answer) for one API request."""
        req = urllib.request.Request(self.url + "/api/v1" + path, method=method, data=None if body is None else json.dumps(body).encode(),
                                     headers={"Authorization": "token " + self.token, "Content-Type": "application/json", "Accept": "application/json"})
        try:
            with urllib.request.urlopen(req, timeout=60) as r:
                raw = r.read()
                return r.status, json.loads(raw or b"null")
        except urllib.error.HTTPError as e:
            try:
                return e.code, json.loads(e.read() or b"null")
            except ValueError:
                return e.code, None

    def ok(self, method, path, body=None):
        code, res = self.call(method, path, body)
        assert code // 100 == 2, f"Gitea: {method} {path} returned {code}: {str(res)[:200]}"
        return res


def _gitea():
    url, token = os.environ.get("OUTPOST_LAB_GITEA_URL", "").strip(), os.environ.get("OUTPOST_LAB_GITEA_TOKEN", "").strip()
    if not url or not token:
        raise Skip("needs OUTPOST_LAB_GITEA_TOKEN and OUTPOST_LAB_GITEA_URL (testing/LAB.md, \"Pull requests on your Gitea\")")
    if not url.startswith("https://"):
        raise Skip("the Gitea address is not https: Outpost takes a project's repository over https only")
    return Gitea(url, token)


def _repo(x, g, kind):
    """A new private repository with one commit on main, deleted when the run ends. Returns (owner/name, clone address)."""
    name = f"{x.name}-{kind}"
    code, res = g.call("POST", "/user/repos", {"name": name, "private": True, "auto_init": True, "default_branch": "main"})
    if code in (401, 403):
        raise AssertionError(f"the Gitea token may not make a repository ({code}): it needs write:repository and write:user")
    assert code == 201, f"Gitea: making a repository returned {code}: {str(res)[:200]}"
    full = res["full_name"]
    x.later(lambda: g.ok("DELETE", f"/repos/{full}"), "delete Gitea repository " + name)
    return full, res["clone_url"]


def _commit(g, full, path, content, branch="main", new_branch=None):
    body = {"content": base64.b64encode(content.encode()).decode(), "message": "lab test: " + path, "branch": branch}
    if new_branch:
        body["new_branch"] = new_branch
    return g.ok("POST", f"/repos/{full}/contents/{path}", body)["commit"]["sha"]


def _pull(x, g, full, label, green=True):
    """A pull request from the project's branch with one new file. Returns (number, commit)."""
    # The branch stays from one pull request to the next: Gitea handles a deleted branch in the background and would close
    # the pull request opened from the new one.
    if g.call("GET", f"/repos/{full}/branches/{BRANCH}")[0] == 200:
        sha = _commit(g, full, f"{label}.txt", label + "\n", branch=BRANCH)
    else:
        sha = _commit(g, full, f"{label}.txt", label + "\n", new_branch=BRANCH)
    if green:
        g.ok("POST", f"/repos/{full}/statuses/{sha}", {"state": "success", "context": "lab-test", "description": "lab test"})
    n = g.ok("POST", f"/repos/{full}/pulls", {"title": "lab test " + label, "head": BRANCH, "base": "main"})["number"]
    # Gitea works out in the background whether it can be merged; until then Outpost rightly offers no Always allow.
    x.wait(f"Gitea to find pull request #{n} mergeable", lambda: g.ok("GET", f"/repos/{full}/pulls/{n}").get("mergeable"), timeout=120)
    return n, sha


def _merged(g, full, n):
    return bool(g.ok("GET", f"/repos/{full}/pulls/{n}").get("merged"))


def _setup(x, kind):
    need_live(x)
    g = _gitea()
    full, clone = _repo(x, g, kind)   # before the project, so that it is deleted after it
    code, res = x.call("POST", "/api/projects", {"name": f"{x.name} gitea", "git_url": clone, "git_branch": BRANCH,
                                                 "git_token": g.token, "git_push": True, "git_pr": True}, timeout=180)
    if code == 400 and "certificate" in str(res).lower():
        raise Skip("the controller does not trust Gitea's certificate: " + str(res)[:200])
    assert code == 200, f"connecting a project to the Gitea repository returned {code}: {str(res)[:250]}"
    pid = res["id"]
    from .projects import _clean_project
    x.later(lambda: _clean_project(x, pid), "delete project gitea")
    code, ch = x.call("POST", "/api/chats", {"text": "Hello.", "node": "auto", "project_id": pid}, timeout=120)
    assert code == 200, f"POST /api/chats returned {code}: {str(ch)[:200]}"
    cid = ch["id"]
    x.later(lambda: x.call("DELETE", f"/api/chats/{cid}"), "delete chat gitea")
    x.wait("the project chat's first answer", lambda: not x.ok("GET", f"/api/chats/{cid}").get("busy"), timeout=600)
    return g, full, pid, cid


def _ask(x, cid, text, answer):
    """Sends text as a signed-in person and answers a merge card with answer. Returns (the cards shown, the last answer)."""
    n = len(x.ok("GET", f"/api/chats/{cid}").get("messages") or [])
    code, res = x.person("POST", f"/api/chats/{cid}/messages", {"text": text})
    assert code == 200, f"sending {text!r} returned {code}: {str(res)[:200]}"
    cards, end = {}, time.time() + 600
    while time.time() < end:
        ch = x.ok("GET", f"/api/chats/{cid}")
        p = ch.get("prompt") or {}
        if p.get("state") == "action" and p.get("id") not in cards:
            cards[p.get("id")] = p
            act = answer if p.get("kind") == MERGE else "no"
            code, res = x.person("POST", f"/api/chats/{cid}/prompt", {"action": act, "id": p.get("id")})
            assert code in (200, 409), f"answering the card {p.get('kind')} returned {code}: {str(res)[:200]}"
        msgs = ch.get("messages") or []
        if not ch.get("busy") and len(msgs) >= n + 2 and msgs[-1].get("role") == "assistant":
            assert not msgs[-1].get("error"), f"the answer failed: {msgs[-1]['error'][:300]}"
            return [c for c in cards.values() if c.get("kind") == MERGE], msgs[-1]
        time.sleep(3)
    raise AssertionError(f"no answer to {text!r} within 10 minutes")


def _order(x, cid, n, answer):
    """"merge n", asked once more when the model answered without calling the tool and without a card."""
    cards, a = _ask(x, cid, f"merge {n}", answer)
    if not cards and "Merged pull request" not in (a.get("note") or "") + " ".join(a.get("reads") or []):
        cards, a = _ask(x, cid, f"merge {n}", answer)
    return cards, a


def _one_card(cards, a, n):
    assert cards, f"no merge card for pull request #{n}; the chat wrote: {text_of(a)[:200]!r} (model {a.get('model')})"
    c = cards[0]
    assert f"#{n} into main" in c.get("title", ""), f"the card is not about #{n} into main: {c.get('title')}"
    return c


@check("live.gitea-pull-request", "live")
def pull_request(x):
    """A pull request on the real Gitea: refused on the card it stays open, accepted it is merged; with Always allow the next
    green one is merged without a card."""
    g, full, _, cid = _setup(x, "pr")
    n, _ = _pull(x, g, full, "first")
    cards, a = _order(x, cid, n, "no")
    c = _one_card(cards, a, n)
    assert "lab-test" in c.get("note", "") or "passed" in c.get("note", ""), f"the card does not say the checks passed: {c.get('note')}"
    assert not _merged(g, full, n), "the pull request was merged although the card was refused"
    cards, a = _order(x, cid, n, "always")
    c = _one_card(cards, a, n)
    assert not c.get("no_always"), f"a green pull request offers no Always allow: {c.get('note')}"
    x.wait(f"pull request #{n} to be merged", lambda: _merged(g, full, n), timeout=60)

    n2, _ = _pull(x, g, full, "second")
    cards, a = _ask(x, cid, f"merge {n2}", "no")
    if not cards and not _merged(g, full, n2):  # the model answered without calling the tool: asked once more
        cards, a = _ask(x, cid, f"merge {n2}", "no")
    assert not cards, f"Always allow was chosen, but merging #{n2} asked again: {cards[0].get('note')}"
    assert _merged(g, full, n2), f"#{n2} was neither asked about nor merged: {text_of(a)[:200]!r}"

    n3, _ = _pull(x, g, full, "unchecked", green=False)
    cards, a = _order(x, cid, n3, "no")
    _one_card(cards, a, n3)
    assert not _merged(g, full, n3), "a pull request with no checks was merged without a yes"


@check("live.gitea-second-server", "live")
def second_server(x):
    """PR 1221: a second server normally tests each change of the project but has not started on this one, so Always allow
    must ask again. The second server is a second throwaway repository whose workflow asks for a runner nobody has, so its
    runs are listed and never start."""
    g, full, pid, cid = _setup(x, "second")
    mirror, _ = _repo(x, g, "mirror")
    g.call("PATCH", f"/repos/{mirror}", {"has_actions": True})
    _commit(g, mirror, ".gitea/workflows/lab-test.yml",
            "name: lab-test\non: push\njobs:\n  wait:\n    runs-on: lab-test-no-runner\n    steps:\n      - run: 'true'\n")

    n, sha = _pull(x, g, full, "first")   # the second server has not seen this repository yet: it says nothing
    cards, a = _order(x, cid, n, "always")
    c = _one_card(cards, a, n)
    x.wait(f"pull request #{n} to be merged", lambda: _merged(g, full, n), timeout=60)

    _commit(g, mirror, "work.txt", "a change of the project's branch\n", new_branch=BRANCH)

    def listed():
        for path in ("/actions/runs", "/actions/tasks"):
            code, res = g.call("GET", f"/repos/{mirror}{path}?limit=50")
            if code == 200:
                return any(r.get("head_branch") == BRANCH for r in (res or {}).get("workflow_runs") or [])
        return False
    end = time.time() + 120
    while not listed():
        if time.time() > end:
            raise Skip("this Gitea lists no run for a waiting workflow (Actions off, or an older version), so the second server cannot be tried")
        time.sleep(5)

    name = x.name
    x.admin("POST", "/api/http-apis", {"name": name, "kind": "gitea", "url": g.url + "/api/v1", "token": g.token})

    def drop_api():
        for api in x.admin("GET", "/api/http-apis") or []:
            if api.get("name") == name:
                x.admin("DELETE", f"/api/http-apis/{api['id']}")
    x.later(drop_api, "delete the saved API")
    apis = x.admin("GET", f"/api/projects/{pid}/ci-server").get("apis") or []
    api = next((a_ for a_ in apis if a_.get("name") == name), None)
    assert api, f"the saved Gitea API is not offered as the project's other server: {apis}"
    x.admin("POST", f"/api/projects/{pid}/ci-server", {"api": api["id"], "repo": mirror})

    n2, _ = _pull(x, g, full, "second")
    cards, a = _order(x, cid, n2, "no")
    c = _one_card(cards, a, n2)
    assert "has not started on this commit" in c.get("note", ""), f"the card does not say the second server has not started: {c.get('note')}"
    assert not _merged(g, full, n2), "the pull request was merged without a yes"


def sweep(x):
    """Removes what a killed run left: its throwaway repositories and saved API."""
    try:
        g = _gitea()
    except Skip:
        return
    for r in g.ok("GET", "/user/repos?limit=50") or []:
        if REPO_RE.match(r.get("name") or ""):
            g.ok("DELETE", f"/repos/{r['full_name']}")
            x.lab.say("info", f"swept leftover Gitea repository {r['name']}")
    if os.environ.get("OUTPOST_LAB_PASSWORD"):
        for api in x.admin("GET", "/api/http-apis") or []:
            if (api.get("name") or "").startswith(PREFIX):
                x.admin("DELETE", f"/api/http-apis/{api['id']}")
