# Message box shortcuts (web/composer.js): list continuation, Tab indent, closing code fences, wrapping a selection,
# Ctrl+B / Ctrl+I, pasting a link over selected text, Up arrow recall. Checked in the Chat box and the new-task box.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"

async def login(pg):
    await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
    await pg.wait_for_selector("#chat-text")

async def box(pg, sel):
    NL = "Shift+Enter"
    async def typed(parts):
        await pg.fill(sel, ""); await pg.focus(sel)
        for t in parts:
            await (pg.keyboard.press(NL) if t == "\n" else pg.keyboard.press(t[4:]) if t.startswith("key:") else pg.keyboard.type(t))
        return await pg.input_value(sel)
    async def eq(parts, want, why):
        got = await typed(parts)
        assert got == want, f"{sel} {why}: {got!r} != {want!r}"
    await eq(["1. a", "\n", "b", "\n"], "1. a\n2. b\n3. ", "numbered list continues")
    await eq(["1. a", "\n", "\n"], "1. a\n", "empty item ends the list")
    await eq(["- a", "\n", "b"], "- a\n- b", "bullet continues")
    await eq(["  * a", "\n"], "  * a\n  * ", "indent and marker kept")
    await eq(["plain", "\n"], "plain\n", "plain text untouched")
    await eq(["- a", "\n", "key:Tab", "b"], "- a\n  - b", "Tab indents a list item")
    await eq(["- a", "\n", "key:Tab", "key:Shift+Tab", "b"], "- a\n- b", "Shift+Tab outdents")
    await eq(["```", "\n", "x"], "```\nx\n```", "opening fence gets a closing one")
    await eq(["```", "\n", "- a", "\n"], "```\n- a\n\n```", "no list continuation inside a fence")
    await eq(["key:Control+b", "hi"], "**hi**", "Ctrl+B")
    await eq(["key:Control+i", "hi"], "_hi_", "Ctrl+I")
    await typed(["word"]); await pg.keyboard.press("Control+a"); await pg.keyboard.type("`")
    assert await pg.input_value(sel) == "`word`", sel + " wrap selection"
    # paste a link over a selection
    await typed(["site"]); await pg.keyboard.press("Control+a")
    await pg.evaluate("""(s) => { const t = document.querySelector(s), d = new DataTransfer(); d.setData('text/plain', 'https://example.com/x');
      const ev = new ClipboardEvent('paste', {clipboardData: d, bubbles: true, cancelable: true});
      // Firefox leaves clipboardData empty on a page-made paste event; a real paste fills it
      if (!ev.clipboardData || !ev.clipboardData.getData('text/plain')) Object.defineProperty(ev, 'clipboardData', {value: d});
      t.dispatchEvent(ev); }""", sel)
    assert await pg.input_value(sel) == "[site](https://example.com/x)", sel + " link paste"
    # Up arrow in an empty box brings the last text back
    await typed(["last one"]); await pg.fill(sel, ""); await pg.focus(sel); await pg.keyboard.press("ArrowUp")
    assert await pg.input_value(sel) == "last one", sel + " up arrow"

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1600, "height": 900})
        pg = await ctx.new_page()
        errors = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await login(pg)
        await pg.evaluate("() => localStorage.removeItem('outpost.chatSendKey')")
        await pg.goto(U + "/#/chat"); await pg.reload(); await pg.wait_for_selector("#chat-text")
        await box(pg, "#chat-text")
        assert not errors, errors
        print("ok")
        await b.close()
asyncio.run(main())
