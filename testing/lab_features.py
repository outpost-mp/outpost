"""Lab stage "inspect": read-only checks of features that were never tried on real machines.

Imported by testing/lab_smoke.py when OUTPOST_LAB_STAGES contains "inspect". It changes nothing on the
cluster. It reuses the helpers (call, say, fail) of the smoke module, which is passed in as `lab`.

Checks, per online node:
  versions   every node runs the controller's version (a node on another version fails a run;
             nodes that are mid-update are reported, not failed)
  pick-best  GET /api/nodes/{id}/load-options returns a ranked best pick; on a GPU node that pick
             must not be marked "no" (does not fit) and must be the only rank 1
  peer port  the node's model-sharing port (Settings > Hello "peer") accepts a TCP connection
             from the runner. This is the Windows firewall rule (port 8444) and any other node's
             firewall. Skip nodes the runner cannot route to with OUTPOST_LAB_SKIP_PEER=name,name
  gpus       every online node with a graphics card can use it: no card gone missing, no card it cannot use, no model that
             runs on the processor although there is a card, and no processor-only llama.cpp build beside a card. A node
             that is off is skipped, not failed
  macOS      a Mac node is online and its node log has no "blocked by the Local Network setting"
             line (the LaunchDaemon change). The Apple Silicon / Metal path is reported as untested
             when no arm64 Mac is in the cluster
  Windows    a Windows node is online, its log is readable, and the log shows no service errors
  update     "Check for updates" against the configured update repository answers (info only when
             no repository is set)
  controller log  the controller's own log (the end kept in memory since its last start, read from
             Download diagnostics, which needs OUTPOST_LAB_PASSWORD) has no "save failed" line: a
             chat or task the controller could not write to disk (15 such lines went unnoticed on dev.207)

Nothing is installed, loaded, restarted or deleted.
"""
import os
import socket
import re

LNP_MARK = "blocking Outpost from the local network"


def _csv(name):
    return {s.strip() for s in os.environ.get(name, "").split(",") if s.strip()}


def _host(addr):
    # node address as the controller sees it: "192.0.2.5:51234" or "[fe80::1]:51234"
    if not addr:
        return ""
    if addr.startswith("["):
        return addr[1:addr.index("]")]
    return addr.rsplit(":", 1)[0]


def check_versions(lab, st, nodes):
    want = st.get("version")
    for n in nodes:
        name, h = n.get("name"), n.get("hello") or {}
        have = h.get("agent_version")
        up = (n.get("update") or {}).get("state")
        # update_to only says an update is offered, which is so for every node that is behind: not a reason to pass it
        if up in ("downloading", "installing", "restarting"):
            lab.say("info", f"{name}: update in progress ({up}); version not compared")
        elif have != want:
            lab.fail(f"{name}: runs {have}, controller runs {want}")
        else:
            lab.say("ok", f"{name}: version {have}")


def check_pick_best(lab, nodes):
    for n in nodes:
        name, nid, h = n.get("name"), n.get("id"), n.get("hello") or {}
        code, res = lab.call("GET", f"/api/nodes/{nid}/load-options")
        if code != 200 or not isinstance(res, dict):
            lab.fail(f"{name}: load-options returned {code}: {res}")
            continue
        opts = res.get("options") or []
        if not res.get("build_ok", True):
            lab.say("info", f"{name}: no llama.cpp build for this node yet, ranking skipped")
            continue
        if not opts:
            lab.say("warn", f"{name}: no model to pick from (empty library and catalog?)")
            continue
        top = [o for o in opts if o.get("rank") == 1]
        if len(top) != 1:
            lab.fail(f"{name}: expected exactly one best pick, got {len(top)}")
            continue
        best = top[0]
        gpus = h.get("gpus") or []
        vram = sum(g.get("vram_bytes", 0) for g in gpus)
        if best.get("fit") == "no":
            lab.fail(f"{name}: best pick {best.get('name')} is marked as not fitting")
        # A node that measured its GPU as slower than its CPU (Intel Mac with Metal) is meant to pick the CPU.
        elif vram and best.get("fit") == "ram" and not best.get("unified") and not (h.get("gpu_check") or {}).get("slower"):
            lab.fail(f"{name}: has {vram >> 30} GiB of GPU memory but the best pick "
                     f"{best.get('name')} would run on the CPU")
        else:
            gpu = f", GPU {gpus[0].get('name')}" if gpus else ""
            lab.say("ok", f"{name}: best pick {best.get('name')} ({best.get('fit')}{gpu}); "
                          f"{best.get('speed_note') or 'no speed note'}")
        if h.get("loaded_model") and not any(o.get("evicts") or o.get("on_node") for o in opts):
            lab.say("info", f"{name}: a model is loaded; no option mentions unloading it")


def check_gpus(lab, nodes, offline=()):
    """Reads what Outpost itself reports about each node's graphics card (a driver update can take one away)."""
    if offline:
        lab.say("info", "graphics cards: not checked on nodes that are off: " + ", ".join(offline))
    for n in nodes:
        name, h, hb = n.get("name"), n.get("hello") or {}, n.get("heartbeat") or {}
        cards = [g for g in h.get("gpus") or [] if g.get("vendor") != "apple"]
        missing = h.get("missing_gpus") or []
        asked_cpu = (n.get("load_prefs") or {}).get("gpu_layers") == "0"
        slower = (h.get("gpu_check") or {}).get("slower")  # measured: the processor is faster on this machine
        bad = []
        if missing:
            bad.append("graphics card not found: " + ", ".join(g.get("name") or "?" for g in missing))
        if h.get("gpu_trouble"):
            bad.append("graphics card not usable: " + str(h["gpu_trouble"])[:200])
        if hb.get("loaded_without_gpu"):
            bad.append(f"{hb.get('loaded_model')} was loaded without the graphics card and runs on the processor")
        variant = (h.get("runtime") or {}).get("variant") or ""
        if cards and h.get("os") != "darwin" and variant.endswith("-cpu") and not (asked_cpu or slower or hb.get("engine")):
            bad.append(f"has {cards[0].get('name')} but its llama.cpp build is the processor-only one ({variant})")
        if bad:
            lab.fail(f"{name}: " + "; ".join(bad))
        elif cards or h.get("gpus"):
            lab.say("ok", f"{name}: graphics card in use ({', '.join(g.get('name') or '?' for g in h.get('gpus'))})")


def check_peer_ports(lab, nodes):
    skip = _csv("OUTPOST_LAB_SKIP_PEER")
    for n in nodes:
        name, h = n.get("name"), n.get("hello") or {}
        port = (h.get("peer") or {}).get("port")
        if not port:
            lab.say("info", f"{name}: serves no model files (no peer port)")
            continue
        if name in skip:
            lab.say("info", f"{name}: peer port check skipped (OUTPOST_LAB_SKIP_PEER)")
            continue
        host = _host(n.get("addr"))
        if not host:
            continue
        try:
            with socket.create_connection((host, int(port)), timeout=8):
                pass
            lab.say("ok", f"{name}: model-sharing port {port} reachable from the runner")
        except OSError as e:
            lab.fail(f"{name}: model-sharing port {port} not reachable from the runner ({e}). "
                     f"A node firewall or another subnet; add the name to OUTPOST_LAB_SKIP_PEER "
                     f"if the runner is not meant to reach it")


def _log(lab, n, source="node", lines=300):
    code, res = lab.call("GET", f"/api/nodes/{n.get('id')}/logs?source={source}&lines={lines}")
    if code != 200 or not isinstance(res, dict):
        return None
    return res.get("text") or ""


def check_macs(lab, nodes):
    macs = [n for n in nodes if (n.get("hello") or {}).get("os") == "darwin"]
    if not macs:
        lab.say("info", "no online Mac node; macOS checks skipped")
        return
    for n in macs:
        name, h = n.get("name"), n.get("hello") or {}
        text = _log(lab, n)
        if text is None:
            lab.fail(f"{name}: could not read its node log")
        elif LNP_MARK in text:
            lab.fail(f"{name}: node log says macOS is blocking the local network; "
                     "see System Settings > Privacy & Security > Local Network")
        else:
            lab.say("ok", f"{name}: online ({h.get('arch')}), no Local Network block in the log")
    if not any((n.get("hello") or {}).get("arch") == "arm64" for n in macs):
        lab.say("warn", "no Apple Silicon Mac online: arm64, Metal and unified memory stay untested")


def check_windows(lab, nodes):
    wins = [n for n in nodes if (n.get("hello") or {}).get("os") == "windows"]
    if not wins:
        lab.say("info", "no online Windows node; Windows checks skipped")
        return
    for n in wins:
        name = n.get("name")
        text = _log(lab, n)
        if text is None:
            lab.fail(f"{name}: could not read its node log")
            continue
        errs = [l for l in text.splitlines() if re.search(r"\bservice: .*(error|failed|cannot)", l, re.I)]
        if errs:
            lab.fail(f"{name}: service errors in node log: {errs[-1][:200]}")
        else:
            lab.say("ok", f"{name}: online, node log readable, no service errors")
    lab.say("warn", "Windows service survival across reboot/sign-out and Defender cannot be checked here")


def check_update_repo(lab):
    code, res = lab.call("POST", "/api/github-updates/check", timeout=60)
    if code == 200:
        lab.say("ok", f"update check answered (latest: {(res or {}).get('latest')})")
    elif code in (400, 502):
        lab.say("info", f"update check not available: {(res or {}).get('error', code)}")
    else:
        lab.fail(f"update check returned {code}: {res}")


SAVE_FAILED = re.compile(r"save failed", re.I)


def _controller_log(lab):
    """The controller.log member of Download diagnostics (a session-only route), or None without the admin password."""
    import http.cookiejar, io, json, urllib.request, zipfile
    pw = os.environ.get("OUTPOST_LAB_PASSWORD", "")
    if not pw:
        return None
    op = urllib.request.build_opener(urllib.request.HTTPSHandler(context=lab.CTX),
                                     urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
    def post(path, body):
        req = urllib.request.Request(lab.BASE + path, data=json.dumps(body).encode(), method="POST",
                                     headers={"Content-Type": "application/json"})
        with op.open(req, timeout=120) as r:
            return r.read()
    post("/api/login", {"name": os.environ.get("OUTPOST_LAB_USER", ""), "password": pw})
    try:
        data = post("/api/diagnostics", {"node_logs": False, "tray_logs": False, "prompts": False})
    finally:
        try:
            post("/api/logout", {})
        except Exception:
            pass
    with zipfile.ZipFile(io.BytesIO(data)) as z:
        return z.read("controller.log").decode("utf-8", "replace")


def check_controller_log(lab):
    try:
        text = _controller_log(lab)
    except Exception as e:
        lab.fail(f"controller log: could not read it from Download diagnostics: {e}")
        return
    if text is None:
        lab.say("info", "controller log: not checked (set OUTPOST_LAB_PASSWORD; Download diagnostics needs a sign-in)")
        return
    bad = [l for l in text.splitlines() if SAVE_FAILED.search(l)]
    if bad:
        lab.fail(f"controller log: {len(bad)} \"save failed\" lines since the controller started; last: {bad[-1][:240]}")
    else:
        lab.say("ok", f"controller log: no \"save failed\" lines ({len(text.splitlines())} lines since the controller started)")


def run(lab, st):
    nodes = [n for n in (st.get("nodes") or []) if n.get("online")]
    check_versions(lab, st, nodes)
    check_pick_best(lab, nodes)
    check_gpus(lab, nodes, [n.get("name") for n in st.get("nodes") or [] if not n.get("online")])
    check_peer_ports(lab, nodes)
    check_macs(lab, nodes)
    check_windows(lab, nodes)
    check_update_repo(lab)
    check_controller_log(lab)
