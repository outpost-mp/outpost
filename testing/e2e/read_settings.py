"""Faults found by reading the Settings, Usage, Skills and setup wizard code (docs/roadmap/web-read-settings.md): what is
typed or picked is not lost, and a page does not say something was saved, capped or changed when it was not. Every check
is on its own, so one run shows all that fail. Settings, caps and shares are answered here and never reach the rig; the
one skill it makes is deleted again. Run after `sh testing/e2e/run.sh up`."""
import asyncio, json, os, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from playwright.async_api import async_playwright
from pwlaunch import BROWSER, launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
BAR = "!!document.querySelector('.sb-bar:not(.hidden)')"
bad = []


def check(ok, what):
    if not ok: bad.append(what); print("FAIL:", what)


async def until(pg, js, what, ms=4000):
    for _ in range(ms // 50):
        if await pg.evaluate(js): return True
        await pg.wait_for_timeout(50)
    check(False, what); return False


class Rig:
    """The page, and the answers that stand in for the controller's."""
    async def start(self, b):
        self.ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 900})
        r = await self.ctx.request.post(U + "/api/login", data=json.dumps({"password": pw}), headers={"content-type": "application/json"})
        assert r.ok, "sign-in: %d" % r.status
        self.pg = await self.ctx.new_page(); self.errs = []
        self.pg.on("pageerror", lambda e: None if console_noise(str(e)) else self.errs.append(str(e)))
        self.base = {**await self.get("/api/settings"), "monthly_cap_usd": 0, "monthly_cap_asked": True}
        self.over, self.posts, self.caps = {}, [], []
        await self.pg.route("**/api/settings", self.settings)
        await self.pg.route("**/api/spending/cap", self.cap)
        await self.pg.goto(U + "/#/settings"); await self.pg.wait_for_function("() => settings && state && me.name")

    async def get(self, path): return await (await self.ctx.request.get(U + path)).json()

    async def settings(self, r):
        if r.request.method == "POST": self.posts.append(r.request.post_data_json)
        await r.fulfill(json={**self.base, **self.over})

    async def cap(self, r): self.caps.append(r.request.post_data_json); await r.fulfill(json={})

    async def section(self, sec):  # a fresh Settings page at one section, every fold open
        self.over = {}; self.posts.clear(); self.caps.clear()
        await self.pg.goto("about:blank"); await self.pg.goto(U + "/#/settings")
        await self.pg.wait_for_function("() => settings && state && me.name")
        await self.pg.evaluate("(s) => { document.querySelector('#set-nav a[data-sec=' + s + ']').click(); document.querySelectorAll('.set-sec details').forEach((d) => { d.open = true; }); }", sec)
        await self.reload()

    async def reload(self):  # the settings read again, as when another tab changed one
        await self.pg.evaluate("async () => { await loadSettings(); await loadSecurity(); }")


async def brand(r):  # 3
    pg = r.pg; await r.section("ui")
    await pg.click("#brand-swatches [data-accent=teal]")
    if not await until(pg, BAR, "3: a color picked on its own does not raise the save bar", 1000): return
    await pg.evaluate("loadSettings()")
    check(await pg.get_attribute("#brand-swatches [data-accent=teal]", "aria-pressed") == "true", "3: a reload takes the picked color away")
    await pg.click(".sb-bar [data-sb=drop]")
    check(await pg.get_attribute('#brand-swatches [data-accent=""]', "aria-pressed") == "true" and not await pg.evaluate(BAR), "3: Discard does not put the color back")
    await pg.click("#brand-swatches [data-accent=teal]"); r.posts.clear()
    await pg.click(".sb-bar [data-sb=save]"); await pg.wait_for_function("() => !SaveBar.saving()")
    check(any(p.get("instance_accent") == "teal" for p in r.posts), "3: Save does not send the color: %s" % r.posts)


async def savebar(r):  # 4
    pg = r.pg; await r.section("nodes")
    r.over = {"health_amber": 7, "health_red": 20}; await r.reload()
    await pg.fill("#set-health-amber", "9"); r.over = {}
    await pg.click("#set-health-default")
    await until(pg, "document.getElementById('set-health-amber').value === '5'", "4a: Use defaults leaves the typed number in the box", 1500)
    check(not await pg.evaluate(BAR), "4a: the save bar shows after Use defaults")
    await r.section("tasks")
    await pg.click("#set-instr"); await pg.evaluate("document.activeElement.blur()")
    r.over = {"instructions": "from another admin"}; await r.reload()
    check(not await pg.evaluate(BAR), "4b: the save bar shows for a box that was only clicked")
    await pg.fill("#set-instr", "mine"); await pg.evaluate("document.activeElement.blur()")
    r.over = {"instructions": "a later one"}; await r.reload()
    check(await pg.input_value("#set-instr") == "mine" and await pg.evaluate(BAR), "4b: typing does not survive a reload")
    await pg.click(".sb-bar [data-sb=drop]")
    check(await pg.input_value("#set-instr") == "a later one", "4b: Discard shows an old value: " + await pg.input_value("#set-instr"))
    await r.section("ui")
    async def refused(x): await x.fulfill(status=502, json={"error": "refused by the test"})
    await pg.route("**/api/notifications/test", refused)
    await pg.fill("#nf-ntfy", "https://ntfy.example/new"); r.over = {"notify_ntfy_url": "https://ntfy.example/new"}
    await pg.click("#nf-test")
    await until(pg, f"document.getElementById('toast').textContent.includes('efused') && !({BAR})", "4c: the save bar stays after Send test saved the address", 1500)
    check(await pg.input_value("#nf-ntfy") == "https://ntfy.example/new", "4c: the saved address is gone from its box")
    await pg.unroute("**/api/notifications/test")
    # the same with two more buttons that save a card: Reset under Name and color, and Clean up now
    r.over = {"instance_name": "Lab"}; await r.reload()
    await pg.click("#brand-name"); r.over = {}; await pg.click("#brand-reset")
    await until(pg, "document.getElementById('brand-name').value === ''", "4d: Reset leaves the name in its box")
    await r.reload()
    check(not await pg.evaluate(BAR), "4d: the save bar shows after Reset")
    await r.section("maint")
    st = {**await r.get("/api/storage"), "cleanup_days": 30, "last_freed": 0}
    async def storage(x):
        if x.request.method == "POST": st["cleanup_days"] = x.request.post_data_json["cleanup_days"]
        await x.fulfill(json=st)
    await pg.route("**/api/storage", storage); await pg.evaluate("loadStorage()")
    await pg.fill("#st-days", "14"); await pg.click("#st-run"); await pg.click("#ask-yes")
    await until(pg, f"document.getElementById('toast').textContent.startsWith('Freed') && !({BAR})", "4e: the save bar stays after Clean up now saved the days", 1500)
    await pg.unroute("**/api/storage")


async def own_boxes(r):  # 5
    pg = r.pg; await r.section("maint")
    await pg.fill("#bk-dir", "/mnt/typed"); await pg.check("#bk-on"); await pg.evaluate("document.activeElement.blur()"); await r.reload()
    check(await pg.input_value("#bk-dir") == "/mnt/typed" and await pg.is_checked("#bk-on"), "5: the typed backup folder is wiped")
    check(await pg.evaluate("!!Guard.pending()"), "5: leaving does not ask about the typed folder")
    await pg.evaluate("document.querySelector('#set-nav a[data-sec=sec]').click()")
    await pg.fill("#ct-cors", "http://localhost:3000"); await pg.fill("#sec-proxies", "192.0.2.5"); await pg.click("#ct-tabs [data-ct=mcp]")
    check(await pg.input_value("#ct-cors") == "http://localhost:3000", "5: the typed origin is wiped")
    check(await pg.input_value("#sec-proxies") == "192.0.2.5", "5: the typed proxy is wiped")
    r.over = {"trusted_proxies": "192.0.2.5/32"}; await pg.click("#sec-proxies-save")  # saved: the controller's own spelling comes in, and later ones too
    await until(pg, "document.getElementById('sec-proxies').value === '192.0.2.5/32'", "5: the saved proxies are not shown")
    r.over = {"trusted_proxies": "192.0.2.6"}; await pg.evaluate("document.activeElement.blur()"); await r.reload()
    check(await pg.input_value("#sec-proxies") == "192.0.2.6", "5: a box nobody typed in does not follow the saved value")
    check(await pg.input_value("#ct-cors") == "http://localhost:3000", "5: saving one box wipes the other")


async def caps(r):  # 10, 11
    pg = r.pg; await r.section("keys")
    for typed in ("1500",) if BROWSER == "webkit" else ("1500", "5-5"):  # Safari leaves the second sign out of a number box: 55 is what is seen and sent
        r.posts.clear(); await pg.fill("#set-cap", ""); await pg.locator("#set-cap").press_sequentially(typed)
        await pg.click(".sb-bar [data-sb=save]"); await pg.wait_for_function("() => !SaveBar.saving()")
        check(not r.posts and "cap per task" in await pg.inner_text("#toast"), f"10: {typed} as the cap per task: sent {r.posts}")
    r.caps.clear()
    await pg.evaluate("() => { settings.monthly_cap_usd = 0; settings.monthly_cap_asked = false; askMonthlyCap(); }")
    await pg.fill("#ask-input", "25 dollars"); await pg.click("#ask-yes")
    await until(pg, "!document.getElementById('modal-ask').classList.contains('hidden')", "11: '25 dollars' is not asked again", 600)
    check(not r.caps, "11: '25 dollars' is saved as %s" % r.caps)
    if await pg.is_visible("#ask-input"):
        await pg.fill("#ask-input", "$30"); await pg.click("#ask-yes")
        await until(pg, "document.getElementById('toast').textContent.includes('$30')", "11: $30 is not taken")
        check(r.caps == [{"cap_usd": 30}], "11: $30 is saved as %s" % r.caps)


async def search(r):  # 14
    pg = r.pg; await r.section("ui")
    await pg.evaluate("document.body.classList.add('is-user')")
    await pg.fill("#set-q", "pooling")
    check(await pg.is_visible("#set-none"), "14: a plain user's search without a match shows a blank page")
    await pg.fill("#set-q", "password")
    check(not await pg.is_visible("#set-none") and await pg.is_visible("#pw-form"), "14: a plain user's own cards are not found")
    await pg.evaluate("document.body.classList.remove('is-user')")


async def wizard(r):  # 6, 8, 17
    pg = r.pg; await r.section("maint")
    async def shares(x): await x.fulfill(json={"shares": [], "os": "linux", "mount_base": "/mnt/outpost"})
    await pg.route("**/api/model-shares", shares)
    await pg.evaluate("wizOpen(null, true)"); await pg.wait_for_selector("#wz-name")
    await pg.fill("#wz-name", "Not finished"); await pg.click("[data-wz-accent=teal]")
    await pg.evaluate("document.getElementById('wz-name').dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', isComposing: true, bubbles: true }))")
    check(await pg.locator("#wz-name").count() == 1 and not r.posts, "17: Enter for a word of an input method leaves the Name step")
    if await pg.locator("#wz-name").count(): await pg.click("[data-wz=skip]")
    await pg.evaluate("wizGo(2)"); await pg.click("input[value=nas]")
    make = "[data-wz=nas-make]"
    await pg.click(make); await pg.wait_for_selector("#wz-nas .error-msg"); await pg.click(make)
    await until(pg, "!document.querySelector('[data-wz=nas-make]').disabled", "6: Show the command stays dead after the same mistake twice", 600)
    await pg.evaluate("wiz.where = 'nodes'; wizGo(5)")
    await pg.click("#wz-upd [data-v=install]"); await pg.click("#wz-own [data-v=off]"); await pg.check("#wz-localonly")
    await pg.click("[data-wz=skip]"); await pg.wait_for_selector(".wz-sum")
    s = await pg.inner_text(".wz-card")
    check("Not finished" not in s and "teal" not in s, "8: the summary names the cluster with the name that was skipped")
    check("checked and installed" not in s and "never" not in s and "local-only mode on" not in s, "8: the summary shows skipped privacy choices as in force")
    await pg.evaluate("wizClose()"); await pg.unroute("**/api/model-shares")


async def usage(r):  # 1, 9, 15, 16
    pg = r.pg; sent = []; gate = asyncio.Event(); hold = {"on": False}
    row = lambda i: {"id": i, "title": i, "planner": "Claude", "calls": 1, "in": 1, "out": 1, "usd": .1}
    ids = {"chat_abc1": "#/chat/abc1", "opinion_abc2": "#/chat/abc2", "prreview_p1": "#/projects/p1", "projdraft_p2": "#/projects/p2", "projchat_p3": "#/projects/p3", "t4": "#/tasks/t4"}
    data = {**await r.get("/api/spending"), "cap_usd": 25, "total": 1, "claude": 1, "calls": 3, "tasks": 3, "months": ["2026-12", "2026-11"], "energy": {"kwh": 1, "price_per_kwh": .3, "cost": .3, "nodes": []}, "top": [row(i) for i in ids]}
    async def answer(x):
        if x.request.method == "POST": sent.append(x.request.post_data_json); await x.fulfill(json={**data, "month": "2026-12", "current": True}); return
        m = "2026-11" if "2026-11" in x.request.url else "2026-12"
        if m == "2026-12" and hold["on"]: await gate.wait()
        await x.fulfill(json={**data, "month": m, "current": m == "2026-12"})
    await pg.route("**/api/spending**", answer); await pg.route("**/api/spending/*", answer)
    await pg.goto(U + "/#/spending"); await pg.wait_for_selector("#sp-top tr.click")
    for box, typed in () if BROWSER == "webkit" else (("cap", "2-5"), ("kwh", "0.3-")):  # not to be typed in Safari's number boxes
        sent.clear(); await pg.fill(f"#sp-{box}", ""); await pg.locator(f"#sp-{box}").press_sequentially(typed); await pg.click(f"#sp-{box}-save")
        await until(pg, f"document.getElementById('sp-{box}-msg').textContent !== ''", f"1: nothing is said about {typed}")
        check(not sent, f"1: {typed} is sent as {sent}")
    await pg.evaluate("document.activeElement.blur()")
    # where a row goes: the address is read and put back at once, before anything opens
    for i, want in ids.items():
        got = await pg.evaluate("(i) => { document.querySelector('#sp-top [data-id=\"' + i + '\"]').click(); const to = location.hash; history.replaceState(history.state, '', '#/spending'); return to; }", i)
        check(got == want, f"9: {i} opens {got}, not {want}")
    # a slow answer for the month left a moment ago
    hold["on"] = True; await pg.evaluate("() => { spendMonth = ''; window._slow = loadSpending(); }")
    await pg.select_option("#sp-month", "2026-11"); await pg.wait_for_function("() => spendData.month === '2026-11'")
    gate.set(); await pg.evaluate("window._slow")
    check(await pg.input_value("#sp-month") == "2026-11", "15: the page jumps back to the month before")
    hold["on"] = False; data["cap_usd"] = 0
    await pg.evaluate("async () => { me.role = 'user'; await loadSpending(); }")
    check("no monthly cap" not in await pg.inner_text("#sp-tiles"), "16: a plain user is told that there is no cap")
    await pg.evaluate("async () => { me.role = 'admin'; await loadSpending(); }")
    check("no monthly cap" in await pg.inner_text("#sp-tiles"), "16: an admin is no longer told that there is no cap")
    await pg.unroute("**/api/spending**"); await pg.unroute("**/api/spending/*")


async def skills(r):  # 2, 7, 12, 13
    pg = r.pg; H = {"content-type": "application/json"}
    md = lambda t: f"---\nname: read-settings-skill\ndescription: Use when testing {t}\n---\n\n# {t}\n"
    async def clean():
        for s in (await r.get("/api/skills"))["skills"]:
            if s["mine"] and s["name"] == "read-settings-skill": await r.ctx.request.delete(U + "/api/skills/" + s["id"])
    await clean()
    try:
        a = (await (await r.ctx.request.post(U + "/api/skills", data=json.dumps({"files": {"SKILL.md": md("AAA one")}}), headers=H)).json())["skill"]["id"]
        async def edit(): await pg.click("[data-sk-tab=files]"); await pg.click("[data-sk-act=edit]"); await pg.wait_for_selector("#sk-text")
        await pg.goto("about:blank"); await pg.goto(U + "/#/skills/" + a); await pg.wait_for_selector(".sk-head")
        # 7: Discard after a click on the skill that is open
        await edit(); await pg.fill("#sk-text", "not kept"); await pg.click(f'.sk-item[href="#/skills/{a}"]'); await pg.click("#leave-discard")
        await until(pg, "!document.getElementById('sk-text')", "7: Discard leaves a dead editor", 1000)
        # 2: a new version of the skill that is open
        await pg.reload(); await pg.wait_for_selector(".sk-head")
        await pg.click(".sk-head details.menu summary")
        async with pg.expect_file_chooser() as fc: await pg.click("[data-sk-act=upver]")
        await (await fc.value).set_files({"name": "SKILL.md", "mimeType": "text/markdown", "buffer": md("BBB two").encode()})
        await until(pg, "document.getElementById('toast').textContent.startsWith('Added')", "2: the upload failed", 8000)
        await until(pg, "document.querySelector('.sk-detail').textContent.includes('BBB two')", "2: the page keeps the version before the upload", 1500)
        await edit()
        check("BBB two" in await pg.input_value("#sk-text"), "2: Edit opens the text from before the upload")
        await pg.click("[data-sk-act=cancel]")
        # 13: an input method's word
        await pg.evaluate("""() => { const q = window._q = document.getElementById('sk-q'); q.focus(); q.value = 'read-set';
          q.dispatchEvent(new InputEvent('input', { bubbles: true, isComposing: true })); }""")
        check(await pg.evaluate("document.getElementById('sk-q') === window._q"), "13: the search box is replaced in the middle of a word")
        await pg.evaluate("window._q.dispatchEvent(new CompositionEvent('compositionend', { bubbles: true, data: 'read-set' }))")
        check(await pg.locator(".sk-item").count() == 1, "13: the finished word is not searched for")
        # 12: a message being written in Chat
        await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#chat-text"); await pg.fill("#chat-text", "a message I was writing")
        await pg.goto(U + "/#/skills/" + a); await pg.wait_for_selector("[data-sk-act=try]"); await pg.click("[data-sk-act=try]")
        await until(pg, "page === 'chat' && document.activeElement === document.getElementById('chat-text')", "12: Try in chat does not open Chat")
        check(await pg.input_value("#chat-text") == "a message I was writing", "12: Try in chat wipes the message")
        await pg.fill("#chat-text", "a message I was writing")
        await pg.goto(U + "/#/skills/" + a); await pg.wait_for_selector(".sk-head"); await pg.click(".sk-head details.menu summary"); await pg.click("[data-sk-act=editchat]")
        await until(pg, "page === 'chat' && document.getElementById('chat-text').value.startsWith('Help me improve')", "12: Edit in chat does not fill the box")
        check("a message I was writing" in await pg.input_value("#chat-text"), "12: Edit in chat wipes the message")
        await pg.fill("#chat-text", ""); await pg.wait_for_timeout(350)  # the draft is saved 300 ms after typing
    finally:
        await clean()


async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        r = Rig(); await r.start(b)
        for part in (brand, savebar, own_boxes, caps, search, wizard, usage, skills):
            try: await part(r)
            except Exception as e: check(False, f"{part.__name__} stopped: {str(e)[:300]}")
        check(not r.errs, "page errors: %s" % r.errs)
        await b.close()
    if bad: raise SystemExit("read_settings: %d failed" % len(bad))
    print("read_settings: ok")
asyncio.run(main())
