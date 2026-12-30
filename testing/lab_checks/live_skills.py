"""Live tier, skills: the skill API end to end, a chat that makes a skill and then changes it, and chats that use one."""
import io
import zipfile
from . import check, Skip
from .live_util import new_chat, send, need_live, expect, text_of, trail, has, skill_md, skill_zip, set_setting


def _skills(x):
    return x.ok("GET", "/api/skills").get("skills") or []


def _need_skills(x):
    if not x.ok("GET", "/api/skills").get("on", True):
        set_setting(x, "chat_skills", True)


def _make(x, name, desc, body):
    s = x.ok("POST", "/api/skills", {"files": {"SKILL.md": skill_md(name, desc, body)}}, want=201)["skill"]
    x.later(lambda: x.call("DELETE", f"/api/skills/{s['id']}"), "delete skill " + name)
    return s


def _forget_new(x, before):
    """Registers the delete of each skill that appeared since `before` (ids), whatever the model named it. Call it right
    after the chat answered, so a skill the owner makes by hand later in the run is never touched."""
    for s in _skills(x):
        if s.get("id") not in before and s.get("mine") and not s.get("builtin"):
            before.add(s["id"])
            x.later(lambda sid=s["id"]: x.call("DELETE", f"/api/skills/{sid}"), "delete skill made in chat " + s.get("name", ""))


@check("live.skill-api", "live")
def skill_api(x):
    """Make, edit, restore, rename, duplicate, download, upload (new and as a new version), turn off and delete. No model."""
    _need_skills(x)
    name = f"{x.name}-api"
    s = _make(x, name, "Lab test skill. Use when the lab asks for it.", "Say LAB-ONE.")
    sid = s["id"]
    x.ok("POST", f"/api/skills/{sid}", {"files": {"SKILL.md": skill_md(name, "Lab test skill, second version.", "Say LAB-TWO.")}})
    got = x.ok("GET", f"/api/skills/{sid}")
    assert "LAB-TWO" in got["files"]["SKILL.md"] and len(got["skill"].get("versions") or []) >= 2, f"no version 2: {got['skill']}"
    x.ok("POST", f"/api/skills/{sid}", {"restore": 1})
    assert "LAB-ONE" in x.ok("GET", f"/api/skills/{sid}")["files"]["SKILL.md"], "restore did not bring version 1 back"
    dup = x.ok("POST", f"/api/skills/{sid}/duplicate", {}, want=201)["skill"]
    x.later(lambda: x.call("DELETE", f"/api/skills/{dup['id']}"), "delete duplicate")
    assert dup["id"] != sid
    code, ctype, body = x.raw("GET", f"/api/skills/{sid}/download")
    assert code == 200 and any(n.endswith("SKILL.md") for n in zipfile.ZipFile(io.BytesIO(body)).namelist()), f"download {code}"
    up_name = f"{x.name}-upload"
    code, _, raw = x.raw("POST", "/api/skills/upload", data=skill_zip(up_name, skill_md(up_name, "Uploaded lab skill.", "Say LAB-UP.")), ctype="application/zip")
    assert code == 201, f"upload returned {code}: {raw[:200]!r}"
    up = [k for k in _skills(x) if k.get("name") == up_name]
    assert up, "the uploaded skill is not listed"
    x.later(lambda: x.call("DELETE", f"/api/skills/{up[0]['id']}"), "delete uploaded skill")
    code, _, raw = x.raw("POST", f"/api/skills/upload?replace={sid}", data=skill_zip(name, skill_md(name, "Lab test skill, uploaded version.", "Say LAB-THREE.")),
                         ctype="application/zip")
    assert code == 201, f"upload as a new version returned {code}: {raw[:200]!r}"
    assert "LAB-THREE" in x.ok("GET", f"/api/skills/{sid}")["files"]["SKILL.md"]
    x.ok("POST", f"/api/skills/{sid}/enabled", {"on": False})
    assert not [k for k in _skills(x) if k["id"] == sid][0].get("enabled"), "turning the skill off did not stick"
    x.ok("POST", f"/api/skills/{sid}/enabled", {"on": True})
    code, _ = x.call("POST", "/api/skills", {"files": {"SKILL.md": "no front matter"}})
    assert code == 400, f"a SKILL.md without front matter was accepted ({code})"


@check("live.skill-make-in-chat", "live")
def skill_make_in_chat(x):
    """A chat asked to make a skill offers it on a save card; the check clicks Save; then asks for a change (version 2)."""
    need_live(x)
    _need_skills(x)
    set_setting(x, "chat_cluster_tools", True)
    before = {s["id"] for s in _skills(x)}
    seen = set(before)
    name = f"{x.name}-relnotes"
    cid, _, a = new_chat(x, "make skill",
                         f"Make me a skill named {name} for writing release notes: group the changes under the headings Added, Fixed "
                         "and Changed, one line per change, newest first. Save it as a skill.", approve=("save_skill",))
    _forget_new(x, seen)
    new = [s for s in _skills(x) if s["id"] not in before]
    assert new, f"no skill was saved (answer: {text_of(a)[:200]!r}; trail: {trail(a)[:200]})"
    s = next((k for k in new if k["name"] == name), new[0])
    if s["name"] != name:
        x.lab.say("warn", f"  the model named the skill {s['name']} instead of {name}")
    md = x.ok("GET", f"/api/skills/{s['id']}")["files"]["SKILL.md"]
    assert has(md, "added", "fixed"), f"the saved SKILL.md does not describe the headings: {md[:300]!r}"
    x.state["live_skill"] = (s["id"], s["name"], cid)

    # change it in the same chat
    _, a2 = send(x, cid, f"Change the skill {s['name']}: add a rule that every release note ends with the line \"Thanks to all contributors.\" "
                 "Save the new version.", approve=("save_skill",))
    _forget_new(x, seen)
    got = x.ok("GET", f"/api/skills/{s['id']}")
    vers = got["skill"].get("versions") or []
    if len(vers) < 2:
        newer = [k for k in _skills(x) if k["id"] not in before and k["id"] != s["id"]]
        raise AssertionError(f"the skill has {len(vers)} version(s) after the change"
                             + (f"; the model saved a new skill {newer[0]['name']} instead" if newer else "") + f" (trail: {trail(a2)[:200]})")
    assert has(got["files"]["SKILL.md"], "contributors"), "version 2 lacks the new rule"


@check("live.skill-use-picked", "live")
def skill_use_picked(x):
    """A skill picked for a message (the ＋ menu or /name) works with any model: its rule shows in the answer."""
    need_live(x)
    _need_skills(x)
    s = _make(x, f"{x.name}-signoff", "Sign-off rule for lab tests.", "End every answer with the exact word ZEPHYRA on its own last line.")
    _, _, a = new_chat(x, "skill picked", "Name three primary colours.", skill=s["id"])
    assert has(text_of(a)[-200:], "zephyra"), f"the answer does not end with the skill's word: {text_of(a)[-200:]!r}"


@check("live.skill-use-auto", "live")
def skill_use_auto(x):
    """Without picking it, a request that matches a skill's description makes the model load it (use_skill) and follow it."""
    need_live(x)
    _need_skills(x)
    set_setting(x, "chat_cluster_tools", True)
    s = _make(x, f"{x.name}-haiku", "Writes haiku about servers. Use when someone asks for a poem or haiku about servers or computers.",
              "Write exactly one haiku (three lines). Put the word KESTREL-PROOF on a fourth line after it.")
    _, _, a = new_chat(x, "skill auto", "Write me a haiku about a server room.")
    used = has(trail(a), s["name"])
    if not used:
        raise AssertionError(f"the model did not load the matching skill (trail: {trail(a)[:200]}; model {a.get('model')})")
    expect(a, "kestrel-proof")


@check("live.chat-to-3d", "live")
def chat_to_3d(x):
    """The built-in 3d-modeling skill lets a chat start a 3D model (make_3d_model, after a yes card)."""
    need_live(x)
    _need_skills(x)
    set_setting(x, "chat_cluster_tools", True)
    if not any(k.get("builtin") and "3d" in k.get("name", "") for k in _skills(x)):
        raise Skip("no built-in 3D skill on this controller")
    cad = x.ok("GET", "/api/cad")
    if not cad.get("render_nodes"):
        raise Skip("no node can render 3D models (OpenSCAD): " + (cad.get("note") or "")[:120])
    before = {r["id"] for r in cad.get("models") or []}
    # Every size is given: without the base's depth the lab's model asked for it, which is a fair question and no fault.
    _, _, a = new_chat(x, "chat to 3d", "Make a 3D model of a simple phone stand. All sizes: a base plate 80 mm wide, 70 mm deep and 5 mm "
                       "thick; a back plate 80 mm wide, 70 mm tall and 5 mm thick, standing on the rear edge of the base and leaning back "
                       "15 degrees; a lip 80 mm wide, 10 mm tall and 5 mm thick along the front edge of the base. One solid part, no holes, "
                       "no rounded edges. Use the 3D modelling skill.",
                       approve=("make_3d_model",))
    for r in x.ok("GET", "/api/cad").get("models") or []:  # right after the answer: only the model this chat started
        if r.get("id") not in before:
            x.later(lambda rid=r["id"]: x.call("DELETE", f"/api/cad/{rid}"), "delete 3D model made from chat")
    assert "3d model" in trail(a).lower(), f"the chat did not start a 3D model (trail: {trail(a)[:200]}; answer: {text_of(a)[:200]!r})"
