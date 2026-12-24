# Phone-width fit checks found by the Dec 13 UI sweep: in node details the Pause menu leaves its label alone, the
# GPU line stays on one line and the model buttons keep the model name readable; in a new chat's Task mode a long
# project name stays inside the chat box and the model box keeps a usable width; no Settings section is wider than the screen, nor is
# Models with a pick recommended for several long-named nodes. Run after `sh testing/e2e/run.sh up`.
import asyncio, os, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from manynodes import many
from playwright.async_api import async_playwright
from pwlaunch import launch
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
POST = """async ([p, b]) => { const r = await fetch(p, {method: 'POST', credentials: 'same-origin', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(b)}); return r.json(); }"""


async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 390, "height": 844})
        async def route(r):
            resp = await r.fetch(); st = await resp.json()
            await r.fulfill(response=resp, json=many(st, 14))
        await ctx.route("**/api/state/events*", lambda r: r.abort()); await ctx.route("**/api/state", route)
        pg = await ctx.new_page(); errs = []
        pg.on("pageerror", lambda e: errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]"); await pg.wait_for_selector("#side-tasks")
        # node details: a simulated node with a GPU (manynodes gives every 4th node one)
        await pg.goto(U + "/#/nodes"); await pg.wait_for_timeout(1200)
        await pg.locator("section[data-page=nodes] b:visible").filter(has_text="-05").first.click(); await pg.wait_for_timeout(1000)
        pause = pg.locator("#node-drawer select[data-pause]")
        assert await pause.count() == 1, "node details have the Pause menu"
        label = pg.locator("#node-drawer .nset-row", has=pg.locator("select[data-pause]")).locator(".nset-l")
        lb, sb = await label.bounding_box(), await pause.bounding_box()
        assert lb["x"] + 30 < sb["x"], f"the Pause menu leaves its label readable: {lb} {sb}"
        v = pg.locator("#node-drawer .metric .v").filter(has_text="GB").last
        vb = await v.bounding_box(); lh = await v.evaluate("e => parseFloat(getComputedStyle(e).lineHeight) || 16")
        assert vb["height"] < lh * 1.6, f"the GPU line stays on one line: {vb}"
        grow = pg.locator("#node-drawer .model-box .row .grow").first
        assert await grow.count(), "node details list a model"
        assert (await grow.bounding_box())["width"] >= 100, "the model name keeps room next to its buttons"
        await pg.keyboard.press("Escape")
        # every Settings section fits the phone's width (Models once ran 247 px past it)
        await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(1200)
        secs = await pg.eval_on_selector_all("#set-nav a", "l => l.map(a => a.dataset.sec)")
        assert len(secs) > 8, f"the Settings sections are listed: {secs}"
        for sec in secs:
            await pg.locator(f"#set-nav a[data-sec={sec}]").click(); await pg.wait_for_timeout(200)
            w = await pg.evaluate("document.documentElement.scrollWidth")
            assert w <= 390, f"Settings, {sec} is {w} px wide on a 390 px phone"
        # Models: a pick recommended for three nodes with long names wraps instead of widening the page (it ran 24 px past it)
        async def recommend(r):
            resp = await r.fetch(headers={**r.request.headers, "if-none-match": ""}); m = await resp.json()
            m["recommended"] = {n["id"]: {"name": m["catalog"][0]["id"]} for n in long_nodes}
            await r.fulfill(response=resp, json=m)
        async def long_names(r):
            resp = await r.fetch(); st = many(await resp.json(), 14)
            for n in st["nodes"]: n["name"] = n["hello"]["hostname"] = "a-long-node-name-" + n["id"][-3:]
            long_nodes[:] = st["nodes"]
            await r.fulfill(response=resp, json=st)
        long_nodes = []
        await ctx.route("**/api/models", recommend); await ctx.route("**/api/state", long_names)
        await pg.goto(U + "/#/models"); await pg.reload()
        await pg.locator("#catalog .pill", has_text="Recommended").first.wait_for()
        w = await pg.evaluate("document.documentElement.scrollWidth")
        assert w <= 390, f"Models is {w} px wide on a 390 px phone"
        await ctx.unroute("**/api/models", recommend); await ctx.unroute("**/api/state", long_names)
        # task mode in a new chat, with a project whose name is long
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Phone fit check with a very long project name that goes on and on"}]))["id"]
        try:
            await pg.goto(U + "/#/chat"); await pg.wait_for_timeout(1000)
            await pg.locator("#pj-mode button[data-mode=task]").click(); await pg.wait_for_timeout(500)
            box = await pg.locator("section[data-page=chat] .chat-compose").first.bounding_box()
            proj = await pg.locator("#nt-project").bounding_box()
            assert proj["x"] + proj["width"] <= box["x"] + box["width"] + 1, f"the project box stays inside the chat box: {proj} {box}"
            assert (await pg.locator("#chat-node").bounding_box())["width"] >= 110, "the model box keeps a usable width"
            sb = await pg.locator("#chat-send").bounding_box()
            assert sb["x"] + sb["width"] > box["x"] + box["width"] - 40, "Start task stays at the right"
        finally:
            await pg.evaluate("([p]) => fetch(p, {method: 'DELETE', credentials: 'same-origin'})", [f"/api/projects/{pid}"])
        await b.close()
        assert not errs, f"page errors: {errs}"
        print("phonefit: ok")
asyncio.run(main())
