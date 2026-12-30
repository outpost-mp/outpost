# Threads pane "Needs you" marker: a thread whose last answer asks the owner something shows the
# amber waiting icon and the line "Needs you". The stub answers never end with a question, so the
# list response is edited in the browser (the Go test TestListChatsMarksWaitingThreads covers the
# server side). Light, dark and phone shots in $OUTPOST_E2E_DIR/shots/waitmark/.
import asyncio, json, os
from playwright.async_api import async_playwright
from pwlaunch import launch
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
OUT = E + "shots/waitmark/"
os.makedirs(OUT, exist_ok=True)
U = "https://127.0.0.1:18460"
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(r => r.json())"

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        for name, scheme, vp in (("light", "light", (1440, 860)), ("dark", "dark", (1440, 860)), ("phone", "dark", (390, 800))):
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": vp[0], "height": vp[1]}, color_scheme=scheme, device_scale_factor=2)
            pg = await ctx.new_page()
            await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#chat-text")
            pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Waiting " + name}]))["id"]
            await pg.goto(U + "/#/projects/" + pid)
            await pg.wait_for_selector("#chat-text")
            await pg.fill("#chat-text", "Please review the README and tell me what to add")
            await pg.click("#chat-send")
            th = ""  # a new thread does not open by itself: the list says which one was started
            for _ in range(300):
                th = await pg.evaluate("(p) => fetch('/api/chats?project=' + p).then((r) => r.json()).then((l) => ((l.find((c) => c.parent_id && !c.busy) || {}).id || ''))", pid)
                if th: break
                await pg.wait_for_timeout(100)
            async def mark(route):
                r = await route.fetch(); data = await r.json()
                for m in data:
                    if m["id"] == th: m["waiting"] = True; m["state"] = "needs"; m["line"] = "Needs you: which section first?"; m["busy"] = ""
                await route.fulfill(response=r, body=json.dumps(data))
            await pg.route("**/api/chats?project=*", mark)
            await pg.goto(U + "/#/projects/" + pid)
            await pg.reload()
            await pg.wait_for_selector(".pj-conv-row", state="attached")
            if not await pg.locator(".pj-conv-row").first.is_visible():
                await pg.click("#pj-threads-btn")
            for _ in range(100):
                if await pg.locator(".pj-conv-row .pj-row-m.needs").count() == 1: break
                await pg.wait_for_timeout(100)
            assert await pg.locator(".pj-conv-row .pj-row-m.needs").count() == 1, "one waiting row"
            assert "Needs you" in await pg.inner_text(".pj-conv-row .pj-row-m.needs")
            await pg.screenshot(path=OUT + name + ".png")
            await pg.unroute_all(behavior="ignoreErrors")  # a poll still in the route handler must not fail the close (WebKit)
            await ctx.close()
        await b.close()
    print("ok")
asyncio.run(main())
