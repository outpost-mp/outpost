# Nodes page "Pick best for all": the dialog lists one coding model per online node (what it replaces, the download),
# the confirm sends exactly the previewed picks, and a paused node is listed under "left alone" with the button off.
# The confirm is answered in the browser (page.route) so the rig's node does not start a real download that would
# change the model later scripts expect; the server side of the confirm is covered by cmd/outpost/place_all_test.go.
# Run after `sh testing/e2e/run.sh up`.
import asyncio, json, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

POST = "async ([p, b]) => { const r = await fetch(p, {method: 'POST', credentials: 'same-origin', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(b)}); return r.status; }"
GET = "async (p) => (await fetch(p, {credentials: 'same-origin'})).json()"

async def open_dialog(pg):
    await pg.click("#btn-best-all")
    await pg.wait_for_selector("#modal-best-all:not(.hidden)")
    await pg.wait_for_function("() => !document.getElementById('ball-list').textContent.includes('Checking every node')", timeout=30000)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900})
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(1000)
        await pg.goto(U + "/#/nodes"); await pg.wait_for_selector("#btn-best-all"); await pg.wait_for_timeout(1200)

        plan = await pg.evaluate(GET, "/api/placement/best-all")
        rows = plan.get("rows") or []
        assert rows, plan
        node = rows[0]["node"]
        change = [r for r in rows if r["state"] == "change"]
        assert change, f"the rig's node should get a better model than the tiny test one: {rows}"

        # 1. the preview
        await open_dialog(pg)
        lst = await pg.inner_text("#ball-list")
        for r in change:
            assert r["name"] in lst and r["label"] in lst, (r, lst)
            if r.get("prev"):
                assert "Replaces " + r["prev"] in lst, lst
            assert ("Downloads" in lst) if r.get("download") else ("Already on its disk" in lst), lst
        assert await pg.inner_text("#ball-sum") == f"{len(change)} to load, {sum(r['state'] == 'same' for r in rows)} already right"
        assert await pg.is_enabled("#ball-go")

        # 2. the confirm sends what was previewed
        sent = []
        async def answer(route):
            if route.request.method == "POST":
                sent.append(json.loads(route.request.post_data))
                await route.fulfill(status=200, content_type="application/json", body=json.dumps({"started": len(change), "skipped": []}))
            else:
                await route.continue_()
        await pg.route("**/api/placement/best-all", answer)
        await pg.click("#ball-go")
        await pg.wait_for_selector("#modal-best-all", state="hidden")
        assert sent and sent[0]["picks"] == [{"node": r["node"], "model": r["model"]} for r in change], sent
        toast = await pg.inner_text("#toast")
        assert "Setting up 1 node" in toast or f"Setting up {len(change)} nodes" in toast, toast
        await pg.unroute("**/api/placement/best-all")

        # 3. a paused node is left alone and nothing can be confirmed
        assert await pg.evaluate(POST, [f"/api/nodes/{node}/pause", {"mode": "now"}]) == 200
        try:
            await pg.wait_for_timeout(800)
            await open_dialog(pg)
            await pg.wait_for_selector(".ball-skips")
            skips = await pg.inner_text(".ball-skips")
            assert "left alone" in skips, skips
            await pg.click(".ball-skips summary")
            assert "paused" in await pg.inner_text(".ball-skips"), await pg.inner_text(".ball-skips")
            assert not await pg.is_enabled("#ball-go"), "nothing to load while the only node is paused"
            await pg.click("#modal-best-all [data-close]")
        finally:
            await pg.evaluate(POST, [f"/api/nodes/{node}/pause", {"mode": "resume"}])
        assert not errs, errs
        await b.close()
    print("pickbestall ok")

asyncio.run(main())
