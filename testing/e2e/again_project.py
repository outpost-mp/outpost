# Project pages, groups, the model picker and "try a model" from the bug hunt of 2026-12-26: late answers, typed text that was
# lost, and lists that stood still. Names as arguments run only those checks. It deletes the projects and groups it makes.
import asyncio, json, os, sys
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise, pick_mode
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
CALL = "([p, b, m]) => fetch(p, {method: m || 'POST', headers: {'Content-Type': 'application/json'}, body: m === 'GET' ? undefined : JSON.stringify(b || {})}).then((r) => r.json().catch(() => ({})))"
made = []

async def until(pg, expr, ms=8000):
    for _ in range(ms // 100):
        if await pg.evaluate(expr):
            return
        await pg.wait_for_timeout(100)
    raise AssertionError("timed out: " + expr)

def answer(body, wait=0.0, status=200):
    async def go(route):
        await asyncio.sleep(wait)
        try: await route.fulfill(status=status, content_type="application/json", body=json.dumps(body))
        except Exception: pass  # the page went on meanwhile
    return go

async def project(pg, name, **kw):
    r = await pg.evaluate(CALL, ["/api/projects", {"name": name, **kw}, None]); made.append(r["id"])
    await pg.evaluate("() => refresh()"); await until(pg, f"!!projectById('{r['id']}')")
    return r["id"]

async def opened(pg, pid):
    await pg.evaluate("() => { document.querySelectorAll('.overlay:not(.hidden)').forEach((o) => { if (o.id === 'modal-ask') askFinish(false); else closeModal(o.id); }); }")
    await pg.evaluate("(h) => { location.hash = h; }", "#/projects/" + pid)
    await until(pg, f"page === 'project' && pageArg === '{pid}' && chatProject === '{pid}' && pjConvsFor === '{pid}' && pjDataFor === '{pid}'")

async def starter(pg, a, b):
    # A starter on the empty project page threw away the message that was being written.
    await opened(pg, a); await pg.fill("#chat-text", "half a question about the parser")
    await pg.click(".pj-empty .pj-starter >> text=Make a plan")
    t = await pg.input_value("#chat-text")
    assert "half a question" in t and "step-by-step plan" in t, "the typed message is gone: " + t
    # Trying one starter after the other still shows just the last one.
    await pg.fill("#chat-text", ""); await pg.click(".pj-empty .pj-starter >> text=Make a plan"); await pg.click(".pj-empty .pj-starter >> text=Pick up recent")
    t = await pg.input_value("#chat-text"); assert "step-by-step" not in t and "recent threads" in t, t
    await pg.fill("#chat-text", "")

async def late_task(pg, a, b):
    # A task was started, another project opened before the answer came: the answer took the person to a chat that is not in that project.
    await opened(pg, a); await pick_mode(pg, "task"); await pg.fill("#chat-text", "write a poem")
    await pg.route("**/api/chats/task", answer({"task": "task_x", "chat": "chat_x"}, 1.5)); await pg.click("#chat-send")
    await opened(pg, b); await pg.wait_for_timeout(2500); await pg.unroute("**/api/chats/task")
    h = await pg.evaluate("location.hash"); assert h == "#/projects/" + b, "taken away to " + h

async def pane_task(pg, a, b):
    # A new thread in the pane that starts with a task: the page around it went on naming an empty new thread, and a reload lost it.
    await pg.evaluate(CALL, [f"/api/projects/{a}/chat", {"text": "hello"}, None])
    for _ in range(100):
        l = await pg.evaluate(CALL, ["/api/chats?project=" + a, None, "GET"])
        if l and not l[0]["busy"]: break
        await pg.wait_for_timeout(200)
    main = next(c["id"] for c in l if c.get("main"))
    th = (await pg.evaluate(CALL, ["/api/chats", {"text": "a thread", "project_id": a, "parent_id": main}, None]))["id"]
    await opened(pg, a); await pg.evaluate("(h) => { location.hash = h; }", f"#/projects/{a}/pane/new")
    await until(pg, "$('pj-frame').contentWindow.location.search.includes('embed=1') && $('pj-frame').contentDocument.readyState === 'complete'")
    # Through the page itself: Playwright's Firefox stops hearing from a frame whose page was replaced twice.
    await until(pg, "$('pj-frame').contentDocument.body.innerText.includes('Here are a few ways')")
    await pg.evaluate("""() => { const d = $('pj-frame').contentDocument, t = d.getElementById('chat-text'); d.querySelector('#pj-mode [data-mode=task]').click();
      t.value = 'write a poem'; t.dispatchEvent(new t.ownerDocument.defaultView.Event('input', { bubbles: true })); }""")
    await pg.route("**/api/chats/task", answer({"task": "task_x", "chat": th})); await pg.evaluate("$('pj-frame').contentDocument.getElementById('chat-send').click()")
    try: await until(pg, f"location.hash === '#/projects/{a}/pane/{th}'", 5000)
    finally: await pg.unroute("**/api/chats/task")

async def pane_parent(pg, a, b):
    # The page loaded again with a new thread open in the pane: the thread no longer knew its project chat, and that chat was not told what became of it.
    await pg.evaluate(CALL, [f"/api/projects/{a}/chat", {"text": "hello"}, None])
    l = await pg.evaluate(CALL, ["/api/chats?project=" + a, None, "GET"]); main = next(c["id"] for c in l if c.get("main"))
    async def slow(route): await asyncio.sleep(1); await route.continue_()
    await pg.route("**/api/chats?project=*", slow)
    try:
        await pg.goto("about:blank"); await pg.goto(U + f"/#/projects/{a}/pane/new")
        await until(pg, "$('pj-frame').contentWindow.location.search.includes('embed=1')", 15000)
        got = await pg.evaluate("$('pj-frame').contentWindow.location.search")
    finally: await pg.unroute("**/api/chats?project=*")
    assert got.endswith("parent=" + main), "the new thread's address: " + got

async def cards(pg, a, b):
    # The card of a thread the project chat started stood still: "Thread", done, while the thread had a name and was working.
    await opened(pg, a)
    await pg.evaluate("""() => { chatCur = {id: chatWant, title: 't', messages: [{id: 'm1', role: 'user', text: 'x', at: '2026-01-01T00:00:00Z'}, {id: 'm2', role: 'assistant', text: 'ok', at: '2026-01-01T00:00:01Z', threads: ['chat_new']}]};
      pjConvs = pjConvs.filter((c) => c.id !== 'chat_new'); chatRender(); }""")
    assert "Thread" in await pg.inner_text(".pj-thline")
    await pg.evaluate("(p) => { pjConvs.push({id: 'chat_new', title: 'Fix the parser', project_id: p, parent_id: 'x', busy: 'answering', messages: 1, updated: new Date().toISOString()}); renderProjectPage(); }", a)
    t = await pg.inner_text(".pj-thline"); assert "Fix the parser" in t, "the card still says: " + t
    assert await pg.locator(".pj-thline .spin").count() == 1, "the card says done while the thread works"
    await pg.evaluate("() => { pjConvs.find((c) => c.id === 'chat_new').busy = ''; renderProjectPage(); }")
    assert await pg.locator(".pj-thline .spin").count() == 0, "the card says working when the thread is done"
    await pg.reload(); await until(pg, "!!state")

async def settings(pg, a, b):
    # Rules typed in a project's settings were lost when a repository was connected from the same dialog.
    async def git(pid):
        await pg.click("[data-psec=repo]"); await pg.fill(f"[data-pf=cg_url][data-id='{pid}']", "https://git.example.com/x.git")
        await pg.click("[data-act=project-git-connect]")
    shown = "!$('modal-pj-settings').classList.contains('hidden')"
    await opened(pg, a); await pg.evaluate("(p) => openPjSettings(p)", a); await pg.fill("#pj-edit-instr", "Use tabs.")
    await pg.route("**/api/projects/*/git", answer({"ok": True}, 1)); await git(a); await pg.wait_for_timeout(2000)
    assert await pg.evaluate(shown) and await pg.input_value("#pj-edit-instr") == "Use tabs.", "the rules typed in the dialog are gone"
    assert not await pg.locator("[data-act=project-git-connect]:visible").count(), "it can be connected a second time"
    # And the answer closed the dialog of another project that had been opened meanwhile.
    await pg.evaluate("() => closeModal('modal-pj-settings')"); await pg.evaluate("(p) => openPjSettings(p)", a); await git(a)
    await pg.evaluate("() => closeModal('modal-pj-settings')"); await pg.evaluate("(p) => openPjSettings(p)", b); await pg.fill("#pj-edit-instr", "Rules of b")
    await pg.wait_for_timeout(2000); await pg.unroute("**/api/projects/*/git")
    assert await pg.evaluate(shown) and await pg.input_value("#pj-edit-instr") == "Rules of b", "the other project's dialog was closed"
    # Nothing typed: it closes as before.
    await pg.route("**/api/projects/*/git", answer({"ok": True})); await pg.evaluate("(p) => openPjSettings(p)", a); await git(a)
    await until(pg, "$('modal-pj-settings').classList.contains('hidden')"); await pg.unroute("**/api/projects/*/git")

async def too_long(pg, a, b):
    # Rules over 8,000 letters were cut at the end, and the page said "Saved".
    long = "rule " * 1700 + "THE END"
    await opened(pg, a); await pg.evaluate("(p) => openPjSettings(p)", a); await pg.fill("#pj-edit-instr", long); await pg.click("[data-act=project-save]")
    await pg.wait_for_timeout(700); has = await pg.evaluate("(p) => api('/api/projects').then((l) => l.find((x) => x.id === p).instructions || '')", a)
    assert has.endswith("THE END") or await pg.evaluate("!$('modal-pj-settings').classList.contains('hidden') && $('pj-edit-instr').value.endsWith('THE END')"), f"cut to {len(has)} letters without a word"
    assert "8,000" in await pg.inner_text("#toast"), await pg.inner_text("#toast")
    await pg.evaluate("() => closeModal('modal-pj-settings')")
    # The same for the first rules of a new project.
    n = await pg.evaluate("projects.length"); await pg.evaluate("() => { location.hash = '#/projects'; }"); await until(pg, "page === 'projects'")
    await pg.evaluate("() => projPageAction('proj-new', {dataset: {}})"); await pg.fill("#np-name", "Again long"); await pg.fill("#np-goal", long); await pg.click("#np-go")
    await pg.wait_for_timeout(1000); now = await pg.evaluate("api('/api/projects').then((l) => l.filter((x) => x.name === 'Again long').map((x) => x.id))"); made.extend(now)
    assert not now and "8,000" in await pg.inner_text("#np-err"), "a project with its rules cut off was made"
    await pg.evaluate("() => { $('np-name').value = $('np-goal').value = ''; closeModal('modal-newproj'); }")

async def new_project(pg, a, b):
    # A git address typed before Cancel was still used by the next new project, with its box out of sight.
    await pg.evaluate("() => { location.hash = '#/projects'; }"); await until(pg, "page === 'projects'")
    form = "() => projPageAction('proj-new', {dataset: {}})"
    await pg.evaluate(form); await pg.click("#np-git-show"); await pg.fill("#np-url", "https://git.example.com/x.git"); await pg.click("#modal-newproj [data-close]")
    await pg.evaluate(form); assert await pg.is_visible("#np-url") or await pg.input_value("#np-url") == "", "the repository to clone is out of sight"
    await pg.fill("#np-url", ""); await pg.fill("#np-name", "First")
    # A clone takes minutes: what was typed for the next project was wiped, its dialog closed, and the person taken away.
    only = lambda f: (lambda r: f(r) if r.request.method == "POST" else r.continue_())
    url = lambda u: u.endswith("/api/projects")
    await pg.route(url, only(answer({"id": "proj_x"}, 1.5))); await pg.click("#np-go"); await pg.keyboard.press("Escape")
    await pg.evaluate("() => { $('new-menu').querySelector('[data-new=project]').click(); }"); await pg.fill("#np-name", "Second"); await pg.fill("#np-goal", "More")
    await pg.wait_for_timeout(2500)
    assert await pg.input_value("#np-name") == "Second" and await pg.input_value("#np-goal") == "More", "the second project's boxes were emptied"
    assert await pg.evaluate("page === 'projects' && !$('modal-newproj').classList.contains('hidden') && !$('np-go').disabled")
    await pg.fill("#np-goal", ""); await pg.click("#np-go"); await pg.keyboard.press("Escape")
    await pg.evaluate("(h) => { location.hash = h; }", "#/projects/" + b); await pg.click("#leave-discard"); await pg.wait_for_timeout(2500)
    assert await pg.evaluate("location.hash") == "#/projects/" + b, "taken away to " + await pg.evaluate("location.hash")
    assert await pg.input_value("#np-name") == "", "the name of the project that was made is still in the box"
    # A clone that failed after the dialog was closed said nothing.
    await pg.evaluate("() => { location.hash = '#/projects'; }"); await until(pg, "page === 'projects'"); await pg.unroute(url)
    await pg.route(url, only(answer({"error": "the clone failed"}, 1, 400))); await pg.evaluate(form); await pg.fill("#np-name", "Fourth"); await pg.click("#np-go"); await pg.keyboard.press("Escape")
    await pg.wait_for_timeout(1500); assert "the clone failed" in await pg.inner_text("#toast"), "nobody hears that the project was not made"
    await pg.unroute(url); await pg.route(url, only(answer({"id": "proj_x"}, 1)))
    # The usual way: the new project opens.
    await pg.evaluate("() => { location.hash = '#/projects'; }"); await until(pg, "page === 'projects'"); await pg.evaluate(form); await pg.fill("#np-name", "Third"); await pg.click("#np-go")
    await until(pg, "location.hash === '#/projects/proj_x' && $('modal-newproj').classList.contains('hidden')"); await pg.unroute(url)

async def duplicate(pg, a, b):
    # A copy of a big project takes a while: who had opened another project was taken to the copy.
    await opened(pg, a); await pg.route("**/duplicate", answer({"id": "proj_x", "name": "copy"}, 1.2))
    await pg.evaluate("(p) => { runProjMenu('duplicate', p); }", a); await opened(pg, b); await pg.wait_for_timeout(2200); await pg.unroute("**/duplicate")
    assert await pg.evaluate("location.hash") == "#/projects/" + b, "taken away to " + await pg.evaluate("location.hash")

async def remember(pg, a, b):
    # A memory note over 300 letters was cut without a word, and one that could not be saved was gone.
    await opened(pg, a); act = "() => { projPageAction('proj-ctx-remember', {dataset: {}}).catch((e) => toast(e.message)); }"
    long = "fact " * 70 + "THE END"
    await pg.evaluate(act); await pg.fill("#ask-input", long); await pg.click("#ask-yes"); await pg.wait_for_timeout(600)
    mem = await pg.evaluate("api('/api/memory').then((m) => m.memories.filter((x) => x.text.startsWith('fact fact')))")
    for m in mem: await pg.evaluate(CALL, ["/api/memory/" + m["id"], None, "DELETE"])
    assert not mem, f"kept only the first {len(mem and mem[0]['text'])} letters"
    assert await pg.is_visible("#ask-input") and await pg.input_value("#ask-input") == long, "the text is gone"
    await pg.route("**/api/memory", answer({"error": "memory is full"}, 0, 400)); await pg.fill("#ask-input", "A short fact"); await pg.click("#ask-yes"); await pg.wait_for_timeout(600)
    await pg.unroute("**/api/memory"); assert await pg.is_visible("#ask-input") and await pg.input_value("#ask-input") == "A short fact", "the note that was not saved is gone"
    await pg.click("#ask-no")

async def pr_draft(pg, a, b):
    # A review draft that came after the dialog was closed showed a JavaScript error.
    await opened(pg, a)
    await pg.evaluate("(p) => { Object.assign(projectById(p), {git_url: 'https://github.com/o/r', git_branch: 'outpost'}); openPjReview(p); }", a)
    await pg.route("**/pr-review", answer({"draft": "Looks good", "title": "T", "files": 1}, 1))
    await pg.fill("[data-pf=pr_url]", "https://github.com/o/r/pull/1"); await pg.click("[data-act=pr-review-draft]")
    await pg.evaluate("(p) => { closeModal('modal-pj-pr'); Object.assign(projectById(p), {git_url: 'https://github.com/o/s'}); openPjReview(p); }", b); await pg.wait_for_timeout(1500); await pg.unroute("**/pr-review")
    t = await pg.inner_text("#toast"); assert "null" not in t and "undefined" not in t, t
    await pg.evaluate("() => closeModal('modal-pj-pr')")

async def member(pg, a, b):
    # Del on a project somebody else shared asked "Delete the project and all its tasks?", and was then refused.
    await opened(pg, b)
    await pg.evaluate("(p) => { projectById(p).role = 'use'; deleteProject(p); }", a); await pg.wait_for_timeout(200)
    asked = await pg.evaluate("!!askDone"); await pg.evaluate("() => { if (askDone) askFinish(false); }")
    assert not asked, "asks to delete a project that belongs to somebody else"
    assert "owner" in await pg.inner_text("#toast")
    # "Manage" beside a change of the project's rules leads somebody who may only use the project nowhere.
    ev = "(p) => { const x = chatProject; chatProject = p; projectById(p).role = '%s'; try { return pjEventLine({kind: 'instructions', text: 'x'}); } finally { chatProject = x; } }"
    assert "Manage" not in await pg.evaluate(ev % "use", a) and "Manage" in await pg.evaluate(ev % "owner", a)

async def groups(pg, a, b):
    # A new group showed twice when the pushed list came before the answer.
    await pg.evaluate("() => { location.hash = '#/chat'; }"); await until(pg, "page === 'chat'")
    async def slow(route):
        r = await route.fetch(); await asyncio.sleep(1.2); await route.fulfill(response=r)
    url = lambda u: u.endswith("/api/groups")
    await pg.route(url, lambda r: slow(r) if r.request.method == "POST" else r.continue_())
    wipe = "() => Promise.all(groups.filter((g) => g.name === 'Again').map((g) => api('/api/groups/' + g.id, {method: 'DELETE'}))).then(() => refreshGroups(true))"
    await pg.evaluate(wipe)
    await pg.click("#sf-add"); await pg.fill("#group-new", "Again"); await pg.keyboard.press("Enter"); await pg.wait_for_timeout(500); await pg.evaluate("() => refreshGroups(true)")
    await until(pg, "/created/.test($('toast').textContent)"); n = await pg.evaluate("groups.filter((g) => g.name === 'Again').length"); await pg.unroute(url)
    assert n == 1, f"the group is in the list {n} times"
    # A name that is taken: the box was gone with what was typed.
    await pg.click("#sf-add"); await pg.fill("#group-new", "again"); await pg.keyboard.press("Enter"); await pg.wait_for_timeout(600)
    try:
        assert await pg.locator("#group-new").count() and await pg.input_value("#group-new") == "again", "the typed name is gone"
        # Left as it was: it is not asked for again (the answer redrew the list in the middle of dragging a row).
        asked = []; pg.on("request", lambda r: asked.append(r.url) if r.method == "POST" and r.url.endswith("/api/groups") else None)
        await pg.click("#chat-text"); await until(pg, "!$('group-new')", 2000)
        assert not asked, f"the refused name was sent again {len(asked)} times"
    finally:
        await pg.evaluate("() => { const i = $('group-new'); if (i) i.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true})); }")
        await pg.evaluate(wipe)

async def moved(pg, a, b):
    # A thread open in the pane was moved to another project: the page around it went on showing it in the old one.
    c = (await pg.evaluate(CALL, ["/api/chats", {"text": "loose", "project_id": a}, None]))["id"]
    await opened(pg, a); await pg.evaluate("(h) => { location.hash = h; }", f"#/projects/{a}/pane/{c}")
    await pg.frame_locator("#pj-frame").locator("#chat-msgs .bubble").first.wait_for()
    f = next(x for x in pg.frames if "embed=1" in x.url); await until(f, "projects.length > 1 && chatCur && !chatCur.busy", 20000)
    await f.evaluate("([c, b]) => moveChatToProject(c, b)", [c, b])
    await until(pg, f"location.hash === '#/projects/{b}/chats/{c}'", 4000)

async def tryout(pg, a, b):
    # The answers of a finished try-out could not be read any more once the model was unloaded.
    await pg.evaluate("() => { location.hash = '#/models'; }"); await until(pg, "page === 'models'")
    done = {"id": "try_x", "model": "tiny", "node": "n", "done": True, "items": [{"title": "T", "prompt": "Why?", "original": {"text": "old"}, "candidate": {"status": "done", "text": "NEWANSWER"}}]}
    await pg.route("**/api/tryouts/try_x", answer(done))
    await pg.evaluate("() => { tryId = 'try_x'; window.wasNodes = tryNodes; tryNodes = () => []; tryOpen(); }"); await pg.wait_for_timeout(500)
    ok = await pg.evaluate("!$('modal-try').classList.contains('hidden') && $('try-items').textContent.includes('NEWANSWER')")
    can = await pg.evaluate("$('try-run').disabled")
    await pg.evaluate("() => { tryNodes = wasNodes; closeModal('modal-try'); tryOpen(); }"); await pg.wait_for_timeout(400); again = await pg.evaluate("$('try-run').disabled")
    await pg.evaluate("() => { closeModal('modal-try'); tryId = null; }"); await pg.unroute("**/api/tryouts/try_x")
    assert ok, "the finished answers cannot be opened"
    assert can and not again, "Start without a model to start on"

async def plan_after(pg, a, b):
    # The node that was to take over after the plan was removed: the list said Auto, but Approve sent the node that is gone and was refused.
    r = await pg.evaluate("""() => { const t = {id: 'task_x', planner: 'claude', planner_label: 'Claude', after_plan: 'node:gone'}, d = document.createElement('div');
      d.innerHTML = planAfterSelect(t); return [d.querySelector('select').value, planAfterNow(t)]; }""")
    assert r[0] == r[1], f"the list shows {r[0]}, Approve sends {r[1]}"

async def late_lists(pg, a, b):
    # Something forgotten or deleted while the page was just reading the list came back on screen, and stayed for seconds.
    await opened(pg, a); await pg.evaluate("() => { setPjPanel(true); pjSetTab('context'); }")
    m = (await pg.evaluate(CALL, ["/api/memory", {"text": "Again this fact", "project": a}, None]))["id"]
    await pg.evaluate("(p) => pjCtxLoad(p, true)", a); await until(pg, "$('pj-context').textContent.includes('Again this fact')")
    async def slow(route):
        r = await route.fetch(); await asyncio.sleep(1); await route.fulfill(response=r)
    await pg.route("**/api/memory", slow); await pg.evaluate("(p) => { pjCtxLoad(p, true); }", a); await pg.wait_for_timeout(400)
    await pg.evaluate("(m) => { projPageAction('proj-ctx-forget', {dataset: {id: m}}); }", m); await pg.click("#ask-yes"); await pg.wait_for_timeout(3500); await pg.unroute("**/api/memory")
    assert not await pg.evaluate("$('pj-context').textContent.includes('Again this fact')"), "the forgotten fact is still on screen"
    await pg.evaluate("() => pjSetTab('threads')")
    c = (await pg.evaluate(CALL, ["/api/chats", {"text": "short life", "project_id": a}, None]))["id"]
    await until(pg, "!pjConvsFetching"); await pg.evaluate("() => pjConvsFetch()"); await until(pg, f"pjConvs.some((x) => x.id === '{c}')")
    gets = []
    async def one(route):
        gets.append(1); r = await route.fetch(); await asyncio.sleep(1.2 if len(gets) == 1 else 0); await route.fulfill(response=r)
    await pg.route("**/api/chats?project=*", one); await until(pg, "!pjConvsFetching"); await pg.evaluate("() => { pjConvsFetch(); }"); await pg.wait_for_timeout(500)
    await pg.evaluate("(c) => api('/api/chats/' + c, {method: 'DELETE'}).then(() => pjConvAfterRemove(c))", c); await pg.wait_for_timeout(1300)
    there = await pg.evaluate(f"pjConvs.some((x) => x.id === '{c}')"); await pg.unroute("**/api/chats?project=*")
    assert not there, "the deleted thread is back in the list"

async def negative_cap(pg, a, b):
    # A negative monthly spending cap was saved as no cap at all.
    await opened(pg, a); await pg.evaluate("(p) => openPjSettings(p)", a)
    cap = pg.locator("#pj-set-cap")
    if not await cap.is_visible(): await pg.click("[data-psec=models]")
    await cap.fill("-1"); await pg.click("[data-act=project-save]")
    await until(pg, "$('toast').textContent.includes('cannot be negative')")
    assert not await pg.evaluate("(p) => api('/api/projects').then((l) => l.find((x) => x.id === p).monthly_cap_usd || 0)", a), "the cap changed"
    await pg.evaluate("() => closeModal('modal-pj-settings')")

ALL = (starter, late_task, cards, settings, too_long, new_project, duplicate, remember, pr_draft, member, groups, tryout, plan_after, late_lists, pane_task, pane_parent, moved, negative_cap)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox"])
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1400, "height": 860})
        if os.environ.get("AGAIN_WEB"):  # the web files of a folder instead of the built ones
            async def local(route):
                f = os.environ["AGAIN_WEB"] + "/" + route.request.url.split("?")[0].rsplit("/", 1)[1]
                await (route.fulfill(path=f, content_type="text/javascript") if os.path.exists(f) else route.continue_())
            await ctx.route("**/*.js*", local)
        pg = await ctx.new_page(); errs, bad = [], []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text"); await until(pg, "!!state && !!me.name")
        first, second = await project(pg, "Again one"), await project(pg, "Again two")
        try:
            for step in ALL:
                if sys.argv[1:] and step.__name__ not in sys.argv[1:]: continue
                try: await step(pg, first, second); print("ok  ", step.__name__, flush=True)
                except Exception as e:
                    bad.append(step.__name__); print("FAIL", step.__name__, "|", str(e).split("\n")[0], flush=True)
                    for r in ("unroute_all",): await getattr(pg, r)()
                    await pg.evaluate("() => { Guard.off(); }"); await pg.goto(U + "/#/chat"); await pg.reload(); await until(pg, "!!state && !!me.name")
        finally:
            for i in made: await pg.evaluate(CALL, ["/api/projects/" + i, None, "DELETE"])
        assert not bad, bad
        assert not errs, errs
        print("again_project ok"); await b.close()
asyncio.run(main())
