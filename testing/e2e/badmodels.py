# Badly behaved models and engines (no browser; docs/roadmap/bad-models.md). The fake llama-server answers a message that says
# "misbehave:MODE" in one of 52 broken ways (misbehave() in fake_llama_server.py): never-ending or repeating answers, answers cut
# in half, empty or thinking only, broken and made-up tool calls, bad JSON and text encoding, error pages, crashes and freezes.
# Without arguments it checks chats, a project chat, tasks, the API and the command line: every answer ends in time, with its text
# or a message that says what went wrong, what was written before Stop or an error stays, a broken node does not get the calls of
# others, and a frozen model server is started again. About two minutes. Removes what it made.
# To look at the raw results instead: badmodels.py chat|project|task|cli|chat-s|messages-s|responses-s|ollama-s [mode,mode,...]
# (without "-s" the API answers in one piece). NODES (6) and LIMIT (seconds before a case is stopped) change the run.
import atexit, http.client, json, os, re, ssl, subprocess, sys, time
from concurrent.futures import ThreadPoolExecutor
E = os.path.abspath(os.environ.get("OUTPOST_E2E_DIR", ".")) + "/"
CTX = ssl._create_unverified_context()
NODES, LIMIT = int(os.environ.get("NODES", 6)), float(os.environ.get("LIMIT", 25))
cookie, token = "", ""

def conn(t=60): return http.client.HTTPSConnection("127.0.0.1", 18460, context=CTX, timeout=t)
def call(method, path, body=None, ok=True):
    global cookie
    c = conn(); c.request(method, path, None if body is None else json.dumps(body), {"Content-Type": "application/json", "Cookie": cookie})
    r = c.getresponse(); b = r.read(); c.close()
    for v in r.headers.get_all("Set-Cookie") or []: cookie = v.split(";")[0]
    if ok and r.status >= 300: raise SystemExit(f"{method} {path}: {r.status} {b[:300]}")
    try: return json.loads(b)
    except ValueError: return b.decode("utf-8", "replace")
def until(what, ok, secs=90):
    end = time.time() + secs
    while time.time() < end:
        v = ok()
        if v: return v
        time.sleep(0.3)
    raise SystemExit("timed out: " + what)
def nodes(): return {n["id"]: n for n in call("GET", "/api/state")["nodes"] if n["online"]}

MODES = """err500 err503 err400html html200 jsonbody reset endless flood repeat repeat_think half half_done empty blank only_done stall stall_think stall_start slow_words
hang crash think_open think_inline think_close think_only tokens_leak tool_unknown tool_badjson tool_noname tool_noid tool_objargs tool_nullargs tool_wrongtypes
tool_loop tool_many tool_huge tool_text badjson all_badjson badutf8 split_utf8 control huge_line long_line err_mid err_text nospace crlf wrong_types odd_finish odd_numbers""".split()

def chat(mode, extra=None):
    t = time.time()
    cid = call("POST", "/api/chats", {"text": f"Please answer. misbehave:{mode}", **(extra or {})})["id"]
    while True:
        d = call("GET", f"/api/chats/{cid}")
        if not d.get("busy"): break
        if time.time() - t > LIMIT:
            call("POST", f"/api/chats/{cid}/stop", {})
            s = time.time(); until(mode + " to stop", lambda: not call("GET", f"/api/chats/{cid}").get("busy"), 60)
            d = call("GET", f"/api/chats/{cid}"); m = d["messages"][-1]
            return f"STILL RUNNING after {LIMIT:.0f} s, stop took {time.time() - s:.1f} s -> {show(m)}"
        time.sleep(0.3)
    return f"{time.time() - t:5.1f} s {show(d['messages'][-1])} title={d['title']!r}"
def project(mode):
    pid = call("POST", "/api/projects", {"name": f"bad {mode} {time.time():.3f}"})["id"]
    return chat(mode, {"project_id": pid})
def task(mode):
    t = time.time(); planner = "node:" + sorted(nodes())[MODES.index(mode) % NODES]
    tid = call("POST", "/api/tasks", {"prompt": f"Build a word counter. misbehave:{mode}", "planner": planner})["id"]
    while True:
        d = call("GET", f"/api/tasks/{tid}")
        d = d.get("task", d)
        if d["status"] in ("done", "failed", "cancelled", "awaiting_approval", "questions"): break
        if time.time() - t > LIMIT:
            call("POST", f"/api/tasks/{tid}/cancel", {}); break
        time.sleep(0.5)
    log = [x.get("text") or x.get("msg") or str(x) for x in d.get("log", [])][-4:]
    return f"{time.time() - t:5.1f} s {d['status']} err={(d.get('error') or '')[:300]!r} log={[str(l)[:160] for l in log]}"
def show(m): return f"[{m['role']}] text({len(m.get('text') or '')})={(m.get('text') or '')[:110]!r} err={m.get('error')!r} note={m.get('note')!r} think={(m.get('think') or '')[:40]!r} partial={(m.get('partial') or '')[:60]!r}({len(m.get('partial') or '')}) cut={m.get('cut')} tps={m.get('tps')}"

ROUTES = {
    "chat": ("/v1/chat/completions", lambda m, s: {"model": "auto", "stream": s, "messages": [{"role": "user", "content": m}], "tools": [{"type": "function", "function": {"name": "web_search", "description": "x", "parameters": {"type": "object"}}}]}),
    "messages": ("/v1/messages", lambda m, s: {"model": "claude-x", "max_tokens": 1000, "stream": s, "messages": [{"role": "user", "content": m}], "tools": [{"name": "web_search", "description": "x", "input_schema": {"type": "object"}}]}),
    "responses": ("/v1/responses", lambda m, s: {"model": "auto", "stream": s, "input": m, "tools": [{"type": "function", "name": "web_search", "description": "x", "parameters": {"type": "object"}}]}),
    "ollama": ("/ollama/api/chat", lambda m, s: {"model": "tiny-test", "stream": s, "messages": [{"role": "user", "content": m}], "tools": [{"type": "function", "function": {"name": "web_search", "description": "x", "parameters": {"type": "object"}}}]}),
}
def api(mode, route, stream, show=420):
    path, body = ROUTES[route]; t = time.time(); c = conn(LIMIT)
    got, n = b"", 0
    try:
        c.request("POST", path, json.dumps(body(f"misbehave:{mode}", stream)), {"Content-Type": "application/json", "Authorization": "Bearer " + token})
        r = c.getresponse()
        while True:
            b = r.read1(65536)
            if not b: break
            n += len(b); got = (got + b) if len(got) < 100000 else got[:50000] + (got[50000:] + b)[-50000:]
            if time.time() - t > LIMIT: c.close(); return f"STILL RUNNING after {LIMIT:.0f} s, {n} bytes"
    except TimeoutError: return f"NOTHING for {LIMIT:.0f} s, {n} bytes"
    except Exception as e: return f"{time.time() - t:5.1f} s broke: {e!r} {n} bytes"
    finally: c.close()
    s = got.decode("utf-8", "replace")
    return f"{time.time() - t:5.1f} s {r.status} {n} bytes ... {s[-show:] if stream else s[:show]!r}"

def cli(mode):
    t = time.time()
    try: p = subprocess.run([E + "outpost", "ask", "--no-stdin", f"misbehave:{mode}"], capture_output=True, timeout=LIMIT, env={**os.environ, "OUTPOST_CONTROLLER": "https://127.0.0.1:18460", "OUTPOST_TOKEN": token, "OUTPOST_FINGERPRINT": FP})
    except subprocess.TimeoutExpired as e: return f"STILL RUNNING after {LIMIT:.0f} s, {len(e.stdout or b'')} bytes"
    return f"{time.time() - t:5.1f} s exit {p.returncode} out({len(p.stdout)})={p.stdout[:120]!r} err={p.stderr[-300:]!r}"

made, procs = [], []  # paths to delete, node processes to stop

def start():
    global token, FP
    call("POST", "/api/login", {"password": open(E + "pw.txt").read().strip()})
    atexit.register(cleanup)
    t = call("POST", "/api/apitokens", {"name": "badmodels", "scope": ""})
    token = t["token"]; made.append("/api/apitokens/" + t["id"])
    import hashlib
    FP = hashlib.sha256(ssl.PEM_cert_to_DER_cert(ssl.get_server_certificate(("127.0.0.1", 18460)))).hexdigest()
    before = set(nodes())
    for i in range(NODES - len(before)):
        d = E + f"bad-node{i}-{time.time():.0f}"; os.makedirs(d, exist_ok=True)
        procs.append(subprocess.Popen([E + "outpost", "node", "--data", d, "--join", call("POST", "/api/tokens", {})["token"]], stdout=open(d + ".log", "w"), stderr=subprocess.STDOUT, cwd=E))
        until("a node to join", lambda: len(nodes()) >= len(before) + i + 1)
    new = set(nodes()) - before
    made.extend("/api/nodes/" + i for i in new)
    for i in new: call("POST", f"/api/nodes/{i}/load", {"name": "tiny-test", "ctx": 8192})
    until("the models", lambda: all((n.get("heartbeat") or {}).get("inference_ready") and not n.get("benching") for n in nodes().values()), 150)

def cleanup():
    for path in made:  # a node that is ended by a signal leaves its model server running
        if path.startswith("/api/nodes/"): call("POST", path + "/unload", {}, ok=False)
    end = time.time() + 20
    while procs and time.time() < end and any((nodes().get(p.split("/")[-1], {}).get("heartbeat") or {}).get("loaded_model") for p in made if p.startswith("/api/nodes/")): time.sleep(0.5)
    for p in procs: p.terminate()
    for p in procs:
        try: p.wait(20)
        except subprocess.TimeoutExpired: p.kill()
    for path in reversed(made): call("DELETE", path, ok=False)

# What each kind of trouble must end as in a chat: the start of the answer ("" = none), a part of the error (None = no error) and,
# for an answer that broke off, the start of what is kept of it.
HALF = "a hash map stores"
EMPTY, STUCK, TOOLS, THOUGHT, BROKE, NOTANSWER = "sent an empty answer", "same thing over and over", "kept asking for tools", "never wrote an answer", "stopped in the middle", "not an answer"
CHAT = {
    "err500": ("", "500"), "err503": ("", "503"), "err400html": ("", "a web page, not an answer"), "html200": ("", NOTANSWER), "jsonbody": ("A whole answer in one piece.", None),
    "reset": ("", "closed the connection"), "endless": ("values", None), "repeat": ("I will now write the answer.", None), "repeat_think": ("", ""), "half": ("", BROKE, HALF), "half_done": (HALF, None),
    "empty": ("", EMPTY), "blank": ("", EMPTY), "only_done": ("", EMPTY), "crash": ("", BROKE, HALF), "think_open": ("", THOUGHT), "think_inline": ("The answer is 42.", None),
    "think_close": ("The answer is 42.", None), "think_only": ("", THOUGHT), "tool_unknown": ("", ""), "tool_badjson": ("", ""), "tool_noname": ("", EMPTY), "tool_noid": ("", TOOLS),
    "tool_objargs": ("", TOOLS), "tool_nullargs": ("", ""), "tool_wrongtypes": ("", TOOLS), "tool_loop": ("", TOOLS), "tool_many": ("", TOOLS), "tool_huge": ("", EMPTY), "badjson": ("The first half. The second half.", None),
    "all_badjson": ("", NOTANSWER), "badutf8": ("caf", None), "control": ("onetwored", None), "huge_line": ("", "no answer"), "long_line": ("xxx", None), "err_mid": ("", "context size", "Half an answer."),
    "err_text": ("", "CUDA out of memory", "Half an answer."), "nospace": ("No space after data.", None), "crlf": ("With CR.", None), "wrong_types": ("", EMPTY), "odd_finish": ("An answer with a strange ending.", None),
    "odd_numbers": ("Fast answer, honest.", None),
}
bad = []
def check(ok, what):
    if not ok: bad.append(what); print("FAIL " + what, flush=True)

def ask(mode, extra=None, secs=150):
    """One chat, waited for: its last message, the chat and the seconds it took."""
    t = time.time(); cid = call("POST", "/api/chats", {"text": f"Please answer. misbehave:{mode}", **(extra or {})})["id"]
    made.append("/api/chats/" + cid)
    until(f"the chat {mode} to end", lambda: not call("GET", f"/api/chats/{cid}").get("busy"), secs)
    d = call("GET", f"/api/chats/{cid}")
    return d["messages"][-1], d, time.time() - t

def check_chat(mode, extra=None):
    text, err, kept = (CHAT[mode] + ("",))[:3]
    where = ("project chat " if extra else "chat ") + mode
    m, d, secs = ask(mode, extra); got, said = m.get("text") or "", m.get("error")
    check(got.startswith(text) and bool(got.strip()) == bool(text), f"{where}: the answer is {got[:80]!r}")
    check(said is None if err is None else said and err in said, f"{where}: the error is {said!r}")
    check((m.get("partial") or "").startswith(kept) and bool(m.get("partial")) == bool(kept), f"{where}: kept {(m.get('partial') or '')[:80]!r} of the answer")
    check(not re.search(r"inference_|127\.0\.0\.1|<html", said or ""), f"{where}: the error shows inner workings: {said!r}")
    check(len(got) < 1_200_000 and not re.search(r"[\x00-\x08\x0b-\x1f\x7f]", got + d["title"]), f"{where}: {len(got)} characters, title {d['title']!r}")
    if mode == "repeat": check(STUCK in (m.get("note") or "") and len(got) < 2000, f"{where}: note {m.get('note')!r}, {len(got)} characters")
    if mode == "odd_numbers": check(0 <= m.get("prompt_tokens", 0) < 1e9 and 0 <= m.get("tok_s", 0) < 1e6, f"{where}: numbers {m.get('prompt_tokens')} {m.get('tok_s')}")
    if os.environ.get("TIMES"): print(f"{where} {secs:.1f} s", flush=True)

def check_stopped():
    """A server that freezes in the middle: Stop works at once, keeps the text, and the server is started again for the next person."""
    nid = sorted(nodes())[-1]
    cid = call("POST", "/api/chats", {"text": "Please answer. misbehave:hang", "node": nid})["id"]; made.append("/api/chats/" + cid)
    until("the frozen chat's turn", lambda: call("GET", f"/api/chats/{cid}").get("busy") == "answering", 60)
    time.sleep(6)  # a stop after 3 quiet seconds makes the node look at its server
    t = time.time(); call("POST", f"/api/chats/{cid}/stop", {})
    until("a stopped chat to end", lambda: not call("GET", f"/api/chats/{cid}").get("busy"), 20)
    m = call("GET", f"/api/chats/{cid}")["messages"][-1]
    check(time.time() - t < 5 and m.get("error") == "stopped" and (m.get("partial") or "").startswith(HALF), f"stop on a frozen server: {time.time() - t:.0f} s, {show(m)}")
    cid = call("POST", "/api/chats", {"text": "Please answer. misbehave:jsonbody", "node": nid})["id"]; made.append("/api/chats/" + cid)
    until("the next chat on the node whose server froze", lambda: not call("GET", f"/api/chats/{cid}").get("busy"), 150)
    m = call("GET", f"/api/chats/{cid}")["messages"][-1]
    check((m.get("text") or "").startswith("A whole answer"), f"the chat after a frozen server: {show(m)}")

def check_all():
    slow = ["endless", "repeat_think", "repeat", "crash", "half", "err503", "html200", "all_badjson", "reset"]
    with ThreadPoolExecutor(NODES) as ex:
        list(ex.map(check_chat, slow + [m for m in CHAT if m not in slow]))
    print("chats done", flush=True)
    pid = call("POST", "/api/projects", {"name": "Bad models"})["id"]; made.append("/api/projects/" + pid)
    with ThreadPoolExecutor(NODES) as ex:
        stopped = ex.submit(check_stopped)  # not beside "crash" above, which could take the same server down
        list(ex.map(lambda m: check_chat(m, {"project_id": pid}), ["jsonbody", "half", "empty", "think_inline", "control", "repeat", "err_mid"]))
        stopped.result()
    print("project chats done", flush=True)
    # One server crashes; calls that arrive right after it must be answered by the others, or wait, and not fail one after the other.
    cli("crash")
    with ThreadPoolExecutor(4) as ex: got = list(ex.map(cli, ["jsonbody"] * 24))
    check(all(" exit 0 " in g for g in got), f"calls after a crash: {sum(' exit 0 ' not in g for g in got)} of 24 failed: {next((g for g in got if ' exit 0 ' not in g), '')}")
    for mode, code, words in (("jsonbody", 0, "A whole answer"), ("empty", 1, EMPTY), ("think_only", 1, THOUGHT), ("half", 1, BROKE), ("control", 0, "onetwored"), ("err_mid", 1, "context size")):
        got = cli(mode)
        check(f" exit {code} " in got and words in got and "\\x1b" not in got and "inference_" not in got, f"command line {mode}: {got}")
    for route in ROUTES:
        for mode, words in (("jsonbody", "A whole answer"), ("half", BROKE), ("tool_badjson", "web_search"), ("nospace", "after data.")):
            for stream in (True, False):
                got = api(mode, route, stream, 20000)
                cut = mode == "half" and not stream and "IncompleteRead" in got  # a call that failed after a long wait: its connection is cut (api_client.go)
                check((words in got or cut) and "STILL" not in got and "NOTHING" not in got, f"API {route} {mode} stream={stream}: {got[:300]}")
    print("command line and API done", flush=True)
    def one(mode):
        t = time.time(); tid = call("POST", "/api/tasks", {"prompt": f"Build a word counter. misbehave:{mode}", "planner": "node:" + sorted(nodes())[0]})["id"]
        made.append("/api/tasks/" + tid)
        get = lambda: (lambda d: d.get("task", d))(call("GET", f"/api/tasks/{tid}"))
        until(f"the plan of a task with {mode}", lambda: get()["status"] != "planning", 90)
        d = get(); check(d["status"] in ("failed", "awaiting_approval", "questions"), f"task {mode}: {d['status']} after {time.time() - t:.0f} s")
    with ThreadPoolExecutor(3) as ex: list(ex.map(one, ["empty", "err500", "tool_loop"]))
    for n in nodes().values(): check(not (n.get("heartbeat") or {}).get("inference_busy"), f"{n['name']} is still busy after everything ended")
    for f in os.listdir(E):
        if f.endswith(".log"):
            with open(E + f, errors="replace") as fh: s = fh.read()
            check("panic:" not in s and "misbehave:" not in s and (f == "ctl.log" or HALF not in s), f"{f} has a panic or text of a chat")

if __name__ == "__main__":
    start()
    if len(sys.argv) < 2:
        t = time.time(); check_all()
        print(f"{'FAILED: ' + str(len(bad)) if bad else 'PASS'} ({time.time() - t:.0f} s)")
        sys.exit(1 if bad else 0)
    what, modes = sys.argv[1], sys.argv[2].split(",") if len(sys.argv) > 2 else MODES
    fn = {"chat": chat, "cli": cli, "project": project, "task": task}.get(what) or (lambda m: api(m, what.split("-")[0], what.endswith("-s")))
    with ThreadPoolExecutor(NODES) as ex:
        for m, r in zip(modes, ex.map(fn, modes)): print(f"{what} {m}: {r}", flush=True)
