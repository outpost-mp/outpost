# Controls that save as soon as they change must show the saved value again when the controller refuses the
# change: Settings boxes (memory, local-only, wake, built-in node, cards that save themselves) and a chat answer's
# "Try on…" menu, a user's role. Also: the phone Settings search icon sits inside its box. Run after `sh testing/e2e/run.sh up`.
import asyncio, os, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from playwright.async_api import async_playwright
from pwlaunch import launch
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
POST = """async ([p, b]) => { const r = await fetch(p, {method: 'POST', credentials: 'same-origin', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(b)}); return r.json(); }"""


async def refuse(ctx):
    async def h(r):
        if r.request.method != "GET": await r.fulfill(status=500, json={"error": "refused by the test"})
        else: await r.fallback()
    await ctx.route("**/api/**", h)
    return h


async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900})
        pg = await ctx.new_page()
        await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]"); await pg.wait_for_selector("#side-tasks")
        chat = (await pg.evaluate(POST, ["/api/chats", {"text": "Refused save check", "node": "auto"}]))["id"]
        await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(1200)
        h = await refuse(ctx)
        for sec, box in [("mem", "#set-mem-on"), ("sec", "#set-localonly"), ("nodes", "#set-wake"), ("nodes", "#set-autofree"), ("tasks", "#set-websearch")]:
            await pg.click(f'#set-nav a[data-sec="{sec}"]'); await pg.wait_for_timeout(300)
            before = await pg.is_checked(box)
            await pg.click(box); await pg.wait_for_timeout(1500)  # autosave cards wait 300 ms, then the reload
            assert await pg.is_checked(box) == before, f"{box} keeps the refused value"
        assert await pg.locator(".sb-bar:not(.hidden)").count() == 0, "a refused autosave leaves nothing in the save bar"
        # the advisor saves itself too, and goes back also while the dropdown still has the focus
        await pg.click('#set-nav a[data-sec="model"]'); await pg.wait_for_timeout(300)
        before = await pg.input_value("#set-advisor")
        other = next(v for v in await pg.eval_on_selector_all("#set-advisor option:not([disabled])", "os => os.map(o => o.value)") if v != before)
        await pg.focus("#set-advisor"); await pg.select_option("#set-advisor", other)
        await pg.wait_for_function("(v) => document.getElementById('set-advisor').value === v && settings && !autosaves.size && document.getElementById('toast').textContent.toLowerCase().includes('refused')", arg=before, timeout=8000)
        # a pasted key is still in its box after a refused save, so it does not have to be found again
        for sec, box, save in [("keys", "#set-or-key", "#set-or-key-save"), ("keys", "#set-hf", "#set-hf-save")]:
            await pg.click(f'#set-nav a[data-sec="{sec}"]'); await pg.wait_for_selector(box)
            await pg.fill(box, "pasted-key")
            async with pg.expect_response(lambda r: r.url.endswith("/api/settings") and r.request.method == "POST"): await pg.click(save)
            await pg.wait_for_timeout(600)
            assert await pg.input_value(box) == "pasted-key", f"{box} loses the key when the save is refused"
            await pg.fill(box, "")
        # a field waiting in the save bar keeps what was typed when another box's save is refused
        await pg.click('#set-nav a[data-sec="tasks"]'); await pg.wait_for_timeout(300)
        await pg.fill("#set-instr", "typed, not saved"); await pg.wait_for_timeout(200)
        await pg.click("#set-websearch"); await pg.wait_for_timeout(1500)
        assert await pg.input_value("#set-instr") == "typed, not saved", "unsaved typing survives the reload"
        await ctx.unroute("**/api/**", h)
        await pg.click(".sb-bar [data-sb=drop]")
        # chat: "Try on…" is a menu and goes back to its label
        await pg.goto(U + f"/#/chat/{chat}"); await pg.wait_for_selector("[data-tryon]", timeout=30000); await pg.wait_for_timeout(800)
        h = await refuse(ctx)
        sel = pg.locator("[data-tryon]").last
        opts = await sel.evaluate("s => [...s.options].map(o => o.value).filter(Boolean)")
        await sel.select_option(opts[0]); await pg.wait_for_timeout(800)
        assert await pg.locator("[data-tryon]").last.input_value() == "", "Try on goes back to its label"
        await ctx.unroute("**/api/**", h)
        await pg.evaluate("([p]) => fetch(p, {method: 'DELETE', credentials: 'same-origin'})", [f"/api/chats/{chat}"])
        # Users: a refused role change shows the saved role again (the table's HTML is unchanged, so it must redraw anyway)
        uid = (await pg.evaluate(POST, ["/api/users", {"name": "refused-save-" + os.urandom(3).hex(), "role": "user"}]))["user"]["id"]
        await pg.goto(U + "/#/users"); await pg.wait_for_selector(f'tr[data-id="{uid}"] [data-us=role]')
        h = await refuse(ctx)
        await pg.select_option(f'tr[data-id="{uid}"] [data-us=role]', "admin"); await pg.wait_for_timeout(1000)
        assert await pg.input_value(f'tr[data-id="{uid}"] [data-us=role]') == "user", "the refused role goes back"
        await ctx.unroute("**/api/**", h)
        await pg.evaluate(POST, [f"/api/users/{uid}", {"disabled": True}])
        # phone: the search icon is inside the Settings search box
        await pg.set_viewport_size({"width": 390, "height": 844})
        await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(800)
        ico, box = await pg.locator(".set-search .ss-ico").bounding_box(), await pg.locator("#set-q").bounding_box()
        assert box["x"] <= ico["x"] <= box["x"] + 40, f"search icon inside the box: {ico} {box}"
        await b.close()
        print("refusedsave: ok")
asyncio.run(main())
