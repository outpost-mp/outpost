"""Lab stage "chaos": failure drills on a REAL cluster, through the controller API plus optional outside commands.

This stage CHANGES the cluster: it restarts a node, unloads its model and (when the commands below are set) cuts a
node's network, power-cycles it and restarts or kills the controller, each in the middle of a chat answer. It runs
only when OUTPOST_LAB_STAGES contains "chaos"; lab_smoke.py refuses it on a scheduled run. Snapshot the controller
and the drill node first. It never restarts the controller while files are moving (model downloads, uploads, copies).

Each drill starts a long chat answer on the drill node, breaks something once the answer is on its way, and checks:
  - the answer ends within OUTPOST_LAB_CHAOS_END seconds (default 180) instead of hanging;
  - it ends either answered on another node (with a note that the first one dropped out) or with a plain error that
    says what happened (no "lost:" code in front, no Vision message for a chat without a picture);
  - half an answer is never kept as if it were whole;
  - the node comes back with its model by itself (OUTPOST_LAB_CHAOS_BACK seconds, default 900: a big model reloads
    slowly on a CPU), and a new chat pinned to it is answered;
  - afterwards no job is left running, the node list has no duplicates, and no chat or project went missing.

Drills (OUTPOST_LAB_CHAOS_DRILLS, comma-separated, default all; a drill whose command is not set is skipped):
  restart      the node is restarted from the controller (the Nodes page's Restart)
  unload       the node's model is unloaded mid-answer, then loaded again with its last load settings
  netdrop      OUTPOST_LAB_CHAOS_NET_DOWN cuts the node's network for OUTPOST_LAB_CHAOS_NET_SECS seconds (default 60),
               then OUTPOST_LAB_CHAOS_NET_UP brings it back (always run, even when a check failed)
  reset        OUTPOST_LAB_CHAOS_RESET_NODE power-cycles the node (a hard reset, like a power cut)
  ctl-restart  OUTPOST_LAB_CHAOS_CTL_RESTART restarts the controller service (a clean stop and start)
  ctl-kill     OUTPOST_LAB_CHAOS_CTL_KILL kills the controller process outright (its service manager starts it again)
The commands run in a shell on the machine running this stage, for example over ssh or a hypervisor's API; they are
yours to write for your network (examples in testing/README.md, "Failure drills"). Secrets they need belong in the
environment, never in the command text you commit. A command that leaves something running in the background must send
its output elsewhere (>/dev/null 2>&1), or the stage waits its full 120 s for the pipe to close and counts it as failed.

Environment:
  OUTPOST_LAB_CHAOS_NODE   name of the node to break (required; the Gitea workflow's load_node input fills it, so the
                           restart and unload drills run from "Run workflow" with stages "chaos"); it must have a model loaded
  OUTPOST_LAB_CHAOS_DELAY  seconds after the answer starts before breaking things (default 2: small models finish fast)
  OUTPOST_LAB_CHAOS_PROMPT the long question to ask (default: a 1500-word essay)
"""
import os
import subprocess
import time

POLL = float(os.environ.get("OUTPOST_LAB_POLL", "3"))
PROMPT = os.environ.get("OUTPOST_LAB_CHAOS_PROMPT", "").strip() or \
    "Write a detailed essay of about 1500 words on how suspension bridges carry their load, with headings."
ALL = ["restart", "unload", "netdrop", "reset", "ctl-restart", "ctl-kill"]
COMMANDS = {"netdrop": "OUTPOST_LAB_CHAOS_NET_DOWN", "reset": "OUTPOST_LAB_CHAOS_RESET_NODE",
            "ctl-restart": "OUTPOST_LAB_CHAOS_CTL_RESTART", "ctl-kill": "OUTPOST_LAB_CHAOS_CTL_KILL"}


def _int(name, default):
    try:
        return int(os.environ.get(name, "") or default)
    except ValueError:
        return default


END, BACK, DELAY, NET_SECS = _int("OUTPOST_LAB_CHAOS_END", 180), _int("OUTPOST_LAB_CHAOS_BACK", 900), \
    _int("OUTPOST_LAB_CHAOS_DELAY", 2), _int("OUTPOST_LAB_CHAOS_NET_SECS", 60)


def _state(lab):
    code, st = lab.call("GET", "/api/state", timeout=15)
    return st if code == 200 and isinstance(st, dict) else None


def _node(st, name):
    for n in (st or {}).get("nodes") or []:
        if (n.get("name") or "").lower() == name.lower():
            return n
    return None


def _ready(st, name, model):
    n = _node(st, name)
    hb = (n or {}).get("heartbeat") or {}
    return bool(n and n.get("online") and hb.get("inference_ready") and (hb.get("loaded_model") or "") == model)


def _wait(what, fn, secs):
    """Polls fn until it returns something true; returns (value, seconds) or (None, secs) on timeout."""
    start = time.time()
    while time.time() - start < secs:
        try:
            v = fn()
        except Exception:  # the controller may be restarting
            v = None
        if v:
            return v, time.time() - start
        time.sleep(POLL)
    return None, secs


def _run(lab, var):
    cmd = os.environ.get(var, "").strip()
    lab.say("info", f"running {var}")
    try:
        r = subprocess.run(cmd, shell=True, capture_output=True, text=True, timeout=120)
    except subprocess.TimeoutExpired:
        lab.fail(f"{var} took more than 120 s")
        return False
    if r.returncode != 0:
        # Its output may hold an address or a token: show only the exit code and the last line of errors, cut short.
        tail = (r.stderr.strip().splitlines() or [""])[-1][:160]
        lab.fail(f"{var} exited with {r.returncode}: {tail}")
        return False
    return True


def _counts(lab):
    """How many chats and projects exist (all users' that the token sees), to tell lost data from a slow page."""
    c1, chats = lab.call("GET", "/api/chats?project=all", timeout=30)
    c2, projects = lab.call("GET", "/api/projects", timeout=30)
    n_chats = len(chats) if c1 == 200 and isinstance(chats, list) else None
    if c2 == 200 and isinstance(projects, dict):
        projects = projects.get("projects")
    n_proj = len(projects) if c2 == 200 and isinstance(projects, list) else None
    return n_chats, n_proj


def _start_chat(lab, node_id, made):
    code, res = lab.call("POST", "/api/chats", {"text": PROMPT, "node": node_id}, timeout=120)
    if code != 200 or not isinstance(res, dict) or not res.get("id"):
        lab.fail(f"starting the drill chat returned {code}: {str(res)[:200]}")
        return None
    cid = res["id"]
    made.append(cid)
    lab.call("POST", f"/api/chats/{cid}/meta", {"title": "lab-chaos drill"})
    busy, _ = _wait("the answer to start", lambda: (lab.call("GET", f"/api/chats/{cid}")[1] or {}).get("busy"), 120)
    if not busy:
        lab.fail("the drill chat never started answering")
        return None
    time.sleep(DELAY)
    ch = lab.call("GET", f"/api/chats/{cid}")[1] or {}
    if not ch.get("busy"):
        # Breaking things now would test nothing and still pass (the first controller restart drill did, 2026-12-22).
        lab.fail(f"the answer ended within {DELAY} s, so nothing was broken: set a longer OUTPOST_LAB_CHAOS_PROMPT or a shorter OUTPOST_LAB_CHAOS_DELAY")
        return None
    return cid


def _check_end(lab, drill, cid):
    def ended():
        code, ch = lab.call("GET", f"/api/chats/{cid}")
        ms = (ch or {}).get("messages") or [] if code == 200 else []
        return code == 200 and not ch.get("busy") and len(ms) >= 2 and ms[-1].get("role") == "assistant" and ms[-1]
    a, secs = _wait("the answer to end", ended, END)
    if not a:
        lab.fail(f"{drill}: the chat was still answering {END} s after the break (it hangs)")
        lab.call("POST", f"/api/chats/{cid}/stop", {})
        return
    err, text, note = a.get("error") or "", a.get("text") or "", a.get("note") or ""
    if err:
        lab.say("info", f"{drill}: the answer ended after {int(secs)} s with: {err[:200]}")
        if text.strip():
            lab.fail(f"{drill}: the failed answer kept {len(text)} characters of half an answer")
        if err.startswith(("lost:", "inference_unavailable:", "inference_failed:")):
            lab.fail(f"{drill}: the error starts with an internal code: {err[:80]}")
        if "Vision" in err:
            lab.fail(f"{drill}: the error blames a missing Vision model for a chat without a picture")
        if "answered again" in note:
            lab.fail(f"{drill}: the note says it was answered on another node, but it failed")
    elif not text.strip():
        # Seen on the lab (2026-12-22): a blank answer saved as a good one. Say what else the message holds.
        lab.fail(f"{drill}: the answer is empty but was saved without an error (note: {note[:160]!r}, "
                 f"thinking: {len(a.get('think') or '')} characters, offer: {(a.get('offer') or {}).get('key') or 'none'})")
    elif "dropped out" in note or "answered again once it was back" in note:
        lab.say("ok", f"{drill}: answered again on {a.get('node')} after {int(secs)} s ({len(text)} characters), note: {note[:160]}")
    else:
        # It finished without the break touching it, or on the same node after a quick return: both fine.
        lab.say("ok", f"{drill}: the answer finished ({len(text)} characters) after {int(secs)} s" + (f", note: {note[:160]}" if note else ", no note"))
        if drill in ("restart", "unload", "reset") and not a.get("cut"):
            lab.say("info", f"{drill}: it ends: ...{text[-120:]!r}")


def _check_back(lab, drill, name, node_id, model, made):
    _, secs = _wait("ready", lambda: _ready(_state(lab), name, model) and not _node(_state(lab), name).get("restarting"), BACK)
    if not _ready(_state(lab), name, model):
        lab.fail(f"{drill}: {name} was not online and ready with {model} within {BACK} s")
        return False
    lab.say("ok", f"{drill}: {name} ready again with {model} after {int(secs)} s")
    t = time.time()
    code, res = lab.call("POST", "/api/chats", {"text": "Reply with the single word: ready", "node": node_id}, timeout=120)
    if code != 200 or not isinstance(res, dict):
        lab.fail(f"{drill}: the next chat could not start ({code}: {str(res)[:160]})")
        return True
    made.append(res["id"])

    def answered():
        ch = lab.call("GET", f"/api/chats/{res['id']}")[1] or {}
        ms = ch.get("messages") or []
        return not ch.get("busy") and len(ms) >= 2 and ms[-1]
    a, _ = _wait("the next answer", answered, 300)
    if not a or a.get("error"):
        lab.fail(f"{drill}: the next chat on {name} failed: {(a or {}).get('error') or 'no answer in 300 s'}")
    else:
        lab.say("ok", f"{drill}: the next chat on {name} answered in {int(time.time() - t)} s")
    return True


def _reload(lab, name, node_id, prefs):
    body = {k: prefs.get(k) for k in ("name", "ctx", "gpu_layers", "threads", "cache_type",
                                      "flash_attn", "draft", "parallel", "cpu_moe") if prefs.get(k)}
    code, res = lab.call("POST", f"/api/nodes/{node_id}/load", body)
    if code != 200:
        lab.fail(f"{name}: could not load {prefs.get('name')} again ({code}: {res})")


def _transfers_clear(lab):
    """No model download, upload or copy is moving, so a controller restart cuts nothing off (Mark's standing rule)."""
    import lab_update
    if lab_update._wait_transfers(lab, _int("OUTPOST_LAB_TRANSFER_WAIT", 1800)):
        return True
    lab.fail("files were still moving after the wait, so the controller was not restarted")
    return False


def run(lab, st):
    name = (os.environ.get("OUTPOST_LAB_CHAOS_NODE", "") or os.environ.get("OUTPOST_LAB_LOAD_NODE", "")).strip()
    if not name:
        lab.fail("stage chaos needs OUTPOST_LAB_CHAOS_NODE (the node to break)")
        return
    want = [d.strip() for d in (os.environ.get("OUTPOST_LAB_CHAOS_DRILLS", "") or ",".join(ALL)).split(",") if d.strip()]
    unknown = [d for d in want if d not in ALL]
    if unknown:
        lab.fail(f"unknown OUTPOST_LAB_CHAOS_DRILLS: {', '.join(unknown)} (known: {', '.join(ALL)})")
        return
    st = _state(lab) or st  # fresh: earlier stages may have run for an hour
    n = _node(st, name)
    if not n or not n.get("online"):
        lab.fail(f"chaos: node {name} is not online")
        return
    node_id = n["id"]
    model = ((n.get("heartbeat") or {}).get("loaded_model")) or ""
    prefs = n.get("load_prefs") or {}
    if not model:
        lab.fail(f"chaos: {name} has no model loaded; load one first")
        return
    node_count = len(st.get("nodes") or [])
    before = _counts(lab)
    lab.say("info", f"chaos: breaking {name} ({model}); {before[0]} chats and {before[1]} projects before")
    made = []
    try:
        for drill in want:
            var = COMMANDS.get(drill)
            if var and not os.environ.get(var, "").strip():
                lab.say("skip", f"{drill}: {var} is not set")
                continue
            if drill == "netdrop" and not os.environ.get("OUTPOST_LAB_CHAOS_NET_UP", "").strip():
                lab.say("skip", "netdrop: OUTPOST_LAB_CHAOS_NET_UP is not set (it would leave the node cut off)")
                continue
            if drill.startswith("ctl-") and not _transfers_clear(lab):
                continue
            if not _ready(_state(lab), name, model):
                lab.fail(f"{drill}: {name} was not ready before the drill; stopping here")
                break
            if drill == "unload" and not prefs.get("name"):  # asked before anything is unloaded
                lab.say("skip", f"unload: {name} has no saved load settings, so {model} could not be loaded again")
                continue
            lab.say("info", f"drill: {drill}")
            cid = _start_chat(lab, node_id, made)
            if not cid:
                continue
            if drill == "restart":
                code, res = lab.call("POST", f"/api/nodes/{node_id}/restart", {})
                if code != 200:
                    lab.fail(f"restart: the controller refused ({code}: {res})")
            elif drill == "unload":
                code, res = lab.call("POST", f"/api/nodes/{node_id}/unload", {})
                if code != 200:
                    lab.fail(f"unload: the controller refused ({code}: {res})")
            elif drill == "netdrop":
                try:
                    if _run(lab, "OUTPOST_LAB_CHAOS_NET_DOWN"):
                        time.sleep(NET_SECS)
                finally:
                    _run(lab, "OUTPOST_LAB_CHAOS_NET_UP")
            else:
                _run(lab, var)
            if drill.startswith("ctl-"):
                # The controller held the cut-off answer: after it starts again the chat must say so.
                _wait("the controller to answer", lambda: _state(lab), 300)
            if drill in ("restart", "reset", "netdrop"):
                # The answer can end before the node is gone (a restart stops its jobs first): see it go, or a
                # quick "ready" below would be the old process.
                # A hard reset can come back within the heartbeat timeout, before the controller ever shows it offline.
                gone, _ = _wait("the node to go away", lambda: (lambda n: n is None or not n.get("online") or n.get("restarting"))(_node(_state(lab), name)), 30)
                if not gone:
                    lab.say("info", f"{drill}: {name} was not seen offline or restarting (it may have come back within 30 s)")
            _check_end(lab, drill, cid)
            if drill == "unload":
                _reload(lab, name, node_id, prefs)
            if not _check_back(lab, drill, name, node_id, model, made):
                break
    finally:
        for cid in made:
            lab.call("DELETE", f"/api/chats/{cid}")
    left, _ = _wait("no job left running", lambda: not [j for j in (_state(lab) or {}).get("jobs") or []
                                                        if (j.get("node_name") or "").lower() == name.lower() and j.get("status") in ("running", "dispatched")], 120)
    if left:
        lab.say("ok", f"chaos: no job left running on {name}")
    else:
        lab.fail(f"chaos: jobs still running on {name} two minutes after the last drill")
    st2 = _state(lab) or {}
    if len(st2.get("nodes") or []) != node_count:
        lab.fail(f"chaos: the controller listed {node_count} nodes before and {len(st2.get('nodes') or [])} after (a duplicate?)")
    after = _counts(lab)
    for label, b, a in (("chats", before[0], after[0]), ("projects", before[1], after[1])):
        if b is not None and a is not None and a < b:
            lab.fail(f"chaos: {b - a} {label} missing after the drills ({b} before, {a} after)")
    lab.say("ok", f"chaos: {after[0]} chats and {after[1]} projects after the drills")
