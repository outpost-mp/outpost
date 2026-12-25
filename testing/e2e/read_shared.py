# What every page shares (app.js, tabs.js, guard.js, dialogs.js): nothing of a person stays on the page or in the browser
# after they sign out or somebody else signs in, and nothing of theirs is lost when only their session ran out; the live
# stream comes back after an outage; and smaller fixes from reading these files (docs/roadmap/web-read-shared.md).
import asyncio, json, os, time
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
UP, PORT = 18460, 18961
U, VIA = f"https://127.0.0.1:{UP}", f"https://127.0.0.1:{PORT}"
RUN = str(int(time.time()))[-6:]
W, FAILED = {}, []
NAME = lambda n: f"rs{n}{RUN}"
SECRET = f"Private words of the first person {RUN}"
SEEN = "(s) => document.body.innerText.includes(s)"  # what is drawn, not what is hidden
# What the first person wrote. Not the word Private alone: Firefox counts a page whose style sheet is still on its way as drawn, with the hint in Settings that begins with it.
THEIRS = "() => /Private (words|note|draft|answer|picture|unsent|plan|of b)/.test(document.body.innerText)"
LEFT = "() => Object.keys(localStorage).filter((k) => k.startsWith('outpost.draft.')).concat(Object.keys(sessionStorage).filter((k) => k.startsWith('outpost.') && sessionStorage[k].includes('Private')))"

def need(ok, what):
    if not ok: raise AssertionError(what)

async def until(pg, what, expr, secs=8, arg=None):
    t0 = time.time()
    while time.time() - t0 < secs:
        try:
            if await pg.evaluate(expr, arg): return
        except Exception: pass  # the page is loading
        await asyncio.sleep(0.05)
    raise AssertionError("waited in vain for " + what)

async def person(n, w=1280, h=860, **kw):
    ctx = await W["browser"].new_context(ignore_https_errors=True, viewport={"width": w, "height": h}, **kw)
    if n: await cookie(ctx, n)
    return ctx

async def cookie(ctx, n):
    name, pw = ("admin", W["pw"]) if n == "admin" else (NAME(n), "pw-read-shared-" + n)
    r = await ctx.request.post(U + "/api/login", data={"name": name, "password": pw}); need(r.status == 200, await r.text())

async def tab(ctx, at="/", base=U):
    pg = await ctx.new_page(); pg.set_default_timeout(9000)
    pg.asked = []
    async def dialog(d): pg.asked.append(d.type); await d.accept()
    pg.on("dialog", dialog)
    pg.on("pageerror", lambda e: None if console_noise(str(e)) else FAILED.append("page error: " + str(e)[:200]))
    await pg.goto(base + at); await up(pg)
    return pg

async def up(pg, name=None):
    await until(pg, "the app", "(n) => !$('app').classList.contains('hidden') && !!state && !!me.name && (!n || me.name === n)", 12, name)

async def sign_in(pg, n):
    await pg.wait_for_selector("#login-name:visible")
    await pg.fill("#login-name", NAME(n)); await pg.fill("#pw", "pw-read-shared-" + n); await pg.click("#login-form button[type=submit]")

async def expire(ctx, pg):
    await ctx.clear_cookies(); await pg.evaluate("() => { refresh(); }"); await pg.wait_for_selector("#login:visible")

async def with_chat(ctx):
    pg = await tab(ctx)
    r = await pg.evaluate("(t) => post('/api/chats', { text: t, node: 'auto' })", SECRET)
    await pg.goto(U + "/#/chat/" + (r.get("id") or r["chat"]["id"]))
    await until(pg, "the chat", SEEN, 8, SECRET)
    return pg

async def leave_things(pg):
    await pg.evaluate("""() => {
      Drafts.set('task:mine', 'Private draft'); Drafts.set('ans:mine:1:aq', 'Private answer');
      $('img-prompt').value = 'Private picture'; $('chat-text').value = 'Private unsent'; $('chat-text').dispatchEvent(new Event('input'));
      pvFile('note.md', '# Private note'); window.__first = 1; }""")

async def nothing_left(pg, who):
    left = await pg.evaluate(LEFT); need(not left, f"{who} still finds {left}")
    need(await pg.evaluate("() => !window.__first && !$('img-prompt').value && !$('chat-text').value && !$('chat-msgs').textContent.includes('Private')"), f"{who} still finds the first person's page")

# ---------- signing out, and somebody else signing in ----------
async def sign_out():
    ctx = await person("a"); pg = await with_chat(ctx); other = await tab(ctx, "/#/projects")
    await leave_things(pg)
    await pg.evaluate("() => { location.hash = '#/projects'; }"); await until(pg, "Projects", "() => page === 'projects'")
    for q in (pg, other): await q.evaluate("() => { $('np-name').value = 'Private plan'; }")  # unsaved: the browser would ask on the way out
    await pg.click("#acct-btn"); await pg.click("#btn-logout")
    await pg.wait_for_selector("#login:visible"); await until(pg, "a new page", "() => !window.__first && location.hash.length < 3")
    need(not await pg.evaluate(LEFT), "drafts stay after signing out")
    need(not pg.asked, "signing out asks to stay on the page")
    await sign_in(pg, "b")
    for _ in range(15):  # from the first moment on
        try: need(not await pg.evaluate(THEIRS), "the next person sees the first one's page")
        except AssertionError: raise
        except Exception: pass
        await asyncio.sleep(0.03)
    await up(pg, NAME("b")); await nothing_left(pg, "the next person")
    await up(other, NAME("b")); need(not other.asked, "the other tab asks before it loads again")
    await ctx.close()

async def somebody_else():
    ctx = await person("a"); pg = await with_chat(ctx); await leave_things(pg); await pg.evaluate("() => pvClose()")
    await expire(ctx, pg); await sign_in(pg, "b")
    for _ in range(15):
        try: seen = await pg.evaluate(THEIRS)
        except Exception: seen = False
        need(not seen, "after a session that ran out the next person sees the first one's page"); await asyncio.sleep(0.03)
    await up(pg, NAME("b")); await nothing_left(pg, "somebody else")
    # a browser opened again later: the drafts kept in it are the first person's
    await pg.evaluate("() => Drafts.set('task:b', 'Private of b')"); await pg.close(); await ctx.clear_cookies()
    pg = await ctx.new_page(); await pg.goto(U + "/"); await sign_in(pg, "a"); await up(pg, NAME("a"))
    need(not await pg.evaluate(LEFT), "drafts wait for whoever signs in next"); await ctx.close()

async def back_out_of_memory():  # Safari brings a page back just as it was left; the tab that signed in as somebody else could not tell it
    ctx = await person("a"); pg = await with_chat(ctx)
    back = "() => dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true }))"
    need(not await pg.evaluate(f"() => {{ ({back})(); return ({THEIRS})(); }}"), "a page back from memory shows before the controller has said who is signed in")
    await until(pg, "the same person's page", "(s) => window.document.body.innerText.includes(s)", 8, SECRET)
    await ctx.route("**/api/me", lambda r: r.abort()); await pg.evaluate(back); await until(pg, "a word on why the page is empty", "() => /did not answer/.test($('toast').textContent)")
    need(not await pg.evaluate(THEIRS), "without an answer the page shows"); await ctx.unroute("**/api/me")
    await until(pg, "the page once there is an answer", "(s) => window.document.body.innerText.includes(s)", 12, SECRET)
    await cookie(ctx, "b"); await pg.evaluate("() => { window.__first = 1; }"); await pg.evaluate(back)
    for _ in range(15):
        try: seen = await pg.evaluate(THEIRS)
        except Exception: seen = False
        need(not seen, "Back shows the first person's page to the next one"); await asyncio.sleep(0.03)
    await up(pg, NAME("b")); need(await pg.evaluate("() => !window.__first"), "the first person's page goes on"); await ctx.close()

async def same_person():
    ctx = await person("a"); pg = await with_chat(ctx); await leave_things(pg)
    at = pg.url
    await pg.evaluate("() => { openModal('modal-newproj'); $('np-name').value = 'Half typed'; askText('A name', 'half an answer'); }")
    await expire(ctx, pg)
    for s in ("#modal-newproj", "#modal-ask", "#pv-panel"): need(not await pg.is_visible(s), s + " covers the sign-in page")
    await pg.focus("#login-name"); await pg.keyboard.press("Escape")
    for _ in range(3):  # late answers of the page under it
        await pg.evaluate("() => refresh()"); await asyncio.sleep(0.15)
        need(await pg.evaluate("() => document.activeElement.id") == "login-name", "a poll takes the focus out of the name box")
    await sign_in(pg, "a"); await up(pg, NAME("a"))
    got = await pg.evaluate("() => [window.__first, $('chat-text').value, $('img-prompt').value, $('np-name').value, $('ask-input').value, Drafts.get('task:mine')]")
    need(got == [1, "Private unsent", "Private picture", "Half typed", "half an answer", "Private draft"] and pg.url == at, f"the same person lost something: {got}")
    for s in ("#modal-newproj", "#modal-ask", "#pv-panel"): need(await pg.is_visible(s), s + " did not come back")
    await ctx.close()

async def add_node_dialog():
    ctx = await person("admin"); pg = await tab(ctx, "/#/nodes")
    await pg.click("#btn-add"); await pg.wait_for_selector("#modal-add:not(.hidden)"); await expire(ctx, pg); await pg.focus("#login-name")
    asked = []; pg.on("request", lambda r: asked.append(r.url) if "/api/tokens" in r.url else None)
    await pg.evaluate("() => pollAddToken()"); await asyncio.sleep(0.4)
    need(not asked and await pg.evaluate("() => document.activeElement.id") == "login-name", "Add node goes on under the sign-in page")
    await cookie(ctx, "admin"); await pg.evaluate("() => { showApp(); return pollAddToken(); }"); need(asked, "Add node does not go on after signing in again")
    # the wizard: hidden too, and Ctrl+K in it opens nothing behind it
    await pg.evaluate("() => { closeModal('modal-add'); return wizOpen(null, true); }"); await pg.keyboard.press("Control+k")
    need(await pg.evaluate("() => $('modal-palette').classList.contains('hidden')"), "Ctrl+K opens the palette behind the wizard")
    await expire(ctx, pg); need(not await pg.is_visible("#wizard"), "the wizard covers the sign-in page"); await ctx.close()

async def sign_out_fails():
    ctx = await person("a"); pg = await tab(ctx)
    await ctx.route("**/api/logout", lambda r: r.abort())
    await pg.click("#acct-btn"); await pg.click("#btn-logout"); await until(pg, "the error", "() => /still signed in/.test($('toast').textContent)")
    need(await pg.is_visible("#app"), "it looks signed out and is not")
    await ctx.route("**/api/setup", lambda r: r.abort()); await expire(ctx, pg); await ctx.unroute("**/api/setup")
    await pg.wait_for_selector("#login-name:visible"); await ctx.close()

async def invites():
    ctx = await person(None); pg = await ctx.new_page(); await pg.goto(U + "/#/invite/" + "0" * 48)
    await until(pg, "the refusal", "() => $('invite-hello').textContent.length > 10"); need(not await pg.is_visible("#invite-form"), "a form for a bad link")
    x = await pg.evaluate("() => { const r = $('invite').getBoundingClientRect(); return [r.left, r.width, innerWidth]; }"); need(x[0] > 200 and x[1] < 500, f"the invite card fills the window: {x}")
    await pg.evaluate("(t) => { location.hash = '#/invite/' + t; }", W["inv_c"]); await until(pg, "the greeting", "() => /^Hello/.test($('invite-hello').textContent)")
    need(await pg.is_visible("#invite-form"), "a good link after a bad one has no form")
    await pg.fill("#iv-new", "pw-read-shared-c"); await pg.fill("#iv-new2", "pw-read-shared-c"); await pg.click("#invite-form button[type=submit]")
    await up(pg, NAME("c")); await ctx.close()

# ---------- the live stream ----------
class Proxy:
    def __init__(self): self.srv, self.conns = None, set()
    async def up(self): self.srv = await asyncio.start_server(self.one, "127.0.0.1", PORT)
    async def one(self, r, w):
        r2, w2 = await asyncio.open_connection("127.0.0.1", UP); self.conns.update({w, w2})
        async def pipe(a, b):
            try:
                while d := await a.read(65536): b.write(d); await b.drain()
            except Exception: pass
            finally: b.close()
        await asyncio.gather(pipe(r, w2), pipe(r2, w)); self.conns -= {w, w2}
    def down(self):
        self.srv.close()
        for w in list(self.conns): w.transport.abort()

LIVE = "() => !!stateES && !stateTimer && !!statePushed"
async def outage():
    px = Proxy(); await px.up(); ctx = await person("a"); pg = await tab(ctx, "/#/image", VIA)
    streams = []; pg.on("request", lambda r: streams.append(r.url) if "/api/state/events" in r.url else None)
    await until(pg, "the stream", LIVE)
    px.down(); await until(pg, "polling after three failures", "() => !stateES && !!stateTimer", 60)  # Playwright's WebKit does not hear that the line was cut: 30 s of silence tell it
    del streams[:]; await px.up(); await until(pg, "the stream after the outage", LIVE, 10)
    need(len(streams) == 1, f"{len(streams)} streams opened to get back"); need(not await pg.is_visible("#offline-banner"), "the banner stays")
    # soon after, gone again: no second try within a minute, polling works meanwhile
    await pg.evaluate("() => { statePolling(true); return refresh(); }"); await pg.evaluate("() => refresh()")
    need(len(streams) == 1 and await pg.evaluate("() => !!stateTimer && !stateES"), "it tries again at once")
    await pg.evaluate("() => { stateNext = 0; return refresh(); }"); await until(pg, "the stream a minute later", LIVE); need(len(streams) == 2, streams)
    px.down(); await ctx.close()

# A proxy that takes the stream and passes nothing on: polling, for good. window.__fake: 'silent' or 'error' for new streams.
FAKE = """() => { window.__fake = 'silent'; window.__opened = 0; const T = setTimeout; window.setTimeout = (f, ms, ...a) => T(f, ms === 8000 ? 300 : ms, ...a);
  window.EventSource = class { constructor() { window.__opened++; if (window.__fake === 'error') T(() => this.onerror && this.onerror(), 20); } addEventListener() {} close() {} }; }"""
async def swallowed():
    ctx = await person("a"); await ctx.add_init_script("(" + FAKE + ")()"); pg = await tab(ctx)
    await until(pg, "polling", "() => !stateES && !!stateTimer")
    await pg.evaluate("async () => { for (let i = 0; i < 5; i++) await refresh(); }")
    need(await pg.evaluate("() => window.__opened === 1 && !!stateTimer"), "a stream that never works is opened again")
    # failed for want of a controller: it is tried once, stays silent, and that settles it
    await pg.evaluate("async () => { statePolling(true); await refresh(); }"); need(await pg.evaluate("() => window.__opened === 2 && !!stateTimer"), "polling stops before the new stream has worked")
    await until(pg, "the end of that try", "() => !stateES"); await pg.evaluate("() => { stateNext = 0; return refresh(); }")
    need(await pg.evaluate("() => window.__opened === 2 && !!stateTimer"), "a swallowed stream is opened again and again"); await ctx.close()

# ---------- the rest ----------
async def task_things():
    ctx = await person("a"); pg = await tab(ctx)
    plan = {"id": "m2", "role": "assistant", "kind": "plan", "round": 1, "time": "2026-12-25T10:00:01Z", "plan": {"summary": "s", "assumptions": [{"topic": "Language", "choice": "Go", "options": ["Go", "Python"]}], "subtasks": [{"id": "a", "title": "A", "files": ["a.go"]}]}}
    t = {"id": "read-shared", "title": "First name", "prompt": "p", "status": "awaiting_approval", "created": "2026-12-25T10:00:00Z", "updated": "2026-12-25T10:00:00Z", "round": 1, "planner": "local", "files": [], "events": [], "messages": [{"id": "m1", "role": "user", "text": "p", "round": 1, "time": "2026-12-25T10:00:00Z"}, plan]}
    posted = []
    async def task(r):
        if r.request.method == "POST": posted.append(r.request.post_data_json); t["title"] = posted[-1]["title"]
        await r.fulfill(json=t)
    await ctx.route("**/api/tasks/read-shared**", task)
    await pg.goto(U + "/#/tasks/read-shared/full"); pick = pg.locator("select[data-asm]")
    async def cancel_other():
        await pick.select_option("__other"); await pg.click("#ask-no"); await pg.wait_for_selector("#modal-ask", state="hidden")
    await cancel_other(); need(await pick.input_value() == "Go", "a cancelled Other… stays in the picker")
    await pick.select_option("Python"); await cancel_other()
    need(await pick.input_value() == "Python" and await pg.evaluate("() => asmEdit.ch.Language") == "Python", "cancelling Other… drops the choice made before")
    # renaming, first with an input method, then on a phone whose drawer is closed
    ROW = "(t) => { tasks = [t]; renderSideTasks(true); }"
    await pg.evaluate(ROW, t); await pg.evaluate("() => startRename('read-shared')"); await pg.fill("#side-rename", "にほ")
    await pg.evaluate("() => $('side-rename').dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', isComposing: true, bubbles: true, cancelable: true }))")
    need(await pg.evaluate("() => renamingId") == "read-shared" and not posted, "the Enter of an input method ends the rename")
    await pg.press("#side-rename", "Escape")
    await pg.set_viewport_size({"width": 390, "height": 800}); await until(pg, "the closed drawer", "() => $('side').inert")
    await pg.evaluate(ROW, t); await pg.evaluate("() => { startRename('read-shared'); }")
    need(await pg.is_visible("#ask-input"), "Rename on a phone shows nothing"); need(await pg.evaluate("() => renamingId") is None, "the sidebar stands still")
    await pg.fill("#ask-input", "Second name"); await pg.click("#ask-yes"); await until(pg, "the new name", "() => $('tv-title').textContent === 'Second name'")
    need(posted == [{"title": "Second name"}], posted); await ctx.close()

async def small_things():
    ctx = await person("a"); pg = await tab(ctx, "/#/image")
    # a plain user's palette
    items = await pg.evaluate("() => palSource().map((i) => i.t)")
    need("Settings" in items and not [i for i in items if i in ("Add node", "Check cluster") or "API keys" in i], "admin entries in a user's palette")
    # a long draft
    await pg.evaluate("() => { tmDraft.restore('task:long'); $('tm-text').value = 'x'.repeat(30000) + 'END'; $('tm-text').dispatchEvent(new Event('input')); tmDraft.flush(); $('tm-text').value = ''; tmDraft.restore('task:long'); }")
    need(await pg.evaluate("() => $('tm-text').value.endsWith('END')"), "the end of a long draft is gone")
    await pg.evaluate("() => { $('tm-text').value = 'y'.repeat(200001); $('tm-text').dispatchEvent(new Event('input')); tmDraft.flush(); $('tm-text').value = ''; tmDraft.restore('task:long'); }")
    note = await pg.evaluate("() => $('tm-draft').textContent"); need("only its first" in note, "a draft that was cut does not say so: " + note)
    await pg.evaluate("() => { $('tm-text').value = ''; tmDraft.done(); Drafts.clear('task:long'); }")
    # a job that is gone
    await ctx.route("**/api/jobs/one", lambda r: r.fulfill(json={"id": "one", "command": "first job", "status": "running", "kind": "exec", "node_name": "vm", "created": "2026-12-25T10:00:00Z"}))
    await pg.evaluate("() => openJob('one')"); await until(pg, "a job", "() => $('job-title').textContent === 'first job'"); await pg.evaluate("() => closeModal('modal-job')")
    await ctx.route("**/api/jobs/gone", lambda r: r.fulfill(status=404, json={"error": "no such job: it may have been deleted, or the link or ID is wrong"}))
    await pg.evaluate("() => openJob('gone')"); await until(pg, "that the job is gone", "() => /no longer has this job/.test($('job-err').textContent)", 4)
    said = await pg.inner_text("#modal-job"); need("first job" not in said and "Running" not in said and "Cancel job" not in said, "the last job shows for one that is gone: " + said)
    await pg.evaluate("() => closeModal('modal-job')")
    # a new version: not over a prompt that was not used yet
    calls = await pg.evaluate("""() => { const was = [bootVersion, imgGens]; const out = []; document.activeElement.blur();
      for (const [id, gens] of [['img-prompt', []], ['cad-prompt', []], ['img-prompt', [{ prompt: 'a hill' }]]]) {
        $(id).value = 'a hill'; imgGens = gens; bootVersion = 'old'; let left = false;
        Object.defineProperty(state, 'version', { configurable: true, get() { return left || 'new'; } });
        const before = Guard.pending; Guard.pending = () => { left = true; return { what: 'x' }; }; // reached only when nothing unsent was found
        versionWatch(); Guard.pending = before; $(id).value = ''; out.push(left); }
      [bootVersion, imgGens] = was; return out; }""")
    need(calls == [False, False, True], f"a new version and an unsent prompt: {calls}"); await ctx.close()

async def phone_pages():
    ctx = await person("admin", 390, 800); pg = await tab(ctx, "/#/scheduled")
    at = "2026-12-26T02:00:00Z"
    await pg.evaluate("""(at) => { clearInterval(stateTimer); stopStateStream(); stateTimer = 1; state.schedules_paused = false; state.templates = [{ id: 'rs', name: 'Nightly', request: { prompt: 'p' }, schedule: { every: 'daily', at: '02:00' }, next_run: at, runs: [] }]; renderScheduled(); }""", at)
    need(await pg.is_visible(".sc-when") and "next run" in await pg.inner_text(".sc-row"), "a phone does not show the next run")
    await pg.evaluate("() => openModal('modal-sched')")
    for every in ("hours", "weekly", "monthly"):
        await pg.select_option("#sched-every", every); r = await pg.evaluate("() => $('sched-at').getBoundingClientRect().right"); need(r <= 390, f"the time ends at {r} px for {every}")
    await pg.evaluate("() => { closeModal('modal-sched'); location.hash = '#/users'; }"); await pg.evaluate("() => { $('us-audit-d').open = true; }")
    await pg.wait_for_selector("#us-audit td:nth-child(5)")
    labels = await pg.evaluate("() => ['#us-audit', '#us-list'].map((s) => [3, 5].map((n) => getComputedStyle(document.querySelector(`${s} td:nth-child(${n})`), '::before').content))")
    need(labels[0] == ["none", "none"] and "none" not in labels[1], f"labels of the people table in the activity table: {labels}")
    need(await pg.evaluate("() => $('set-cap').max") == "1000", "the cap field has no upper limit"); await ctx.close()

CHECKS = [sign_out, somebody_else, back_out_of_memory, same_person, add_node_dialog, sign_out_fails, invites, outage, swallowed, task_things, small_things, phone_pages]

async def main():
    W["pw"] = open(E + "pw.txt").read().strip()
    async with async_playwright() as p:
        W["browser"] = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        adm = await person("admin"); api = adm.request
        try:
            for n in "abc":
                j = await (await api.post(U + "/api/users", data={"name": NAME(n), "role": "user"})).json(); W["inv_" + n] = j["invite"].split("/")[-1]
            guest = await person(None)
            for n in "ab": need((await guest.request.post(U + "/api/invite/" + W["inv_" + n], data={"password": "pw-read-shared-" + n})).status == 200, "invite")
            await guest.close()
            todo = list(CHECKS)
            async def lane():
                while todo:
                    f = todo.pop(0); t = time.time()
                    try: await f(); print(f"ok    {f.__name__} ({time.time() - t:.0f} s)", flush=True)
                    except Exception as e: FAILED.append(f.__name__); print(f"FAIL  {f.__name__}: {str(e).splitlines()[0][:300]}", flush=True)
            await asyncio.gather(lane(), lane(), lane())
        finally:
            us = await (await api.get(U + "/api/users")).json()
            for u in us.get("users", us) if isinstance(us, dict) else us:
                if u["name"] in [NAME(n) for n in "abc"]: await api.delete(U + "/api/users/" + u["id"])
        await W["browser"].close()
    if FAILED: print("read_shared: failed: " + ", ".join(dict.fromkeys(FAILED))); raise SystemExit(1)
    print("read_shared: ok")

asyncio.run(main())
