# Project chat routing with a decision model (decide.go, node_decide.go): a stub decision model is uploaded to the library
# (Models shows it as Routing, the chat model picker does not offer it) and copied to the node by itself. Then the project
# chat's model wrongly answers a follow-up with a new task: when the routing model is 93% sure the message belongs in the
# existing thread it goes there, no task starts and the answer says so; at 55% the chat model's task stands.
# The stub's rules are in fake_llama_server.py (decide, "routing sample"). Removes the project and the model again.
import asyncio, http.cookiejar, json, os, ssl, time, urllib.request
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/routedecide/"
os.makedirs(S, exist_ok=True)
U = "https://127.0.0.1:18460"
MODEL = "tiny-decision"
pw = open(E + "pw.txt").read().strip()
op = urllib.request.build_opener(urllib.request.HTTPSHandler(context=ssl._create_unverified_context()), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

def call(method, path, body=None, raw=None):
    data = raw if raw is not None else json.dumps(body).encode() if body is not None else None
    r = urllib.request.Request(U + path, data, {"Content-Type": "application/json" if raw is None else "application/octet-stream"}, method=method)
    return json.loads(op.open(r, timeout=30).read() or b"null")

def until(what, test, timeout=60):
    end = time.time() + timeout
    while time.time() < end:
        got = test()
        if got: return got
        time.sleep(0.3)
    raise AssertionError("timed out: " + what)

def say(cid, text):
    """Sends text to the project chat and returns the finished answer."""
    n = len(call("GET", "/api/chats/" + cid)["messages"])
    call("POST", f"/api/chats/{cid}/messages", {"text": text})
    def done():
        ch = call("GET", "/api/chats/" + cid)
        return not ch.get("busy") and len(ch["messages"]) >= n + 2 and ch["messages"][n + 1]
    return until("the answer to " + text, done)

def picks(cid):
    return [l for l in open(E + "ctl.log", encoding="utf-8", errors="replace") if f"routing model: chat {cid} ->" in l]

def thread_msgs(th):
    return [m["text"] for m in call("GET", "/api/chats/" + th)["messages"] if m["role"] == "user"]

async def main():
    call("POST", "/api/login", {"password": pw})
    gguf = b"GGUF" + bytes(4096)
    if any(m["name"] == MODEL for m in call("GET", "/api/models")["models"]): call("DELETE", "/api/models/" + MODEL)
    up = call("POST", "/api/models/upload", {"name": MODEL, "files": [{"name": MODEL + ".gguf", "size": len(gguf)}]})
    assert up["name"] == MODEL, up
    call("PUT", f"/api/models/{MODEL}/upload/0?offset=0", raw=gguf)
    until("the model is ready", lambda: any(m["name"] == MODEL and m["status"] == "ready" for m in call("GET", "/api/models")["models"]))
    pid = call("POST", "/api/projects", {"name": "Routing"})["id"]
    try:
        # A thread to route to; this message also makes the controller copy the model to the node.
        cid = call("POST", "/api/chats", {"project_id": pid, "node": "auto", "text": "Please review the README and tell me what to add"})["id"]
        th = until("the project chat starts a thread", lambda: next((m["threads"][0] for m in call("GET", "/api/chats/" + cid)["messages"] if m.get("threads")), None))
        until("the project chat is done", lambda: not call("GET", "/api/chats/" + cid).get("busy") and not call("GET", "/api/chats/" + th).get("busy"))
        until("the node has the model", lambda: any(m["name"] == MODEL for m in (call("GET", "/api/state")["nodes"][0]["hello"].get("models") or [])))
        assert not call("GET", "/api/state")["nodes"][0]["heartbeat"].get("loaded_model", "") == MODEL, "the decision model must not take the chat model's place"

        sure = say(cid, "Routing sample: this is about the README, it needs install steps too")
        until("the controller logs its pick", lambda: picks(cid))
        assert f"-> thread {th} (93% sure" in picks(cid)[-1], picks(cid)
        assert not sure.get("tasks"), f"a task was started although the message belongs in a thread: {sure}"
        assert sure.get("threads") == [th] and "93% sure" in (sure.get("note") or ""), sure
        until("the thread gets the message", lambda: any("install steps" in t for t in thread_msgs(th)))
        assert [c["id"] for c in call("GET", "/api/chats?project=" + pid) if c.get("parent_id")] == [th], "a second thread was started"

        before = len(thread_msgs(th))
        unsure = say(cid, "Routing sample: maybe this is about the README")
        until("the second pick", lambda: len(picks(cid)) >= 2)
        assert "(55% sure" in picks(cid)[-1], picks(cid)
        own = unsure.get("threads") or []
        assert len(own) == 1 and own != [th], f"below 80% the chat model's task must stand, in a thread of its own: {unsure}"
        assert any(m.get("tasks") for m in call("GET", "/api/chats/" + own[0])["messages"]), "that thread has no task"
        assert len(thread_msgs(th)) == before, "an unsure pick reached the thread"

        async with async_playwright() as p:
            b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
            errors = []
            for scheme, vp in (("light", (1440, 900)), ("dark", (390, 844))):
                ctx = await b.new_context(ignore_https_errors=True, viewport={"width": vp[0], "height": vp[1]}, color_scheme=scheme)
                pg = await ctx.new_page()
                pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
                await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]"); await pg.wait_for_selector("#chat-text")
                names = await pg.evaluate("fetch('/v1/models').then(r => r.json()).then(r => (r.data || []).map((m) => m.id))")
                assert MODEL not in names, f"the decision model is offered as a chat model: {names}"
                await pg.goto(U + "/#/models")
                row = pg.locator("#models-list tr", has_text=MODEL).first
                await row.wait_for()
                assert await row.locator(".mtag", has_text="Routing").count() == 1, "Models marks it as Routing"
                await pg.goto(U + "/#/projects/" + pid)
                card = pg.locator(f"#chat-msgs [data-thread='{th}']")
                await card.nth(1).wait_for()  # the first answer's card and the routed one's
                assert "[start task]" not in await pg.inner_text("#chat-msgs")
                assert await pg.evaluate("document.documentElement.scrollWidth <= window.innerWidth"), "the page is wider than the window"
                await pg.screenshot(path=S + f"project-{scheme}-{vp[0]}.png")
                await ctx.close()
            await b.close()
            assert not errors, errors
    finally:
        for t in call("GET", "/api/tasks") or []:
            if t.get("project_id") == pid:
                try: call("POST", f"/api/tasks/{t['id']}/cancel", {})
                except urllib.error.HTTPError: pass  # it ended by itself
        call("DELETE", "/api/projects/" + pid)
        call("DELETE", "/api/models/" + MODEL)
    print("routedecide ok")
asyncio.run(main())
