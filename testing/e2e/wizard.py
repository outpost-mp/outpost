# Setup wizard (web/wizard.js): the rig's controller is past first-run (run.sh marks the wizard done), so it must not
# open by itself; Settings → Storage and backup → Run setup again opens it. Walks every step: name and color are
# saved and previewed, the models step, the first node (join command, the rig's node shown online), the starter model
# rows, privacy and updates (only changed values are sent), and the summary; Finish later closes it without saving.
# Light, dark and phone. Shots in $OUTPOST_E2E_DIR/shots/wizard/.
import asyncio, json, os
from playwright.async_api import async_playwright
from pwlaunch import launch
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/wizard/"
os.makedirs(S, exist_ok=True)
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

def check(c, msg):
    if not c: raise SystemExit("FAIL: " + msg)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None)
        for scheme, vp in [("light", {"width": 1280, "height": 860}), ("dark", {"width": 1280, "height": 860}), ("phone", {"width": 390, "height": 844})]:
            ctx = await b.new_context(viewport=vp, ignore_https_errors=True)
            await ctx.add_init_script("localStorage.setItem('outpost.theme','%s')" % ("light" if scheme == "phone" else scheme))
            await ctx.request.post(U + "/api/login", data=json.dumps({"password": pw}), headers={"content-type": "application/json"})
            api = lambda path: ctx.request.get(U + path)
            pg = await ctx.new_page()
            await pg.goto(U + "/#/chat"); await pg.wait_for_timeout(1500)
            check(await pg.is_hidden("#wizard"), "the wizard opened by itself on a controller that is past first run")
            s = await (await api("/api/settings")).json()
            check(s.get("setup_wizard_due") is False, "setup_wizard_due should be false: %r" % s.get("setup_wizard_due"))
            await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(1000)
            await pg.evaluate("document.querySelector('#set-nav a[data-sec=maint]').click()")
            await pg.click("#wiz-again")
            await pg.wait_for_selector("#wizard .wz-card h1")
            # 2 · Name: preview the color, then save
            check("Name this cluster" in await pg.inner_text("#wizard h1"), "step 1 heading")
            check("127.0.0.1:18460" in await pg.inner_text(".wz-addr"), "advertised address")
            await pg.fill("#wz-name", "Home lab")
            await pg.click("[data-wz-accent=teal]")
            await pg.wait_for_function("() => document.documentElement.getAttribute('data-accent') === 'teal'")
            await pg.screenshot(path=S + "name-" + scheme + ".png")
            await pg.click("[data-wz=next]")
            await pg.wait_for_selector("text=Where models live")
            s = await (await api("/api/settings")).json()
            check(s["instance_name"] == "Home lab" and s["instance_accent"] == "teal", "name and color saved: %r %r" % (s["instance_name"], s["instance_accent"]))
            # 3 · Models: free disk shown, two choices, nothing changed means nothing sent
            await pg.wait_for_function("() => /free/.test(document.querySelector('.wz-sub').textContent)")
            check(await pg.locator(".wz-opt label.o").count() == 2, "two model choices")
            await pg.screenshot(path=S + "models-" + scheme + ".png")
            await pg.click("[data-wz=next]")
            # 4 · First node: the join command and the rig's node online
            await pg.wait_for_selector("text=Add your first node")
            await pg.wait_for_function("() => /install|outpost/.test(document.getElementById('wz-cmd').textContent)", timeout=10000)
            await pg.wait_for_selector("#wz-live .wz-wait.ok", timeout=10000)
            check("online" in await pg.inner_text("#wz-live"), "node online line")
            await pg.screenshot(path=S + "node-" + scheme + ".png")
            await pg.click("[data-wz=next]")
            # 5 · Starter model: one row per online node
            await pg.wait_for_selector("text=Pick a starter model")
            await pg.wait_for_selector("#wz-live .wz-row", timeout=10000)
            await pg.wait_for_timeout(1500)
            await pg.screenshot(path=S + "model-" + scheme + ".png")
            await pg.click("[data-wz=next]")
            # 6 · Privacy and updates
            await pg.wait_for_selector("text=Privacy and updates")
            check(await pg.locator("#wz-own button.on").get_attribute("data-v") == (s.get("own_net") or "chat"), "phoning home shows the saved mode")
            await pg.click("#wz-cert summary")
            await pg.fill("#wz-cert-pem", "not a certificate"); await pg.fill("#wz-key-pem", "not a key")
            await pg.click("[data-wz=cert]")
            await pg.wait_for_function("() => /PEM|match/.test(document.getElementById('toast').textContent)", timeout=5000)
            check(await pg.is_visible("#wz-cert-pem"), "the certificate form stays open after a bad upload")
            await pg.click("#wz-upd [data-v=install]")
            await pg.screenshot(path=S + "privacy-" + scheme + ".png")
            await pg.click("[data-wz=next]")
            await pg.wait_for_selector("text=Home lab is ready")
            s = await (await api("/api/settings")).json()
            check(s["github_auto_install"] is True, "check and install saved")
            check(s["own_net"] == "chat" or s.get("own_net") is None, "unchanged phoning home not rewritten")
            await pg.screenshot(path=S + "done-" + scheme + ".png")
            await pg.click("[data-wz=chat]")
            await pg.wait_for_function("() => document.getElementById('wizard').classList.contains('hidden')")
            check("#/chat" in pg.url, "Start a chat goes to Chat")
            # Finish later from the first step closes it and leaves settings alone
            await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(800)
            await pg.evaluate("document.querySelector('#set-nav a[data-sec=maint]').click()")
            await pg.click("#wiz-again")
            await pg.wait_for_selector("#wizard .wz-card h1")
            await pg.click("[data-wz=later]")
            await pg.wait_for_function("() => document.getElementById('wizard').classList.contains('hidden')")
            # put the rig back
            await ctx.request.post(U + "/api/settings", data=json.dumps({"instance_name": "", "instance_accent": "", "github_auto_install": False}), headers={"content-type": "application/json"})
            await ctx.close()
            print("ok", scheme)
        await b.close()
    print("PASS wizard")

asyncio.run(main())
