"""Settings and its connectors, SSH servers, web APIs and programs, read once more: what is typed stays, an answer that
comes late does not change what was opened since, and nothing is saved, dropped or doubled behind the person's back.
Every check is on its own, so one run shows all that fail. The answers for lists, shares, calls and look-ups are made
here; the settings, tokens and the account's defaults it changes on the rig are put back.
Run after `sh testing/e2e/run.sh up`; names of checks as arguments run only those."""
import asyncio, json, os, sys, traceback
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
BAR = "!!document.querySelector('.sb-bar:not(.hidden)')"
bad = []


def check(ok, what):
    if not ok: bad.append(what); print("FAIL:", what)


async def until(pg, js, what, ms=4000):
    for _ in range(ms // 50):
        if await pg.evaluate(js): return True
        await pg.wait_for_timeout(50)
    check(False, what); return False


class Held:
    """Requests of one method to one address that are not answered until go(). Then they get body, or the controller's answer."""
    def __init__(self, method, body=None, status=200, first=None):
        self.method, self.body, self.status, self.left, self.seen = method, body, status, first, []
        self.open = asyncio.Event()

    async def __call__(self, r):
        if r.request.method != self.method or self.left == 0: await r.fallback(); return
        if self.left: self.left -= 1
        self.seen.append(r.request.post_data_json if r.request.post_data else None)
        await self.open.wait()
        body = self.body(r) if callable(self.body) else self.body
        if body is None: await r.continue_()
        else: await r.fulfill(status=self.status, json=body)

    def go(self): self.open.set()

    async def asked(self, pg, n=1):
        for _ in range(80):
            if len(self.seen) >= n: return
            await pg.wait_for_timeout(50)
        raise AssertionError("no request came")


class Rig:
    async def start(self, b, pw):
        self.b = b
        self.ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 900})
        r = await self.ctx.request.post(U + "/api/login", data=json.dumps({"password": pw}), headers={"content-type": "application/json"})
        assert r.ok, "sign-in: %d" % r.status
        self.ctx.set_default_timeout(8000); self.errs = []

    async def get(self, path): return await (await self.ctx.request.get(U + path)).json()

    async def post(self, path, body):
        r = await self.ctx.request.post(U + path, data=json.dumps(body), headers={"content-type": "application/json"})
        assert r.ok, "%s: %d %s" % (path, r.status, await r.text())
        return await r.json()

    async def page(self, sec, routes=()):  # a new page at one section of Settings
        pg = await self.ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else self.errs.append(str(e)))
        for at, f in routes: await pg.route(at, f)
        await pg.goto(U + "/#/settings")
        await until(pg, "!!(settings && state && me.name)", "Settings did not load")
        await self.section(pg, sec)
        await pg.wait_for_timeout(400)  # its lists are read too
        return pg

    async def section(self, pg, sec):
        await pg.evaluate("(s) => document.querySelector('#set-nav a[data-sec=' + s + ']').click()", sec)


def answers(body):  # a GET answered with body (or what body() gives), everything else goes on
    async def f(r):
        if r.request.method != "GET": await r.fallback(); return
        await r.fulfill(json=body() if callable(body) else body)
    return f


def server(i, **k): return {"id": f"s{i}", "name": f"web0{i}", "host": f"192.0.2.{i}", "user": "admin", "port": 22, "auth": "password", "trusted": True, "tested": True, "fingerprint": "SHA256:x", "key_type": "ssh-ed25519", "chat": False, **k}
def webapi(i): return {"id": f"a{i}", "name": f"git{i}", "kind": "gitea", "base_url": f"https://git{i}.example.local/api/v1", "tested": True, "chat": False, "ask_reads": False}
def connector(i, **k): return {"id": f"c{i}", "name": f"hub{i}", "url": f"https://hub{i}.example.local/mcp", "tools": [], "policies": {}, "everyone": False, **k}
def program(i, **k): return connector(i, url="", local={"state": "stopped", "node_name": "box", "package": f"notes-{i}", "version": "1.0.0", "registry": "npm", "runs": "npx notes", "sites": [], "env": [], "blocked": [], **k})


async def cn_page(r, items, more=()):  # Connections with these connectors, programs allowed
    st = {**await r.get("/api/settings"), "connector_programs": True}
    pg = await r.page("conn", [("**/api/connectors", answers(items)), ("**/api/settings", answers(st)), *more])
    await pg.evaluate("() => document.querySelectorAll('#cn-list > details').forEach((d) => { d.open = true; })")
    return pg


async def own_boxes(r):
    # The OpenRouter model and the SearXNG address have a Save of their own: saving the key beside them emptied the box.
    st = await r.get("/api/settings")
    async def fake(x): await x.fulfill(json={**st, "monthly_cap_asked": True})
    pg = await r.page("keys", [("**/api/settings", fake)])
    await pg.fill("#set-or-model", "vendor/typed-model"); await pg.fill("#set-or-key", "sk-or-test"); await pg.click("#set-or-key-save")
    await until(pg, "$('set-or-key').value === ''", "the OpenRouter key was not saved"); await pg.wait_for_timeout(500)
    check(await pg.input_value("#set-or-model") == "vendor/typed-model", "own_boxes: the typed OpenRouter model is gone after the key was saved")
    await pg.fill("#set-searxng", "https://search.example.local"); await pg.fill("#set-brave-key", "BSAtest"); await pg.click("#set-brave-key-save")
    await until(pg, "$('set-brave-key').value === ''", "the Brave key was not saved"); await pg.wait_for_timeout(500)
    check(await pg.input_value("#set-searxng") == "https://search.example.local", "own_boxes: the typed SearXNG address is gone after the Brave key was saved")
    # more typed while the model itself is saved stays as well
    held = Held("POST", lambda x: {**st, "openrouter_model": "vendor/typed-model"}); await pg.route("**/api/settings", held)
    await pg.click("#set-or-model-save"); await held.asked(pg); st["openrouter_model"] = "vendor/typed-model"
    await pg.click("#set-or-model"); await pg.keyboard.press("End"); await pg.keyboard.type("-2"); held.go(); await pg.wait_for_timeout(500)
    check(await pg.input_value("#set-or-model") == "vendor/typed-model-2", "own_boxes: what was typed in the model box while it was being saved is gone")
    # and once saved, the controller's own spelling comes in, now and later
    st["searxng_url"] = "https://search.example.local/x"
    await pg.click("#set-searxng-save"); await until(pg, "$('set-searxng').value === 'https://search.example.local/x'", "own_boxes: the saved address is not shown")
    st["searxng_url"] = ""
    await pg.click("#set-searxng-clear"); await pg.wait_for_timeout(500)
    check(await pg.input_value("#set-searxng") == "", "own_boxes: a removed address is still shown")
    await pg.close()


async def ask_again(r):
    # Two "Always allowed" choices taken back one right after the other: the first one was allowed again.
    was = (await r.get("/api/me"))["prefs"].get("always_allow") or []
    await r.post("/api/me/prefs", {"always_allow": ["start_task", "load_model", "unload_model"]})
    try:
        pg = await r.page("defaults")
        async def slow(x): await asyncio.sleep(0.4); await x.continue_()
        await pg.route("**/api/me", slow)  # the list is drawn again after this answer
        await pg.click("[data-ask-again=load_model]"); await pg.wait_for_timeout(150); await pg.click("[data-ask-again=unload_model]")
        await pg.wait_for_timeout(1500)
        now = (await r.get("/api/me"))["prefs"].get("always_allow") or []
        check(now == ["start_task"], f"ask_again: always allowed is {now} after taking back load and unload")
        check(await pg.evaluate("document.querySelectorAll('#pref-allow [data-ask-again]').length") == 1, "ask_again: the page shows something else")
        await pg.close()
    finally: await r.post("/api/me/prefs", {"always_allow": was})


async def typing(r):
    # A slow test of one server ended while the password of another was being typed: the box lost the cursor, and the rest of it was typed nowhere.
    ss, ha, cn = Held("POST", server(1, error="no answer")), Held("POST", webapi(1)), Held("POST", connector(1))
    pg = await cn_page(r, [connector(1), connector(2)], [("**/api/ssh-servers", answers([server(1), server(2)])), ("**/api/http-apis", answers([webapi(1), webapi(2)])),
                       ("**/api/ssh-servers/s1/test", ss), ("**/api/http-apis/a1/test", ha), ("**/api/connectors/c1/refresh", cn)])
    await pg.evaluate("() => document.querySelectorAll('#set-conn .cn-row').forEach((d) => { d.open = true; })")
    for held, press, box in ((ss, "[data-ss-act=test][data-id=s1]", "[data-ss-pw=s2]"), (ha, "[data-ha-act=test][data-id=a1]", "[data-ha-tok=a2]"), (cn, "[data-cn-act=refresh][data-id=c1]", "[data-cn-hval=c2]")):
        await pg.click(press); await held.asked(pg)
        await pg.click(box); await pg.keyboard.type("half-"); held.go(); await pg.wait_for_timeout(300)
        await pg.keyboard.type("whole")
        got = await pg.input_value(box)
        check(got == "half-whole", f"typing: {box} holds {got!r}")
    await pg.close()


async def allow_two(r):
    # A program tried two sites. "Allow site…" on the second one threw away the first, which was not saved yet.
    pg = await cn_page(r, [program(1, blocked=["one.example.com", "two.example.com"])])
    await pg.click("[data-cp-act=allow][data-site='one.example.com']"); await pg.click("[data-cp-act=allow][data-site='two.example.com']")
    got = await pg.evaluate("cpEdit.sites.map((s) => s.host)")
    check(got == ["one.example.com", "two.example.com"], f"allow_two: the sites to save are {got}")
    await pg.click("[data-cp-act=allow][data-site='two.example.com']")
    check(await pg.evaluate("cpEdit.sites.length") == 2, "allow_two: a site is in the list twice")
    await pg.close()


async def sites_late(r):
    # Sites of one program were being saved while those of another were edited: the answer closed that editor.
    held = Held("POST", program(1))
    pg = await cn_page(r, [program(1), program(2)], [("**/api/connectors/c1", held)])
    await pg.click("[data-cp-act=edit][data-id=c1]"); await pg.click("[data-cp-act=edit-save]"); await held.asked(pg)
    await pg.click("[data-cp-act=edit][data-id=c2]"); await pg.fill("[data-cp-site=c2]", "api.example.com"); await pg.press("[data-cp-site=c2]", "Enter")
    held.go(); await pg.wait_for_timeout(300)
    check(await pg.evaluate("!!cpEdit && cpEdit.id === 'c2' && cpEdit.sites.length === 1"), "sites_late: the other program's site editor closed and its site is gone")
    await pg.close()


async def half_site(r):
    # A site typed in the install form, not added yet, was gone after a look at the other nodes, and Install did not ask about it.
    nodes = {"nodes": [{"id": "n1", "name": "box", "about": "Linux", "ok": True}, {"id": "n2", "name": "tower", "about": "Linux", "ok": True}]}
    look = {"draft": "d", "name": "notes", "node": "n1", "registry": "npm", "main": {"name": "notes-mcp", "version": "1.0.0"}, "deps": 0, "scripts": 0, "age_days": 90, "runs": "npx notes", "sites": [], "env": []}
    async def looked(x): await x.fulfill(json=look)
    pg = await cn_page(r, [], [("**/api/mcp/nodes", answers(nodes)), ("**/api/mcp/look", looked)])
    await pg.evaluate("() => { $('cn-addbox').open = true; }"); await pg.click("[data-cp-tab=program]")
    await pg.fill("#cp-text", "npx notes-mcp"); await pg.click("[data-cp-act=look]"); await pg.wait_for_selector("[data-cp-act=nodes]")
    await pg.fill("#cp-pane [data-cp-site]", "api.example.com"); await pg.click("[data-cp-act=nodes]")
    got = await pg.input_value("#cp-pane [data-cp-site]")
    check(got == "api.example.com", f"half_site: the typed site is {got!r} after Change")
    await pg.fill("#cp-pane [data-cp-site]", "api.example.com"); await pg.click("#cp-pane [data-cp-act=site-add]")
    check(await pg.evaluate("document.activeElement.matches('#cp-pane [data-cp-site]')"), "half_site: the cursor is not in the box for the next site")
    check(await pg.input_value("#cp-pane [data-cp-site]") == "" and await pg.evaluate("cp.sites.length") == 1, "half_site: an added site stays in the box")
    await pg.close()


async def install_poll(r):
    # One failed look while a program installs (a bad moment of the Wi-Fi) and the page said "installing…" for ever.
    now = {"list": [program(1, state="installing")], "fail": 0}
    pg = await cn_page(r, lambda: now["list"])
    async def fail(x): now["fail"] += 1; await x.abort()
    await pg.route("**/api/connectors", fail)
    for _ in range(100):
        if now["fail"]: break
        await pg.wait_for_timeout(50)
    check(now["fail"] > 0, "install_poll: the list was not read again")
    now["list"] = [program(1)]; await pg.unroute("**/api/connectors", fail)
    await until(pg, "!$('cn-list').textContent.includes('installing')", "install_poll: after one failed look the page still says installing", 7000)
    await pg.close()


async def exact_prompt(r):
    # The exact prompt of one call, asked for and closed again, came late and took the place of the one open now.
    call = lambda i: {"id": i, "label": "answer " + i, "node": "box", "model": "m", "at": "2026-01-01T00:00:00Z", "request": {"messages": []}, "reply": {"text": "x"}}
    slow = Held("GET", call("one"))
    async def quick(x): await x.fulfill(json=call("two"))
    pg = await r.page("chat", [("**/api/calls/one", slow), ("**/api/calls/two", quick)])
    await pg.evaluate("() => { openCalls(['one']); }"); await slow.asked(pg); await pg.keyboard.press("Escape")
    await pg.evaluate("() => { openCalls(['two']); }"); await until(pg, "$('call-body').textContent.includes('answer two')", "exact_prompt: the second call did not open")
    slow.go(); await pg.wait_for_timeout(300)
    check(await pg.evaluate("$('call-body').textContent.includes('answer two')"), "exact_prompt: the call opened first replaced the one on screen")
    await pg.close()


async def skill_editor(r):
    # A background skill was still being saved when another one was opened: the answer closed that one, with what was typed.
    names = [s["name"] for s in (await r.get("/api/background-skills"))["skills"]][:2]
    held = Held("POST", {})
    pg = await r.page("chat", [("**/api/background-skills/" + names[0], held)])
    await pg.click(f"[data-bgs-edit='{names[0]}']"); await pg.click("#bgs-save"); await held.asked(pg); await pg.keyboard.press("Escape")
    await pg.click(f"[data-bgs-edit='{names[1]}']"); await pg.fill("#bgs-text", "typed here"); held.go(); await pg.wait_for_timeout(400)
    check(await pg.evaluate("!$('modal-bgs').classList.contains('hidden') && $('bgs-text').value === 'typed here'"), "skill_editor: the other skill's editor closed")
    await pg.close()


async def source_test(r):
    # Test of an update address that does not answer, then of the right one: the first answer came last and called it broken.
    slow = Held("POST", {"error": "no answer from the old address"}, 502, first=1)
    async def quick(x): await x.fulfill(json={"message": "Found the releases"})
    pg = await r.page("upd", [("**/api/github-updates/test", quick), ("**/api/github-updates/test", slow)])
    await pg.fill("#set-ghrepo", "https://old.example.local/a/b"); await pg.click("#set-ghtest"); await slow.asked(pg)
    await pg.fill("#set-ghrepo", "https://new.example.local/a/b"); await pg.click("#set-ghtest")
    await until(pg, "$('set-ghtest-out').textContent === 'Found the releases'", "source_test: no answer")
    slow.go(); await pg.wait_for_timeout(300)
    got = await pg.inner_text("#set-ghtest-out"); check(got == "Found the releases", f"source_test: the page says {got!r} about the new address")
    await pg.close()


async def mount_again(r):
    # A mistake in the user name for a share: corrected, "Show the command" refused, because the folder was already added.
    shares = []
    def view(): return {"shares": shares, "os": "linux", "mount_base": "/mnt/outpost"}
    async def fake(x):
        if x.request.method == "POST":
            b = x.request.post_data_json
            if any(s["path"] == b["path"] for s in shares): await x.fulfill(status=400, json={"error": "that folder is or overlaps models (/mnt/outpost/models)"}); return
            shares.append({"id": "x", "name": b["name"], "path": b["path"], "state": "missing", "error": "not mounted", "models": 0})
        await x.fulfill(json=view())
    pg = await r.page("model", [("**/api/model-shares", fake)])
    await pg.evaluate("() => { $('set-share-mount').open = true; }"); await pg.select_option("#set-mount-kind", "smb")
    await pg.fill("#set-mount-target", "//192.0.2.20/models"); await pg.fill("#set-mount-user", "wrnog"); await pg.click("#set-mount-go"); await pg.wait_for_selector("#set-mount-cmd")
    await pg.fill("#set-mount-user", "right"); await pg.click("#set-mount-go"); await pg.wait_for_timeout(400)
    got = await pg.inner_text("#set-mount-cmd"); check("--user 'right'" in got, f"mount_again: the command is still {got}")
    # a folder that is there and read is another share: refused as before
    shares[0].update(state="ok", models=3); await pg.click("#set-share-rescan"); await pg.evaluate("() => loadShares()")
    await pg.fill("#set-mount-target", "//192.0.2.21/models"); await pg.click("#set-mount-go"); await pg.wait_for_timeout(400)
    check("192.0.2.21" not in await pg.inner_text("#set-mount-cmd"), "mount_again: a command that would mount over a share in use")
    await pg.close()


async def share_watch(r):
    # A folder being read when the person looked at another section stayed at "Checking…" when they came back.
    share = {"id": "x", "name": "nas", "path": "/mnt/nas", "state": "checking", "models": 0}
    pg = await r.ctx.new_page(); await pg.clock.install()
    await pg.route("**/api/model-shares", answers(lambda: {"shares": [share], "os": "linux"}))
    await pg.goto(U + "/#/settings"); await until(pg, "!!(settings && state && me.name)", "Settings did not load"); await r.section(pg, "model")
    await until(pg, "$('set-shares').textContent.includes('Checking')", "share_watch: the folder is not listed")
    await r.section(pg, "ui"); await pg.clock.run_for(11000)
    share.update(state="ok", models=2); await r.section(pg, "model"); await pg.clock.run_for(11000)
    await until(pg, "$('set-shares').textContent.includes('Reachable')", "share_watch: the folder still says Checking…")
    await pg.close()


async def late_read(r):
    # Settings were being read when a list that saves itself was changed: the old choice came back on screen, and the next switch of that card saved it.
    was = await r.get("/api/settings"); posts = []
    old = {**was, "best_of_n": "hard"}; slow = Held("GET", old, first=1)
    now = dict(old)
    async def fake(x):
        if x.request.method == "POST": posts.append(x.request.post_data_json); now.update(posts[-1])
        await x.fulfill(json=now)
    pg = await r.page("tasks", [("**/api/settings", fake)])
    await pg.route("**/api/settings", slow); await pg.evaluate("() => { loadSettings(); }"); await slow.asked(pg)
    await pg.select_option("#set-bestofn", "all"); await pg.wait_for_timeout(700)
    check(len(posts) == 1 and posts[0]["best_of_n"] == "all", "late_read: the choice was not sent")
    slow.go(); await pg.wait_for_timeout(500)
    got = await pg.input_value("#set-bestofn"); check(got == "all", f"late_read: Best of N shows {got}, saved is all")
    await pg.click("#set-agent"); await pg.wait_for_timeout(700)
    check(posts[-1]["best_of_n"] == "all", "late_read: the next switch saved the old choice")
    await pg.close()


async def typed_while_saving(r):
    # More was typed in a box while the bar was saving it: the answer took that away, and nothing said it was not saved.
    st = {**await r.get("/api/settings"), "instructions": ""}
    held = Held("POST", lambda x: st)
    def save(x): st["instructions"] = "first"; return st
    held.body = save
    pg = await r.page("tasks", [("**/api/settings", answers(lambda: st)), ("**/api/settings", held)])
    await pg.fill("#set-instr", "first"); await pg.click(".sb-bar [data-sb=save]"); await held.asked(pg)
    await pg.click("#set-instr"); await pg.keyboard.press("End"); await pg.keyboard.type(" and second"); held.go(); await pg.wait_for_timeout(600)
    got = await pg.input_value("#set-instr"); check(got == "first and second", f"typed_while_saving: the box holds {got!r}")
    check(await pg.evaluate(BAR), "typed_while_saving: the bar does not offer to save the rest")
    await pg.click(".sb-bar [data-sb=drop]"); got = await pg.input_value("#set-instr"); check(got == "first", f"typed_while_saving: Discard goes back to {got!r}")
    # a token is emptied by its save, which is no change
    await r.section(pg, "ui"); await pg.fill("#nf-ntfy-token", "tk_test"); await pg.click(".sb-bar [data-sb=save]"); await pg.wait_for_timeout(600)
    got = await pg.input_value("#nf-ntfy-token"), await pg.evaluate(BAR); check(got == ("", False), f"typed_while_saving: after saving a token the box and the bar are {got}")
    await pg.close()


async def discard_leaving(r):
    # "Discard changes" on leaving Settings: the change was still there on the way back, and the next Save saved it.
    posts = []; st = await r.get("/api/settings")
    async def fake(x):
        if x.request.method == "POST": posts.append(x.request.post_data_json)
        await x.fulfill(json=st)
    pg = await r.page("tasks", [("**/api/settings", fake)])
    await pg.fill("#set-instr", "not wanted"); await r.section(pg, "sec"); await pg.evaluate("() => { document.querySelectorAll('#set-sec details').forEach((d) => { d.open = true; }); }")
    await pg.fill("#sec-proxies", "192.0.2.5")
    await pg.click("#side a[href='#/nodes']"); await pg.click("#leave-discard"); await until(pg, "page === 'nodes'", "discard_leaving: did not leave")
    await pg.evaluate("() => { location.hash = '#/settings'; }"); await until(pg, "page === 'settings'", "discard_leaving: did not come back"); await pg.wait_for_timeout(500)
    got = await pg.input_value("#set-instr"), await pg.input_value("#sec-proxies"), await pg.evaluate(BAR)
    check(got == (st.get("instructions") or "", st.get("trusted_proxies") or "", False), f"discard_leaving: back in Settings are {got}")
    await pg.close()


async def model_note(r):
    # A Claude model that is being retired, picked and discarded: the warning about it stayed under the model that is used.
    st = await r.get("/api/settings"); st["claude_models"] = [{"id": "claude-a", "label": "A", "in": 1, "out": 2}, {"id": "claude-b", "label": "B", "in": 1, "out": 2, "retires": "soon"}]; st["claude_model"] = "claude-a"
    pg = await r.page("keys", [("**/api/settings", answers(st))])
    await pg.focus("#set-model"); await pg.select_option("#set-model", "claude-b"); check("retiring" in await pg.inner_text("#set-model-note"), "model_note: no warning")
    await pg.click(".sb-bar [data-sb=drop]"); got = await pg.input_value("#set-model"), await pg.inner_text("#set-model-note")
    check(got == ("claude-a", ""), f"model_note: after Discard: {got}")
    await pg.close()


async def no_false_alarm(r):
    # Leaving Settings asked about unsaved changes when all was saved: a server with a password, a web API, a theme, a search, a backup.
    async def ssh(x):
        if x.request.method == "POST": await x.fulfill(json=server(1))
        else: await x.fulfill(json=[])
    async def api(x):
        if x.request.method == "POST": await x.fulfill(json=webapi(1))
        else: await x.fulfill(json=[])
    pg = await r.page("conn", [("**/api/ssh-servers", ssh), ("**/api/http-apis", api)])
    left = "(Guard.pending() || {}).what || ''"
    async def quiet(what):
        got = await pg.evaluate(left); check(got == "", f"no_false_alarm: after {what} leaving asks about {got}")
        await pg.evaluate("() => Guard.settingsReset()")
    await pg.evaluate("() => document.querySelectorAll('#set-conn details.cn-add').forEach((d) => { d.open = true; })")
    await pg.fill("#ss-name", "web01"); await pg.fill("#ss-host", "192.0.2.1"); await pg.fill("#ss-user", "admin")
    await pg.focus("#ss-auth"); await pg.select_option("#ss-auth", "password"); await pg.fill("#ss-pw", "x"); await pg.click("#ss-add")
    await until(pg, "$('ss-name').value === ''", "no server was added"); await quiet("adding a server with a password")
    await pg.fill("#ha-name", "pve"); await pg.focus("#ha-kind"); await pg.select_option("#ha-kind", "proxmox"); await pg.fill("#ha-url", "https://192.0.2.2"); await pg.fill("#ha-token", "x"); await pg.click("#ha-add")
    await until(pg, "$('ha-name').value === ''", "no API was added"); await quiet("adding a web API")
    await r.section(pg, "ui"); await pg.focus("#set-theme"); await pg.select_option("#set-theme", "dark"); await quiet("changing the theme")
    await pg.select_option("#set-theme", ""); await pg.evaluate("() => Guard.settingsReset()")
    await pg.click("#set-chatkey"); await quiet("changing the key that sends"); await pg.click("#set-chatkey"); await pg.evaluate("() => Guard.settingsReset()")
    await pg.fill("#set-q", "backup"); await quiet("searching the settings"); await pg.fill("#set-q", "")
    await pg.close()
    # On a page of its own, where programs are off from the first read and only the save says they are allowed: were they
    # on already, the click would switch them off and the wait would end before the save was answered.
    st = await r.get("/api/settings")
    async def allowed(x): await x.fulfill(json={**st, "connector_programs": x.request.method == "POST"})
    pg = await r.page("conn", [("**/api/settings", allowed)])
    await until(pg, "!cpOn && !$('cp-on').checked", "programs are not off at the start")
    await pg.click("#cp-on"); await until(pg, "cpOn", "programs were not allowed"); await quiet("allowing programs")
    await pg.close()


async def after_outage(r):
    # Test connection while the controller was away for a moment: the button stayed dead afterwards.
    pg = await r.page("conn", [("**/api/ssh-servers", answers([server(1)])), ("**/api/http-apis", answers([webapi(1)]))])
    await pg.evaluate("() => document.querySelectorAll('#set-conn .cn-row').forEach((d) => { d.open = true; })")
    async def away(x): await x.abort()
    for at in ("**/api/ssh-servers**", "**/api/ssh-servers/**", "**/api/http-apis**", "**/api/http-apis/**"): await pg.route(at, away)
    for b in ("[data-ss-act=test]", "[data-ss-act=scan]", "[data-ha-act=test]", "[data-ha-act=check]"):
        await pg.click(b); await pg.wait_for_timeout(300)
        check(await pg.is_enabled(b), f"after_outage: {b} stays disabled")
    await pg.close()


async def token_twice(r):
    # Create token pressed twice on a slow line: two tokens were made, and only one was ever shown.
    held = Held("POST"); before = {t["id"] for t in await r.get("/api/apitokens")}
    pg = await r.page("sec", [("**/api/apitokens", held)])
    try:
        await pg.fill("#tok-name", "again-settings"); await pg.click("#tok-create"); await held.asked(pg)
        await pg.click("#tok-create", force=True); await pg.wait_for_timeout(300); held.go(); await pg.wait_for_selector("#tok-val"); await pg.wait_for_timeout(500)
        n = len([t for t in await r.get("/api/apitokens") if t["id"] not in before])
        check(n == 1, f"token_twice: {n} tokens were made")
        check(await pg.is_enabled("#tok-create"), "token_twice: the button stays disabled")
        await pg.close()
    finally:
        for t in await r.get("/api/apitokens"):
            if t["id"] not in before: await r.ctx.request.delete(U + "/api/apitokens/" + t["id"])


async def pressed_twice(r):
    # Change password and Add user, pressed twice on a slow line: it worked, and an error said it did not.
    held = Held("POST", {}, first=1)
    async def wrong(x): await x.fulfill(status=403, json={"error": "the current password is wrong"})
    pg = await r.page("sec", [("**/api/password", wrong), ("**/api/password", held)])
    await pg.fill("#pw-cur", "x"); await pg.fill("#pw-new", "long enough"); await pg.fill("#pw-new2", "long enough")
    await pg.press("#pw-new2", "Enter"); await held.asked(pg); await pg.press("#pw-new2", "Enter"); await pg.wait_for_timeout(300); held.go(); await pg.wait_for_timeout(300)
    check(await pg.is_hidden("#pw-err"), "pressed_twice: the password was changed, and the page says it was not")
    check(await pg.is_enabled("#pw-form [type=submit]"), "pressed_twice: Change password stays disabled")
    held = Held("POST", {"user": {"name": "again"}, "invite": "/#/invite/x", "expires": "2030-01-01T00:00:00Z"}, first=1)
    async def taken(x):
        if x.request.method == "POST": await x.fulfill(status=409, json={"error": "there is already a user with that name"})
        else: await x.fallback()
    await pg.route("**/api/users", taken); await pg.route("**/api/users", held)
    await pg.evaluate("() => { location.hash = '#/users'; }"); await pg.fill("#us-name", "again")
    await pg.press("#us-name", "Enter"); await held.asked(pg); await pg.press("#us-name", "Enter"); await pg.wait_for_timeout(300); held.go(); await pg.wait_for_selector("#us-url")
    await pg.wait_for_timeout(300); check(await pg.is_hidden("#us-err"), "pressed_twice: the person was added, and the page says the name is taken")
    check(await pg.is_enabled("#us-form [type=submit]"), "pressed_twice: Add user stays disabled")
    await pg.close()


async def header_late(r):
    # A connector's header was being saved while the list was drawn again: the saved secret stayed in the box, or more typed since was wiped.
    held, other = Held("POST", connector(1, has_header=True, header_name="Authorization")), Held("POST", connector(2))
    pg = await cn_page(r, [connector(1), connector(2)], [("**/api/connectors/c1", held), ("**/api/connectors/c2/refresh", other)])
    await pg.fill("[data-cn-hval=c1]", "Bearer secret"); await pg.click("[data-cn-act=header][data-id=c1]"); await held.asked(pg)
    other.go(); await pg.click("[data-cn-act=refresh][data-id=c2]"); await pg.wait_for_timeout(300); held.go(); await pg.wait_for_timeout(400)
    got = await pg.input_value("[data-cn-hval=c1]"); check(got == "", f"header_late: the box still holds {got!r}")
    await pg.close()


CHECKS = [own_boxes, ask_again, typing, allow_two, sites_late, half_site, install_poll, exact_prompt, skill_editor, source_test, mount_again, share_watch, late_read,
          typed_while_saving, discard_leaving, model_note, no_false_alarm, after_outage, token_twice, pressed_twice, header_late]


async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox"])
        r = Rig(); await r.start(b, open(E + "pw.txt").read().strip())
        for f in CHECKS:
            if sys.argv[1:] and f.__name__ not in sys.argv[1:]: continue
            try: await f(r)
            except Exception as e: check(False, f"{f.__name__}: {type(e).__name__}: {str(e)[:300]}"); traceback.print_exc(limit=2)
            for pg in r.ctx.pages: await pg.close()
        check(not r.errs, f"page errors: {r.errs}")
        await b.close()
    if bad: sys.exit(f"{len(bad)} failed")
    print("again_settings ok")
asyncio.run(main())
