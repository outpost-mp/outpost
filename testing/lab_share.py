"""Lab stage "share": a model downloaded into a network model folder and run from it, through the controller API.

This stage CHANGES the cluster: it downloads a small model into the network folder that has **Download here**
ticked (Settings, Models, Model folders on the network), loads it on one node, sends one chat, and then
unloads it, deletes it again and loads the node's own model back. It runs only when OUTPOST_LAB_STAGES contains
"share"; lab_smoke.py refuses it on a scheduled run.

Before it starts, the share must already be mounted on the controller and listed in that settings card
(for example with `sudo outpost share mount nfs SERVER:/PATH --name NAME`), and the controller must be
able to write to it. The test does not mount anything.

Environment:
  OUTPOST_LAB_SHARE_NODE   node to load the model on (default: OUTPOST_LAB_LOAD_NODE, else an online node with
                           nothing loaded, else the first online node)
  OUTPOST_LAB_SHARE_FOLDER name of the network folder to use (default: the one with Download here ticked; if none is
                           ticked but exactly one folder is reachable, the test ticks it and unticks it afterwards)
  OUTPOST_LAB_SHARE_REPO   Hugging Face repo of the test model (default Qwen/Qwen2.5-Coder-0.5B-Instruct-GGUF, about 0.5 GB;
                           a model without a thinking phase, so a short answer is a real answer)
  OUTPOST_LAB_SHARE_FILE   .gguf file in that repo (default qwen2.5-coder-0.5b-instruct-q4_k_m.gguf)
  OUTPOST_LAB_SHARE_TIMEOUT seconds the download and the load may each take (default 1800)

Steps:
  1. the folder is reachable and the controller may write to it
  2. the test model (named lab-share-test) is downloaded with "Store on the controller": the library record
     points into the folder (share, share_dir) and turns ready
  3. a rescan of the folder does not offer the downloaded model again as a found model
  4. the model loads on the node (the node fetches it from the controller, which reads the share) and answers
  5. clean-up, also after a failed step: unload, delete the model (Outpost deletes only folders it downloaded),
     untick Download here if the test ticked it, and load the node's own model back
"""
import os
import time

import lab_pool

NAME = "lab-share-test"
POLL = float(os.environ.get("OUTPOST_LAB_POLL", "5"))


def _shares(lab):
    code, res = lab.call("GET", "/api/model-shares")
    return (res or {}).get("shares") or [] if code == 200 else None


def _model(lab):
    code, lib = lab.call("GET", "/api/models")
    return next((m for m in ((lib or {}).get("models") or []) if m.get("name") == NAME), None)


def _pick_node(lab, st):
    want = (os.environ.get("OUTPOST_LAB_SHARE_NODE") or os.environ.get("OUTPOST_LAB_LOAD_NODE") or "").strip()
    online = [n for n in st.get("nodes") or [] if n.get("online") and not n.get("running_jobs")
              and not n.get("lending_to") and not n.get("pool_names")]
    if want:
        n = lab_pool._find(st, want)
        if not n or n not in online:
            lab.fail(f"node {want}: not found, offline, busy or pooled")
            return None
        return n
    idle = [n for n in online if not lab_pool._loaded(n)]
    if idle or online:
        return (idle or online)[0]
    lab.fail("no idle online node to load the test model on")
    return None


def _pick_folder(lab):
    shares = _shares(lab)
    if shares is None:
        lab.fail("GET /api/model-shares failed")
        return None, False
    want = os.environ.get("OUTPOST_LAB_SHARE_FOLDER", "").strip()
    if want:
        sh = next((s for s in shares if s.get("name") == want), None)
        if not sh:
            lab.fail(f"no network folder named {want}")
            return None, False
    else:
        sh = next((s for s in shares if s.get("downloads")), None)
        if not sh:
            ok = [s for s in shares if s.get("state") == "ok"]
            if len(ok) != 1:
                lab.fail("no network folder has Download here ticked; tick one or set OUTPOST_LAB_SHARE_FOLDER")
                return None, False
            sh = ok[0]
    if sh.get("state") != "ok":
        lab.fail(f"folder {sh.get('name')}: {sh.get('state')} ({sh.get('error') or 'no detail'}); is the share mounted?")
        return None, False
    ticked = False
    if not sh.get("downloads"):
        # The controller tries a write when Download here is ticked, so this is also the write check.
        code, res = lab.call("POST", f"/api/model-shares/{sh['id']}", {"downloads": True})
        if code != 200:
            lab.fail(f"folder {sh['name']}: Download here refused ({code}): {(res or {}).get('error', res)}")
            return None, False
        ticked = True
        lab.say("ok", f"folder {sh['name']}: Download here ticked for the test (the controller can write to it)")
    lab.say("ok", f"folder {sh['name']} at {sh['path']} is reachable ({sh.get('models', 0)} models, "
                  f"{(sh.get('free') or 0) / 1e9:.0f} GB free)")
    return sh, ticked


def _download(lab, sh, timeout):
    old = _model(lab)
    if old:
        if old.get("share") != sh["id"]:
            lab.fail(f"a model named {NAME} is already in the library and not in this folder; remove it first")
            return False
        lab.call("DELETE", f"/api/models/{NAME}")
        time.sleep(5)
    repo = os.environ.get("OUTPOST_LAB_SHARE_REPO", "Qwen/Qwen2.5-Coder-0.5B-Instruct-GGUF").strip()
    f = os.environ.get("OUTPOST_LAB_SHARE_FILE", "qwen2.5-coder-0.5b-instruct-q4_k_m.gguf").strip()
    code, res = lab.call("POST", "/api/models", {"repo": repo, "files": [f], "name": NAME, "storage": "controller"})
    if code != 200:
        lab.fail(f"download request returned {code}: {(res or {}).get('error', res)}")
        return False
    if (res or {}).get("share") != sh["id"] or (res or {}).get("share_dir") != NAME:
        lab.fail(f"the new model is not placed in the folder (share={res.get('share')!r}, share_dir={res.get('share_dir')!r})")
        return False
    lab.say("ok", f"download of {repo}/{f} started into {sh['path']}/{NAME}")
    start = time.time()
    while time.time() - start < timeout:
        m = _model(lab) or {}
        if m.get("status") == "ready":
            mb = (m.get("bytes_total") or m.get("bytes") or 0) / 1e6
            lab.say("ok", f"downloaded into the folder in {int(time.time() - start)} s ({mb:.0f} MB)")
            return True
        if m.get("status") == "failed":
            lab.fail(f"download failed: {m.get('error') or 'no detail'}")
            return False
        time.sleep(POLL)
    lab.fail(f"download not ready within {timeout} s")
    return False


def _not_found_again(lab, sh):
    code, res = lab.call("POST", "/api/model-shares/rescan", {}, timeout=60)
    if code != 200:
        lab.fail(f"rescan returned {code}")
        return
    code, lib = lab.call("GET", "/api/models")
    items = ((lib or {}).get("found") or []) if code == 200 else []
    again = [x for x in items if x.get("share") == sh["id"] and (x.get("dir") or "").split("/")[0] == NAME]
    if again:
        lab.fail(f"the downloaded model is offered again as found in the folder: {again[0].get('name')}")
    elif code == 200:
        lab.say("ok", "rescan: the downloaded model is not offered again as a found model")
    else:
        lab.say("warn", f"could not read the library ({code}); skipped that check")


def _load_and_chat(lab, node, timeout):
    code, res = lab.call("POST", f"/api/nodes/{node['id']}/load", {"name": NAME})
    if code != 200:
        lab.fail(f"{node['name']}: load returned {code}: {(res or {}).get('error', res)}")
        return False

    def ready(st):
        n = lab_pool._find(st, node["name"]) or {}
        hb = n.get("heartbeat") or {}
        op = lab_pool._op(st, n.get("id"))
        if op.get("op") == "model.load" and op.get("target") == NAME and op.get("state") == "failed":
            lab.fail(f"{node['name']}: load failed: {op.get('error') or 'no detail'}")
            return "error"
        return lab_pool._loaded(n) == NAME and hb.get("inference_ready")

    start = time.time()
    if not lab_pool._wait(lab, f"{node['name']}: {NAME} loaded from the folder", ready, timeout):
        return False
    load_s = int(time.time() - start)
    t0 = time.time()
    code, res = lab.call("POST", "/v1/chat/completions", {
        "model": NAME, "max_tokens": 256, "temperature": 0,
        "chat_template_kwargs": {"enable_thinking": False},  # a thinking model would spend the tokens before answering
        "messages": [{"role": "user", "content": "Reply with the single word: ready"}]}, timeout=180)
    text = ""
    if code == 200:
        try:
            msg = res["choices"][0]["message"]
            text = msg.get("content") or msg.get("reasoning_content") or ""
        except (KeyError, IndexError, TypeError):
            pass
    if code != 200 or not text.strip():
        lab.fail(f"chat with {NAME} returned {code}: {str(res)[:200]}")
        return False
    lab.say("ok", f"{NAME} answered {text.strip()[:40]!r} in {time.time() - t0:.1f} s (load took {load_s} s)")
    return True


def run(lab, st):
    timeout = int(os.environ.get("OUTPOST_LAB_SHARE_TIMEOUT", "1800") or 1800)
    st = lab_pool._state(lab)
    node = _pick_node(lab, st)
    if not node:
        return
    sh, ticked = _pick_folder(lab)
    if not sh:
        return
    had, prefs = lab_pool._loaded(node), node.get("load_prefs")
    lab.say("info", f"share test on {node['name']} (had {had or 'nothing'} loaded), folder {sh['name']}")
    try:
        if _download(lab, sh, timeout):
            _not_found_again(lab, sh)
            _load_and_chat(lab, node, timeout)
    finally:
        st = lab_pool._state(lab)
        if lab_pool._loaded(lab_pool._find(st, node["name"])) == NAME:
            lab.call("POST", f"/api/nodes/{node['id']}/unload", {})
            lab_pool._wait(lab, f"{node['name']}: {NAME} unloaded",
                           lambda s: lab_pool._loaded(lab_pool._find(s, node["name"])) != NAME or None, 180)
        if _model(lab):
            code, res = lab.call("DELETE", f"/api/models/{NAME}")
            if code == 200:
                lab.say("ok", f"{NAME} deleted (Outpost removes its download folder from the share)")
            else:
                lab.fail(f"deleting {NAME} returned {code}: {(res or {}).get('error', res)}; remove it by hand")
        if ticked:
            lab.call("POST", f"/api/model-shares/{sh['id']}", {"downloads": False})
            lab.say("info", f"folder {sh['name']}: Download here unticked again")
        if had and (prefs or {}).get("name") != had:
            prefs = {"name": had}  # no saved settings for that model: the node's defaults
        lab_pool._reload(lab, node, prefs, node["name"], had)
