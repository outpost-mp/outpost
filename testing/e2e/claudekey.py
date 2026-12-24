# Settings → API keys → Claude: the key test (good, refused, no credit), the monthly cap beside the task cap, and the
# model list read from the (stub) models API with a model newer than Outpost. Also: the old #/stash address of Artifacts.
# Shots: run/shots/claudekey/. Puts the rig's key, model and cap back.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
S = E + "shots/claudekey/"; os.makedirs(S, exist_ok=True)
CARD = ".card:has(#set-key)"

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        for scheme, w, h in (("light", 1360, 900), ("dark", 1360, 900), ("phone", 390, 844)):
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": w, "height": h}, device_scale_factor=2, color_scheme="light" if scheme == "light" else "dark")
            pg = await ctx.new_page(); errs = []
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#side", state="visible" if w > 900 else "attached"); await pg.wait_for_function("() => !!state")
            await pg.evaluate("() => fetch('/api/spending/cap', {method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify({cap_usd: 0})})")
            get = lambda: pg.evaluate("() => fetch('/api/settings').then(r => r.json())")
            before = await get()
            await pg.goto(U + "/#/settings"); await pg.wait_for_function("() => !!settings && !!document.querySelector('#set-model option')")
            await pg.evaluate("() => document.querySelector('#set-nav a[data-sec=keys]').click()"); await pg.wait_for_selector("#set-key", state="visible")
            out = lambda s: pg.wait_for_function("(s) => document.querySelector('#set-key-out').textContent.includes(s)", arg=s, timeout=15000)

            # a refused key is tested before it is saved, and the saved one stays
            await pg.fill("#set-key", "sk-wrong"); await pg.click("#set-key-test"); await out("does not accept this key")
            await pg.locator(CARD).screenshot(path=S + f"refused-{scheme}.png")
            await pg.fill("#set-key", "sk-no-credit"); await pg.click("#set-key-test"); await out("credit balance is too low")
            assert "The key is right" in await pg.inner_text("#set-key-out")
            await pg.locator(CARD).screenshot(path=S + f"nocredit-{scheme}.png")
            assert (await get())["anthropic_key_hint"] == before["anthropic_key_hint"], "a test saved the key"

            # Save tests by itself
            await pg.fill("#set-key", "sk-test-key"); await pg.click("#set-key-save"); await out("The key works")
            assert await pg.input_value("#set-key") == ""

            # the list now holds a model this Outpost has never heard of, first of its kind
            await pg.wait_for_function("() => !!document.querySelector('#set-model option[value=\"claude-opus-9-1\"]')", timeout=15000)
            opts = await pg.eval_on_selector_all("#set-model option", "(o) => o.map((x) => [x.value, x.textContent, x.parentElement.tagName])")
            byid = {o[0]: o for o in opts}
            assert "price not known, counted as $5 / $25" in byid["claude-opus-9-1"][1] and byid["claude-opus-9-1"][2] == "SELECT", byid["claude-opus-9-1"]
            assert byid["claude-opus-5-6"][2] == "OPTGROUP" and "retiring" in byid["claude-opus-4-5-20251101"][1], opts
            await pg.focus("#set-model"); await pg.select_option("#set-model", "claude-opus-9-1")  # focused first, as by a person: the save bar goes by that
            await pg.evaluate("() => loadSettings()")  # a reload meanwhile keeps the choice and its note
            assert "price is not known yet" in await pg.inner_text("#set-model-note")
            assert await pg.evaluate("() => { const e = document.querySelector('#set-model-note'); return e.scrollHeight <= e.clientHeight + 1; }"), "the note is cut short"

            # both caps and the model are saved from the one save bar
            await pg.fill("#set-mcap", "30"); await pg.fill("#set-cap", "3")
            await pg.evaluate("() => document.activeElement.blur()"); await pg.wait_for_timeout(3500)  # the "saved" note is gone
            await pg.locator(CARD).screenshot(path=S + f"card-{scheme}.png")
            await pg.screenshot(path=S + f"page-{scheme}.png")
            await pg.click("[data-sb=save]")
            for _ in range(50):
                s = await get()
                if s["monthly_cap_usd"] == 30 and s["claude_model"] == "claude-opus-9-1": break
                await pg.wait_for_timeout(100)
            assert (s["monthly_cap_usd"], s["default_cap_usd"], s["claude_model"]) == (30, 3, "claude-opus-9-1"), s
            await pg.wait_for_function("() => document.querySelector('.sb-bar').classList.contains('hidden')")
            await pg.goto(U + "/#/spending"); await pg.wait_for_function("() => document.querySelector('#sp-cap').value === '30'")
            await pg.goto(U + "/#/settings"); await pg.evaluate("() => document.querySelector('#set-nav a[data-sec=keys]').click()"); await pg.fill("#set-mcap", ""); await pg.click("[data-sb=save]")
            for _ in range(50):
                if (await get())["monthly_cap_usd"] == 0: break
                await pg.wait_for_timeout(100)
            assert (await get())["monthly_cap_usd"] == 0, "an emptied cap is still on"

            # links to the old address of the Artifacts page still open it
            await pg.goto(U + "/#/stash"); await pg.wait_for_function("() => location.hash === '#/artifacts' && page === 'stash' && document.title.includes('Artifacts')")
            await pg.evaluate("(s) => fetch('/api/settings', {method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify({claude_model: s.claude_model, default_cap_usd: s.default_cap_usd})})", before)
            assert not errs, errs
            await ctx.close()
        await b.close()
    print("claudekey ok")
asyncio.run(main())
