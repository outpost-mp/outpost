# Slash commands in the Chat box (web/chatcmds.js): "/" lists commands, arrows + Tab/Enter pick, /help shows a local card
# (no message is sent), unknown /words are ordinary messages. Shots in run/shots/chatcmds/.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox"])
        pg = await (await b.new_context(ignore_https_errors=True, viewport={"width": 1200, "height": 800})).new_page()
        errs = []; pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")
        os.makedirs(E + "shots/chatcmds", exist_ok=True)
        sent = []
        pg.on("request", lambda r: sent.append(r.url) if r.method == "POST" and "/api/chats" in r.url else None)
        await pg.focus("#chat-text"); await pg.keyboard.type("/")
        assert await pg.is_visible("#chat-cmd-menu"), "list opens on /"
        assert await pg.locator(".cmd-opt").count() >= 2
        await pg.keyboard.type("he")
        assert await pg.locator(".cmd-opt").count() == 1, "list filters"
        await pg.keyboard.press("Escape")
        assert not await pg.is_visible("#chat-cmd-menu"), "Esc closes the list"
        await pg.fill("#chat-text", ""); await pg.keyboard.type("/he"); await pg.keyboard.press("Enter")  # Enter picks, runs /help
        await pg.wait_for_selector(".help-card")
        assert await pg.input_value("#chat-text") == "", "box cleared"
        txt = await pg.inner_text(".help-card")
        for w in ("/help", "/new", "Keys", "Attachments"): assert w.lower() in txt.lower(), w
        await pg.screenshot(path=E + "shots/chatcmds/help.png")
        await pg.keyboard.type("/help"); await pg.keyboard.press("Enter")  # toggles closed
        assert await pg.locator(".help-card").count() == 0, "/help again closes"
        await pg.keyboard.type("/nosuch"); await pg.keyboard.press("Enter")  # unknown: sent as a message
        await pg.wait_for_timeout(1500)
        assert sent, "unknown /word is sent as a message"
        assert not errs, errs
        print("chatcmds ok"); await b.close()
asyncio.run(main())
