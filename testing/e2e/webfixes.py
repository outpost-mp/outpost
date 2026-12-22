# Web UI fixes from the line-by-line review (docs/roadmap/review-fixes-web-ui.md): the "/" list a second time,
# a key box with its own Save stays out of the Settings save bar, the leave prompt closed by its backdrop,
# Back + Discard draws the page in the address bar, and "Connect a git repository…" in a project's Settings.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(r => r.json())"

async def until(pg, expr, ms=8000):
    for _ in range(ms // 100):
        if await pg.evaluate(expr):
            return
        await pg.wait_for_timeout(100)
    raise AssertionError("timed out: " + expr)

SHOWN = "(() => { const s = [...document.querySelectorAll('section[data-page]')].find((x) => !x.classList.contains('hidden')); return s && s.dataset.page; })()"

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox"])
        pg = await (await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860})).new_page()
        errs = []; pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")

        # The "/" list is drawn again after it was closed with the same rows.
        await pg.focus("#chat-text"); await pg.keyboard.type("/")
        n = await pg.locator(".cmd-opt").count(); assert n >= 2
        await pg.keyboard.press("Escape"); await pg.fill("#chat-text", ""); await pg.keyboard.type("/")
        assert await pg.locator(".cmd-opt").count() >= 2, "the / list is empty the second time"
        await pg.keyboard.press("Escape"); await pg.fill("#chat-text", "")

        # Settings: the API key box has its own Save and must not raise the save bar.
        await pg.goto(U + "/#/settings"); await pg.wait_for_selector("#set-nav")
        await pg.click("#set-nav a[data-sec=keys]"); await pg.wait_for_selector("#set-key", state="visible")
        await pg.fill("#set-key", "sk-ant-test"); await pg.wait_for_timeout(300)
        assert await pg.locator(".sb-bar:visible").count() == 0, "typing a key raised the save bar"
        await pg.fill("#set-key", "")

        # A changed field, a link, the prompt closed by its backdrop: the next link asks again.
        await pg.fill("#set-cap", "7.5"); await pg.wait_for_selector(".sb-bar", state="visible")
        await pg.click("a[href='#/nodes']"); await pg.wait_for_selector("#modal-leave:not(.hidden)")
        await pg.mouse.click(5, 5)
        await pg.wait_for_selector("#modal-leave", state="hidden")
        assert "settings" in await pg.evaluate("location.hash")
        await pg.click("a[href='#/nodes']"); await pg.wait_for_selector("#modal-leave:not(.hidden)")
        await pg.click("#leave-discard")
        await until(pg, "location.hash === '#/nodes'"); await until(pg, SHOWN + " === 'nodes'")

        # Back with unsaved changes, then Discard: the page drawn is the one in the address bar.
        await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#chat-text")
        await pg.evaluate("location.hash = '#/settings'"); await pg.wait_for_selector("#set-nav", state="visible")
        await pg.click("#set-nav a[data-sec=keys]"); await pg.wait_for_selector("#set-cap", state="visible")
        await pg.fill("#set-cap", "8.5"); await pg.wait_for_selector(".sb-bar", state="visible")
        await pg.go_back(); await pg.wait_for_selector("#modal-leave:not(.hidden)")
        await pg.click("#leave-discard"); await pg.wait_for_timeout(800)
        h = await pg.evaluate("location.hash"); shown = await pg.evaluate(SHOWN)
        assert "settings" not in h and shown != "settings", f"address {h}, page shown {shown}"

        # Project Settings: "Connect a git repository…" shows the fields.
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Web fixes"}]))["id"]
        await pg.goto(U + "/#/projects"); await pg.wait_for_selector(f".pj-card-wrap[data-proj='{pid}']")
        await pg.locator(f".pj-card-wrap[data-proj='{pid}']").click(button="right")
        await pg.locator("[data-pctx=settings]").wait_for()
        await pg.evaluate("() => document.querySelector('[data-pctx=settings]').click()")
        await pg.wait_for_selector("#modal-pj-settings:not(.hidden) [data-act=project-git-show]")
        await pg.click("#modal-pj-settings [data-act=project-git-show]")
        await pg.wait_for_selector("#modal-pj-settings [data-pf=cg_url]", state="visible")
        assert not errs, errs
        print("webfixes ok"); await b.close()
asyncio.run(main())
