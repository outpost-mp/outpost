# Failure drills on the stub rig, through the API (no browser): break a process in the middle of a chat answer and
# check that Outpost recovers cleanly. Each drill starts a slow answer ("slow write test", about 12 s on the fake
# llama-server), breaks something 6 s in, then checks how the chat ended, that the cluster comes back by itself and
# that the next chat is answered without a long wait.
#
#   1. model server killed   the fake llama-server gets SIGKILL: the answer must fail (not be saved half written as
#                            if whole), the node restarts the model server, the next chat is answered.
#   2. node killed           the node process gets SIGKILL and is started again 3 s later, as systemd would: the
#                            answer fails with a clear reason (no Vision message, no "answered on another node"),
#                            the node reconnects and reloads its model, the next chat does not wait out a cooldown.
#   3. node frozen           SIGSTOP for 45 s (like a dropped network: no heartbeats, no close): the answer fails
#                            within about a minute instead of hanging, then SIGCONT and the node reconnects.
#   4. controller stopped    SIGTERM, then started again: the cut-off answer says the controller restarted, the
#                            node reconnects, the next chat is answered.
#   5. controller killed     the same with SIGKILL (no clean shutdown).
# At the end the node is online, with its model, and no job is left running.
#
#   OUTPOST_E2E_DIR=$PWD/testing/e2e/run python3 testing/e2e/chaos.py
#
# Restarts the rig's processes the way run.sh starts them; about 5 minutes. The real-cluster version of these drills
# is the lab "chaos" stage (testing/lab_chaos.py). A failure can leave the rig half broken: run.sh up starts fresh.
import http.cookiejar, json, os, signal, ssl, subprocess, sys, time, urllib.request

E = os.path.abspath(os.environ.get("OUTPOST_E2E_DIR", ".")) + "/"
U = "https://127.0.0.1:18460"
ctx = ssl.create_default_context(); ctx.check_hostname = False; ctx.verify_mode = ssl.CERT_NONE
jar = http.cookiejar.CookieJar()
op = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar), urllib.request.HTTPSHandler(context=ctx))
SLOW = "slow write test: what is a hash map?"


def call(method, path, body=None, timeout=60):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(U + path, data, method=method, headers={"Content-Type": "application/json"})
    try:
        with op.open(req, timeout=timeout) as r:
            b = r.read()
            return json.loads(b) if b else {}
    except urllib.error.HTTPError as e:
        raise AssertionError(f"{method} {path}: {e.code} {e.read().decode()[:200]}")


def login():
    call("POST", "/api/login", {"password": open(E + "pw.txt").read().strip()})


def until(what, fn, secs):
    end = time.time() + secs
    last = None
    while time.time() < end:
        try:
            v = fn()
            if v:
                return v
        except Exception as e:
            last = e
        time.sleep(0.5)
    raise AssertionError(f"timed out after {secs} s waiting for {what}" + (f" (last error: {last})" if last else ""))


def argv(pid):
    try:
        return open(f"/proc/{pid}/cmdline", "rb").read().split(b"\0")
    except OSError:
        return []


def pids(kind):
    """The rig's processes of one kind: node, controller or llama (the fake llama-server)."""
    out = []
    for p in os.listdir("/proc"):
        if not p.isdigit() or int(p) == os.getpid():
            continue
        a = argv(p)
        if len(a) < 2:
            continue
        if kind in ("node", "controller") and a[0].endswith(b"outpost") and a[1] == kind.encode() and E.encode() in b" ".join(a):
            out.append(int(p))
        elif kind == "llama" and a[1].endswith(b"/llama-server") and E.encode() in a[1]:
            out.append(int(p))
    return out


RIG_ENV = {"OUTPOST_E2E_DIR": E.rstrip("/"), "OUTPOST_ANTHROPIC_URL": "http://127.0.0.1:18700",
           "OUTPOST_TEST_DDG": "http://127.0.0.1:18700/ddg", "OUTPOST_GITHUB_API": "http://127.0.0.1:1", "OUTPOST_TEST_HF": "http://127.0.0.1:18700/hf", "OUTPOST_NO_PYLIBS": "1"}


def start(kind):
    """Starts the node or the controller again as run.sh does (the node is joined already, so it needs only its data)."""
    args = ["./outpost", "node", "--data", E + "node"] if kind == "node" else \
        ["./outpost", "controller", "--listen", "127.0.0.1:18460", "--advertise", U, "--data", E + "ctl"]
    log = open(E + ("node.log" if kind == "node" else "ctl.log"), "ab")
    subprocess.Popen(args, cwd=E, stdout=log, stderr=log, env={**os.environ, **RIG_ENV}, start_new_session=True)


def kill(kind, sig):
    ps = pids(kind)
    assert ps, f"no {kind} process to signal"
    for p in ps:
        os.kill(p, sig)
    return ps


def gone(ps):
    return all(not argv(p) or open(f"/proc/{p}/stat").read().split()[2] == "Z" for p in ps)


def node():
    """The rig's own node: an earlier script may have joined another that is offline now."""
    with open(E + "node/node.json") as f:
        nid = json.load(f)["node_id"]
    return next(n for n in call("GET", "/api/state")["nodes"] if n["id"] == nid)


def ready():
    n = node()
    hb = n.get("heartbeat") or {}
    return n.get("online") and hb.get("loaded_model") and hb.get("inference_ready")


def new_chat(text):
    return call("POST", "/api/chats", {"text": text, "node": "auto"}, timeout=120)["id"]


def last_answer(cid, secs):
    """Waits until the chat is idle with an answer last; returns that answer."""
    def done():
        ch = call("GET", f"/api/chats/{cid}")
        ms = ch.get("messages") or []
        return not ch.get("busy") and len(ms) >= 2 and ms[-1].get("role") == "assistant" and ms[-1]
    return until("the chat to end", done, secs)


def next_chat_answers(label, secs=40):
    t = time.time()
    cid = new_chat("hello again")
    a = last_answer(cid, secs)
    assert not a.get("error") and a.get("text"), f"{label}: the next chat failed: {a}"
    print(f"  next chat answered in {time.time() - t:.0f} s")
    call("DELETE", f"/api/chats/{cid}")


def slow_chat():
    cid = new_chat(SLOW)
    until("the answer to start", lambda: call("GET", f"/api/chats/{cid}").get("busy"), 20)
    time.sleep(6)  # the fake server reads the prompt for 4 s, then writes for about 8
    return cid


def drill(name, fn):
    print(f"drill: {name}")
    t = time.time()
    fn()
    print(f"  ok ({time.time() - t:.0f} s)")


def history(kind, *want):
    """Waits for the newest event of this kind in the node's History to hold every wanted text."""
    def look():
        evs = [e for e in call("GET", f"/api/nodes/{node()['id']}/events")["events"] if e["kind"] == kind]
        text = " | ".join(str(evs[0].get(k) or "") for k in ("text", "error", "detail")) if evs else ""
        return text if text and all(w in text for w in want) else None
    print(f"  history: {until(f'{kind} with {want} in the History', look, 20)[:300]}")


def model_server_killed():
    cid = slow_chat()
    kill("llama", signal.SIGKILL)
    t = time.time()
    a = last_answer(cid, 40)
    print(f"  answer ended after {time.time() - t:.0f} s: {a.get('error') or a.get('text', '')[:60]}")
    assert a.get("error"), f"half an answer was saved as a whole one: {a.get('text')!r}"
    assert "stopped in the middle" in a["error"] and not a["error"].startswith("inference_unavailable:"), a["error"]
    until("the model server to come back", lambda: pids("llama") and ready(), 60)
    history("crash", "The model server crashed", "killed")
    next_chat_answers("model server killed")
    call("DELETE", f"/api/chats/{cid}")


def node_killed():
    cid = slow_chat()
    ps = kill("node", signal.SIGKILL)
    until("the node process to exit", lambda: gone(ps), 10)
    # Outside a service manager the node's llama-server outlives it (systemd, launchd and the Windows service
    # end it with the node); end it here as they would, so the rig keeps one model server.
    for p in pids("llama"):
        os.kill(p, signal.SIGKILL)
    time.sleep(3)
    start("node")
    t = time.time()
    a = last_answer(cid, 40)
    print(f"  answer ended after {time.time() - t:.0f} s: {a.get('error')}")
    assert a.get("error"), a
    assert "Vision" not in a["error"] and "answered again" not in (a.get("note") or "") and not a["error"].startswith("lost:"), a
    until("the node to reconnect with its model", ready, 60)
    # The controller still shows the last heartbeat from before the kill until the node sends a new one: a chat sent in
    # those seconds fails with "no model is loaded and ready on this node". Look again once a new one must have come.
    time.sleep(6)
    until("the node to have its model again", ready, 60)
    history("disconnected", "it was cut", "Last report")
    history("connected", "back after", "Outpost restarted there")
    next_chat_answers("node killed")
    call("DELETE", f"/api/chats/{cid}")


def node_frozen():
    cid = slow_chat()
    ps = kill("node", signal.SIGSTOP)
    try:
        t = time.time()
        a = last_answer(cid, 75)
        print(f"  answer ended after {time.time() - t:.0f} s: {a.get('error')}")
        assert a.get("error") and "Vision" not in a["error"], a
        until("the controller to show the node offline", lambda: not node().get("online"), 30)
    finally:
        for p in ps:
            os.kill(p, signal.SIGCONT)
    until("the node to reconnect", ready, 30)
    history("disconnected", "no heartbeat for", "Last report")
    history("connected", "back after", "kept running there", "The node's side")
    next_chat_answers("node frozen")
    call("DELETE", f"/api/chats/{cid}")


def controller_restarted(sig):
    def run():
        cid = slow_chat()
        ps = kill("controller", sig)
        until("the controller to exit", lambda: gone(ps), 30)
        start("controller")
        until("the controller to answer", lambda: call("GET", "/healthz", timeout=5) is not None, 30)
        login()
        ch = call("GET", f"/api/chats/{cid}")
        ms = ch.get("messages") or []
        assert not ch.get("busy") and ms and ms[-1].get("role") == "assistant" and "controller restarted" in (ms[-1].get("error") or ""), \
            f"the cut-off answer: busy={ch.get('busy')} last={ms[-1] if ms else None}"
        until("the node to reconnect", ready, 40)
        next_chat_answers("controller restarted")
        call("DELETE", f"/api/chats/{cid}")
    return run


def no_jobs_left():
    left = [j for j in call("GET", "/api/state").get("jobs") or [] if j.get("status") in ("running", "dispatched")]
    return not left


def main():
    login()
    until("the node to be ready", ready, 60)
    drill("model server killed mid-answer", model_server_killed)
    drill("node killed mid-answer and started again", node_killed)
    drill("node frozen mid-answer (no heartbeats) for 45 s", node_frozen)
    drill("controller stopped mid-answer and started again", controller_restarted(signal.SIGTERM))
    drill("controller killed mid-answer and started again", controller_restarted(signal.SIGKILL))
    until("no job left running", no_jobs_left, 60)
    assert ready(), node()
    print("chaos: ok")


if __name__ == "__main__":
    try:
        main()
    except AssertionError as e:
        print("FAILED:", e)
        sys.exit(1)
