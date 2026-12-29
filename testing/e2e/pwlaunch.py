"""Browser choice for the e2e scripts.

OUTPOST_E2E_BROWSER picks the engine: chromium (default), firefox or webkit. Chromium keeps the
executable path and flags each script passes; Firefox and WebKit use Playwright's own builds and
drop the Chromium-only flags. Scripts that need a Chromium-only feature (a CDP session, for one)
check BROWSER and skip that part.
"""
import os

BROWSER = os.environ.get("OUTPOST_E2E_BROWSER", "chromium").strip().lower() or "chromium"


async def launch(p, **kw):
    if BROWSER == "chromium":
        if not kw.get("executable_path") and os.environ.get("OUTPOST_CHROMIUM"):
            kw["executable_path"] = os.environ["OUTPOST_CHROMIUM"]  # a script that reads only PW_CHROMIUM, or neither
        return await p.chromium.launch(**kw)
    kw.pop("executable_path", None)
    kw.pop("args", None)
    if BROWSER == "firefox":
        # Chromium's --use-fake-device-for-media-stream and --use-fake-ui-for-media-stream
        kw.setdefault("firefox_user_prefs", {"media.navigator.streams.fake": True, "media.navigator.permission.disabled": True})
    b = await getattr(p, BROWSER).launch(**kw)
    if BROWSER == "firefox":
        # Playwright's Firefox forgets a context's color_scheme after the first page load (found 2026-12-12: every
        # "dark" Firefox run was light), so each page is told again whenever its main frame loads a document.
        import asyncio
        def keep_scheme(page, scheme):
            def again(frame):
                if frame == page.main_frame and not page.is_closed():
                    asyncio.ensure_future(_quiet(page.emulate_media(color_scheme=scheme)))
            page.on("framenavigated", again)
        async def _quiet(coro):
            try:
                await coro
            except Exception:
                pass  # the page closed meanwhile
        orig_ctx, orig_page = b.new_context, b.new_page
        async def new_context(*a, **k):
            ctx = await orig_ctx(*a, **k)
            if k.get("color_scheme"):
                ctx.on("page", lambda pg, s=k["color_scheme"]: keep_scheme(pg, s))
            return ctx
        async def new_page(*a, **k):
            pg = await orig_page(*a, **k)
            if k.get("color_scheme"):
                keep_scheme(pg, k["color_scheme"])
            return pg
        b.new_context, b.new_page = new_context, new_page
        # About one first page in 25 is fully loaded (readyState "complete", no request open) without Playwright's
        # Firefox reporting it: goto then waits its 30 s, and so does whatever comes next (measured 2026-12-22).
        # Loading it once more clears that.
        from playwright.async_api import Page, TimeoutError as PWTimeout
        if not hasattr(Page, "_outpost_goto"):
            Page._outpost_goto = Page.goto
            async def goto(self, url, **k):
                try:
                    return await self._outpost_goto(url, **{"timeout": 15000, **k})
                except PWTimeout:
                    if "timeout" in k:
                        raise
                    return await self._outpost_goto(url, **k)
            Page.goto = goto
    if BROWSER in ("webkit", "firefox"):
        # WebKit applies the page's CSP to Playwright itself: a string given to wait_for_function is refused
        # (no 'unsafe-eval') and so is the <style> a screenshot adds. Firefox does it now and then too (nightly
        # 2026-12-21, chatpolish.py: "call to eval() blocked by CSP"). Chromium still checks the CSP.
        for name in ("new_context", "new_page"):
            orig = getattr(b, name)
            async def wrapped(*a, _orig=orig, **k):
                k.setdefault("bypass_csp", True)
                return await _orig(*a, **k)
            setattr(b, name, wrapped)
    return b


def permissions(*names):
    """Context permissions the engine knows: Firefox has no "microphone" permission to grant
    (launch() turns its prompt off instead)."""
    return [n for n in names if not (BROWSER == "firefox" and n == "microphone")]


_NOISE = (
    # a request cut off on purpose (a script that aborts the state stream or answers it with an error) or by a navigation
    "ERR_FAILED", "Aborting the connection", "establish a connection", "was interrupted while the page was loading", "due to access control checks",
    # WebKit: a viewport key it does not know (Chromium uses it for the phone keyboard), and the <style> that
    # Playwright adds for a screenshot, which the page's CSP refuses
    'Viewport argument key "interactive-widget"', "Refused to apply a stylesheet because its hash",
)


def console_noise(text):
    """Console messages and page errors that are not the page's fault: requests cut off by a navigation or on
    purpose (WebKit rejects the fetches a reload cancels), and messages the test tool itself causes."""
    return any(n in text for n in _NOISE)


async def grant_clipboard(ctx, **kw):
    """Allow clipboard reads and writes where the engine has those permissions. Chromium knows both,
    WebKit only clipboard-read, and Firefox ignores them (a page there writes after a click)."""
    names = ["clipboard-read"] if BROWSER == "webkit" else ["clipboard-read", "clipboard-write"]  # WebKit has no clipboard-write
    try:
        await ctx.grant_permissions(names, **kw)
    except Exception:
        pass


async def answer_details(pg, nth=-1):
    """Open Details on a saved answer: right-click its text and pick Details. After an answer nothing extra
    shows; the thinking, what was read or run and the model line are behind this item."""
    a = pg.locator(".chat-msgs > .chat-answer[data-mid], #chat-msgs .chat-answer[data-mid]").nth(nth)
    await a.locator(".chat-text").first.click(button="right", position={"x": 4, "y": 4})
    await pg.click("#chat-ctx [data-ctx-det]")
    await pg.wait_for_selector(".chat-answer.det")


async def gone(pg, sel, timeout=30000):
    """Wait until nothing matches sel (the page's CSP refuses wait_for_function with a string)."""
    for _ in range(timeout // 100):
        if await pg.locator(sel).count() == 0:
            return
        await pg.wait_for_timeout(100)
    raise AssertionError("still there: " + sel)


async def pick_mode(pg, mode):
    """Ask, Task or Research for the next message: the switch of a plain chat, the ＋ menu and its chip in a project."""
    switch = pg.locator(f"#pj-mode [data-mode={mode}]")
    if await switch.is_visible():
        await switch.click()
        return
    chip = pg.locator('[data-sk-chip="mode"]')
    if await chip.count():
        await chip.first.click()
    if mode != "ask":
        await pg.click("#chat-plus")
        await pg.click(f'[data-sk-menu="mode-{mode}"]')
