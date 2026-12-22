# Reactions: right-click an answer, react, note a bad one, clear it; the next answer is told.
import asyncio, os
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/chatreact/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

async def idle(pg):
    await pg.wait_for_timeout(700)
    await pg.wait_for_function("() => !document.querySelector('#chat-stop') || document.querySelector('#chat-stop').classList.contains('hidden')", timeout=60000)
    await pg.wait_for_timeout(600)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        for scheme in ("light", "dark"):
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860}, color_scheme=scheme, device_scale_factor=2)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#tile-nodes, #side-tasks"); await pg.wait_for_timeout(1200)
            await pg.goto(U + "/#/chat"); await pg.wait_for_selector(".mcard")
            await pg.fill("#chat-text", "Say hello"); await pg.click("#chat-send")
            await pg.wait_for_selector(".chat-answer .chat-text", timeout=60000); await idle(pg)
            assert await pg.locator("[data-react]").count() == 0, "no buttons in the footer"
            await pg.click(".chat-answer .chat-text", button="right")
            await pg.wait_for_selector("#chat-ctx"); await pg.screenshot(path=S + f"menu-{scheme}.png")
            await pg.click("[data-ctx-react='👎']"); await pg.wait_for_selector(".react-note")
            await pg.fill("#react-note-text", "too chatty"); await pg.screenshot(path=S + f"note-{scheme}.png")
            await pg.click("[data-react-save]"); await idle(pg)
            assert await pg.locator(".sub button.react").inner_text() == "👎", "reaction shown"
            note = await pg.evaluate("() => fetch('/api/chats/' + chatCur.id).then((r) => r.json()).then((c) => c.messages.map((m) => m.react_note || '').join(''))")
            assert note == "too chatty", f"the note is saved: {note!r}"
            await pg.click(".sub button.react"); await idle(pg)
            assert await pg.locator(".sub button.react").count() == 0, "cleared"
            await ctx.close()
        await b.close()
        assert not errs, errs
        print("ok")
asyncio.run(main())
