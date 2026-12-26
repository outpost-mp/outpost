# Settings marks every cluster setting that differs from a fresh install with a quiet "Changed" and a Reset
# button, and puts a dot on its section's link. A switch that saves itself (Resume interrupted tasks) resets
# and saves at once; a field in a card with a Save button (Command sandbox) resets into the save bar.
# Also checks the node details' First token and Prompt rows and the 90d range (nodehist.go) after one chat.
# Shots (light, dark, phone) in $OUTPOST_E2E_DIR/shots/setdefaults/.
import asyncio, json, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/setdefaults/"
os.makedirs(S, exist_ok=True)
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(r => r.json())"

def check(c, msg):
    if not c: raise SystemExit("FAIL: " + msg)

async def fake90(route):
    r = await route.fetch(); d = await r.json()
    import math, time
    day = 86400; t0 = (int(time.time()) // day - 89) * day
    for nid in d["nodes"]:
        pts = []
        for i in range(90):
            slow = 1.25 if i >= 61 else 1.0  # an update on day 61 made it slower
            pts.append({"t": t0 + i * day, "cpu": round(35 + 10 * math.sin(i / 5), 1), "ram": round(55 + 5 * math.sin(i / 9), 1), "gpu": -1, "vram": -1, "temp": -1,
                        "tps": round(14.2 / slow + 0.4 * math.sin(i), 1), "ft": round(1.6 * slow + 0.2 * math.sin(i / 3), 2), "pp": round(820 / slow + 30 * math.sin(i / 4), 1)})
        d["nodes"][nid] = pts
    await route.fulfill(response=r, json=d)

async def section(pg, sec):
    await pg.evaluate("(s) => document.querySelector('#set-nav a[data-sec=' + s + ']').click()", sec)
    await pg.wait_for_timeout(300)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None)
        first = True
        for scheme, vp in [("light", {"width": 1280, "height": 800}), ("dark", {"width": 1280, "height": 800}), ("phone", {"width": 390, "height": 800})]:
            ctx = await b.new_context(viewport=vp, ignore_https_errors=True, device_scale_factor=2)
            await ctx.add_init_script("try { localStorage.setItem('outpost.theme','%s') } catch (e) {}" % ("light" if scheme == "phone" else scheme))
            await ctx.request.post(U + "/api/login", data=json.dumps({"password": pw}), headers={"content-type": "application/json"})
            pg = await ctx.new_page()
            errors = []
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
            await pg.goto(U + "/#/settings"); await pg.wait_for_selector("#set-nav")
            await pg.wait_for_timeout(1200)
            if first:
                # Start from the defaults for the two settings this script changes.
                await pg.evaluate(POST, ["/api/settings", {"auto_resume": True, "sandbox": "basic", "best_of_n": "hard"}])
                await pg.reload(); await pg.wait_for_timeout(1200)
            await section(pg, "tasks")
            check(await pg.locator("[data-chg-key=auto_resume]").count() == 0, "auto resume marked while at its default")
            # A switch that saves itself.
            await pg.click("#set-autoresume")
            await pg.wait_for_selector("[data-chg-key=auto_resume]")
            await pg.wait_for_timeout(800)  # autosave
            s = await pg.evaluate("fetch('/api/settings').then(r => r.json())")
            check(s["auto_resume"] is False, "the switch saved")
            check(await pg.locator("#set-nav a[data-sec=tasks].chg").count() == 1, "the Tasks link has a dot")
            if first:  # the rig plans with the stub Claude, so Default planner shows as changed; a fresh install would not
                check(await pg.locator("[data-chg-key=default_planner]").count() == 1, "the rig's planner is marked")
            await pg.select_option("#set-bestofn", "all"); await pg.wait_for_timeout(900)  # same card: saves itself
            await pg.locator("[data-chg-key=auto_resume]").scroll_into_view_if_needed()
            await pg.screenshot(path=S + "tasks-" + scheme + ".png")
            await pg.click("[data-set-reset=auto_resume]")
            await pg.wait_for_timeout(900)
            s = await pg.evaluate("fetch('/api/settings').then(r => r.json())")
            check(s["auto_resume"] is True and await pg.is_checked("#set-autoresume"), "Reset put the switch back on and saved it")
            check(await pg.locator("[data-chg-key=auto_resume]").count() == 0, "marker gone after Reset")
            await pg.click("[data-set-reset=best_of_n]"); await pg.wait_for_timeout(900)
            s = await pg.evaluate("fetch('/api/settings').then(r => r.json())")
            check(s["best_of_n"] == "hard", "best of n reset and saved: " + s["best_of_n"])
            check(await pg.locator("[data-chg-key=best_of_n], [data-chg-key=auto_resume]").count() == 0, "no marker once both are back")
            # A field in a card with a Save button: Reset goes through the save bar.
            await section(pg, "sec")
            await pg.focus("#set-sandbox"); await pg.select_option("#set-sandbox", "strict")  # a person focuses the field first (the save bar notes its old value then)
            await pg.click(".sb-bar [data-sb=save]"); await pg.wait_for_timeout(1000)
            await pg.locator("[data-chg-key=sandbox]").scroll_into_view_if_needed()
            await pg.screenshot(path=S + "sandbox-" + scheme + ".png")
            await pg.click("[data-set-reset=sandbox]")
            check(await pg.is_visible(".sb-bar"), "the save bar offers the reset")
            await pg.click(".sb-bar [data-sb=save]"); await pg.wait_for_timeout(1000)
            s = await pg.evaluate("fetch('/api/settings').then(r => r.json())")
            check(s["sandbox"] == "basic" and await pg.locator("[data-chg-key=sandbox]").count() == 0, "sandbox back to Basic")
            if first:
                # One chat on the fake model, which reports a prompt speed: the node's charts get the new rows.
                await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#chat-text")
                await pg.fill("#chat-text", "hello there"); await pg.click("#chat-send")
                await pg.wait_for_selector("#chat-msgs > .chat-answer .chat-text", timeout=60000); await pg.wait_for_timeout(1500)
                h = await pg.evaluate("fetch('/api/node-history?range=90d').then(r => r.json())")
                pts = [x for v in h["nodes"].values() for x in v]
                check(h["step"] == 86400 and any(x["ft"] > 0 for x in pts) and any(x["pp"] == 850 for x in pts), "90d history has first token and prompt speed: %s" % pts[-1:])
            await pg.goto(U + "/#/nodes"); await pg.wait_for_selector("#nodes .nv-row")
            await pg.click("#nodes .nv-row"); await pg.wait_for_selector("#node-drawer:not(.hidden)")
            await pg.wait_for_timeout(1200)
            try:  # a fresh rig needs a minute of heartbeats before the charts start
                await pg.wait_for_function("() => [...document.querySelectorAll('#node-drawer .hist-row .k')].some((k) => k.textContent === 'Prompt')", timeout=120000)
            except Exception:
                pass
            if not await pg.locator("#node-drawer .hist-fold[open]").count(): await pg.click("#node-drawer .hist-fold > summary")
            rows = await pg.locator("#node-drawer .hist-row .k").all_inner_texts()
            check("First token" in rows and "Prompt" in rows, "1h rows: %s" % rows)
            await pg.screenshot(path=S + "nodes-1h-" + scheme + ".png")
            # 90 days (SIMULATED in the shot: a rig a few minutes old has one daily point, so the page is fed a made-up history).
            await pg.route("**/api/node-history?range=90d", fake90)
            await pg.click("#node-drawer [data-hist-range='90d']"); await pg.wait_for_timeout(2500)
            rows = await pg.locator("#node-drawer .hist-row .k").all_inner_texts()
            check("First token" in rows and "Prompt" in rows and "Speed" in rows, "90d rows: %s" % rows)
            box = pg.locator("#node-drawer .hist-box").first
            await box.scroll_into_view_if_needed()
            await pg.screenshot(path=S + "nodes-90d-" + scheme + ".png")
            check(not errors, "page errors: %s" % errors)
            first = False
            await ctx.close()
        await b.close()
        print("PASS setdefaults")

asyncio.run(main())
