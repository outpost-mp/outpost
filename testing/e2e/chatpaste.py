# Long paste in the Chat composer becomes a text attachment chip; typed text stays; edit dialog; Ctrl+Z puts it back.
import asyncio, os
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
PASTE = """(t) => { const dt = new DataTransfer(); dt.setData('text/plain', t);
  const ev = new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true });
  if (!ev.clipboardData || !ev.clipboardData.files.length && !ev.clipboardData.getData('text/plain')) Object.defineProperty(ev, 'clipboardData', { value: dt }); // Firefox leaves it empty on a page-made event
  document.getElementById('chat-text').dispatchEvent(ev); }"""

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900})
        pg = await ctx.new_page(); errs = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#tile-nodes, #side-tasks"); await pg.wait_for_timeout(2000)
        await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#chat-text", state="visible"); await pg.wait_for_timeout(800)
        await pg.fill("#chat-text", "Why does this fail?")
        await pg.evaluate(PASTE, "short paste")
        assert await pg.locator(".doc-chip.pasted").count() == 0, "short paste must stay inline"
        big = '{"items": [' + ",".join('{"id": %d, "name": "item %d"}' % (i, i) for i in range(300)) + "]}"
        await pg.evaluate(PASTE, big)
        chip = pg.locator(".doc-chip.pasted"); assert await chip.count() == 1
        assert "pasted.json" in await chip.inner_text(), await chip.inner_text()
        assert await pg.input_value("#chat-text") == "Why does this fail?"
        await chip.click(); await pg.wait_for_selector("#modal-paste:not(.hidden)")
        await pg.fill("#paste-text", '{"a": 1}'); await pg.click("#paste-save")
        assert "pasted.json" in await chip.inner_text()
        await chip.click(); await pg.click("#paste-remove")
        assert await pg.locator(".doc-chip.pasted").count() == 0
        # Ctrl+Z straight after a paste puts the text back inline
        await pg.fill("#chat-text", ""); await pg.evaluate(PASTE, big)
        assert await pg.locator(".doc-chip.pasted").count() == 1
        await pg.focus("#chat-text"); await pg.keyboard.press("Control+z")
        assert await pg.locator(".doc-chip.pasted").count() == 0
        assert (await pg.input_value("#chat-text")) == big
        assert not errs, errs
        await b.close()
    print("chatpaste ok")
asyncio.run(main())
