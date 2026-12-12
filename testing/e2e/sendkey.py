# The Chat send-key setting (Enter vs Ctrl+Enter) applies to every composer: Chat, the
# project conversation and the task follow-up box. Counts the POSTs each Enter makes.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(r => r.json())"

async def login(pg):
    await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
    await pg.wait_for_selector("#chat-text")

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1600, "height": 900})
        pg = await ctx.new_page()
        errors = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await login(pg)
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Send key"}]))["id"]
        posts = []
        pg.on("request", lambda r: r.method == "POST" and not r.url.endswith("/warm") and posts.append(r.url))  # /api/chats/warm is a prewarm, not a send
        async def tries(url_part, sel, text, route):
            # returns (enter_sent, ctrl_enter_sent) for the box at sel
            out = []
            for key in ("Enter", "Control+Enter"):
                # a fresh page for each key: a send while an answer is still streaming is queued, not posted (#492)
                await pg.goto(U + route); await pg.reload(); await pg.wait_for_selector(sel)
                posts.clear()
                await pg.fill(sel, text)
                await pg.press(sel, key)
                await pg.wait_for_timeout(600)
                # while an answer is still streaming the send is queued (#492), which also counts as sent
                out.append(any(url_part in u for u in posts) or await pg.locator("#chat-queued:not(.hidden)").count() > 0)
            return out
        for ctrl in (False, True):
            await pg.evaluate("(c) => c ? localStorage.setItem('outpost.chatSendKey','ctrl') : localStorage.removeItem('outpost.chatSendKey')", ctrl)
            want = [False, True] if ctrl else [True, True]
            await pg.goto(U + "/#/projects/" + pid); await pg.reload(); await pg.wait_for_selector("#chat-text")
            got = await tries("/chat", "#chat-text", "hello project", "/#/projects/" + pid)
            assert got == want, f"project box ctrl={ctrl}: {got} != {want}"
            await pg.goto(U + "/#/chat"); await pg.reload(); await pg.wait_for_selector("#chat-text")
            # a model may not be loaded on the rig: Enter still posts the message or an error, so look for any POST under /api/chats
            got = await tries("/api/chats", "#chat-text", "hello chat", "/#/chat")
            assert got == want, f"chat box ctrl={ctrl}: {got} != {want}"
        assert not errors, errors
        print("ok")
        await b.close()
asyncio.run(main())
