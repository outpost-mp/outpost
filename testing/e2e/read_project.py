# Faults found by reading project.js, files.js and memory.js (docs/roadmap/web-read-project.md), one check each: Back and
# Forward with threads in the pane, Project settings after Cancel, a draft or a suggested rule while text is typed, slow
# and repeated file views, a failed upload in New project, memories of a deleted project, a person who can only use a
# shared project, and failed answers. Every failed check is listed; it removes the projects, person and memories it made.
import asyncio, os, sys
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
CALL = """async (a) => { const r = await fetch(a[1], {method: a[0], headers: {'Content-Type': 'application/json'}, body: a[2] ? JSON.stringify(a[2]) : undefined});
  return {code: r.status, body: await r.json().catch(() => null)}; }"""
bad = []

def check(name, ok, seen=""):
    if not ok:
        bad.append(name); print("FAILED", name, repr(seen)[:300])

async def until(pg, expr, timeout=6000):  # wait_for_function evaluates a string, which the page's CSP forbids
    for _ in range(timeout // 50):
        if await pg.evaluate(f"() => !!({expr})"):
            return True
        await pg.wait_for_timeout(50)
    return False

async def call(pg, method, path, body=None):
    r = await pg.evaluate(CALL, [method, path, body])
    assert r["code"] == 200, (method, path, r)
    return r["body"]

async def framed(pg, th, timeout=8000):
    """The thread the pane's frame shows once it shows th, or what it shows when it does not come to that."""
    js = "() => { try { return chatCur ? chatCur.id : ''; } catch (e) { return ''; } }"
    got = ""
    for _ in range(timeout // 50):
        f = await (await pg.query_selector("#pj-frame")).content_frame()
        try:
            got = await f.evaluate(js)
        except Exception:
            got = ""  # the frame is loading
        if got == th:
            return got
        await pg.wait_for_timeout(50)
    return got

async def history(pg, pid, main_id, t1, t2):
    row = lambda th: f"#pj-threads .pj-conv-row[data-chat='{th}'] .pj-row-main"
    at = lambda th: f"location.hash === '#/projects/{pid}/pane/{th}'"
    await pg.evaluate("p => { location.hash = '#/projects/' + p; }", pid)
    if not await until(pg, "document.querySelector('#pj-wrap.panel-open')", 1500):
        await pg.click("#pj-threads-btn")
    await pg.wait_for_selector(row(t1))
    n0 = await pg.evaluate("history.length")
    # one thread, back to the list, then the other
    await pg.click(row(t1)); assert await framed(pg, t1) == t1
    await pg.click("#pj-pane-back"); await pg.wait_for_selector(row(t2))
    check("closed frame is empty", await until(pg, "document.querySelector('#pj-frame').contentDocument.URL === 'about:blank'"))
    await pg.click(row(t2)); assert await framed(pg, t2) == t2
    n = await pg.evaluate("history.length") - n0
    check("the frame adds nothing to the history", n == 3, n)
    await pg.evaluate("history.back()")
    check("Back from a thread: the list", await until(pg, f"location.hash === '#/projects/{pid}'", 2000), await pg.evaluate("location.hash"))
    await pg.evaluate("history.back()"); ok = await until(pg, at(t1), 2000)
    got = await framed(pg, t1, 3000)
    check("Back twice: the first thread, in the pane too", ok and got == t1, [await pg.evaluate("location.hash"), got])
    # from thread to thread without the list between
    await pg.evaluate("h => { location.hash = h; }", f"#/projects/{pid}/pane/{t1}"); assert await framed(pg, t1) == t1
    await pg.evaluate("h => { location.hash = h; }", f"#/projects/{pid}/pane/{t2}"); assert await framed(pg, t2) == t2
    await pg.evaluate("history.back()"); ok = await until(pg, at(t1), 2000)
    got = await framed(pg, t1, 3000)
    check("Back from thread to thread: address and frame agree", ok and got == t1, [await pg.evaluate("location.hash"), got])
    await pg.evaluate("history.forward()"); ok = await until(pg, at(t2), 2000)
    got = await framed(pg, t2, 3000)
    check("Forward: address and frame agree", ok and got == t2, [await pg.evaluate("location.hash"), got])
    # closed and opened again at once
    await pg.evaluate("a => { pjFrame(''); pjFrame(a); }", t2)
    check("closed and opened at once", await framed(pg, t2) == t2)
    # after a reload the frame is back, and Back still goes with the address
    await pg.reload(); await pg.wait_for_selector("#pj-name")
    check("reload keeps the thread", await framed(pg, t2) == t2)
    await pg.evaluate("history.back()"); ok = await until(pg, at(t1), 2000)
    got = await framed(pg, t1, 3000)
    check("Back after a reload", ok and got == t1, [await pg.evaluate("location.hash"), got])
    assert await pg.evaluate("chatCur && chatCur.id") == main_id  # the project chat stayed in the middle
    # a new thread in the frame, sent from there: the address gets its id and the frame keeps it
    await pg.evaluate("h => { location.hash = h; }", f"#/projects/{pid}/pane/new")
    fr = pg.frame_locator("#pj-frame")
    assert await until(pg, "document.querySelector('#pj-frame').contentWindow.location.search.includes('parent=')")
    await fr.locator("#chat-text").fill("A third question"); await fr.locator("#chat-send").click()
    assert await until(pg, "/pane\\/(?!new)/.test(location.hash)", 10000)
    t3 = (await pg.evaluate("location.hash")).split("/")[-1]
    check("a new thread stays in the pane", t3 not in (t1, t2) and await framed(pg, t3) == t3)
    # signed out in the frame: the frame asks for the password itself, and goes on after it
    f = await (await pg.query_selector("#pj-frame")).content_frame()
    await f.evaluate("showLogin()")
    await fr.locator("#pw").fill(open(E + "pw.txt").read().strip()); await fr.locator("#login button[type=submit]").click()
    await fr.locator("#chat-text").wait_for(state="visible")
    check("signing in again inside the frame", await framed(pg, t3) == t3)
    await pg.evaluate("p => { location.hash = '#/projects/' + p; }", pid)
    await pg.wait_for_selector(row(t1))

async def settings(pg, A, B):
    openset = lambda i: pg.evaluate("i => openPjSettings(i)", i)
    cancel = lambda: pg.click("#pj-set-body [data-close]")
    await openset(A); await pg.fill("#pj-edit-instr", "typed rule"); await cancel(); await openset(A)
    v = await pg.input_value("#pj-edit-instr")
    check("PROJECT-1 Cancel drops what was typed", v == "", v)
    # Enter that picks a word (IME) does not save
    await pg.evaluate("document.querySelector('#pj-edit-name').dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', isComposing: true, bubbles: true, cancelable: true}))")
    check("PROJECT-17 composing Enter in the name", not await until(pg, "document.querySelector('#modal-pj-settings').classList.contains('hidden')", 500))
    # a draft for A that comes when B's dialog is open
    go = asyncio.Event()
    async def draft(r):
        await go.wait(); await r.fulfill(status=200, content_type="application/json", body='{"text":"DRAFT OF A"}')
    await pg.route("**/draft-instructions", draft)
    await openset(A); await pg.click("#pj-edit-draft"); await cancel(); await openset(B)
    async with pg.expect_response("**/draft-instructions"):
        go.set()
    await pg.wait_for_timeout(100)
    v = await pg.input_value("#pj-edit-instr")
    check("PROJECT-3 the draft of another project", v == "", v)
    await cancel(); await openset(B); await pg.click("#pj-edit-draft")
    check("the draft in its own dialog", await until(pg, "document.querySelector('#pj-edit-instr').value === 'DRAFT OF A'"))
    await cancel(); await pg.unroute("**/draft-instructions")
    # suggested rules: the notes are made up, the controller's part of it is done by hand
    await pg.route("**/suggestions/**", lambda r: r.fulfill(status=200, content_type="application/json", body='{"ok":true}'))
    await pg.evaluate("i => { projectById(i).suggestions = [{id: 's1', text: 'Use pytest.', task_title: 't'}, {id: 's2', text: 'No tabs.', task_title: 't'}]; openPjSettings(i); }", B)
    await pg.fill("#pj-edit-instr", "my own text"); await pg.click("#pj-set-body [data-psec=checks]"); await pg.fill("#pj-set-body [data-pf=test_command]", "pytest -q")
    await pg.click("#pj-set-body [data-psec=general]")
    await pg.click("[data-sid=s2][data-do=dismiss]")
    assert await until(pg, "!document.querySelector('[data-sid=s2]')")
    seen = [await pg.input_value("#pj-edit-instr"), await pg.input_value("#pj-set-body [data-pf=test_command]")]
    check("PROJECT-5 Dismiss keeps what was typed", seen == ["my own text", "pytest -q"], seen)
    if await pg.locator("[data-sid=s1]").count():
        await call(pg, "POST", f"/api/projects/{B}", {"instructions": "Use pytest."})
        await until(pg, f"projectById('{B}').instructions")
        await pg.evaluate("i => { const p = projectById(i); p.instructions = ''; p.suggestions = [{id: 's1', text: 'Use pytest.', task_title: 't'}]; document.querySelector('[data-sid=s1][data-do=add]').click(); }", B)
        assert await until(pg, "!document.querySelector('[data-sid=s1]')")
        seen = [await pg.input_value("#pj-edit-instr"), await pg.input_value("#pj-set-body [data-pf=test_command]")]
        check("PROJECT-5 Add puts the rule after what was typed", seen == ["my own text\nUse pytest.", "pytest -q"], seen)
        await pg.click("#pj-set-body [data-act=project-save]")
        check("PROJECT-5 Save without a question", await until(pg, "document.querySelector('#modal-pj-settings').classList.contains('hidden')", 3000))
        p = [x for x in await call(pg, "GET", "/api/projects") if x["id"] == B][0]
        check("PROJECT-5 all of it saved", (p["instructions"], p["test_command"]) == ("my own text\nUse pytest.", "pytest -q"), p)
    else:
        check("PROJECT-5 the other note stays", False); await cancel()
    await pg.unroute("**/suggestions/**")

async def files(pg, A):
    go, sent = asyncio.Event(), []
    async def answer(r):
        if "slow" in r.request.url:
            sent.append(1); await go.wait()
            await r.fulfill(status=500 if ".stl" in r.request.url else 200, content_type="text/plain", body="SLOW BODY"); sent.append(2)
        else:
            await r.fulfill(status=200, content_type="text/plain", body="quick body")
    body = lambda s: pg.evaluate("s => document.querySelector(s).textContent", s)
    await pg.route("**/api/projects/*/file?*", answer); await pg.route("**/artifacts/file?*", answer)
    for i in (1, 2):
        await pg.evaluate("openPjFile('quick.txt')")
        await until(pg, "document.querySelector('#pjf-body').textContent.includes('quick body')", 1000)
        check(f"PROJECT-6 the same file, time {i}", "quick body" in await body("#pjf-body"), await body("#pjf-body"))
        await pg.evaluate("closeModal('modal-pj-file')")
    await pg.evaluate("() => { openPjFile('slow.txt'); }"); await pg.evaluate("openPjFile('quick.txt')")
    go.set()
    while len(sent) < 2: await pg.wait_for_timeout(20)
    await pg.wait_for_timeout(100)
    check("PROJECT-7 a late file in the viewer", "SLOW" not in await body("#pjf-body"), await body("#pjf-body"))
    await pg.evaluate("closeModal('modal-pj-file')")
    go.clear(); sent.clear()
    await pg.evaluate("i => openProjArts(i)", A)
    await pg.evaluate("() => { fbShowUpload('slow.stl'); }"); await pg.evaluate("fbShowUpload('quick.txt')")
    assert await until(pg, "document.querySelector('#fb-body').textContent.includes('quick body')")
    go.set()
    while len(sent) < 2: await pg.wait_for_timeout(20)
    await pg.wait_for_timeout(100)
    check("PROJECT-7 a late error in the file browser", "quick body" in await body("#fb-body"), await body("#fb-body"))
    await pg.evaluate("closeModal('modal-files')")
    await pg.unroute("**/api/projects/*/file?*"); await pg.unroute("**/artifacts/file?*")
    n = await pg.evaluate("() => { const d = document.createElement('div'); d.innerHTML = fbTree([{path: 'constructor/a.txt', bytes: 1}, {path: 'constructor/b.txt', bytes: 1}], {src: 'up', del: true}); return d.querySelector('[data-dir]').dataset.n; }")
    check("PROJECT-18 files in a folder called constructor", n == "2", n)

async def overview(pg, A):
    """Failed and missing answers about the project's details."""
    await pg.evaluate("p => { location.hash = '#/projects/' + p; }", A)
    await pg.evaluate("() => { pjSetTab('context'); if (!pjPanelOpen) setPjPanel(true); }")
    assert await until(pg, "document.querySelector('#pj-context .pj-sec.files').textContent.includes('notes.md')")
    await pg.route("**/overview", lambda r: r.fulfill(status=500, body="{}"))
    await pg.evaluate("pjFetch(true)")
    t = await pg.inner_text("#pj-context .pj-sec.files")
    check("PROJECT-13 a failed answer keeps what was read", "notes.md" in t, t)
    await pg.evaluate("() => { pjData = null; pjDataFor = ''; renderProjectPage(); }"); await pg.evaluate("pjFetch(true)")
    t = await pg.inner_text("#pj-context .pj-sec.files")
    check("PROJECT-13 nothing read yet: files", "Loading" in t and "No files" not in t, t)
    await pg.evaluate("pjSetTab('threads')")
    t = await pg.inner_text("#pj-threads .pj-sec.arts")
    check("PROJECT-13 nothing read yet: artifacts", "Loading" in t and "0" not in t, t)
    await pg.unroute("**/overview"); await pg.evaluate("pjFetch(true)")
    assert await until(pg, "document.querySelector('#pj-threads .pj-sec.arts').textContent.includes('· 0')")

async def newproject(pg, made):
    await pg.route("**/api/projects/*/artifacts", lambda r: r.fulfill(status=507, content_type="application/json", body='{"error":"not enough free disk"}') if r.request.method == "POST" else r.continue_())
    await pg.evaluate("location.hash = '#/projects'"); await pg.evaluate("projPageAction('proj-new', {dataset: {}})")
    await pg.fill("#np-name", "Read C"); await pg.set_input_files("#np-file", [{"name": "spec.txt", "mimeType": "text/plain", "buffer": b"x"}]); await pg.click("#np-go")
    assert await until(pg, "/^#.projects.[\\w-]+$/.test(location.hash) && pageArg", 10000)
    made.append(await pg.evaluate("pageArg"))
    t = await pg.inner_text("#toast")
    check("PROJECT-4 a refused upload is said", "not enough free disk" in t and "Project created" in t, t)
    await pg.unroute("**/api/projects/*/artifacts")

async def projectlist(pg):
    await pg.evaluate("location.hash = '#/projects'"); await pg.wait_for_selector("#projects-list .pj-card")
    # drawn and read in one go: the next answer from the controller drops the made-up projects
    t = await pg.evaluate("() => { while (projects.length < 7) projects.push({...projects[0], id: 'x' + projects.length}); pjListQ = 'no such project'; renderProjects(); return document.querySelector('#projects-list').textContent; }")
    check("PROJECT-16 a filter that matches nothing", "No projects match" in t, t)
    await pg.evaluate("() => { pjListQ = ''; return refresh(); }")

async def memory(pg, D, mems):
    fact = (await call(pg, "POST", "/api/memory", {"text": "READ fact one", "project": D}))["id"]; mems.append(fact)
    await call(pg, "DELETE", f"/api/projects/{D}")
    await pg.evaluate("refresh()")
    await pg.evaluate("location.hash = '#/settings'")
    await pg.evaluate("loadMemory()")
    await pg.evaluate("i => document.querySelector(`[data-mem-edit='${i}']`).click()", fact)
    t = await pg.evaluate("document.querySelector('#mem-edit-scope').selectedOptions[0].textContent")
    check("PROJECT-9 a deleted project stays chosen", "deleted" in t, t)
    await pg.evaluate("document.querySelector('#mem-edit-text').value = 'READ fact two'")
    # Enter that picks a word (IME) adds nothing
    n = len((await call(pg, "GET", "/api/memory"))["memories"])
    await pg.evaluate("() => { const b = document.querySelector('#mem-new'); b.value = 'READ half'; b.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', isComposing: true, bubbles: true, cancelable: true})); }")
    await pg.wait_for_timeout(300)
    ms = (await call(pg, "GET", "/api/memory"))["memories"]
    check("PROJECT-17 composing Enter in a memory", len(ms) == n, len(ms))
    mems += [m["id"] for m in ms if m["text"] == "READ half"]
    # another fact is added while this one is being edited
    await pg.evaluate("() => { document.querySelector('#mem-new').value = 'READ other'; return memAdd(); }")
    assert await until(pg, "document.querySelector('#mem-list').textContent.includes('READ other')")
    mems += [m["id"] for m in (await call(pg, "GET", "/api/memory"))["memories"] if m["text"] == "READ other"]
    t = await pg.evaluate("document.querySelector('#mem-edit-text').value")
    check("PROJECT-10 the edit survives another fact", t == "READ fact two", t)
    await pg.evaluate("document.querySelector('#mem-edit-text').value = 'READ fact two'")
    await pg.evaluate("i => document.querySelector(`[data-mem-save='${i}']`).click()", fact)
    await until(pg, "!document.querySelector('#mem-edit-text')")
    m = [x for x in (await call(pg, "GET", "/api/memory"))["memories"] if x["id"] == fact][0]
    check("PROJECT-9 the fact keeps its project", m.get("project") == D and m["text"] == "READ fact two", m)

async def shared(pg, sp, A, uid):
    """Somebody who can only use the project, then one who can edit it."""
    await call(pg, "POST", f"/api/projects/{A}", {"instructions": "Be brief.\nNo tabs."})
    await call(pg, "POST", f"/api/projects/{A}/stash", {})
    await call(pg, "POST", f"/api/projects/{A}/share", {"user_id": uid, "role": "use"})
    have = lambda sel: sp.locator(sel).count()
    async def look():
        await sp.goto(U + "/#/projects/" + A); await sp.reload(); await sp.wait_for_selector(".share-pill")
        await sp.evaluate("() => { pjSetTab('context'); if (!pjPanelOpen) setPjPanel(true); }")
        assert await until(sp, "document.querySelector('#pj-context .pj-sec.files').textContent.includes('notes.md')")
        r = {"instr": await have("#pj-context [data-act=proj-ctx-instr]"), "stash": await have("#pj-context [data-act=proj-ctx-upload]"), "text": await sp.inner_text("#pj-context")}
        await sp.evaluate("pjSetTab('threads')"); await sp.wait_for_selector("#pj-threads .pj-sec.arts")
        r["up"] = await have("#pj-threads .pj-sec-h [data-act=proj-art-up]")
        await sp.click("#pj-name-btn"); await sp.wait_for_selector("#proj-ctx:not(.hidden)")
        r["rename"], r["settings"] = await have("[data-pctx=rename]"), await have("[data-pctx=settings-all]")
        await sp.keyboard.press("Escape")
        await sp.evaluate("i => openProjArts(i)", A)
        r["dialog"] = await sp.locator("#fb-up-f").is_visible()
        await sp.evaluate("closeModal('modal-files')")
        return r
    r = await look()
    check("PROJECT-12 Can use: no buttons that are refused", not any(r[k] for k in ("instr", "stash", "up", "rename", "settings", "dialog")), r)
    check("PROJECT-12 Can use: the instructions can be read", "No tabs." in r["text"] and "Loading" not in r["text"], r)
    await sp.evaluate("i => openPjSettings(i)", A)
    check("PROJECT-12 Can use: no settings dialog", not await sp.locator("#modal-pj-settings").is_visible())
    await sp.evaluate("closeModal('modal-pj-settings')")
    await call(pg, "POST", f"/api/projects/{A}/share", {"user_id": uid, "role": "edit"})
    r = await look()
    check("PROJECT-12 Can edit: what works is offered, Rename is not", r["instr"] and r["up"] and r["settings"] and r["dialog"] and not r["rename"] and not r["stash"], r)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        errors, made, mems, uid = [], [], [], ""
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1500, "height": 900})
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")
        try:
            for n in ("Read A", "Read B", "Read D"):
                made.append((await call(pg, "POST", "/api/projects", {"name": n}))["id"])
            A, B, D = made
            await call(pg, "POST", f"/api/projects/{A}/file", {"path": "notes.md", "content": "hello"})
            chat = lambda text, parent=None: call(pg, "POST", "/api/chats", {"text": text, "node": "planner", "project_id": A, **({"parent_id": parent} if parent else {})})
            main_id = (await chat("First question"))["id"]
            t1, t2 = (await chat("Thread one", main_id))["id"], (await chat("Thread two", main_id))["id"]
            await pg.evaluate("refresh()")
            await history(pg, A, main_id, t1, t2)
            await settings(pg, A, B)
            await files(pg, A)
            await overview(pg, A)
            await newproject(pg, made)
            await projectlist(pg)
            await memory(pg, D, mems); made.remove(D)
            name = "reader" + str(os.getpid())
            inv = (await call(pg, "POST", "/api/users", {"name": name, "role": "user"}))["invite"].split("/invite/")[1]
            uid = [u for u in await call(pg, "GET", "/api/users/names") if u["name"] == name][0]["id"]
            sp = await (await b.new_context(ignore_https_errors=True, viewport={"width": 1500, "height": 900})).new_page()
            sp.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
            await sp.goto(U + "/"); await call(sp, "POST", "/api/invite/" + inv, {"password": "reader-password-1"})
            await shared(pg, sp, A, uid)
        finally:
            for m in mems: await pg.evaluate(CALL, ["DELETE", "/api/memory/" + m])
            for i in made: await pg.evaluate(CALL, ["DELETE", "/api/projects/" + i])
            if uid: await pg.evaluate(CALL, ["DELETE", "/api/users/" + uid])
            await b.close()
        check("no script errors", not errors, errors)
    if bad:
        print(f"read_project: {len(bad)} checks failed"); sys.exit(1)
    print("read_project: ok")

asyncio.run(main())
