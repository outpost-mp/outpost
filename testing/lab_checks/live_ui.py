"""Live tier, the web UI itself: every button of a throwaway chat, project and skill, clicked in a real browser with its
writes going through (testing/lab_uipass.py with UIPASS_OWN). Anything else on the controller stays write-blocked."""
import json
import os
import subprocess
import sys
import tempfile
import time
from . import check, Skip
from .live_util import need_live, new_chat, send, skill_md

LIMIT = 50 * 60  # seconds for the whole click-through


@check("live.ui-buttons", "live")
def ui_buttons(x):
    """Edit, regenerate, branch, rename, react, save, duplicate, turn off, delete: whatever those pages offer. Fails on a
    script error or a 5xx; refused writes (4xx) are printed, since an empty form is refused on purpose."""
    py = os.environ.get("OUTPOST_UIPASS_PYTHON")
    if not py:
        raise Skip("needs Playwright: run testing/lab_uipass_setup.sh first (the lab workflow does for the row lab-live-ui-buttons)")
    need_live(x)
    cid, _, _ = new_chat(x, "ui", "Reply with the single word: ok")
    send(x, cid, "Reply with the single word: yes")
    pid = x.ok("POST", "/api/projects", {"name": f"{x.name} ui", "instructions": "lab test project"})["id"]
    x.later(lambda: x.call("DELETE", f"/api/projects/{pid}"), "delete project ui")
    x.ok("POST", f"/api/projects/{pid}/file", {"path": "notes.txt", "content": "hello from the lab\n"})
    s = x.ok("POST", "/api/skills", {"files": {"SKILL.md": skill_md(f"{x.name}-ui", "Lab test skill.", "Say LAB.")}}, want=201)["skill"]
    x.later(lambda: x.call("DELETE", f"/api/skills/{s['id']}"), "delete skill ui")
    own = {"pages": [f"chat/{cid}", f"projects/{pid}", f"skills/{s['id']}"], "ids": [cid, pid, s["id"]]}
    out = tempfile.mkdtemp(prefix="uipass-own-")
    script = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "lab_uipass.py")
    env = {**os.environ, "OUTPOST_LAB_URL": x.lab.BASE, "OUTPOST_LAB_TOKEN": x.lab.TOKEN, "UIPASS_OWN": json.dumps(own), "UIPASS_QUIET": "1"}
    try:
        r = subprocess.run([py, "-I", script, out], env=env, timeout=LIMIT)
    except BaseException:
        time.sleep(65)  # the workers send nothing more once the run is gone; let a request already on its way finish
        raise
    finally:
        made = os.path.join(out, "made.jsonl")
        if os.path.exists(made):
            with open(made) as fh:
                for kind, i in map(json.loads, fh):
                    x.later(lambda k=kind, i=i: x.call("DELETE", f"/api/{k}/{i}"), f"delete copy in {kind}")
    assert r.returncode == 0, f"the click-through stopped with exit code {r.returncode}"
    with open(os.path.join(out, "report.txt")) as fh:
        print(fh.read())
    with open(os.path.join(out, "report.json")) as fh:
        rep = json.load(fh)
    rows = rep["rows"] + rep["loads"]
    sent = [w for row in rows for w in row.get("writes", [])]
    broken = [e for row in rows for e in row.get("errors", [])] + [b for row in rows for b in row.get("bad", []) if b.startswith("5") or "got no answer" in b or "did not say" in b]
    broken += [row["result"] for row in rows if str(row.get("result", "")).startswith("crawl error")]
    print(f"ui-buttons: {len(sent)} writes sent to the throwaway items, {sum(1 for w in sent if w >= '4')} refused", file=sys.stdout)
    for page in own["pages"]:
        assert any(page.split("/")[1] in w for w in sent), f"no click on {page.split('/')[0]} reached the controller: that page was not tested"
    assert not broken, f"{len(broken)} problems, first: " + " | ".join(broken[:5])
