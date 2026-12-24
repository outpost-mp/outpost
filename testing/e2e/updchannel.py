# Update channel box (Nodes page, update bar Details): after picking another branch the box keeps the pick while the
# confirm question is open (page redraws used to put the old channel back), after the save, and when the branch list
# is read again with the focus back on the box; cancelling the question goes back to the saved channel.
# The branch list and the save are answered by the script (the rig has no update server). Run after `sh testing/e2e/run.sh up`.
import asyncio, json, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs, saved, cur = [], [], {"branch": "dev"}
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900})
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        async def state(route):
            r = await route.fetch(); d = await r.json()
            d["github_updates"] = dict(d.get("github_updates") or {}, branch=cur["branch"], enabled=True)
            await route.fulfill(response=r, json=d)
        async def branches(route):
            # "selected" is deliberately the old channel: the list can be answered before the save lands
            await route.fulfill(json={"branches": [{"branch": "dev", "version": "1.0.1-dev.5"}, {"branch": "premium-feel", "version": "1.0.1-premium-feel.7"}], "selected": "dev"})
        async def channel(route):
            saved.append(json.loads(route.request.post_data)["branch"]); cur["branch"] = saved[-1]
            await route.fulfill(json={"branch": saved[-1]})
        await pg.route("**/api/state", state); await pg.route("**/api/state/events*", lambda r: r.abort())
        await pg.route("**/api/github-updates/branches", branches); await pg.route("**/api/github-updates/channel", channel)
        await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(800)
        await pg.goto(U + "/#/nodes"); await pg.wait_for_selector("#upd-bar .upd-bar"); await pg.wait_for_timeout(800)
        await pg.evaluate("updPanel = true; renderUpdates()"); await pg.wait_for_selector("#gh-channel", state="visible")
        assert await pg.input_value("#gh-channel") == "dev"
        await pg.focus("#gh-channel"); await pg.wait_for_selector("#gh-channel option[value=premium-feel]", state="attached")

        # pick, and let the page redraw while the question is open
        await pg.select_option("#gh-channel", "premium-feel"); await pg.wait_for_selector("#modal-ask:not(.hidden)")
        await pg.evaluate("refresh()"); await pg.wait_for_timeout(600)
        assert await pg.input_value("#gh-channel") == "premium-feel", "the pick stays in the box while the question is open"
        await pg.click("#ask-yes"); await pg.wait_for_timeout(800)
        assert saved == ["premium-feel"], saved
        assert await pg.input_value("#gh-channel") == "premium-feel", "the saved channel shows after the save"
        # the focus is back on the box and the list is read again, with a stale "selected"
        await pg.focus("#gh-channel"); await pg.evaluate("loadBranches()"); await pg.wait_for_timeout(600)
        assert await pg.input_value("#gh-channel") == "premium-feel", "reading the list again keeps the saved channel"
        await pg.evaluate("document.activeElement.blur(); refresh()"); await pg.wait_for_timeout(600)
        assert await pg.input_value("#gh-channel") == "premium-feel"

        # cancelling the question goes back to the saved channel and saves nothing
        await pg.focus("#gh-channel"); await pg.select_option("#gh-channel", "dev"); await pg.wait_for_selector("#modal-ask:not(.hidden)")
        await pg.click("#ask-no"); await pg.wait_for_timeout(500)
        assert saved == ["premium-feel"] and await pg.input_value("#gh-channel") == "premium-feel"
        assert not errs, errs
        await b.close()
    print("updchannel ok")

asyncio.run(main())
