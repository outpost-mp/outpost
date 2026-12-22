"""Checks for the features merged on 2026-12-21 that had only been tried against stubs: `outpost launch` and the MCP
hand-off tools, /v1/responses, approve links in notifications, connector OAuth sign-in, Keep exact prompts and the routing
decision model. The roadmap item docs/roadmap/lab-checks-dec-21-features.md names them and says what stays manual."""
import hashlib
import http.client
import json
import os
import platform
import re
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
from . import check, Skip


# ---- helpers ----

def _anon(x, method, path, data=None):
    """A request with no token and no sign-in: (status, headers, text)."""
    req = urllib.request.Request(x.lab.BASE + path, data=data, method=method)
    try:
        with urllib.request.urlopen(req, timeout=30, context=x.lab.CTX) as r:
            return r.status, r.headers, r.read().decode("utf-8", "replace")
    except urllib.error.HTTPError as e:
        return e.code, e.headers, e.read().decode("utf-8", "replace")


def _mcp(x, method, params=None, timeout=90):
    r = x.ok("POST", "/mcp", {"jsonrpc": "2.0", "id": 1, "method": method, "params": params or {}}, timeout=timeout)
    assert not r.get("error"), f"MCP {method}: {r['error']}"
    return r["result"]


def _tool(x, name, args=None, want_error=False):
    """The text of one MCP tool call."""
    r = _mcp(x, "tools/call", {"name": name, "arguments": args or {}})
    text = "".join(c.get("text") or "" for c in r.get("content") or [])
    assert bool(r.get("isError")) == want_error, f"MCP tool {name}: isError is {r.get('isError')}: {text[:300]}"
    return text


def _loaded(x):
    """The loaded models as list_models reports them, one per node, or Skip."""
    ms = _mcp(x, "tools/call", {"name": "list_models", "arguments": {}})["structuredContent"]["models"]
    if not ms:
        raise Skip("no model is loaded on any node")
    return ms


def _sse(body):
    """[(event, data)] of a Responses API stream."""
    out = []
    for block in body.decode("utf-8", "replace").split("\n\n"):
        ev, data = None, None
        for line in block.split("\n"):
            if line.startswith("event: "):
                ev = line[7:]
            elif line.startswith("data: "):
                data = json.loads(line[6:])
        if ev:
            out.append((ev, data))
    return out


def _stream_ok(events):
    """Checks a Responses stream the way a client reads it and returns the final response object."""
    names = [e for e, _ in events]
    assert names[:1] == ["response.created"], f"the stream starts with {names[:2]}"
    assert names[-1] in ("response.completed", "response.incomplete"), f"the stream ends with {names[-1]}: {str(events[-1][1])[:300]}"
    assert [d.get("sequence_number") for _, d in events] == list(range(len(events))), "sequence numbers have gaps"
    assert all(d.get("type") == e for e, d in events), "an event's type differs from its name"
    final = events[-1][1]["response"]
    deltas = "".join(d["delta"] for e, d in events if e == "response.output_text.delta")
    assert deltas == final["output_text"], f"the pieces do not add up to the answer: {deltas[:120]!r} and {final['output_text'][:120]!r}"
    done = [d["item"] for e, d in events if e == "response.output_item.done"]
    assert done == final["output"], "the finished items differ from the final response's output"
    return final


def _token_call(r):
    calls = [i for i in r["output"] if i["type"] == "function_call"]
    assert calls, f"no function call came back: {[i['type'] for i in r['output']]}, text {r['output_text'][:200]!r}"
    for c in calls:
        assert c.get("call_id") and isinstance(json.loads(c["arguments"]), dict), f"a broken call: {c}"
    return calls


# ---- read ----

@check("api.responses")
def responses(x):
    """POST /v1/responses on a real model, whole and streamed; nothing is stored (store: false)."""
    x.need_model()
    body = {"model": "auto", "input": "Reply with the single word: ok", "store": False, "max_output_tokens": 1024}
    r = x.v1("/v1/responses", body)
    assert r.get("object") == "response" and r.get("status") in ("completed", "incomplete"), str(r)[:300]
    assert r.get("store") is False and (r.get("usage") or {}).get("output_tokens", 0) > 0, f"usage {r.get('usage')}, store {r.get('store')}"
    if r["status"] == "incomplete":
        x.lab.say("warn", f"  {r.get('model')} used all 1024 tokens without finishing (a thinking model?)")
    else:
        assert r["output_text"].strip(), "a completed answer without text"
    code, ctype, raw = x.raw("POST", "/v1/responses", {**body, "stream": True}, timeout=300)
    assert code == 200 and "event-stream" in ctype, f"{code} {ctype}: {raw[:200]!r}"
    final = _stream_ok(_sse(raw))
    x.lab.say("info", f"  {final['model']}: {final['usage']['output_tokens']} tokens streamed, {final['status']}")
    code, res = x.call("POST", "/v1/responses", {"model": "auto", "input": "hi", "previous_response_id": "resp_lab_test_unknown"})
    assert code == 404, f"an unknown previous_response_id returned {code}: {str(res)[:200]}"
    code, _, _ = _anon(x, "POST", "/v1/responses", b"{}")
    assert code == 401, f"/v1/responses without a token returned {code}"


@check("api.mcp-models")
def mcp_models(x):
    """The hand-off tools are offered over MCP, and list_models agrees with GET /v1/models, context sizes included."""
    names = {t["name"] for t in _mcp(x, "tools/list")["tools"]}
    miss = {"list_models", "start_chat", "chat_reply", "send_chat", "start_task"} - names
    assert not miss, "MCP lacks the tools " + ", ".join(sorted(miss))
    ms = _loaded(x)
    api = {m["id"]: m for m in x.ok("GET", "/v1/models")["data"]}
    for m in ms:
        a = api.get(m["model"])
        assert a, f"list_models names {m['model']} on {m['node']}, /v1/models does not"
        assert m["context"] > 0 and (a.get("context_length") or 0) > 0, f"no context size for {m['model']}: {m['context']}, {a.get('context_length')}"
    x.lab.say("info", "  " + "; ".join(f"{m['model']} on {m['node']}, context {m['context']}" for m in ms))


@check("security.prompt-captures-closed")
def captures_closed(x):
    """No API token, not even a full-access one, reads kept prompts; neither does a visitor."""
    for path in ("/api/calls", "/api/calls/cap_lab_test"):
        code, _ = x.call("GET", path)
        assert code in (401, 403), f"GET {path} with an API token returned {code}, expected a refusal"
        code, _, _ = _anon(x, "GET", path)
        assert code == 401, f"GET {path} without a sign-in returned {code}"


@check("security.notify-link-closed")
def notify_link_closed(x):
    """An unknown approval link gives the same "already used" page whether opened or pressed, without a sign-in, uncached
    and unframed. Two wrong codes per run stay far below the ten that slow an address down."""
    for method, data in (("GET", None), ("POST", b"")):
        code, h, text = _anon(x, method, "/act/ota_lab-test-not-a-link", data)
        assert code == 404 and "already used, has expired" in text, f"{method} /act returned {code}: {text[:200]!r}"
        assert "no-store" in (h.get("Cache-Control") or ""), f"the page may be cached: {h.get('Cache-Control')}"
        assert "<form" not in text and "<script" not in text, "the page of a dead link offers something to press or run"
    s = x.ok("GET", "/api/settings")
    pub, ntfy = s.get("notify_public_url") or "", s.get("notify_ntfy_url") or ""
    if s.get("notify_actions") and not (pub.startswith("https://") and re.match(r"https://|http://(localhost|127\.|\[::1\])", ntfy)):
        x.lab.say("warn", "  Approve from the notification is on, but the link address or the ntfy address is not https, so no buttons are sent")
    x.lab.say("info", f"  approve from the notification is {'on' if s.get('notify_actions') else 'off'} on this controller")


@check("security.oauth-return-closed")
def oauth_return_closed(x):
    """The OAuth return address has no sign-in, so it must refuse a made-up state and hand out no cookie (clearing one is fine)."""
    code, h, text = _anon(x, "GET", "/api/connectors/oauth/callback?code=lab-test&state=lab-test")
    on = x.ok("GET", "/api/settings").get("connector_oauth")
    want = "not valid any more" if on else "is off"
    assert code == 400 and want in text, f"the return address answered {code} (sign-in {'on' if on else 'off'}): {text[:300]!r}"
    ck = h.get("Set-Cookie") or ""
    assert not ck or "Max-Age=0" in ck, "a refused return set a cookie"


# ---- write ----

@check("api.responses-chain", "write")
def responses_chain(x):
    """previous_response_id continues a stored answer, on the controller's memory only: the follow-up reads a longer
    prompt than the question alone, and an answer made with store false cannot be continued."""
    x.need_model()
    first = x.v1("/v1/responses", {"model": "auto", "instructions": "Answer in one short sentence.", "max_output_tokens": 1024,
                                   "input": "My lab test code word is TAMARIND. Reply with: noted."})
    nxt = {"model": first["model"], "input": "Which code word did I give you?", "max_output_tokens": 1024}
    r = x.v1("/v1/responses", {**nxt, "previous_response_id": first["id"]})
    assert r.get("previous_response_id") == first["id"], r.get("previous_response_id")
    if not os.environ.get("OUTPOST_LAB_FAKE_MODEL"):
        alone = x.v1("/v1/responses", {**nxt, "store": False})
        assert r["usage"]["input_tokens"] > alone["usage"]["input_tokens"], f"the follow-up read {r['usage']['input_tokens']} tokens, the bare question {alone['usage']['input_tokens']}"
        if "tamarind" not in r["output_text"].lower():
            x.lab.say("warn", f"  {r['model']} got the earlier turn but did not use it: {r['output_text'][:120]!r}")
    unsaved = x.v1("/v1/responses", {"model": first["model"], "input": "Say ok.", "store": False, "max_output_tokens": 256})
    code, _ = x.call("POST", "/v1/responses", {**nxt, "previous_response_id": unsaved["id"]})
    assert code == 404, f"an answer made with store false could be continued ({code})"


def _small(model):
    """Under 4 billion parameters by its name: such a model may fail at the task itself, which is no fault of Outpost's."""
    size = re.search(r"(\d+(?:\.\d+)?)b\b", model.lower())
    return bool(size) and float(size.group(1)) < 4


@check("api.mcp-handoff", "write")
def mcp_handoff(x):
    """What Claude Code does with the hand-off tools: start_chat on every loaded model at once, collect each answer with
    chat_reply, ask one follow-up. The chats are plain ones marked as made by a tool, on the node asked for."""
    ms = _loaded(x)
    bad = _tool(x, "start_chat", {"prompt": "hi", "model": "lab-test-no-such-model"}, want_error=True)
    assert "list_models" in bad, f"an unknown model is not explained: {bad[:200]}"
    seen, started = set(), []
    for m in ms:
        if m["model"] in seen:
            continue
        seen.add(m["model"])
        t0 = time.time()
        text = _tool(x, "start_chat", {"prompt": f"({x.name}) Name three uses for a spare house brick, one line each.", "model": m["model"]})
        cid = re.search(r"chat_\w+", text)
        assert cid, f"start_chat gave no chat id: {text[:200]}"
        cid = cid.group(0)
        x.later(lambda cid=cid: x.call("DELETE", f"/api/chats/{cid}"), "delete hand-off chat")
        x.call("POST", f"/api/chats/{cid}/meta", {"title": f"{x.name} hand-off"})
        assert time.time() - t0 < 15, f"start_chat took {time.time() - t0:.0f} s; it must return before the answer"
        started.append((m, cid))
    for m, cid in started:
        answer = _reply(x, cid)
        assert m["model"] in answer, f"the answer is not from {m['model']}: {answer[-160:]!r}"
        ch = x.ok("GET", f"/api/chats/{cid}")
        last = ch["messages"][-1]
        assert ch.get("agent"), "the chat is not marked as started by a tool"
        assert not last.get("runs") and not last.get("reads"), f"an answer for a tool used tools itself: {last.get('reads')}"
        n = len((last.get("text") or "").strip())
        assert n or _small(m["model"]), f"{m['model']} on {m['node']} gave a blank answer"
        x.lab.say("info" if n else "warn", f"  {m['model']} on {m['node']}: {n} characters")
    cid = started[0][1]
    _tool(x, "send_chat", {"chat_id": cid, "text": "Which of the three is the safest? One line."})
    _reply(x, cid)
    assert len(x.ok("GET", f"/api/chats/{cid}")["messages"]) == 4, "the follow-up is not in the same chat"
    assert "no such chat" in _tool(x, "chat_reply", {"chat_id": "chat_labtestnone"}, want_error=True)


def _reply(x, cid, minutes=10):
    end = time.time() + minutes * 60
    while time.time() < end:
        t = _tool(x, "chat_reply", {"chat_id": cid, "wait_seconds": 30})
        if not t.startswith("Still ") and not t.startswith("No answer"):
            return t
    raise AssertionError(f"chat_reply gave no finished answer within {minutes} minutes")


def _pinned_get(x, path, pin):
    """GET over a connection whose certificate is checked before anything is sent: what comes back is run."""
    u = urllib.parse.urlsplit(x.lab.BASE)
    c = http.client.HTTPSConnection(u.hostname, u.port or 443, timeout=300, context=x.lab.CTX)
    c.connect()
    try:
        assert hashlib.sha256(c.sock.getpeercert(binary_form=True)).hexdigest() == pin, "the certificate changed during the run"
        c.request("GET", path)
        r = c.getresponse()
        return r.status, r.read()
    finally:
        c.close()


def _program(x, folder, pin):
    """The outpost program to run: OUTPOST_LAB_CLI, else the controller's own copy for this machine (as Add node serves it)."""
    own = os.environ.get("OUTPOST_LAB_CLI")
    if own:
        return own
    arch = {"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64"}.get(platform.machine().lower())
    plat = f"{sys.platform}-{arch}"
    code = urllib.parse.quote(x.ok("POST", "/api/tokens", {})["token"])  # a join code that is never used; it ends by itself within the hour
    st, want = _pinned_get(x, f"/install/sha256/{plat}?t={code}", pin)
    if st == 404:
        raise Skip(f"the controller has no Outpost program for {plat}; set OUTPOST_LAB_CLI to one")
    assert st == 200, f"/install/sha256 returned {st}: {want[:200]!r}"
    st, prog = _pinned_get(x, f"/install/bin/{plat}?t={code}", pin)
    assert st == 200 and hashlib.sha256(prog).hexdigest() == want.decode().strip().lower(), f"the program does not match its checksum ({st})"
    p = os.path.join(folder, "outpost")
    with open(p, "wb") as f:
        f.write(prog)
    os.chmod(p, 0o755)
    return p


@check("cli.launch", "write")
def launch(x):
    """`outpost launch` against the real controller and its real certificate, with a stand-in for each tool
    (testing/fake_coding_tool.py) that reads the settings where the real one does, trusts only what launch told it to
    trust, and makes one real call: an MCP tool without --local, a model call with it."""
    if sys.platform == "win32" or not x.lab.BASE.startswith("https://"):
        raise Skip("needs a Linux or macOS runner and an https controller")
    import fake_coding_tool
    u = urllib.parse.urlsplit(x.lab.BASE)
    http_probe = http.client.HTTPSConnection(u.hostname, u.port or 443, timeout=30, context=x.lab.CTX)
    http_probe.connect()
    pin = hashlib.sha256(http_probe.sock.getpeercert(binary_form=True)).hexdigest()
    http_probe.close()
    assert not x.lab.FINGERPRINT or pin == x.lab.FINGERPRINT, "the certificate changed during the run"
    local = x.model_ready()
    with tempfile.TemporaryDirectory(prefix="outpost-lab-") as tmp:
        prog = _program(x, tmp, pin)
        bin_dir, out = os.path.join(tmp, "bin"), os.path.join(tmp, "seen.json")
        os.mkdir(bin_dir)
        fake_coding_tool.install(bin_dir)
        drop = ("OUTPOST_", "ANTHROPIC_", "OPENCODE_", "CODEX_", "NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE")  # the runner's own secrets and settings
        env = {k: v for k, v in os.environ.items() if not k.startswith(drop)}
        # HOME and XDG_CONFIG_HOME: launch saves the certificate in the config folder, which must not be the runner's
        env.update(PATH=bin_dir + os.pathsep + env.get("PATH", ""), HOME=tmp, XDG_CONFIG_HOME=os.path.join(tmp, "config"), OUTPOST_CONTROLLER=x.lab.BASE,
                   OUTPOST_FINGERPRINT=pin, OUTPOST_TOKEN=x.lab.TOKEN, FAKE_TOOL_OUT=out, FAKE_TOOL_EXIT="7", ANTHROPIC_API_KEY="lab-test-must-be-removed")
        bad = []
        for tool in ("claude", "codex", "opencode"):
            for mode in ([], ["--local"]) if local else ([],):
                if os.path.exists(out):
                    os.remove(out)
                what = " ".join(["outpost launch", tool, *mode])
                r = subprocess.run([prog, "launch", tool, *mode, "--", "--lab-extra"], env=env, capture_output=True, text=True, timeout=400)
                if not os.path.exists(out):
                    bad.append(f"{what} did not start the tool (exit {r.returncode}): {r.stderr[-300:]}")
                    continue
                with open(out) as f:
                    s = json.load(f)
                if not s["ok"]:
                    bad.append(f"{what}: the tool could not use the controller: {s.get('error')}")
                    continue
                reply = s["reply"]
                good = {"mcp": '"structuredContent"', "anthropic": '"usage"', "chat": '"choices"', "responses": "event: response.completed"}[s["kind"]]
                problems = [w for w, wrong in (
                    ("the wrong API was used: " + s["kind"], (s["kind"] == "mcp") == bool(mode)),
                    (f"no {good} in the reply: {reply[-200:]!r}", good not in reply and "response.incomplete" not in reply),
                    ("the token is on the command line", s["token_on_command_line"]),
                    (f"the tool can read {s['token_vars']}", s["token_vars"] != ["OUTPOST_LAUNCH_TOKEN"]),
                    ("the tool's own arguments were lost", "--lab-extra" not in s["args"]),
                    (f"the tool's exit code 7 became {r.returncode}", r.returncode != 7)) if wrong]
                if problems:
                    bad.append(what + ": " + ", ".join(problems))
                else:
                    x.lab.say("info", f"  {what}: {s['kind']} call answered")
        if not local:
            x.lab.say("warn", "  no model loaded: --local was not tried")
        assert not bad, "; ".join(bad)


@check("admin.keep-exact-prompts", "write")
def keep_exact_prompts(x):
    """Keep exact prompts on a real chat: the answer points at its kept call, which holds the exact message, the model's
    reply and no cache key; turning the setting off drops it. If the owner keeps prompts already, the setting is left alone."""
    from .live_util import set_setting, wait_answer
    x.admin("GET", "/api/calls")  # skips without the admin password
    ms = _loaded(x)
    was = x.ok("GET", "/api/settings").get("keep_calls") or 0
    if not was:
        set_setting(x, "keep_calls", 10)
    word = "MARZIPAN-" + x.run_id
    cid = x.ok("POST", "/api/chats", {"text": f"({x.name}) Repeat this word once: {word}", "node": ms[0]["node_id"]})["id"]
    x.later(lambda: x.call("DELETE", f"/api/chats/{cid}"), "delete chat")
    _, a = wait_answer(x, cid, 0)
    assert a.get("calls"), "the answer does not point at a kept call"
    rows = {r["id"]: r for r in x.admin("GET", "/api/calls")["calls"]}
    assert set(a["calls"]) <= set(rows), f"the answer's calls {a['calls']} are not in the list"
    row = json.dumps(rows[a["calls"][-1]])
    assert word not in row, "the list shows prompt text; only an opened call may"
    kept = [x.admin("GET", f"/api/calls/{i}") for i in a["calls"]]
    assert any(word in json.dumps(k["request"]) for k in kept), "no kept call holds the message"
    last = kept[-1]
    assert (last.get("reply") or {}).get("text", "").strip() and last.get("model"), f"the kept call has no reply or model: {str(last)[:200]}"
    for k in kept:
        assert isinstance(k["request"], dict) and not k["request"].get("kv"), "the kept call holds the chat cache's name or key"
    code, _ = x.call("GET", f"/api/calls/{a['calls'][0]}")
    assert code in (401, 403), f"an API token read a kept prompt ({code})"
    if was:
        x.lab.say("info", f"  the owner keeps {was} calls already: Off was not tried")
        return
    x.ok("POST", "/api/settings", {"keep_calls": 0})
    assert not x.admin("GET", "/api/calls")["calls"], "Off left kept calls behind"
    x.admin("GET", f"/api/calls/{a['calls'][0]}", want=404)


@check("admin.connector-oauth-guard", "write")
def connector_oauth_guard(x):
    """OAuth sign-in switched on for a moment: a connector on plain http elsewhere in the network cannot start a sign-in, and
    says why. With OUTPOST_LAB_OAUTH_URL (an MCP server on the internet that wants OAuth) it also reads that server's real
    sign-in details up to the page a person would see. That step may register Outpost there, so it only runs when set."""
    from .live_util import set_setting

    def start(cid, timeout=60):
        code, raw = x.admin_raw("POST", f"/api/connectors/{cid}/oauth/start", {}, timeout=timeout)
        return code, json.loads(raw or b"{}")

    def add(url):
        r = x.admin("POST", "/api/connectors", {"name": x.name, "url": url})
        x.later(lambda: x.admin("DELETE", f"/api/connectors/{r['id']}"), "delete connector")
        return r["id"]
    host = urllib.parse.urlsplit(x.lab.BASE).hostname
    x.admin("GET", "/api/connectors")  # skips without the admin password, before anything is changed
    set_setting(x, "connector_oauth", True)
    cid = add(f"http://{host}:9/mcp")  # the discard port: nothing answers there
    # Only a connector on the controller itself may use http; from the local rig that is what this one is.
    why = "did not answer" if host in ("127.0.0.1", "localhost", "::1") else "https"
    code, res = start(cid)
    assert code == 400 and why in (res.get("error") or ""), f"start returned {code}: {res}"
    real = os.environ.get("OUTPOST_LAB_OAUTH_URL")
    if not real:
        x.lab.say("info", "  a real sign-in service was not tried (OUTPOST_LAB_OAUTH_URL is not set)")
        return
    code, res = start(add(real), 90)
    assert code == 200, f"the real server's sign-in could not start ({code}): {res.get('error')}"
    q = urllib.parse.parse_qs(urllib.parse.urlsplit(res["url"]).query)
    assert res["url"].startswith("https://") and q.get("code_challenge_method") == ["S256"] and q.get("state") and q.get("client_id"), f"a sign-in address without PKCE, state or client: {sorted(q)}"
    assert q["redirect_uri"][0].endswith("/api/connectors/oauth/callback"), q["redirect_uri"]
    x.lab.say("info", f"  {urllib.parse.urlsplit(real).hostname}: sign-in page at {res['host']}, ready for a person")


# ---- live ----

@check("live.responses-tools", "live")
def responses_tools(x):
    """The loop Codex runs, on every node with a chat model: the model is made to call a function, gets its result through
    previous_response_id, and answers from it. A model under 4 billion parameters that makes no call or ignores the result is a
    warning; when no model gets through the whole loop the check is skipped, not passed."""
    from .live_util import need_live
    need_live(x)
    tool = {"type": "function", "name": "read_meter", "description": "Reads a meter in the cellar and returns its value.",
            "parameters": {"type": "object", "properties": {"meter": {"type": "string", "enum": ["water", "gas"]}}, "required": ["meter"]}}
    bad, seen, done = [], set(), 0
    for m in _loaded(x):
        if m["model"] in seen:
            continue
        seen.add(m["model"])
        try:
            code, _, raw = x.raw("POST", "/v1/responses", {"model": m["model"], "stream": True, "tools": [tool], "tool_choice": "required", "max_output_tokens": 2048,
                                 "input": "What does the water meter in the cellar read now? Use the tool."}, timeout=600)
            assert code == 200, f"HTTP {code}: {raw[:200]!r}"
            r = _stream_ok(_sse(raw))
            if _small(m["model"]) and not any(o["type"] == "function_call" for o in r["output"]):
                x.lab.say("warn", f"  {m['model']} (small) made no call: {r.get('output_text', '')[:120]!r}")
                continue
            call = _token_call(r)[0]
            assert call["name"] == "read_meter" and json.loads(call["arguments"]).get("meter") in ("water", "gas"), f"a wrong call: {call}"
            r2 = x.v1("/v1/responses", {"model": m["model"], "tools": [tool], "previous_response_id": r["id"], "max_output_tokens": 2048,
                                        "input": [{"type": "function_call_output", "call_id": call["call_id"], "output": "48213 litres"}]}, timeout=600)
            text = re.sub(r"(?<=\d)[,. \u00a0\u202f](?=\d{3})", "", r2["output_text"])
            if "48213" in text:
                done += 1
                x.lab.say("info", f"  {m['model']} on {m['node']}: called the tool and answered from it")
            elif _small(m["model"]):
                x.lab.say("warn", f"  {m['model']} (small) called the tool but did not use the result: {r2['output_text'][:120]!r}")
            else:
                raise AssertionError(f"the answer does not use the tool's result: {r2['output_text'][:200]!r}, status {r2['status']}")
        except AssertionError as e:
            bad.append(f"{m['model']} on {m['node']}: {e}")
    assert not bad, "; ".join(bad)
    if not done:
        raise Skip("no loaded model got through the loop, and all of them are under 4 billion parameters")


ROUTE_LINE = re.compile(r"routing model: chat (\S+) -> (\w+) (\S*) ?\((\d+)% sure, ([^)]+)\)")


@check("live.route-decision", "live")
def route_decision(x):
    """With a decision model in the library: a project chat with one thread, and a message that belongs in it. The controller's
    log must show the routing model's pick for that message, and a sure pick must be that thread. The first message may find
    the model still being copied to a node, so it asks up to four times over about ten minutes."""
    from .live_util import need_live, new_chat, send, wait_answer
    from .live_projects import _project
    from lab_features import _controller_log
    lib = [m for m in x.ok("GET", "/api/models").get("models") or [] if m.get("decision") and m.get("status") == "ready"]
    if not lib:
        raise Skip("no decision model in the library (Models, Add a model: Nemotron 3.5 Decision 8B)")
    need_live(x)
    if _controller_log(x.lab) is None:
        raise Skip("needs OUTPOST_LAB_PASSWORD to read the controller's log")
    pid = _project(x, "routing")
    cid, _, _ = new_chat(x, "routing", "Hello. We will plan a garden here. Just say hello back.", project_id=pid)
    r = x.ok("POST", "/api/chats", {"project_id": pid, "parent_id": cid, "node": "auto",
                                    "text": "Compare drip and sprinkler irrigation for the vegetable beds, in three short lines."}, timeout=120)
    th = r["id"]
    x.call("POST", f"/api/chats/{th}/meta", {"title": "Irrigation for the vegetable beds"})
    wait_answer(x, th, 0)

    def picks():
        return [m for m in ROUTE_LINE.finditer(_controller_log(x.lab)) if m.group(1) == cid]
    for i, text in enumerate(("For the irrigation comparison: also take into account that our water pressure is low.",
                              "And the irrigation comparison should mention what each costs per bed.",
                              "One more for the irrigation thread: we are away for two weeks in July.",
                              "The irrigation comparison also has to work with a rain barrel.")):
        before = len(picks())  # the greeting, or a message before this one, may have a pick of its own
        send(x, cid, text)
        if len(picks()) > before:
            _, choice, tid, sure, took = picks()[-1].groups()
            x.lab.say("info", f"  {lib[0]['name']}: {choice} {'(the right thread) ' if tid == th else ''}{sure}% sure in {took}, message {i + 1}")
            assert int(sure) < 80 or tid == th, f"the routing model is {sure}% sure of {choice} {tid}, the message belongs in {th}"
            return
        time.sleep(120)
    raise AssertionError("the routing model made no pick for four messages; the controller's log says why (\"routing model: no pick\"), or the model is not on a node yet")
