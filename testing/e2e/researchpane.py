# Research in a plain chat on a wide window runs in the right pane: choosing Research and sending opens the
# pane (lanes live, then the report), the chat keeps one line with a link, Esc and ✕ close it, and a narrow
# window keeps the old inline research. Shots in $OUTPOST_E2E_DIR/shots/researchpane/.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/researchpane/"
os.makedirs(S, exist_ok=True)
U = "https://127.0.0.1:18460"

async def idle(pg):
    await pg.wait_for_timeout(700)
    await pg.wait_for_function("() => !document.querySelector('#chat-stop') || document.querySelector('#chat-stop').classList.contains('hidden')", timeout=180000)
    await pg.wait_for_timeout(500)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        errs = []
        pg = await (await b.new_context(ignore_https_errors=True, viewport={"width": 1400, "height": 900})).new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(1000)
        await pg.goto(U + "/#/chat"); await pg.wait_for_selector(".mcard")
        await pg.click('#pj-mode [data-mode="research"]')
        await pg.fill("#chat-text", "How much power does a Raspberry Pi 5 use?")
        await pg.click("#chat-send")
        await pg.wait_for_selector("#chat-pane-rs .rs-lane", timeout=60000)
        assert "/research" in await pg.evaluate("location.hash")
        assert await pg.locator("#chat-wrap.panel-open").count() == 1
        assert await pg.locator("#chat-msgs .rs-lane").count() == 0   # the lanes are in the pane, not the chat
        await pg.screenshot(path=S + "live.png")
        await idle(pg)
        assert "Short answer" in await pg.inner_text("#chat-pane-rs .chat-text"), await pg.inner_html("#chat-pane-rs")
        assert await pg.locator("#chat-msgs .rs-line").count() == 1
        assert "Short answer" not in await pg.inner_text("#chat-msgs")
        await pg.screenshot(path=S + "done.png")
        await pg.evaluate("document.activeElement.blur()"); await pg.keyboard.press("Escape")
        await pg.wait_for_function("() => !location.hash.includes('/research')")
        await pg.wait_for_timeout(300)
        assert await pg.locator("#chat-wrap.panel-open").count() == 0
        await pg.click("#chat-msgs .rs-line")
        await pg.wait_for_selector("#chat-pane-rs .rs-lane")
        await pg.click("#chat-pane-close")
        await pg.wait_for_function("() => !location.hash.includes('/research')")
        # a narrow window keeps the research in the chat
        await pg.set_viewport_size({"width": 800, "height": 900})
        await pg.reload(); await pg.wait_for_selector("#chat-msgs .chat-answer")
        assert await pg.locator("#chat-msgs .rs-line").count() == 0 and await pg.locator("#chat-msgs .rs-rec").count() == 1
        await b.close()
        assert not errs, errs
        print("researchpane ok")
asyncio.run(main())
