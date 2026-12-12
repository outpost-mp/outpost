# Models page: per-model sampler settings (dialog, pill, reset) and the "Download models from" setting.
import asyncio, os
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/modelsampling/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860}, color_scheme="light", device_scale_factor=2)
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/")
        await pg.fill("#pw", pw); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#tile-nodes, #side-tasks"); await pg.wait_for_timeout(1200)
        await pg.goto(U + "/#/models"); await pg.wait_for_selector("[data-act=model-sampling]", state="attached", timeout=20000)
        click = lambda: pg.evaluate("document.querySelector('[data-act=model-sampling]').click()")
        await click(); await pg.wait_for_selector("#modal-sampling:not(.hidden)")
        await pg.fill("#smp-temperature", "3"); await pg.click("#smp-save")
        await pg.wait_for_selector("#smp-err:not(.hidden)")
        await pg.fill("#smp-temperature", "0.25"); await pg.fill("#smp-top-k", "20"); await pg.fill("#smp-min-p", "0.05")
        await pg.screenshot(path=S + "dialog-light.png")
        await pg.click("#smp-save"); await pg.wait_for_selector("#modal-sampling.hidden", state="attached")
        await pg.wait_for_selector("text=Custom sampling", timeout=10000)
        await pg.screenshot(path=S + "row-light.png")
        await click()
        assert await pg.input_value("#smp-temperature") == "0.25" and await pg.input_value("#smp-top-k") == "20", "values saved"
        await pg.click("#smp-reset"); await pg.wait_for_selector("#modal-sampling.hidden", state="attached")
        await pg.wait_for_function("() => !document.body.innerText.includes('Custom sampling')", timeout=10000)
        # Download address: a bad one is refused, a good one saved, empty resets.
        await pg.goto(U + "/#/settings"); await pg.wait_for_selector("#set-model-source", state="attached")
        r = await pg.evaluate("""async () => { const o = {}; for (const v of ['ftp://x.example', 'https://mirror.example.com/']) {
          const x = await fetch('/api/settings', {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify({model_source: v})});
          o[v] = [x.status, (await x.json().catch(() => ({})))]; } return o; }""")
        assert r["ftp://x.example"][0] == 400, r
        assert r["https://mirror.example.com/"][0] == 200, r
        s = await pg.evaluate("fetch('/api/settings').then(r => r.json())")
        assert s["model_source"] == "https://mirror.example.com", s
        await pg.evaluate("fetch('/api/settings', {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify({model_source: ''})})")
        assert not errs, errs
        await b.close()
    print("modelsampling ok")
asyncio.run(main())
