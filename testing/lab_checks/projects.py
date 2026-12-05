"""Write tier, projects and saved tasks (rows 11, 21, 31, 35, 43, 53, 59)."""
import io
import zipfile
from . import check, Skip


def _project(x, suffix=""):
    pid = x.ok("POST", "/api/projects", {"name": f"{x.name} project{suffix}", "instructions": "lab test project"})["id"]
    x.later(lambda: x.call("DELETE", f"/api/projects/{pid}"), "delete project " + pid)
    return pid


@check("project.files", "write")
def files(x):
    pid = _project(x)
    x.ok("POST", f"/api/projects/{pid}/file", {"path": "src/hello.txt", "content": "hello from the lab\n"})
    code, ctype, body = x.raw("GET", f"/api/projects/{pid}/file?path=src/hello.txt")
    assert code == 200 and b"hello from the lab" in body, f"{code}"
    code, ctype, body = x.raw("GET", f"/api/projects/{pid}/download")
    assert code == 200 and zipfile.ZipFile(io.BytesIO(body)).namelist(), "the download is not a zip with files"
    ov = x.ok("GET", f"/api/projects/{pid}/overview")
    assert ov, ov
    dup = x.ok("POST", f"/api/projects/{pid}/duplicate", {})
    did = dup.get("id")
    if did:
        x.later(lambda: x.call("DELETE", f"/api/projects/{did}"), "delete copy")


@check("project.artifacts", "write")
def artifacts(x):
    pid = _project(x)
    r = x.ok("GET", f"/api/projects/{pid}/artifacts")
    assert r is not None


@check("project.instructions", "write")
def instructions(x):
    pid = _project(x)
    x.ok("POST", f"/api/projects/{pid}", {"name": x.name + " renamed", "instructions": "Always say lab."})
    got = [p for p in x.ok("GET", "/api/projects") if p.get("id") == pid][0]
    assert got.get("instructions") == "Always say lab." and got["name"].endswith("renamed"), got


@check("project.conversation", "write")
def conversation(x):
    x.need_model()
    pid = _project(x)
    x.ok("POST", f"/api/projects/{pid}/file", {"path": "notes.txt", "content": "The lab password word is pelican.\n"})
    cid = x.ok("POST", "/api/chats", {"text": "What does notes.txt say?", "node": "auto", "project_id": pid})["id"]
    x.later(lambda: x.call("DELETE", f"/api/chats/{cid}"), "delete chat")
    x.wait("the project conversation's answer",
           lambda: (lambda c: c if not c.get("busy") and len(c.get("messages") or []) >= 2 else None)(x.ok("GET", f"/api/chats/{cid}")), 240)


@check("task.saved-and-chains", "write")
def saved_and_chains(x):
    def mk(name, **kw):
        t = x.ok("POST", "/api/templates", {"name": name, "request": {"prompt": "lab test, never run"}, **kw})
        x.later(lambda: x.call("DELETE", f"/api/templates/{t['id']}"), "delete saved task")
        return t
    a = mk(x.name + " A")
    b = mk(x.name + " B", then=a["id"], then_when="always")
    assert b.get("then") == a["id"]
    code, res = x.call("POST", f"/api/templates/{a['id']}", {"then": b["id"]})
    assert code == 400, f"a chain loop was accepted ({code}: {str(res)[:120]})"
    assert x.ok("GET", f"/api/templates/{a['id']}/status")["status"] == "never_run"
