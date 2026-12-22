# README screenshots: retakes the eight dark-mode images in docs/images/ from the local rig
# (stub Claude, fake model), at 1280x800 and deviceScaleFactor 2.5 (3200x2000 files,
# sharp when GitHub or a browser zooms in; a wider viewport only adds empty margins, since the chat column has a fixed width). Run on a fresh rig:
#   OUTPOST_E2E_DIR=$PWD/testing/e2e/run python3 testing/e2e/shots.py [out-dir]
# out-dir defaults to $OUTPOST_E2E_DIR/shots/readme/; pass docs/images to replace the committed ones.
# The Nodes shot copies the rig's one node in the browser (manynodes.py), so names are examples.
# Not a test: run_all.sh leaves it out of the nightly set.
import asyncio, os, re, sys
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
from manynodes import many
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
OUT = (sys.argv[1] if len(sys.argv) > 1 else E + "shots/readme").rstrip("/") + "/"
os.makedirs(OUT, exist_ok=True)
U = "https://127.0.0.1:18460"
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(r => r.json())"

async def wait_status(pg, words, timeout=180):
    t = ""
    for _ in range(timeout * 2):
        t = await pg.inner_text("#tv-status")
        if any(w in t for w in words):
            return t
        await pg.wait_for_timeout(500)
    raise SystemExit(f"timed out waiting for {words}; status {t!r}")

async def until(pg, expr, timeout=60000):
    for _ in range(timeout // 200):
        if await pg.evaluate(f"() => {{ try {{ return !!({expr}); }} catch (e) {{ return false; }} }}"):
            return
        await pg.wait_for_timeout(200)
    raise SystemExit("timed out: " + expr)

async def shot(pg, name):
    await pg.wait_for_timeout(800)
    await pg.screenshot(path=OUT + name + ".png")
    print("saved", OUT + name + ".png")

async def main():
    async with async_playwright() as p:
        b = await launch(p)
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 800}, color_scheme="dark", device_scale_factor=2.5)
        pg = await ctx.new_page()
        errors = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text"); await pg.wait_for_timeout(1500)

        # 0. A plain chat answer (the fake model's markdown sample, without its must-stay-text HTML line), scrolled to the top
        await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#chat-text")
        await pg.fill("#chat-text", "readme sample: what should I do with onions that are about to go bad")
        await pg.click("#chat-send")
        await pg.wait_for_selector("#chat-msgs > .chat-answer .chat-text.md", timeout=60000); await pg.wait_for_timeout(1500)
        await pg.evaluate("$('chat-msgs').scrollTop = 0")
        await shot(pg, "chat-dark")

        # 1. Chat in Task mode with its options open
        await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#chat-text")
        await pg.click("#pj-mode [data-mode=task]"); await pg.wait_for_timeout(500)
        opts = pg.locator("text=Change options >> visible=true")
        if await opts.count():
            await opts.first.click()
        await shot(pg, "task-mode-dark")

        # 2. A plan waiting for approval
        await pg.fill("#chat-text", "Build a word counter CLI. ask me first about the details.")
        await pg.click("#chat-send")
        await wait_status(pg, ["Has questions"])
        await pg.wait_for_timeout(800)
        await pg.click(".opt >> text=Python"); await pg.click(".opt >> text=Case-insensitive"); await pg.click(".opt >> text=Top-N limit")
        await pg.click("[data-act=task-answer]")
        await wait_status(pg, ["Plan ready"])
        await pg.wait_for_timeout(800)
        # open the task as a full page, as a reader would after "Review plan"
        await pg.click("#chat-pane-full"); await pg.wait_for_timeout(1500)
        await pg.locator(".plan-steps summary >> visible=true").nth(1).click()
        await pg.locator("[data-act=task-approve] >> visible=true").first.scroll_into_view_if_needed()
        await shot(pg, "plan-dark")

        # 3. The task working
        await pg.locator("[data-act=task-approve] >> visible=true").first.click()
        await wait_status(pg, ["Working"])
        await pg.wait_for_timeout(4000)
        await shot(pg, "task-working-dark")
        await wait_status(pg, ["Done"])

        # 4. A project with its conversation and Threads panel
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Word tools"}]))["id"]
        await pg.goto(U + "/#/projects/" + pid); await pg.wait_for_selector("#chat-text")
        await pg.fill("#chat-text", "Please review the README and tell me what to add")
        await pg.click("#chat-send")
        await until(pg, f"/^#\\/projects\\/{pid}\\/pane\\/chat_/.test(location.hash)")
        await until(pg, "chatCur && chatCur.messages.some((m) => (m.threads || []).length)")
        await pg.wait_for_timeout(4000)
        await pg.goto(U + "/#/projects/" + pid); await pg.wait_for_timeout(2500)
        await shot(pg, "project-dark")

        # 5. Models
        await pg.goto(U + "/#/models"); await pg.wait_for_timeout(2500)
        # the rig's stub model files are a few bytes long, so the file check flags them; that chip says nothing about the app
        await pg.evaluate("document.querySelectorAll('details.holders.chk').forEach((e) => e.remove())")
        await shot(pg, "models-dark")

        # 6. Settings, Tasks section
        await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(2000)
        sec = pg.locator("[data-sec=tasks], a:has-text('Tasks')")
        if await sec.count():
            await sec.first.click(); await pg.wait_for_timeout(1000)
        await shot(pg, "settings-dark")

        # 7. Nodes, with the rig's node copied to six in the browser
        async def route(r):
            resp = await r.fetch(); st = await resp.json(); await r.fulfill(response=resp, json=many(st, 6))
        await ctx.route("**/api/state/events*", lambda r: r.abort())
        await ctx.route("**/api/state", route)
        await ctx.route(re.compile(r".*/api/nodes/[^/]+x\d+/events$"), lambda r: r.fulfill(json={"events": []}))
        await pg.goto(U + "/#/nodes"); await pg.reload(); await pg.wait_for_timeout(3000)
        notnow = pg.locator("button:has-text('Not now')")
        if await notnow.count():
            await notnow.first.click(); await pg.wait_for_timeout(800)
        await shot(pg, "nodes-dark")

        print("page errors:", errors or "none")
        await b.close()
asyncio.run(main())
