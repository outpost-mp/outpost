# Typing Japanese, Chinese or Korean: a word is made in steps and ended with Enter. That Enter must not send, start, rename
# or save anything, and a list or chat that is drawn again meanwhile must not end the word. Chromium types with its real
# input method interface; Firefox and WebKit have none for tests, so there the events come in the order each browser sends them.
import asyncio, os, time
from playwright.async_api import async_playwright
from pwlaunch import BROWSER, launch, console_noise
E = os.path.abspath(os.environ.get("OUTPOST_E2E_DIR", ".")) + "/"
U = "https://127.0.0.1:18460"
FAILED = []

def check(name, ok, got=""):
    print(("ok    " if ok else "FAIL  ") + name + ("" if ok else f": {got}"), flush=True)
    if not ok: FAILED.append(name)

class Word:
    """One word being made in the box that has the focus: step() as often as wanted, then done()."""
    def __init__(self, pg, cdp): self.pg, self.cdp, self.now = pg, cdp, ""
    async def step(self, text):
        if self.cdp:
            await self.cdp.send("Input.imeSetComposition", {"text": text, "selectionStart": len(text), "selectionEnd": len(text)})
        else:
            await self.pg.evaluate("""([was, text]) => { const a = document.activeElement, o = { bubbles: true, data: text, isComposing: true };
              if (!was) { window.__at = a.selectionStart ?? a.value.length; a.dispatchEvent(new CompositionEvent('compositionstart', { bubbles: true, data: '' })); }
              a.dispatchEvent(new CompositionEvent('compositionupdate', o));
              a.setRangeText(text, window.__at, window.__at + was.length, 'end');
              a.dispatchEvent(new InputEvent('input', { ...o, inputType: 'insertCompositionText' })); }""", [self.now, text])
        self.now = text
    async def done(self):
        if self.cdp:  # Enter reaches the page with the key code of an input method, and ends the word
            await self.cdp.send("Input.dispatchKeyEvent", {"type": "rawKeyDown", "key": "Process", "code": "Enter", "windowsVirtualKeyCode": 229})
            await self.cdp.send("Input.insertText", {"text": self.now})
            await self.cdp.send("Input.dispatchKeyEvent", {"type": "keyUp", "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13})
        else:  # Safari ends the word before the key arrives, the others after it
            await self.pg.evaluate("""([safari, text]) => { const a = document.activeElement;
              const end = () => a.dispatchEvent(new CompositionEvent('compositionend', { bubbles: true, data: text }));
              const key = (is) => a.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', code: 'Enter', keyCode: 229, isComposing: is, bubbles: true, cancelable: true }));
              if (safari) { end(); key(false); } else { key(true); end(); }
              a.dispatchEvent(new KeyboardEvent('keyup', { key: 'Enter', code: 'Enter', keyCode: 13, bubbles: true })); }""", [BROWSER == "webkit", self.now])
        self.now = ""

async def main():
    pw = open(E + "pw.txt").read().strip()
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None)
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860})
        await ctx.request.post(U + "/api/login", data={"password": pw})
        pg = await ctx.new_page(); pg.set_default_timeout(10000)
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else FAILED.append("page error: " + str(e)[:200]))
        sent = []
        pg.on("request", lambda r: sent.append(r.url) if r.method != "GET" and "/warm" not in r.url else None)
        await pg.goto(U + "/#/chat"); await pg.wait_for_function("() => typeof state !== 'undefined' && !!state && !!me.id")
        w = Word(pg, await ctx.new_cdp_session(pg) if BROWSER == "chromium" else None)

        await pg.click("#chat-text"); await w.step("に"); await w.step("にほん"); await w.step("日本"); await w.done(); await asyncio.sleep(0.4)
        check("the Enter that ends a word does not send a chat message", not sent and await pg.input_value("#chat-text") == "日本", sent or await pg.input_value("#chat-text"))
        await w.step("ご"); await w.step("語"); await w.done(); await pg.keyboard.press("Enter")
        await pg.wait_for_function("() => chatCur && chatCur.messages.length && !chatCur.busy", timeout=60000)
        check("the next Enter sends both words", await pg.evaluate("() => chatCur.messages[0].text") == "日本語", await pg.evaluate("() => chatCur.messages[0].text"))

        # an edit of a message: the chat is drawn again while a word is being made
        await pg.evaluate("() => { document.querySelector('[data-edit]').click(); }"); await pg.focus("#chat-edit-text")
        await pg.evaluate("() => { window.__box = $('chat-edit-text'); }")
        await w.step("か"); await w.step("かん")
        await pg.evaluate("() => { chatRender(); chatRender(); }")
        check("a chat drawn again leaves the box alone during a word", await pg.evaluate("() => window.__box.isConnected && document.activeElement === window.__box"))
        await w.step("漢"); await pg.evaluate("() => chatRender()"); await w.done(); await asyncio.sleep(0.3)
        got = await pg.evaluate("() => [document.activeElement.id, $('chat-edit-text').value, $('chat-edit-text').selectionStart, chatTyped.edit && chatTyped.edit.v]")
        check("the word, the focus and the caret are there after it", got == ["chat-edit-text", "日本語漢", 4, "日本語漢"], got)
        # a click ends the word: nothing typed is lost, and the button pressed is still there when it is let go
        await w.step("じ"); await pg.evaluate("() => chatRender()"); await w.step("字を"); btn = await pg.locator("[data-edit-cancel]").bounding_box()
        await pg.mouse.move(btn["x"] + 5, btn["y"] + 5)
        await pg.evaluate("""() => { const a = $('chat-edit-text'), b = document.querySelector('[data-edit-cancel]'); b.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true, button: 0 }));
          a.blur(); a.dispatchEvent(new CompositionEvent('compositionend', { bubbles: true, data: '' })); window.__btn = b; }"""); w.now = ""; await asyncio.sleep(0.3)
        check("the pressed button stays until it is let go", await pg.evaluate("() => window.__btn.isConnected"))
        await pg.evaluate("() => document.dispatchEvent(new PointerEvent('pointercancel', { bubbles: true }))"); await asyncio.sleep(0.3)
        got = await pg.evaluate("() => $('chat-edit-text').value")
        check("a word ended by a click elsewhere is kept", got == "日本語漢字を", got)
        await pg.click("[data-edit-cancel]"); await pg.wait_for_selector("#chat-edit-text", state="detached")
        check("Cancel under the edit works afterwards", True)

        # the search in the model picker draws its list again at every letter
        await pg.evaluate("() => { const f = pickRows; window.pickRows = (o) => ({ ...f(o), total: 9 }); $('pick-btn').click(); pickMenu.all = true; pickMenuRender(); $('pick-q').focus(); window.__box = $('pick-q'); }")
        await w.step("き"); await w.step("きた")
        check("the model search keeps its box during a word", await pg.evaluate("() => window.__box.isConnected && document.activeElement === window.__box"))
        await w.done(); await asyncio.sleep(0.3)
        got = await pg.evaluate("() => [document.activeElement.id, $('pick-q').value, pickMenu.q, /No model matches/.test($('pick-menu').textContent)]")
        check("the model search looks for the whole word", got == ["pick-q", "きた", "きた", True], got)
        await pg.keyboard.press("Escape")

        # boxes where Enter saves or runs something
        cid = await pg.evaluate("() => chatCur.id"); sent.clear()
        await pg.keyboard.press("Control+k"); await pg.wait_for_selector("#pal-q:visible"); await w.step("せ"); await w.step("設定"); await w.done(); await asyncio.sleep(0.3)
        check("the palette stays open", await pg.is_visible("#pal-q") and await pg.input_value("#pal-q") == "設定"); await pg.keyboard.press("Escape")
        await pg.evaluate("() => { window.__r = 'open'; askText('A name', '').then((v) => { window.__r = v; }); }"); await pg.wait_for_selector("#ask-input:visible"); await pg.focus("#ask-input")
        await w.step("な"); await w.step("名前"); await w.done(); await asyncio.sleep(0.3)
        check("a question stays open", await pg.evaluate("() => window.__r") == "open", await pg.evaluate("() => window.__r"))
        await pg.keyboard.press("Enter"); await pg.wait_for_function("() => window.__r !== 'open'")
        check("the next Enter answers it", await pg.evaluate("() => window.__r") == "名前", await pg.evaluate("() => window.__r"))
        await pg.evaluate("() => { location.hash = '#/settings'; }"); await pg.click("#set-nav a[href='#set-mem']"); await pg.wait_for_selector("#mem-new:visible"); await pg.focus("#mem-new")
        await w.step("お"); await w.step("覚え"); await w.done(); await asyncio.sleep(0.3)
        check("nothing was saved by any of these", not sent, sent); await pg.fill("#mem-new", "")
        await pg.evaluate("(id) => api('/api/chats/' + id, { method: 'DELETE' })", cid)
        await b.close()
    if FAILED: raise SystemExit("inputmethod: failed: " + ", ".join(FAILED))
    print("inputmethod: all passed")
asyncio.run(main())
