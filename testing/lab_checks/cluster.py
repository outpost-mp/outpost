"""Cluster tier: changes node state and puts it back. Needs OUTPOST_LAB_LOAD_NODE (node name) and OUTPOST_LAB_LOAD_MODEL.
Ask for a snapshot of that node first. Memory pooling and updates have their own stages (pool, update)."""
import os
import time
from . import check, Skip


def _node(x, name):
    st = x.ok("GET", "/api/state")
    for n in st.get("nodes") or []:
        if (n.get("name") or "").lower() == name.lower():
            return n
    return None


def _loaded(n):
    hb = (n or {}).get("heartbeat") or {}
    return hb.get("loaded_model") or ((n or {}).get("hello") or {}).get("loaded_model") or ""


@check("cluster.model-roundtrip", "cluster")
def model_roundtrip(x):
    name, model = os.environ.get("OUTPOST_LAB_LOAD_NODE", ""), os.environ.get("OUTPOST_LAB_LOAD_MODEL", "")
    if not name or not model:
        raise Skip("set OUTPOST_LAB_LOAD_NODE and OUTPOST_LAB_LOAD_MODEL")
    n = _node(x, name)
    assert n and n.get("online"), f"node {name} is not online"
    lib = {m.get("name"): m.get("status") for m in x.ok("GET", "/api/models").get("models") or []}
    assert lib.get(model) == "ready", f"{model} is not ready in the library (status {lib.get(model)!r}); download it first"
    import lab_pool
    prefs = (n.get("prefs") or n.get("load_prefs") or {})
    had = _loaded(n)
    if had and had != model and prefs.get("name") != had:
        prefs = {"name": had}  # no saved settings for that model: the node's defaults

    def ready():
        cur = _node(x, name)
        hb = (cur or {}).get("heartbeat") or {}
        assert not hb.get("llama_error"), hb.get("llama_error")
        return _loaded(cur) == model and hb.get("inference_ready")
    try:
        x.ok("POST", f"/api/nodes/{n['id']}/load", {"name": model})
        x.wait(f"{model} ready on {name}", ready, 900, 5)
        res = x.v1("/v1/chat/completions", {"model": model, "max_tokens": 512, "messages": [{"role": "user", "content": "Say ok"}]})
        assert res.get("choices"), res
    finally:  # also when the load or the answer failed
        if had and had != model:
            x.lab.say("info", f"putting {had} back on {name}")
            lab_pool._reload(x.lab, n, prefs, name, had)
        elif not had:
            x.call("POST", f"/api/nodes/{n['id']}/unload", {})
