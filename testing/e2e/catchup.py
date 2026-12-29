# Away from a project chat and back: two posts that came meanwhile (two threads, then one of them again) become one "While you were away" list, the posts are
# folded under it and open again; and a question nobody looked at goes out
# as a notification.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
OUT = E + "shots/catchup/"
os.makedirs(OUT, exist_ok=True)
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(r => r.json())"
GET = "(u) => fetch(u).then((r) => r.json())"

async def run():
    async with async_playwright() as p:
        b = await launch(p, args=["--no-sandbox"])
        errors = []
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900}, color_scheme="dark")
        pg = await ctx.new_page(); pg.set_default_timeout(30000)
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Away"}]))["id"]
        await pg.goto(U + "/#/projects/" + pid); await pg.wait_for_selector(".pj-starter")
        async def say(text):
            await pg.fill("#chat-text", text); await pg.click("#chat-send")
        async def idle(n):
            await pg.wait_for_function("(n) => chatCur && !chatCur.busy && chatCur.messages.length >= n", arg=n)
        notes = lambda: pg.evaluate("() => fetch('/api/notifications?since=0').then((r) => r.json()).then((x) => JSON.stringify(x))")
        await say("Hello there"); await idle(2)
        chat = await pg.evaluate("() => chatCur.id")
        # leave: another page of Outpost, while two pieces of work come back one after the other
        await pg.mouse.move(400, 300)
        await pg.evaluate(POST, [f"/api/chats/{chat}/messages", {"text": "Compare the stores and review the README"}])
        await pg.goto(U + "/#/models")
        async def reports(n):
            for _ in range(80):
                c = await pg.evaluate(GET, "/api/chats/" + chat)
                if not c.get("busy") and sum(1 for m in c["messages"] if m.get("auto") and m.get("status")) >= n:
                    return
                await asyncio.sleep(0.5)
            raise AssertionError("no report came")
        await reports(1)
        for _ in range(40):  # the question that waits was seen by nobody
            if "Which store should the notes use?" in await notes():
                break
            await asyncio.sleep(0.5)
        else:
            raise AssertionError("no notification: " + await notes())
        th = next(c["id"] for c in await pg.evaluate(GET, "/api/chats?project=" + pid) if c["title"] == "Pick a store")
        await pg.evaluate(POST, [f"/api/chats/{th}/messages", {"text": "SQLite", "card": True, "pick": True}])
        await reports(2)
        await pg.goto(U + "/#/projects/" + pid)
        block = pg.locator("#chat-msgs .pj-catch"); await block.wait_for()
        text = await block.inner_text()
        assert "While you were away" in text and "Nothing needs you" in text and "Pick a store" in text and "Review the README" in text, text
        assert await block.count() == 1 and await pg.locator("#chat-msgs .pj-status").count() == 1, "the posts are folded"
        await pg.screenshot(path=OUT + "back.png")
        await block.locator("[data-catch]").click()
        assert await pg.locator("#chat-msgs .pj-status, #chat-msgs .pj-auto").count() > 1
        await pg.screenshot(path=OUT + "open.png")
        await block.locator("[data-catch]").click()
        await ctx.close()
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 390, "height": 844}, color_scheme="light")
        pg = await ctx.new_page(); pg.set_default_timeout(30000)
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]"); await pg.wait_for_selector("#chat-text")
        await pg.goto(U + "/#/projects/" + pid); await pg.locator(".pj-catch").wait_for()
        await pg.wait_for_timeout(300); await pg.screenshot(path=OUT + "phone.png")
        await b.close()
        assert not errors, errors
    print("catchup ok")

open(E + "away", "w").write("6s,3s")
try:
    asyncio.run(run())
finally:
    os.remove(E + "away")
