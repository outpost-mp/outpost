# What a first-time user ran into (docs/roadmap/new-user-walkthrough.md): buttons that need a text say so, a chat with
# nothing to answer it says why and who can fix it, steps only an admin can do are not offered to others, and
# Check cluster has no link test with one node. States the rig cannot be in are set on the page's own `state`.
import asyncio, os
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/newuser/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

READY = """([nodes, ops, role]) => {
  const was = [state, me];
  state = { ...state, nodes, ops, has_claude_key: false, has_openrouter_key: false }; me = { ...me, role };
  const out = { none: chatNothingReady(), text: chatNothingReadyText(), card: setupCardHTML() };
  [state, me] = was;
  return out;
}"""
EMPTY = {"id": "a", "name": "alpha", "online": True, "heartbeat": {}}

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900})
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/")
        await pg.fill("#pw", pw); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#side-tasks"); await pg.wait_for_function("() => !!state && !!me")

        async def ready(nodes, ops={}, role="admin"):
            r = await pg.evaluate(READY, [nodes, ops, role])
            assert r["none"], (nodes, role)
            return r
        r = await ready([])
        assert "Add one on the Nodes page" in r["text"], r["text"]
        r = await ready([], role="user")
        assert "Ask an admin" in r["text"] and "<button class" not in r["card"] and "API key" not in r["card"], r
        assert "Start one of your nodes" in (await ready([{**EMPTY, "online": False}]))["text"]
        r = await ready([EMPTY])
        assert "Load model" in r["text"] and "Pick a model for" in r["card"], r
        r = await ready([EMPTY], role="user")
        assert "Ask an admin to load one" in r["text"] and "Pick a model for" not in r["card"], r
        now = await pg.evaluate("() => new Date().toISOString()")
        op = {"a": {"op": "model.fetch", "state": "downloading", "updated": now, "bytes_total": 100, "bytes_done": 10}}
        assert "still being downloaded" in (await ready([EMPTY], op))["text"]

        # A task whose tests were skipped offers them once a node allows commands.
        acts = await pg.evaluate("""() => [0, 1].map((n) => resultActions({ id: 't', status: 'done', test_status: 'skipped', exec_nodes: n, plan: { test_command: 'x' } }, { round: 1 }, true))""")
        assert "Run the tests" not in acts[0] and "Run the tests" in acts[1], acts

        await pg.goto(U + "/#/settings"); await pg.click("#set-nav [data-sec=sec]")
        await pg.fill("#tok-name", ""); await pg.click("#tok-create")
        await pg.wait_for_selector("text=Give the token a name first")
        assert await pg.evaluate("() => document.activeElement.id") == "tok-name", "the cursor goes to the empty box"
        assert await pg.inner_text("#set-nav [data-sec=ui]") == "Display and alerts"

        await pg.goto(U + "/#/nodes"); await pg.click("#btn-check")
        await pg.wait_for_selector("#modal-check:not(.hidden)"); await pg.wait_for_timeout(1000)
        online = await pg.evaluate("() => state.nodes.filter((n) => n.online).length")
        for sel in ["#check-links-box", "#check-links-test"]:
            assert await pg.is_visible(sel) == (online > 1), f"{sel} with {online} node(s) online"
        assert "-0.0 s" not in await pg.inner_text("#check-body")
        await pg.screenshot(path=S + "check.png")
        assert not errs, errs
        await b.close()
        print("newuser ok")

asyncio.run(main())
