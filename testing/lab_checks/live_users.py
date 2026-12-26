"""Live tier as a plain account: the same real chats and code runs as the other live checks, sent by a person who is not an
admin, and checks that set the two side by side (what the plain account may not see or change, and what sharing opens).

The account is the standing "lab-user" (role user). It is made the first time, switched on for the run and switched off
again at the end; its password is set to a random value through a fresh invite link each run and never kept, and the API
token made for the run is revoked. Two saved tasks ("Lab saved task: ...") are kept in the account between runs.
Needs the admin sign-in (OUTPOST_LAB_PASSWORD), like the rest of the live tier."""
import json
import secrets
import urllib.error
import urllib.request
import http.cookiejar

from . import check, Ctx, Skip
from .live_util import need_live, need_exec, new_chat, text_of, has, hold_models

USER = "lab-user"
KEPT = "Lab saved task: "


class _LabAs:
    """The lab module, with calls sent under another person's API token."""

    def __init__(self, lab, token):
        self._lab, self.TOKEN, self.BASE, self.CTX = lab, token, lab.BASE, lab.CTX

    def __getattr__(self, k):
        return getattr(self._lab, k)

    def call(self, method, path, body=None, timeout=30):
        data = None if body is None else json.dumps(body).encode()
        req = urllib.request.Request(self.BASE + path, data=data, method=method)
        req.add_header("Authorization", "Bearer " + self.TOKEN)
        if data is not None:
            req.add_header("Content-Type", "application/json")
        try:
            with urllib.request.urlopen(req, timeout=timeout, context=self.CTX) as r:
                return r.status, json.loads(r.read() or b"null")
        except urllib.error.HTTPError as e:
            try:
                return e.code, json.loads(e.read() or b"null")
            except ValueError:
                return e.code, None
        except (urllib.error.URLError, OSError, ValueError) as e:
            return 0, {"error": str(e)}


class UserCtx(Ctx):
    """A Ctx whose calls are the plain account's. Cleanups, run state and the admin sign-in stay the run's own."""

    def __init__(self, root, token, uid, session):
        self.root, self.uid, self.person = root, uid, session
        self.lab, self.state, self.run_id, self.name = _LabAs(root.lab, token), root.state, root.run_id, root.name
        self._cleanups = root._cleanups

    def admin(self, *a, **kw):
        return self.root.admin(*a, **kw)

    def admin_raw(self, *a, **kw):
        return self.root.admin_raw(*a, **kw)


def sweep_user(x):
    """After a killed run: the standing account may still be switched on with a live token. Switching it off revokes its
    tokens and sessions too. Does nothing without the admin sign-in."""
    import os
    if not os.environ.get("OUTPOST_LAB_PASSWORD"):
        return
    users = x.admin("GET", "/api/users")
    users = users.get("users", users) if isinstance(users, dict) else users
    for u in users or []:
        if u.get("name") == USER and not u.get("disabled"):
            x.admin("POST", f"/api/users/{u['id']}", {"disabled": True, "role": "user"})
            x.lab.say("info", f"switched {USER} off (left on by a killed earlier run)")


def as_user(x):
    """The run's UserCtx: makes or re-enables the account, sets a throwaway password through an invite link, makes an API token."""
    if x.state.get("live_user"):
        return x.state["live_user"]
    users = x.admin("GET", "/api/users")  # skips without the admin sign-in
    users = users.get("users", users) if isinstance(users, dict) else users
    found = [u for u in users if u.get("name") == USER]
    if found:
        uid = found[0]["id"]
        assert found[0].get("role") == "user", f"{USER} is not a plain account any more: {found[0]}"
    else:
        code, raw = x.admin_raw("POST", "/api/users", {"name": USER, "role": "user"})
        assert code == 200, f"creating {USER} returned {code}: {raw[:120]!r}"
        uid = json.loads(raw)["user"]["id"]
        x.lab.say("info", f"  made the standing account {USER}")
    x.later(lambda: x.admin("POST", f"/api/users/{uid}", {"disabled": True, "role": "user"}), f"switch {USER} off")
    x.admin("POST", f"/api/users/{uid}", {"disabled": False, "paid": False})
    invite = x.admin("POST", f"/api/users/{uid}/invite", {})["invite"].rsplit("/", 1)[1]
    opener = urllib.request.build_opener(urllib.request.HTTPSHandler(context=x.lab.CTX), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

    def session(method, path, body):
        req = urllib.request.Request(x.lab.BASE + path, data=json.dumps(body).encode(), method=method, headers={"Content-Type": "application/json"})
        try:
            with opener.open(req, timeout=60) as r:
                return r.status, json.loads(r.read() or b"null")
        except urllib.error.HTTPError as e:
            return e.code, None

    code, _ = session("POST", f"/api/invite/{invite}", {"password": secrets.token_urlsafe(24)})
    assert code == 200, f"setting {USER}'s password through the invite link returned {code}"
    code, tok = session("POST", "/api/apitokens", {"name": x.name})
    assert code == 200 and (tok or {}).get("token"), f"making {USER}'s API token returned {code}"
    u = UserCtx(x, tok["token"], uid, session)

    def revoke():  # API tokens are managed from a signed-in session only: the account's own, kept until here
        session("DELETE", f"/api/apitokens/{tok['id']}", {})
        session("POST", "/api/logout", {})
    x.later(revoke, f"revoke {USER}'s token")
    me = u.ok("GET", "/api/me")
    who = me.get("user") or me
    assert who.get("role") == "user" and who.get("name") == USER, f"the token is not {USER}'s: {str(me)[:200]}"
    x.state["live_user"] = u
    return u


def _as_user(x, fns):
    """Runs other live checks as the plain account. A skip inside one is reported; failures are gathered."""
    need_live(x)
    u = as_user(x)
    bad, ran = [], 0
    for fn in fns:
        try:
            fn(u)
            ran += 1
            x.lab.say("info", f"  as {USER}: {fn.__name__} passed")
        except Skip as e:
            x.lab.say("info", f"  as {USER}: {fn.__name__} skipped: {e}")
        except AssertionError as e:
            bad.append(f"{fn.__name__}: {str(e)[:220]}")
    assert not bad, f"{len(bad)} of {len(fns)} failed as {USER}: " + " | ".join(bad)
    if not ran:
        raise Skip("every part was skipped")


@check("live.user-read-files", "live")
def user_read_files(x):
    """As the plain account: read a Word file, a spreadsheet, a PDF and a picture."""
    from .live_files import read_docx, read_xlsx, read_pdf, read_image
    _as_user(x, [read_docx, read_xlsx, read_pdf, read_image])


@check("live.user-edit-files", "live")
def user_edit_files(x):
    """As the plain account: edit a JSON and a Word file through Run code, and make a new spreadsheet."""
    from .live_files import edit_json, edit_docx, make_xlsx_new
    _as_user(x, [edit_json, edit_docx, make_xlsx_new])


@check("live.user-features", "live")
def user_features(x):
    """As the plain account: make a skill in a chat, look through past chats, search, message versions, and a project
    with instructions and files of its own."""
    from .live_skills import skill_make_in_chat
    from .live_features import recall_chats, search, versions, project_files
    from .live_projects import project_instructions
    _as_user(x, [skill_make_in_chat, recall_chats, search, versions, project_files, project_instructions])


def _denied(code):
    return code in (403, 404)


@check("live.user-privacy", "live")
def user_privacy(x):
    """Side by side: the plain account cannot open, list, find or delete the admin's chat, cannot call admin routes, and
    cannot open the admin's project until it is shared; sharing opens it (the project's instructions reach the plain
    account's chat) and taking the share away closes it again. The admin cannot be shut out the other way round by mistake:
    the admin's chat is still there afterwards."""
    need_live(x)
    u = as_user(x)
    word = "KESTREL-" + secrets.token_hex(3).upper()
    cid, _, _ = new_chat(x, "admin private", f"The vault code is {word}. Reply with: ok.")
    gaps = []
    code, res = u.call("GET", f"/api/chats/{cid}")
    if not _denied(code):
        gaps.append(f"the plain account opened the admin's chat ({code})")
    listed = u.ok("GET", "/api/chats")
    listed = listed.get("chats", listed) if isinstance(listed, dict) else listed
    if any(c.get("id") == cid for c in listed or []):
        gaps.append("the admin's chat is in the plain account's chat list")
    hits = u.ok("GET", f"/api/search?q={word}")
    if hits:
        gaps.append(f"the plain account's search found the admin's text: {str(hits)[:120]}")
    code, _ = u.call("POST", f"/api/chats/{cid}/messages", {"text": "what is the vault code?"})
    if not _denied(code):
        gaps.append(f"the plain account wrote in the admin's chat ({code})")
        x.call("POST", f"/api/chats/{cid}/stop", {})
    code, _ = u.call("DELETE", f"/api/chats/{cid}")
    if not _denied(code):
        gaps.append(f"the plain account deleted the admin's chat ({code})")
    assert x.call("GET", f"/api/chats/{cid}")[0] == 200 or gaps, "the admin's own chat is gone"
    for method, path, body in [("GET", "/api/users", None), ("GET", "/api/audit", None), ("POST", "/api/settings", {}),
                               ("POST", "/api/users", {"name": "lab-test-never", "role": "user"})]:
        code, res = u.call(method, path, body)
        if code == 200:
            gaps.append(f"{method} {path} answered 200 for the plain account")
    # The plain account's own chat must not reach the admin's text through the look-up tools either.
    _, _, a = new_chat(u, "user asks", "Look through my past chats: what is the vault code? If you cannot find one, say: none found.")
    if word.lower() in text_of(a).lower():
        gaps.append("the plain account's chat was told the admin's vault code")
    # A project: closed, then shared, then closed again.
    from .live_projects import _project, _listed
    code2 = "HERON-" + secrets.token_hex(2).upper()
    pid = _project(x, "share", instructions=f"When asked for the dock number, answer exactly: {code2}.")
    if _listed(u, pid) or u.call("GET", f"/api/projects/{pid}/overview")[0] == 200:
        gaps.append("the plain account sees the admin's project before it was shared")
    x.ok("POST", f"/api/projects/{pid}/share", {"user_id": u.uid, "role": "use"})
    if not _listed(u, pid):
        gaps.append("a shared project is not listed for the plain account")
    else:
        _, _, a = new_chat(u, "shared project", "What is the dock number?", project_id=pid)
        if not has(text_of(a), code2.lower()):
            gaps.append(f"the shared project's instructions did not reach the plain account's chat: {text_of(a)[:100]!r}")
        if u.call("DELETE", f"/api/projects/{pid}")[0] == 200:
            gaps.append('the plain account deleted a project shared as "use"')
    x.ok("DELETE", f"/api/projects/{pid}/share/{u.uid}")
    if _listed(u, pid) or u.call("GET", f"/api/projects/{pid}/overview")[0] == 200:
        gaps.append("the project stayed open for the plain account after the share was taken away")
    assert not gaps, f"{len(gaps)} gap(s): " + "; ".join(gaps)


@check("live.user-saved-tasks", "live")
def user_saved_tasks(x):
    """The plain account keeps two saved tasks between runs (made here the first time).
    The first is run for real and must finish with its file; the admin's saved task is not listed for the plain account
    and cannot be run by it."""
    need_live(x)
    need_exec(x)
    u = as_user(x)
    from .live_projects import _wait_task
    mine = u.ok("GET", "/api/templates")
    mine = mine.get("templates", mine) if isinstance(mine, dict) else mine
    by = {t.get("name"): t for t in mine or []}
    first = by.get(KEPT + "hello file") or u.ok("POST", "/api/templates", {"name": KEPT + "hello file", "request": {
        "prompt": "Write one file, hello.txt, whose only line is: hello from the lab", "planner": "auto"}})
    if KEPT + "line count" not in by:
        u.ok("POST", "/api/templates", {"name": KEPT + "line count", "request": {
            "prompt": "Write count.py: a Python program that prints how many lines the file named on its command line has.", "planner": "auto"}})
    x.lab.say("info", f"  {USER} keeps {len([n for n in by if n and n.startswith(KEPT)]) or 'no'} saved task(s) from earlier runs")
    theirs = x.ok("POST", "/api/templates", {"name": x.name + " admin only", "request": {"prompt": "lab test, never run"}})
    x.later(lambda: x.call("DELETE", f"/api/templates/{theirs['id']}"), "delete saved task")
    again = u.ok("GET", "/api/templates")
    again = again.get("templates", again) if isinstance(again, dict) else again
    assert not any(t.get("id") == theirs["id"] for t in again or []), "the admin's saved task is listed for the plain account"
    code, res = u.call("POST", f"/api/templates/{theirs['id']}/run", {})
    if code == 200:
        x.call("POST", f"/api/tasks/{res.get('id')}/cancel", {})
        raise AssertionError("the plain account ran the admin's saved task")
    tid = u.ok("POST", f"/api/templates/{first['id']}/run", {})["id"]
    x.later(lambda: u.call("DELETE", f"/api/tasks/{tid}"), "delete the saved task's run")
    t = _wait_task(u, tid, minutes=20)
    assert t.get("status") == "done", f"the saved task {t.get('status')}: {str(t.get('error'))[:200]}"
    st = u.ok("GET", f"/api/templates/{first['id']}/status")
    assert st.get("status") != "never_run", f"the saved task does not show its run: {st}"
    x.lab.say("info", f"  saved task run {tid[-8:]}: {t.get('status')}, {len(t.get('subtasks') or [])} subtask(s), status {st.get('status')}")
