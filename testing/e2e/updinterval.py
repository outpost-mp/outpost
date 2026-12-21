# Update-check interval: Settings has no box for it any more (the 6-hour default suits everyone; the API and the
# config file still take a value). A value set through the API shows on the Nodes page ("Checks every 24 hours") and
# survives saving the Updates card; out-of-range values are refused; 0 goes back to the 6-hour default. Leaves the default set.
# Run after `sh testing/e2e/run.sh up`. The Go side is TestUpdateCheckInterval (cmd/outpost/update_source_test.go).
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

POST = "async ([p, b]) => { const r = await fetch(p, {method: 'POST', credentials: 'same-origin', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(b)}); return r.status; }"
GET = "async (p) => (await fetch(p, {credentials: 'same-origin'})).json()"

async def open_updates(pg):
    await pg.goto(U + "/#/settings"); await pg.wait_for_selector("#set-q"); await pg.wait_for_timeout(600)
    await pg.locator("#set-nav a[data-sec=upd]").click(); await pg.wait_for_selector("#set-ghupd", state="visible")
    await pg.wait_for_timeout(300)

async def save_and_settle(pg):
    # The bar's Save ends by reloading the form from the server (loadSettings), which sets every field to its saved
    # value. A change typed before that finishes is overwritten and the bar hides (seen once in Firefox, the
    # nightly run's second save), so wait for the reload to be over before touching the next field.
    await pg.click(".sb-bar [data-sb=save]")
    await pg.wait_for_selector(".sb-bar", state="hidden")
    for _ in range(100):
        if not await pg.evaluate("() => SaveBar.saving()"): break
        await pg.wait_for_timeout(100)
    await pg.wait_for_load_state("networkidle"); await pg.wait_for_timeout(500)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900})
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(1000)
        try:
            assert await pg.evaluate(POST, ["/api/settings", {"github_check_hours": 0}]) == 200
            await open_updates(pg)
            assert await pg.locator("#set-ghhours").count() == 0, "no interval box in Settings"

            # set through the API; saving the Updates card from the page must not put it back to the default
            assert await pg.evaluate(POST, ["/api/settings", {"github_check_hours": 24}]) == 200
            await pg.reload(); await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(800)
            await open_updates(pg)
            await pg.focus("#set-ghauto"); await pg.check("#set-ghauto")  # focus first, as a person would: the save bar notes the old value on focus
            await save_and_settle(pg)
            s = await pg.evaluate(GET, "/api/settings")
            assert s.get("github_check_hours") == 24 and s.get("github_auto_install") is True, s
            await pg.focus("#set-ghauto"); await pg.uncheck("#set-ghauto")
            await save_and_settle(pg)
            st = await pg.evaluate(GET, "/api/state")
            assert (st.get("github_updates") or {}).get("check_hours") == 24, st.get("github_updates")

            # the Nodes page says it
            await pg.goto(U + "/#/nodes"); await pg.wait_for_selector("#btn-best-all"); await pg.wait_for_timeout(1500)
            info = await pg.evaluate("document.getElementById('gh-info').textContent")
            assert "every 24 hours" in info, info

            assert await pg.evaluate(POST, ["/api/settings", {"github_check_hours": 2}]) == 200
            # out of range is refused and changes nothing
            for bad in (-3, 100000):
                assert await pg.evaluate(POST, ["/api/settings", {"github_check_hours": bad}]) == 400, bad
            assert (await pg.evaluate(GET, "/api/settings")).get("github_check_hours") == 2
        finally:
            # back to the default so later scripts see a plain rig
            await pg.evaluate(POST, ["/api/settings", {"github_check_hours": 0}])
        s = await pg.evaluate(GET, "/api/settings")
        assert s.get("github_check_hours") == 6, s.get("github_check_hours")
        assert not errs, errs
        await b.close()
    print("updinterval ok")

asyncio.run(main())
