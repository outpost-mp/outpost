# Queue a message while an answer streams: Send turns into Queue, one message waits (with a Cancel), goes out when the answer ends; a second is refused.
import asyncio, os
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/chatqueue/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

async def idle(pg):
    await pg.wait_for_timeout(700)
    await pg.wait_for_function("() => !document.querySelector('#chat-stop') || document.querySelector('#chat-stop').classList.contains('hidden')", timeout=90000)
    await pg.wait_for_timeout(600)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        for scheme, vp in [("light", (1280, 860)), ("dark", (1280, 860)), ("light", (390, 800))]:
            tag = f"{scheme}-{vp[0]}"
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": vp[0], "height": vp[1]}, color_scheme=scheme)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            await pg.goto(U + "/")
            await pg.fill("#pw", pw); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#tile-nodes, #side-tasks"); await pg.wait_for_timeout(1500)
            await pg.goto(U + "/#/chat"); await pg.wait_for_selector(".mcard")
            await pg.fill("#chat-text", "First question about hash maps.")
            await pg.click("#chat-send")
            await pg.wait_for_selector("#chat-stop:not(.hidden)", timeout=30000)
            assert await pg.inner_text("#chat-send") == "Queue" and await pg.is_disabled("#chat-send"), "Queue is off with an empty box"
            await pg.fill("#chat-text", "Second question, queued.")
            assert await pg.is_enabled("#chat-send"), "Queue is on once there is text"
            await pg.click("#chat-send")
            assert await pg.locator("#chat-queued:not(.hidden)").count() == 1, "queued chip shows"
            assert await pg.input_value("#chat-text") == "", "box cleared"
            await pg.fill("#chat-text", "Third, should be refused.")
            assert await pg.is_disabled("#chat-send"), "only one message can wait"
            await pg.fill("#chat-text", "")
            await pg.screenshot(path=S + f"queued-{tag}.png")
            await idle(pg)
            await pg.wait_for_function("() => document.querySelectorAll('.bubble-row').length >= 2 || (document.getElementById('chat-msgs').innerText.match(/Second question, queued/g) || []).length >= 1", timeout=60000)
            await idle(pg)
            txt = await pg.inner_text("#chat-msgs")
            assert "Second question, queued." in txt, "the queued message was sent"
            assert await pg.locator("#chat-queued:not(.hidden)").count() == 0, "chip gone"
            assert await pg.inner_text("#chat-send") == "Send", "button back to Send"
            # Cancel path
            await pg.fill("#chat-text", "Fourth question.")
            await pg.click("#chat-send")
            await pg.wait_for_selector("#chat-stop:not(.hidden)", timeout=30000)
            await pg.fill("#chat-text", "Never sent.")
            await pg.click("#chat-send")
            await pg.click("[data-queue-clear]")
            assert await pg.locator("#chat-queued:not(.hidden)").count() == 0
            await idle(pg)
            assert "Never sent." not in await pg.inner_text("#chat-msgs"), "cancelled message not sent"
            await ctx.close()
        assert not errs, errs
        await b.close()
    print("chatqueue ok")
asyncio.run(main())
