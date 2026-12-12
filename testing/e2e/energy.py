# Electricity estimate card on the Spending page: shown for an admin, kWh and cost, nodes without a sensor named, price saved.
# The spending response is patched in the browser (the rig has no power sensor); energy.go has the unit tests.
import asyncio, json, os
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/energy/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs, saved = [], []
        for scheme, vp in [("light", (1360, 900)), ("dark", (1360, 900)), ("light", (390, 800))]:
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": vp[0], "height": vp[1]}, color_scheme=scheme)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#tile-nodes, #side-tasks"); await pg.wait_for_timeout(1200)
            async def spending(route):
                r = await route.fetch(); d = await r.json()
                d["energy"] = {"kwh": 41.236, "price_per_kwh": 0.18, "cost": 7.42, "nodes": [{"name": "gpu-desktop", "kwh": 30.1}, {"name": "cpu-server", "kwh": 11.136}], "days": [], "no_sensor": ["mac-mini"]}
                await route.fulfill(response=r, json=d)
            async def price(route):
                saved.append(json.loads(route.request.post_data)); await route.fulfill(json={"price_per_kwh": saved[-1]["price_per_kwh"]})
            await pg.route("**/api/spending?*", spending); await pg.route("**/api/spending", spending)
            await pg.route("**/api/spending/power-price", price)
            await pg.goto(U + "/#/spending"); await pg.wait_for_selector("#sp-energy:not(.hidden)")
            txt = await pg.inner_text("#sp-energy")
            assert "41.2 kWh" in txt and "gpu-desktop" in txt and "mac-mini" in txt and "floor" in txt, txt
            await pg.fill("#sp-kwh", "0.25"); await pg.click("#sp-kwh-save"); await pg.wait_for_timeout(500)
            assert saved and saved[-1]["price_per_kwh"] == 0.25
            await pg.locator("#sp-energy").scroll_into_view_if_needed()
            await pg.screenshot(path=S + f"energy-{scheme}-{vp[0]}.png")
            await ctx.close()
        assert not errs, errs
        await b.close()
    print("energy ok")
asyncio.run(main())
