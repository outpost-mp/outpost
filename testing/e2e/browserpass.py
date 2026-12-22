"""Browser pass: open every page in dark, light and phone width; report script errors, console errors and sideways overflow.
Screenshots go to $BROWSERPASS_OUT (default $OUTPOST_E2E_DIR/pass). Run against the rig (sh testing/e2e/run.sh up)."""
import asyncio, os, json
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
OUT = os.environ.get("BROWSERPASS_OUT", E + "pass") + "/"
os.makedirs(OUT, exist_ok=True)
U = "https://127.0.0.1:18460"
PAGES = ["chat", "projects", "stash", "nodes", "models", "spending", "settings", "users", "scheduled", "image", "cad"]
MODES = [("dark", "dark", 1360, 850), ("light", "light", 1360, 850), ("phone", "dark", 390, 844)]
async def main():
    findings = []
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None)
        for name, scheme, w, h in MODES:
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": w, "height": h}, color_scheme=scheme)
            pg = await ctx.new_page()
            errs = []
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append("pageerror: " + str(e)))
            pg.on("console", lambda m: errs.append("console: " + m.text) if m.type == "error" and not console_noise(m.text) else None)
            await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#chat-text", timeout=15000)
            for pgname in PAGES:
                errs.clear()
                await pg.goto(U + "/#/" + pgname); await pg.wait_for_timeout(1200)
                await pg.screenshot(path=f"{OUT}{pgname}-{name}.png")
                ov = await pg.evaluate("document.documentElement.scrollWidth - document.documentElement.clientWidth")
                if ov > 1: findings.append(f"{pgname} {name}: sideways overflow {ov}px")
                for e in errs: findings.append(f"{pgname} {name}: {e}")
            # every Settings section (the sections are one page; the left list scrolls to each)
            await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(1200)
            secs = await pg.evaluate("[...document.querySelectorAll('#set-nav a')].map(a => a.dataset.sec)")
            for sec in secs:
                errs.clear()
                await pg.evaluate("(sec) => document.querySelector('#set-nav a[data-sec=' + sec + ']').click()", sec); await pg.wait_for_timeout(600)
                await pg.screenshot(path=f"{OUT}settings-{sec}-{name}.png")
                ov = await pg.evaluate("document.documentElement.scrollWidth - document.documentElement.clientWidth")
                if ov > 1: findings.append(f"settings/{sec} {name}: sideways overflow {ov}px")
                for e in errs: findings.append(f"settings/{sec} {name}: {e}")
            await ctx.close()
        await b.close()
    print("\n".join(findings) or "no findings")
    if findings: raise SystemExit(1)
asyncio.run(main())
