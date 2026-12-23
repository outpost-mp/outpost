# Task mode in a plain chat: Ask | Task switch, the task card under the message, the task page's link back to the chat;
# files attached in Ask go along to the task.
import asyncio, os
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/chattask/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        for scheme, w in [("light", 1440), ("dark", 390)]:
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": w, "height": 900}, color_scheme=scheme)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            await pg.goto(U + "/")
            await pg.fill("#pw", pw); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(2000)
            # New menu: chat and project only; tasks start from the chat's Task mode.
            await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#pj-mode"); await pg.wait_for_timeout(500)
            assert await pg.locator('#new-menu [data-new="task"]').count() == 0, "no New task entry"
            assert await pg.locator('#pj-mode [data-mode="research"]').is_visible(), "plain chat has the Research switch too"
            await pg.click('#pj-mode [data-mode="task"]')
            assert (await pg.inner_text("#chat-send")) == "Start task"
            await pg.fill("#chat-text", "Write hello.py that prints hello world.")
            await pg.click("#chat-send")
            await pg.wait_for_selector(".pj-tline", timeout=30000)
            assert "#/chat/" in pg.url, pg.url
            await pg.screenshot(path=S + f"card-{scheme}-{w}.png")
            await pg.click(".pj-ttitle")
            if w >= 1100:
                # wide: the task opens in a pane beside the chat, which stays on screen
                await pg.wait_for_selector("#chat-pane #tv-title", timeout=15000); await pg.wait_for_timeout(1500)
                assert "/tasks/" in pg.url and "#/chat/" in pg.url, pg.url
                assert await pg.locator("#chat-msgs .pj-tline").count() == 1, "the chat is still there"
                assert await pg.locator("#chat-pane #thread").is_visible()
                await pg.screenshot(path=S + f"pane-{scheme}-{w}.png")
                await pg.click("#chat-pane-close"); await pg.wait_for_selector("#chat-pane", state="hidden")
            else:
                # narrow: the task's own page, with a way back to the chat
                await pg.wait_for_selector("#tv-chat:not(.hidden)", timeout=15000)
                await pg.screenshot(path=S + f"task-{scheme}-{w}.png")
                await pg.click("#tv-chat")
            await pg.wait_for_selector(".pj-tline")
            await ctx.close()
        # Files attached in Ask go along when the chat is switched to Task; a page added from a link does not.
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900})
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]"); await pg.wait_for_selector("#side-tasks")
        await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#pj-mode"); await pg.wait_for_timeout(500)
        await pg.click('#pj-mode [data-mode="ask"]')
        text = "Names: Zoë, 東京, ✓\n".encode()
        await pg.set_input_files("#chat-file", [{"name": "names.txt", "mimeType": "text/plain", "buffer": text}])
        await pg.wait_for_selector("#chat-imgs .doc-chip")
        async def doc(r): await r.fulfill(json={"name": "page.txt", "size": 2, "data": "data:text/plain;base64,aGk=", "web": True})
        await pg.route("**/api/chats/doc-url", doc)
        await pg.evaluate("() => chatImg.addLink('https://example.local/page')")
        await pg.click('#pj-mode [data-mode="task"]')
        assert await pg.locator("#chat-imgs .doc-chip").count() == 2, "the attached files stay in view in Task mode"
        await pg.set_input_files("#nt-files", [{"name": "more.txt", "mimeType": "text/plain", "buffer": b"more"}])
        await pg.click("#chat-send"); await pg.wait_for_selector("text=Write what the task should do first")
        await pg.fill("#chat-text", "Write greet.py that greets the attached names.")
        await pg.click("#chat-send"); await pg.wait_for_selector("text=page.txt came from a link")
        assert "/tasks/" not in pg.url and await pg.input_value("#chat-text"), "nothing was started"
        await pg.click('#chat-imgs .doc-chip:has-text("page.txt") button')
        await pg.click("#chat-send"); await pg.wait_for_selector("#chat-pane #tv-title", timeout=30000)
        d = await pg.evaluate("() => api('/api/tasks/' + location.hash.split('/tasks/')[1])")
        got = {a["name"]: a["bytes"] for a in d.get("attachments") or []}
        assert got == {"names.txt": len(text), "more.txt": 4}, got
        assert await pg.locator("#chat-imgs .doc-chip").count() == 0, "the box is empty again"
        await ctx.close()
        await b.close()
        assert not errs, errs
    print("ok")
asyncio.run(main())
