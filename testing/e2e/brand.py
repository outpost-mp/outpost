# Settings → Display and alerts → Name and color: an admin names the controller and picks an accent preset; the sidebar,
# the tab title and the accent follow at once and after a reload; Reset puts the defaults back. Light, dark and phone.
# Shots in $OUTPOST_E2E_DIR/shots/brand/.
import asyncio, json, os, ssl, urllib.request, http.cookiejar
from playwright.async_api import async_playwright
from pwlaunch import launch
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/brand/"
os.makedirs(S, exist_ok=True)
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

def check(c, msg):
    if not c: raise SystemExit("FAIL: " + msg)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None)
        for scheme, vp in [("light", {"width": 1280, "height": 800}), ("dark", {"width": 1280, "height": 800}), ("phone", {"width": 390, "height": 800})]:
            ctx = await b.new_context(viewport=vp, ignore_https_errors=True)
            await ctx.add_init_script("localStorage.setItem('outpost.theme','%s')" % ("light" if scheme == "phone" else scheme))
            await ctx.request.post(U + "/api/login", data=json.dumps({"password": pw}), headers={"content-type": "application/json"})
            pg = await ctx.new_page()
            await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(1500)
            await pg.evaluate("document.querySelector('#set-nav a[data-sec=ui]').click()")
            await pg.click("#brand-card summary")
            await pg.wait_for_selector("#brand-name", state="visible")
            # default state
            check(await pg.evaluate("document.documentElement.getAttribute('data-accent')") is None, "default has no accent")
            check((await pg.title()).startswith("Outpost"), "default title " + await pg.title())
            await pg.fill("#brand-name", "Home lab")
            await pg.click("#brand-swatches [data-accent=teal]")
            await pg.click(".sb-bar [data-sb=save]")
            await pg.wait_for_function("() => document.documentElement.getAttribute('data-accent') === 'teal'")
            check(await pg.inner_text(".side-head .brand") == "Home lab", "sidebar name")
            check((await pg.title()) == "Settings · Home lab", "tab title " + await pg.title())
            await pg.screenshot(path=S + "settings-" + scheme + ".png")
            await pg.goto(U + "/#/chat"); await pg.wait_for_timeout(800)
            check((await pg.title()) == "Chat · Home lab", "chat title " + await pg.title())
            await pg.screenshot(path=S + "chat-" + scheme + ".png")
            await pg.reload(); await pg.wait_for_timeout(1500)
            check(await pg.evaluate("document.documentElement.getAttribute('data-accent')") == "teal", "accent survives reload")
            check(await pg.inner_text(".side-head .brand") == "Home lab" or scheme == "phone", "name survives reload")
            await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(800)
            await pg.evaluate("document.querySelector('#set-nav a[data-sec=ui]').click()")
            await pg.click("#brand-card summary"); await pg.click("#brand-reset")
            await pg.wait_for_function("() => document.documentElement.getAttribute('data-accent') === null")
            check((await pg.title()).startswith("Outpost"), "title back to default")
            await ctx.close()
        await b.close()
    print("brand ok")
asyncio.run(main())
