# Background skills: Settings -> Tasks -> Background skills lists every skill; turning one off, editing the house
# style and resetting it save through the API and show at once; Settings -> Memory marks a Style: note as house
# style and shows the cluster's house style. Light, dark, phone. Run after `sh testing/e2e/run.sh up`.
import asyncio, json, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/bgskills/"
os.makedirs(S, exist_ok=True)
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

async def login(pg):
    await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]"); await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(1200)

async def api(pg, method, path, body=None):
    return await pg.evaluate("""([m,p,b]) => fetch(p,{method:m,headers:{'Content-Type':'application/json'},body:b===null?undefined:JSON.stringify(b)}).then(r=>r.json())""", [method, path, body])

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        for scheme, vw, vh, tag in (("light", 1440, 900, "desktop-light"), ("dark", 1440, 900, "desktop-dark"), ("dark", 390, 844, "phone")):
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": vw, "height": vh}, color_scheme=scheme, device_scale_factor=2)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            await login(pg)
            for s in (await api(pg, "GET", "/api/background-skills"))["skills"]:  # start from the defaults
                await api(pg, "POST", "/api/background-skills/" + s["name"], {"reset": True, "on": True})
            for m in (await api(pg, "GET", "/api/memory"))["memories"]:
                await pg.evaluate("id=>fetch('/api/memory/'+id,{method:'DELETE'})", m["id"])
            await pg.goto(U + "/#/settings"); await pg.wait_for_selector("#set-q"); await pg.wait_for_timeout(500)
            await pg.locator("#set-nav a[data-sec=tasks]").click()
            await pg.wait_for_selector("#bgs-list .mem-row")
            rows = pg.locator("#bgs-list .mem-row")
            assert await rows.count() == 12, await rows.count()
            assert "12 of 12 on" in await pg.locator("#bgs-count").inner_text()
            # turn Citing sources off, edit the house style
            await pg.locator("[data-bgs-on=citations]").uncheck(); await pg.wait_for_timeout(600)
            st = {s["name"]: s for s in (await api(pg, "GET", "/api/background-skills"))["skills"]}
            assert st["citations"]["on"] is False, st["citations"]
            await pg.click("[data-bgs-edit=house-style]"); await pg.wait_for_selector("#modal-bgs:not(.hidden)")
            await pg.fill("#bgs-text", "House style:\n- Use metric units.\n- Keep answers short; code first.")
            if tag == "desktop-light":
                await pg.evaluate("document.querySelector('#modal-bgs details').open = true")
                await pg.screenshot(path=S + tag + "-edit.png")
            await pg.click("#bgs-save"); await pg.wait_for_selector("#modal-bgs", state="hidden"); await pg.wait_for_timeout(500)
            st = {s["name"]: s for s in (await api(pg, "GET", "/api/background-skills"))["skills"]}
            assert st["house-style"]["edited"] and "code first" in st["house-style"]["text"], st["house-style"]
            await pg.locator("#bgs-list").scroll_into_view_if_needed()
            await pg.locator(".section-head:has(#bgs-count)").scroll_into_view_if_needed()
            await pg.screenshot(path=S + tag + "-card.png")
            # Memory: a Style: note is marked, and the cluster's house style is shown
            await api(pg, "POST", "/api/memory", {"text": "Style: Answer in British English.", "project": ""})
            await pg.evaluate("loadMemory()"); await pg.locator("#set-nav a[data-sec=mem]").click(); await pg.wait_for_timeout(800)
            txt = await pg.locator("#set-mem").inner_text()
            assert "House style" in txt and "British" in txt, txt
            await pg.evaluate("document.querySelector('#mem-style-wrap').open = true")
            assert "code first" in await pg.locator("#mem-style").inner_text()
            await pg.locator("#mem-style-wrap").scroll_into_view_if_needed()
            await pg.screenshot(path=S + tag + "-memory.png")
            # reset brings the default back
            await pg.locator("#set-nav a[data-sec=tasks]").click(); await pg.wait_for_selector("[data-bgs-reset=house-style]:not([disabled])")
            await pg.click("[data-bgs-reset=house-style]")
            await pg.locator("#ask-yes, .ask-yes, [data-ask=yes]").first.click()
            await pg.wait_for_timeout(600)
            st = {s["name"]: s for s in (await api(pg, "GET", "/api/background-skills"))["skills"]}
            assert not st["house-style"]["edited"], st["house-style"]
            await api(pg, "POST", "/api/background-skills/citations", {"on": True})
            await ctx.close()
        await b.close()
        assert not errs, errs
    print("bgskills ok")

asyncio.run(main())
