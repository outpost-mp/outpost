# What the web UI says when a request fails without words of its own: no answer at all, a proxy's 502, an answer that is
# not JSON, a sign-in that has ended. Also: a missing item says what may have happened, and a pop-up stays long enough
# to read. Run after `sh testing/e2e/run.sh up`.
import asyncio, os, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from playwright.async_api import async_playwright
from pwlaunch import launch
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
SAY = "async (p) => { try { await api(p); return ''; } catch (e) { return e.message; } }"


async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900})
        pg = await ctx.new_page()
        await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]"); await pg.wait_for_selector("#side-tasks")

        async def said(answer):
            async def h(r): await answer(r)
            await ctx.route("**/api/errorwords", h)
            out = await pg.evaluate(SAY, "/api/errorwords")
            await ctx.unroute("**/api/errorwords", h)
            return out
        assert "did not answer" in (m := await said(lambda r: r.abort("connectionrefused"))), m
        assert "behind its proxy" in (m := await said(lambda r: r.fulfill(status=502, body="<html>Bad Gateway</html>"))), m
        assert "had a problem" in (m := await said(lambda r: r.fulfill(status=500, body=""))), m
        assert "too large" in (m := await said(lambda r: r.fulfill(status=413, body="<html></html>"))), m
        assert (m := await said(lambda r: r.fulfill(status=409, json={"error": "its own words"}))) == "its own words", m

        # the controller's own words
        m = await pg.evaluate(SAY, "/api/chats/chat_none")
        assert m.startswith("no such chat: ") and "deleted" in m, m

        # a pop-up: sentence case, names left alone, and there long enough to read
        await pg.evaluate("toast('no such chat: it may have been deleted, or the link or ID is wrong')")
        assert (await pg.inner_text("#toast")).startswith("No such chat"), await pg.inner_text("#toast")
        await pg.wait_for_timeout(3200)
        assert await pg.is_visible("#toast"), "a long pop-up is gone before it can be read"
        await pg.evaluate("toast('llama.cpp is not installed')")
        assert (await pg.inner_text("#toast")).startswith("llama.cpp"), "a name was changed"

        # a sign-in that has ended
        m = await said(lambda r: r.fulfill(status=401, json={"error": "login required"}))
        assert "sign-in has ended" in m, m
        await pg.wait_for_selector("#pw", state="visible", timeout=5000)
        await b.close()
    print("ALL PASSED")

asyncio.run(main())
