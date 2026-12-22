# outpost launch, as seen in the browser: a stand-in for Claude Code (testing/fake_coding_tool.py), started by the real
# program with an MCP only token, hands a request to the cluster with start_chat; the chat then shows in the web UI with its
# question and the local model's answer. Also: a Chat only token is refused for the hand-off tools with the right advice and
# works with --local, and a tool that is not installed is named. The six tool and mode pairs are in the lab check cli.launch.
import asyncio, hashlib, http.cookiejar, json, os, ssl, subprocess, sys, tempfile, urllib.request
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), ".."))
import fake_coding_tool
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.path.abspath(os.environ.get("OUTPOST_E2E_DIR", ".")) + "/"
S = E + "shots/launch/"
os.makedirs(S, exist_ok=True)
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
op = urllib.request.build_opener(urllib.request.HTTPSHandler(context=ssl._create_unverified_context()), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

def call(method, path, body=None):
    r = urllib.request.Request(U + path, json.dumps(body).encode() if body is not None else None, {"Content-Type": "application/json"}, method=method)
    return json.loads(op.open(r, timeout=30).read() or b"null")

async def main():
    call("POST", "/api/login", {"password": pw})
    mcp, chat = (call("POST", "/api/apitokens", {"name": "launch " + s, "scope": s}) for s in ("mcp", "chat"))
    tmp = tempfile.mkdtemp()
    fake_coding_tool.install(tmp)
    pin = hashlib.sha256(ssl.PEM_cert_to_DER_cert(ssl.get_server_certificate(("127.0.0.1", 18460)))).hexdigest()
    env = {k: v for k, v in os.environ.items() if not k.startswith(("OUTPOST_", "ANTHROPIC_", "NODE_EXTRA_CA_CERTS"))}
    env.update(PATH=tmp + os.pathsep + env["PATH"], HOME=tmp, XDG_CONFIG_HOME=tmp + "/config", OUTPOST_CONTROLLER=U, OUTPOST_FINGERPRINT=pin, FAKE_TOOL_OUT=tmp + "/seen.json")

    def run(*args, **more):
        if os.path.exists(tmp + "/seen.json"): os.remove(tmp + "/seen.json")
        r = subprocess.run([E + "outpost", "launch", *args], env={**env, **more}, capture_output=True, text=True, timeout=90)
        seen = json.load(open(tmp + "/seen.json")) if os.path.exists(tmp + "/seen.json") else None
        return r, seen
    cid = ""
    try:
        ask = "Handed over by launch.py: explain what a hash map is"
        r, seen = run("claude", OUTPOST_MCP_TOKEN=mcp["token"], FAKE_TOOL_CALL=json.dumps({"name": "start_chat", "arguments": {"prompt": ask, "model": "tiny-test"}}))
        assert r.returncode == 0 and seen and seen["ok"], (r.stderr, seen)
        assert not seen["token_on_command_line"] and seen["token_vars"] == ["OUTPOST_LAUNCH_TOKEN"], seen
        assert "full access" not in r.stderr, "an MCP only token needs no warning: " + r.stderr
        res = json.loads(seen["reply"])["result"]
        assert not res["isError"], res
        cid = res["content"][0]["text"].split("Started chat ")[1].split(";")[0]
        # the wrong kind of token: refused before the tool starts, with what to do about it
        r, seen = run("claude", OUTPOST_MCP_TOKEN=chat["token"])
        assert r.returncode != 0 and seen is None and "MCP only" in r.stderr, (r.returncode, r.stderr)
        r, seen = run("claude", "--local", "--model", "tiny-test", OUTPOST_CHAT_TOKEN=chat["token"])
        assert r.returncode == 0 and seen["ok"] and seen["kind"] == "anthropic" and seen["model"] == "tiny-test", (r.stderr, seen)
        assert "4096 token context" in r.stderr, "the small context is pointed out: " + r.stderr
        os.remove(tmp + "/opencode")
        r, seen = run("opencode", OUTPOST_MCP_TOKEN=mcp["token"], PATH=tmp)
        assert r.returncode != 0 and "opencode is not installed" in r.stderr, (r.returncode, r.stderr)

        async with async_playwright() as p:
            b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
            errors = []
            pg = await b.new_page(ignore_https_errors=True, viewport={"width": 1360, "height": 900})
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
            await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]"); await pg.wait_for_selector("#chat-text")
            await pg.goto(U + "/#/chat/" + cid)
            await pg.wait_for_selector("#chat-msgs >> text=" + ask)
            await pg.wait_for_selector("#chat-msgs > .chat-answer[data-mid] >> text=A hash map stores values under keys", timeout=40000)
            assert await pg.locator(f"#side-tasks [href*='{cid}'], #side-tasks [data-chat='{cid}'], #side-tasks [data-id='{cid}']").count() > 0, "the chat is in the sidebar"
            await pg.screenshot(path=S + "handed-over.png")
            assert not errors, errors
            await b.close()
    finally:
        if cid: call("DELETE", "/api/chats/" + cid)
        for t in (mcp, chat): call("DELETE", "/api/apitokens/" + t["id"])
    print("launch ok")
asyncio.run(main())
