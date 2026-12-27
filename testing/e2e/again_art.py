# Artifacts, files, images, 3D, memory, skills and attachments, read once more: answers that come late, typing that has
# to stay, and buttons that act on what is on screen (docs/roadmap/web-again-*.md).
import asyncio, json, os, struct, zlib
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"

async def until(pg, expr, ms=8000):
    for _ in range(ms // 100):
        if await pg.evaluate(expr):
            return
        await pg.wait_for_timeout(100)
    raise AssertionError("timed out: " + expr)

async def go(pg, h, expr):
    await pg.evaluate("(h) => { location.hash = h; }", h); await until(pg, expr)

async def section(pg, el):
    await pg.evaluate("(el) => document.querySelector(`#set-nav a[href='#${$(el).closest('.set-sec').id}']`).click()", el)
    await pg.evaluate("(el) => { for (let d = $(el).closest('details'); d; d = d.parentElement.closest('details')) d.open = true; }", el)

async def new_chat(pg):
    await go(pg, "#/chat", "page === 'chat' && !chatCur")
    await pg.fill("#chat-text", "Name one colour."); await pg.keyboard.press("Enter")
    await until(pg, "location.hash.startsWith('#/chat/') && chatCur && !chatCur.busy && chatCur.messages.length > 1", 60000)
    return await pg.evaluate("chatCur.id")

def answer(body, status=200):
    async def f(r): await r.fulfill(status=status, content_type="application/json", body=json.dumps(body))
    return f

def after(secs): # the request goes on later; one that is no longer waited for by then is let go
    async def f(r):
        await asyncio.sleep(secs)
        try: await r.continue_()
        except Exception: pass
    return f

async def folder(pg, name, text=""):
    return await pg.evaluate("""async ([name, text]) => { const s = await post('/api/stash', { name });
      if (text) await send(`/api/stash/${s.id}/resources?name=notes.txt`, { method: 'POST', body: text }); return s.id; }""", [name, text])

async def drop_folder(pg, *ids):
    for i in ids:
        await pg.evaluate("(id) => api('/api/stash/' + id, { method: 'DELETE' }).catch(() => {})", i)

# ---------- Artifacts ----------
async def paste_text(pg):
    # "Add text" pressed twice added the text twice, and what was typed for the next one while it was sent was wiped.
    a = await folder(pg, "Again paste")
    await go(pg, "#/artifacts/" + a, f"shBuilt === '{a}'")
    slow = after(0.8)
    await pg.route("**/resources?name=*", slow)
    await pg.click("#sh-paste summary"); await pg.fill("#sh-paste-text", "first text"); await pg.fill("#sh-paste-name", "First")
    await pg.dblclick("[data-sh=paste]")
    await pg.fill("#sh-paste-text", "second text, typed meanwhile")
    await until(pg, "shDetail.resources.length > 0 && !shUploading"); await pg.wait_for_timeout(1200)
    n = await pg.evaluate("(id) => api('/api/stash/' + id).then((d) => d.resources.length)", a)
    left = await pg.input_value("#sh-paste-text")
    await pg.unroute("**/resources?name=*"); await drop_folder(pg, a)
    assert n == 1, f"a double click on Add text added {n} files"
    assert left == "second text, typed meanwhile", f"the text typed while the first was sent is gone: {left!r}"

async def upload_line(pg):
    # The "Uploading 1 of 1" line of one folder stood in the folder opened after it.
    a, b = await folder(pg, "Again up A"), await folder(pg, "Again up B")
    await go(pg, "#/artifacts/" + a, f"shBuilt === '{a}'")
    slow = after(2)
    await pg.route("**/resources?name=*", slow)
    await pg.set_input_files("#sh-file", files=[{"name": "big.txt", "mimeType": "text/plain", "buffer": b"words"}])
    await until(pg, "$('sh-d-docs').textContent.includes('Uploading')")
    await go(pg, "#/artifacts/" + b, f"shBuilt === '{b}'")
    seen = await pg.inner_text("#sh-d-docs")
    await until(pg, "!shUploading"); await pg.unroute("**/resources?name=*"); await drop_folder(pg, a, b)
    assert "Uploading" not in seen, "folder B says it is receiving the file that goes to folder A"

async def folder_gone(pg):
    # A folder that was deleted elsewhere: Open did nothing at all for a person who is not an admin, and neither did any other failure.
    a = await folder(pg, "Again gone")
    await go(pg, "#/artifacts", "page === 'stash' && !!shList && shList.stashes.some((s) => s.name === 'Again gone') && !!document.querySelector('.sh-list')")
    await pg.route("**/api/stash/" + a, answer({"error": "not found: it may have been deleted, or the link is wrong"}, 404))
    await pg.click(f"[data-sh=open][data-id='{a}']"); await pg.wait_for_timeout(700)
    text, h = await pg.inner_text("#sh-root"), await pg.evaluate("location.hash")
    await pg.unroute("**/api/stash/" + a)
    assert h == "#/artifacts" or "not found" in text, f"at {h} the page still shows the list and says nothing"
    await go(pg, "#/artifacts", "!pageArg")
    await pg.route("**/api/stash/" + a, answer({"error": "the disk is full"}, 500))
    await pg.click(f"[data-sh=open][data-id='{a}']"); await pg.wait_for_timeout(700)
    text = await pg.inner_text("#sh-root")
    await pg.unroute("**/api/stash/" + a)
    await until(pg, f"shBuilt === '{a}'", 14000)  # and it opens by itself once the controller answers
    await drop_folder(pg, a)
    assert "the disk is full" in text, "Open failed and the page says nothing"

async def folder_switch(pg):
    # While folder B was still loading, the buttons of folder A were there and worked on B, or failed with a line of code.
    a, b = await folder(pg, "Again one", "alpha"), await folder(pg, "Again two", "beta")
    await go(pg, "#/artifacts/" + a, f"shBuilt === '{a}' && !!document.querySelector('#sh-d-docs [data-sh=remove]')")
    slow = after(1.5)
    await pg.route("**/api/stash/" + b, slow)
    asked = []; pg.on("request", lambda r: asked.append(r.url) if "/search" in r.url else None)
    await pg.evaluate("(h) => { $('toast').textContent = ''; location.hash = h; }", "#/artifacts/" + b); await until(pg, f"pageArg === '{b}'")
    await pg.evaluate("() => document.querySelector('[data-sh=rename]').click()"); await pg.wait_for_timeout(200)
    said = await pg.inner_text("#toast") if await pg.is_visible("#toast") else ""
    await until(pg, f"shBuilt === '{b}'"); await pg.unroute("**/api/stash/" + b); await drop_folder(pg, a, b)
    assert "null" not in said and "undefined" not in said, f"Rename says: {said}"

async def passage_order(pg):
    # Two results pressed one after the other: the slower first one came last and stood there instead of the second.
    a = await folder(pg, "Again passages")
    await go(pg, "#/artifacts/" + a, f"shBuilt === '{a}'")
    async def passage(r):
        n = r.request.url.split("/")[-1]
        if n == "1": await asyncio.sleep(0.8)
        await answer({"passage": {"t": "passage number " + n}, "resource": "f" + n, "stash": "S"})(r)
    await pg.route("**/passages/*", passage)
    await pg.evaluate("() => { shOpenPassage('x', 1); shOpenPassage('x', 2); }"); await pg.wait_for_timeout(1300)
    got = await pg.inner_text("#sh-pass-body")
    await pg.evaluate("() => { closeModal('modal-passage'); shOpenPassage('x', 1); }")
    await go(pg, "#/nodes", "page === 'nodes'"); await pg.wait_for_timeout(1000)
    late = await pg.is_visible("#modal-passage")
    await pg.evaluate("() => closeModal('modal-passage')"); await pg.unroute("**/passages/*"); await drop_folder(pg, a)
    assert "number 2" in got, f"the second result was pressed last, on screen is: {got}"
    assert not late, "the passage opened over another page"

async def hits_after_remove(pg):
    # Search, remove a file, press a result: the passage of another file opened.
    a = await folder(pg, "Again hits")
    for n, t in (("a.txt", "apples grow on trees in autumn"), ("b.txt", "bananas are yellow fruit"), ("c.txt", "cherries are red and small")):
        await pg.evaluate("([a, n, t]) => send(`/api/stash/${a}/resources?name=${n}`, { method: 'POST', body: t })", [a, n, t])
    await go(pg, "#/artifacts/" + a, f"shBuilt === '{a}'"); await until(pg, "shDetail.stash.status !== 'indexing'", 20000)
    await pg.fill("#sh-q-in", "bananas"); await pg.keyboard.press("Enter"); await until(pg, "!!document.querySelector('.sh-hit')")
    first = await pg.inner_text(".sh-hit b")
    await pg.click("[data-sh=remove][data-name='a.txt']"); await pg.click("#modal-ask button.danger, #modal-ask button.primary"); await until(pg, "shDetail.resources.length === 2")
    got = first
    if await pg.locator(".sh-hit").count():
        await pg.click(".sh-hit"); await pg.wait_for_timeout(500); got = await pg.inner_text("#sh-pass-title"); await pg.evaluate("() => closeModal('modal-passage')")
    await drop_folder(pg, a)
    assert first == "b.txt" and got == first, f"the result of {first} opened {got}"

async def embed_offer(pg):
    # A person who is not an admin was offered "Add Nomic Embed Text", which is refused.
    await pg.evaluate("() => { me.role = 'user'; }")
    html = await pg.evaluate("() => shBanner(false)")
    await pg.evaluate("() => { me.role = 'admin'; }")
    assert "add-embed" not in html and "admin" in html, "a plain user gets a button that is refused"
    assert "add-embed" in await pg.evaluate("() => shBanner(false)")

async def folder_chip(pg):
    # A folder renamed on the Artifacts page kept its old name on the chat's chip until the page was loaded again.
    a = await folder(pg, "Again old name", "words")
    c = await new_chat(pg)
    await pg.evaluate("([c, a]) => post(`/api/chats/${c}/stash`, { ids: [a] })", [c, a])
    await go(pg, "#/chat/" + c, f"chatCur && chatCur.id === '{c}'"); await until(pg, "$('chat-chips').textContent.includes('Again old name')")
    await go(pg, "#/artifacts/" + a, f"shBuilt === '{a}'")
    await pg.click("[data-sh=rename]"); await pg.fill("#ask-input", "Again new name"); await pg.keyboard.press("Enter")
    await until(pg, "shDetail && shDetail.stash.name === 'Again new name'")
    await go(pg, "#/chat/" + c, "page === 'chat' && !!chatCur && $('chat-chips').textContent.includes('Again')"); await pg.wait_for_timeout(500)
    chips = await pg.inner_text("#chat-chips")
    # A folder made since the picker was last open is named too.
    await pg.click("#chat-plus"); await pg.click("[data-sk-menu=stash]"); await until(pg, "!!shPickList"); await pg.keyboard.press("Escape")
    b = await folder(pg, "Again later", "words")
    await pg.evaluate("(id) => shChatSet([id])", b); await pg.wait_for_timeout(700)
    later = await pg.inner_text("#chat-chips")
    await pg.evaluate("async (c) => { await api('/api/chats/' + c, { method: 'DELETE' }); location.hash = '#/chat'; }", c); await drop_folder(pg, a, b)
    assert "Again new name" in chips, f"the chip says: {chips}"
    assert "Again later" in later, f"the chip of a new folder says: {later}"

# ---------- files ----------
async def stl_files(pg):
    # A damaged STL opened as an empty box, and so did a good one with bytes after its last triangle.
    tri = struct.pack("<12fH", 0, 0, 1, 0, 0, 0, 10, 0, 0, 0, 10, 0, 0)
    good = b"\0" * 80 + struct.pack("<I", 1) + tri
    assert await pg.evaluate("(b) => parseSTL(new Uint8Array(b).buffer).tris", list(good)) == 1
    assert await pg.evaluate("(b) => parseSTL(new Uint8Array(b).buffer).tris", list(good + b"\0\0\0\0")) == 1, "an STL with bytes after the last triangle shows nothing"
    await pg.route("**/again.stl*", lambda r: r.fulfill(status=200, body=b"this is no model"))
    await pg.evaluate("() => { openModal('modal-files'); return fbShow('again.stl', { base: '/again.stl?x=1', dl: '/again.stl' }); }")
    text = await pg.inner_text("#fb-media")
    await pg.evaluate("() => { fbClear(); closeModal('modal-files'); }"); await pg.unroute("**/again.stl*")
    assert "no triangles" in text or "WebGL" in text, f"a damaged STL shows an empty box: {text!r}"

def png(color):
    part = lambda t, d: struct.pack(">I", len(d)) + t + d + struct.pack(">I", zlib.crc32(t + d))
    raw = b"".join(b"\0" + bytes(color) * 8 for _ in range(8))
    return b"\x89PNG\r\n\x1a\n" + part(b"IHDR", struct.pack(">IIBBBBB", 8, 8, 8, 2, 0, 0, 0)) + part(b"IDAT", zlib.compress(raw)) + part(b"IEND", b"")

async def picture_again(pg):
    # A picture uploaded again under the same name: the old one stayed on screen, also after a click on it in the list.
    pid = await pg.evaluate("() => post('/api/projects', { name: 'Again picture' }).then((p) => p.id)")
    up = "([p, b]) => pjArtUpload(p, [new File([new Uint8Array(b)], 'pic.png', { type: 'image/png' })])"
    seen = """() => new Promise((res) => { const i = document.querySelector('.fb-img'), f = () => { const c = document.createElement('canvas'); c.width = c.height = 1;
      const g = c.getContext('2d'); g.drawImage(i, 0, 0); res([...g.getImageData(0, 0, 1, 1).data].slice(0, 3)); }; if (i.complete) f(); else i.onload = f; })"""
    await go(pg, "#/projects/" + pid, "page === 'project'"); await pg.evaluate(up, [pid, list(png((255, 0, 0)))])
    await pg.evaluate("(p) => openProjArts(p, 'pic.png')", pid); await until(pg, "!!document.querySelector('.fb-img')"); await pg.wait_for_timeout(300)
    was = await pg.evaluate(seen); await pg.evaluate(up, [pid, list(png((0, 0, 255)))]); await pg.wait_for_timeout(500)
    now = await pg.evaluate(seen); await pg.click("[data-act=fb-up-view]"); await pg.wait_for_timeout(500); clicked = await pg.evaluate(seen)
    # The project's list failed late and its error took the place of the files of a task opened meanwhile.
    async def late(r): await asyncio.sleep(0.8); await answer({"error": "late error"}, 500)(r)
    await pg.route("**/artifacts", late)
    await pg.evaluate("""(p) => { openProjArts(p); setTimeout(() => renderFiles({ id: 't1', files: [{ path: 'x.go', bytes: 3 }], status: 'done' }), 200); }""", pid)
    await pg.wait_for_timeout(1300); text = await pg.inner_text("#tv-files"); await pg.unroute("**/artifacts")
    await pg.evaluate("() => { fbClear(); closeModal('modal-files'); }"); await go(pg, "#/nodes", "page === 'nodes'")
    await pg.evaluate("(p) => api('/api/projects/' + p, { method: 'DELETE' })", pid)
    assert was == [255, 0, 0] and now == [0, 0, 255], f"after the second upload the picture is {now}"
    assert clicked == [0, 0, 255], f"after a click it is {clicked}"
    assert "x.go" in text, f"the task's files: {text}"

async def viewer_back(pg):
    # Alt+Left is the browser's Back; with a file open it stepped to the previous file instead.
    r = await pg.evaluate("""() => { const d = document.createElement('div'); d.innerHTML = '<a href="/a.txt" data-view>a</a><a href="/b.txt" data-view>b</a>';
      document.querySelector('main').prepend(d); fvOpen(d.children[0]);
      const press = (o) => { const e = new KeyboardEvent('keydown', { key: 'ArrowLeft', bubbles: true, cancelable: true, ...o }); fv.el.dispatchEvent(e); return [e.defaultPrevented, fv.i]; };
      const out = [press({ altKey: true }), press({ metaKey: true }), press({})]; fvClose(); d.remove(); return out; }""")
    assert r[0] == [False, 0] and r[1] == [False, 0], f"Alt+Left was taken by the viewer: {r}"
    assert r[2] == [True, 1], r

# ---------- images and 3D ----------
IMG_MODEL = {"id": "m1", "kind": "image", "label": "Model One", "steps": 20, "cfg": 7, "license": "MIT", "about": "", "bytes": 1, "accepted": True, "negative": True,
             "nodes": [{"id": "n1", "name": "n1", "online": True, "can_run": True, "has_model": True, "fit": "yes"}]}
async def image_reuse(pg):
    # "Use prompt" on a picture of a size that is not in the list left the size empty, and another size was made.
    sent = []
    g = {"id": "g1", "kind": "image", "model": "m1", "label": "Model One", "prompt": "a red boat", "width": 640, "height": 448, "steps": 20, "cfg": 7, "count": 1,
         "status": "done", "created": "2026-12-01T10:00:00Z", "items": [{"index": 0, "status": "failed", "error": "x"}]}
    async def gens(r):
        if r.request.method == "POST": sent.append(json.loads(r.request.post_data)); return await answer({"id": "g2"})(r)
        await answer({"generations": [g]})(r)
    await pg.route("**/api/images/models", answer({"models": [IMG_MODEL]})); await pg.route("**/api/images?limit*", gens); await pg.route("**/api/images", gens)
    await go(pg, "#/image", "page === 'image' && !!document.querySelector('[data-act=reuse]')")
    await pg.click("[data-act=reuse]"); await pg.click("#img-go"); await pg.wait_for_timeout(400)
    # A number the browser cannot read counted as empty, and the picture was made with another one.
    await pg.click("#img-opt-toggle"); await pg.click("#img-steps"); await pg.keyboard.type("1e")
    n = len(sent); await pg.click("#img-go"); await pg.wait_for_timeout(400)
    more, err = len(sent) - n, await pg.inner_text("#img-err")
    await pg.evaluate("() => { $('img-steps').value = ''; $('img-prompt').value = ''; $('img-err').classList.add('hidden'); $('img-opt-toggle').click(); imgSetKind('image'); }")
    await go(pg, "#/nodes", "page === 'nodes'")
    for u in ("**/api/images/models", "**/api/images?limit*", "**/api/images"): await pg.unroute(u)
    assert sent and (sent[0].get("width"), sent[0].get("height")) == (640, 448), f"asked for {sent and sent[0]}"
    assert more == 0 and "steps" in err.lower(), f"steps that are no number: sent {more}, message {err!r}"

async def image_limits(pg):
    # Settings: a limit the browser could not read was saved as 0, which means keep everything for ever.
    await go(pg, "#/settings", "page === 'settings' && !!settings && !!imgSet")
    await pg.wait_for_timeout(500); sent = []
    async def f(r):
        if r.request.method == "POST": sent.append(r.request.post_data)
        await r.continue_()
    await pg.route("**/api/images/settings", f)
    was = await pg.evaluate("() => imgSet.retention_days")
    await section(pg, "set-img-days")
    await pg.fill("#set-img-days", ""); await pg.click("#set-img-days"); await pg.keyboard.type("1e")
    r = await pg.evaluate("async () => [await $('set-img-save').onclick(), $('toast').textContent]")
    await pg.unroute("**/api/images/settings")
    await pg.evaluate("async (d) => { imgSet = await post('/api/images/settings', { retention_days: d }); document.activeElement.blur(); $('set-img-days').value = ''; Guard.settingsReset(); SaveBar.saved($('set-img-save')); await imgLoadSettings(); }", was)
    assert not sent and r[0] is not True, f"saved: {sent}"

def cad_rec(i, **k):
    return {"id": i, "title": "Part " + i, "prompt": "p", "status": "done", "created": "2026-12-01T10:00:00Z", "updated": "u1", "version": 1, "tris": 0,
            "params": [{"name": "wide", "value": "10"}, {"name": "high", "value": "20"}], **k}
async def cad_typed(pg):
    recs = {"c1": cad_rec("c1"), "c2": cad_rec("c2")}
    async def one(r):
        u = r.request.url.split("?")[0]
        if u.endswith("/params"):
            recs["c1"].update(status="working", updated="u2", overrides={"wide": "11"}); return await answer(recs["c1"], 202)(r)
        await answer({"model": recs[u.split("/")[-1]], "code": "wide = 10;"})(r)
    async def many(r):
        if r.request.method == "POST":
            await asyncio.sleep(0.6); return await answer({"model": recs["c2"]}, 202)(r)
        await answer({"models": list(recs.values()), "model_nodes": [], "render_nodes": ["n1"], "note": ""})(r)
    await pg.route("**/api/cad/**", one); await pg.route("**/api/cad", many)
    await go(pg, "#/cad", "page === 'cad' && !!document.querySelector('[data-param=wide]')")
    # A value typed while the last ones are being rendered was gone when the render ended.
    await pg.fill("[data-param=wide]", "11"); await pg.click("[data-cad=params]"); await until(pg, "cadBusy(cadDetail.model)")
    await pg.fill("[data-param=high]", "25")
    recs["c1"].update(status="done", updated="u3"); await pg.evaluate("() => cadPoll()"); await until(pg, "!cadBusy(cadDetail.model)")
    typed = await pg.evaluate("() => ['wide', 'high'].map((n) => document.querySelector(`[data-param=${n}]`).value)")
    # A change written for one part was gone after a look at another one.
    await pg.fill("#cad-ask-text", "round the edges")
    await pg.click("[data-cad=pick][data-id=c2]"); await until(pg, "cadBuiltFor === 'c2'"); other = await pg.input_value("#cad-ask-text")
    await pg.click("[data-cad=pick][data-id=c1]"); await until(pg, "cadBuiltFor === 'c1'"); ask = await pg.input_value("#cad-ask-text")
    # The next description, typed while the first was sent, was wiped.
    await pg.fill("#cad-prompt", "a hook"); await pg.click("#cad-go"); await pg.fill("#cad-prompt", "a hook, and then a clip"); await pg.wait_for_timeout(1000)
    nxt = await pg.input_value("#cad-prompt"); await pg.fill("#cad-prompt", "")
    await go(pg, "#/nodes", "page === 'nodes'"); await pg.unroute("**/api/cad/**"); await pg.unroute("**/api/cad")
    await pg.evaluate("() => { cadList = []; cadDetail = null; cadSel = null; cadResult(); }")
    assert typed == ["11", "25"], f"wide and high are {typed}"
    assert other == "" and ask == "round the edges", f"the change asked for is {ask!r}, on the other part {other!r}"
    assert nxt == "a hook, and then a clip", f"the description typed next is {nxt!r}"

# ---------- memory ----------
async def memory_project(pg):
    # Settings opened by its address: every fact of a project said "Project (deleted) only", and no project could be chosen.
    pid = await pg.evaluate("() => post('/api/projects', { name: 'Again memory' }).then((p) => p.id)")
    mid = await pg.evaluate("(p) => post('/api/memory', { text: 'Again uses metric units', project: p }).then((m) => m.id)", pid)
    slow = after(1.5)
    async def none(r): await r.abort()
    await pg.route("**/api/projects", slow); await pg.route("**/api/state/events*", none) # a slow answer for the projects, by whichever way they come
    await pg.goto(U + "/#/settings"); await pg.reload()
    await until(pg, "projects.length > 0 && !!$('mem-list').children.length"); await pg.wait_for_timeout(600)
    text = await pg.evaluate("() => $('mem-list').textContent"); opts = await pg.evaluate("() => $('mem-new-scope').textContent")
    await pg.unroute("**/api/projects"); await pg.unroute("**/api/state/events*")
    await pg.evaluate("async ([m, p]) => { await api('/api/memory/' + m, { method: 'DELETE' }); await api('/api/projects/' + p, { method: 'DELETE' }); await loadMemory(); }", [mid, pid])
    assert "Project Again memory only" in text, f"the list says: {text}"
    assert "Again memory" in opts, "the project cannot be chosen for a new fact"

async def memory_edit(pg):
    # Edit on a second fact threw away what was typed in the first without a word.
    ids = await pg.evaluate("() => Promise.all(['Again fact one', 'Again fact two'].map((text) => post('/api/memory', { text }).then((m) => m.id)))")
    await go(pg, "#/settings", "page === 'settings'"); await pg.evaluate("() => loadMemory()"); await until(pg, f"!!document.querySelector('[data-mem-edit={ids[0]}]')")
    await section(pg, "mem-list")
    await pg.click(f"[data-mem-edit={ids[0]}]"); await pg.fill("#mem-edit-text", "Again fact one, longer")
    await pg.click(f"[data-mem-edit={ids[1]}]"); await pg.wait_for_timeout(300)
    asked = await pg.is_visible("#modal-ask")
    if asked: await pg.click("#modal-ask button:not(.primary):not(.danger)"); await pg.wait_for_timeout(200)
    kept = await pg.input_value("#mem-edit-text")
    # Two presses on Enter, or the next fact typed while the first is saved: the box was emptied under the fingers.
    await pg.evaluate("() => { memEditing = null; renderMemory(); }")
    slow = after(0.7)
    await pg.route("**/api/memory", slow)
    await pg.fill("#mem-new", "Again fact three"); await pg.press("#mem-new", "Enter"); await pg.fill("#mem-new", "Again fact four, half")
    await pg.wait_for_timeout(1200); left = await pg.input_value("#mem-new")
    await pg.unroute("**/api/memory"); await pg.fill("#mem-new", "")
    await pg.evaluate("async () => { for (const m of (await api('/api/memory')).memories) if (m.text.startsWith('Again')) await api('/api/memory/' + m.id, { method: 'DELETE' }); await loadMemory(); }")
    assert kept == "Again fact one, longer", f"the first edit is gone: {kept!r}"
    assert left == "Again fact four, half", f"typed while saving: {left!r}"

async def memory_card(pg):
    # "Remember …?" that was answered came back under the answer when Details was opened.
    await new_chat(pg)
    await pg.route("**/api/memory/suggestion", answer({"ok": True}))
    await pg.evaluate("() => { chatCur.messages[1].suggest = 'Again likes blue.'; chatRender(); }")
    await pg.click(".mem-sug [data-mem-dismiss]"); await until(pg, "!document.querySelector('.mem-sug')")
    back = await pg.evaluate("() => { chatDet[chatCur.messages[1].id] = 1; chatRender(); return !!document.querySelector('.mem-sug'); }")
    await pg.unroute("**/api/memory/suggestion")
    await pg.evaluate("async () => { const id = chatCur.id; await api('/api/chats/' + id, { method: 'DELETE' }); location.hash = '#/chat'; }")
    assert not back, "the suggestion that was answered is there again"

# ---------- skills ----------
MD = "---\nname: again-skill\ndescription: Use when testing again\n---\n\n# Again\n"
async def skill_save(pg):
    s = await pg.evaluate("(md) => post('/api/skills', { files: { 'SKILL.md': md } }).then((r) => r.skill.id)", MD)
    await go(pg, "#/skills/" + s, f"page === 'skills' && skState.detail && skState.detail.skill.id === '{s}'")
    # New skill, nothing typed yet, then a click on the skill that is open: the editor stayed and the click did nothing.
    await pg.click(".sk-new summary"); await pg.click("[data-sk-new=write]"); await pg.wait_for_selector("#sk-text")
    await pg.click(f".sk-item[href='#/skills/{s}']"); await pg.wait_for_timeout(400)
    stuck = await pg.is_visible("#sk-text")
    if stuck: await pg.click("[data-sk-act=cancel]")
    # Save pressed twice made two versions.
    await pg.click("[data-sk-tab=files]"); await pg.click(".sk-bar [data-sk-act=edit]"); await pg.fill("#sk-text", MD + "More.\n")
    slow = after(0.6)
    await pg.route("**/api/skills/" + s, slow)
    await pg.dblclick("[data-sk-act=save]"); await pg.wait_for_timeout(3500)
    n = await pg.evaluate("(id) => api('/api/skills/' + id).then((d) => d.skill.versions.length)", s)
    # What was typed while a version was being saved went into no version: the box takes nothing then.
    if not await pg.is_visible("#sk-text"): await pg.click(".sk-bar [data-sk-act=edit]")
    await pg.fill("#sk-text", MD + "Even more.\n"); await pg.click("[data-sk-act=save]"); takes = await pg.is_editable("#sk-text")
    await until(pg, "!$('sk-text')")
    # After a refusal it can be typed in again.
    await pg.unroute("**/api/skills/" + s); await pg.click(".sk-bar [data-sk-act=edit]"); await pg.fill("#sk-text", "no front matter")
    await pg.click("[data-sk-act=save]"); await pg.wait_for_timeout(500); again = await pg.is_editable("#sk-text")
    await pg.evaluate("async (id) => { skState.edit = null; skState.newDraft = false; await api('/api/skills/' + id, { method: 'DELETE' }); }", s)
    await go(pg, "#/nodes", "page === 'nodes'")
    assert not stuck, "a click on the open skill left the empty editor there"
    assert n == 2, f"one save made {n - 1} versions"
    assert not takes and again, f"the box takes text while saving: {takes}, after a refusal: {again}"

async def skill_off(pg):
    # "Try in chat" on a skill that is turned off led to a message that was refused.
    s = await pg.evaluate("(md) => post('/api/skills', { files: { 'SKILL.md': md } }).then((r) => r.skill.id)", MD)
    await pg.evaluate("(id) => post(`/api/skills/${id}/enabled`, { on: false })", s)
    await go(pg, "#/skills/" + s, f"page === 'skills' && skState.detail && skState.detail.skill.id === '{s}'")
    await pg.click("[data-sk-act=try]"); await pg.wait_for_timeout(400)
    at, said = await pg.evaluate("() => [page, $('toast').textContent]")
    await pg.evaluate("async (id) => { chatUserSkill = null; await api('/api/skills/' + id, { method: 'DELETE' }); }", s); await go(pg, "#/nodes", "page === 'nodes'")
    assert at == "skills" and "Turn it on" in said, f"on {at}, saying {said!r}"

async def skills_down(pg):
    # The skills could not be read: the page said "No skill matches" and "0 of 50 skills".
    await pg.route("**/api/skills", answer({"error": "the disk cannot be read"}, 500))
    await pg.evaluate("() => { skState.list = null; }")
    await go(pg, "#/skills", "page === 'skills'"); await pg.wait_for_timeout(700)
    text = await pg.inner_text("#sk-root")
    await go(pg, "#/nodes", "page === 'nodes'"); await pg.unroute("**/api/skills")
    assert "the disk cannot be read" in text, f"the page says: {text[:200]}"

async def skill_guard(pg):
    # "Make it in chat" with unsaved edits: Stay kept the edits, and still put words into the chat's box.
    await go(pg, "#/skills", "page === 'skills' && !!skState.list && !!document.querySelector('.sk-new')")
    await pg.click(".sk-new summary"); await pg.click("[data-sk-new=write]"); await pg.fill("#sk-text", MD)
    await pg.click(".sk-new summary"); await pg.click("[data-sk-new=chat]"); await pg.wait_for_timeout(500)
    if await pg.is_visible("#modal-leave"): await pg.click("#leave-stay")
    else: await pg.click("#modal-ask button:not(.primary):not(.danger)")
    await pg.wait_for_timeout(300)
    box, still = await pg.evaluate("() => [$('chat-text').value, page === 'skills' && !!skState.edit]")
    await pg.evaluate("() => { $('chat-text').value = ''; skDropEdit(); }"); await go(pg, "#/nodes", "page === 'nodes'")
    assert still and box == "", f"the chat's box holds {box!r}"

# ---------- the ＋ menu and its cards ----------
async def skill_menu_again(pg):
    # One failed read of the skills, and Make an image and Make a 3D model were gone from the ＋ menu for good.
    await go(pg, "#/chat", "page === 'chat'")
    await pg.route("**/api/skills", answer({"error": "no"}, 500))
    await pg.evaluate("async () => { userSkills = null; await userSkillsLoad(); }")
    await pg.click("#chat-plus"); await pg.wait_for_timeout(300); first = await pg.inner_text("#chat-plus-menu"); await pg.keyboard.press("Escape")
    await pg.unroute("**/api/skills")
    await pg.click("#chat-plus"); await pg.wait_for_timeout(500); await pg.keyboard.press("Escape")
    n = await pg.evaluate("() => (userSkills || []).length")
    assert "Make an image" in first, "the menu has no Make an image"
    assert n > 0, "the skills are not asked for again"

async def card_node(pg):
    # Another node was chosen for OpenSCAD, then the description changed: the card was drawn again and installed on the first one.
    await go(pg, "#/chat", "page === 'chat'")
    await pg.route("**/api/cad", answer({"models": [], "model_nodes": [{"id": "n1", "name": "one"}], "render_nodes": [], "note": "x"}))
    asked = []
    async def inst(r): asked.append(r.request.url); await answer({"ok": True})(r)
    await pg.route("**/toolchain", inst)
    await pg.evaluate("""() => { window.keepState = state; Object.defineProperty(state, 'tool_recs', { configurable: true, get: () => [{ tool: 'openscad', size: '50 MB', nodes: [{ id: 'nA', name: 'A' }, { id: 'nB', name: 'B' }] }] });
      return skillOpenCard('cad', 'a box'); }""")
    await pg.wait_for_selector("#sk-inst-node"); await pg.select_option("#sk-inst-node", "nB")
    await pg.fill("#sk-prompt", "a bigger box"); await pg.keyboard.press("Tab")
    await pg.evaluate("""() => { Object.defineProperty(state, 'tool_recs', { configurable: true, get: () => [{ tool: 'openscad', size: '50 MB', nodes: [{ id: 'nA', name: 'A' }, { id: 'nB', name: 'B' }] }] }); skillRender(); }""")
    await pg.click("[data-sk=install]"); await pg.wait_for_timeout(300)
    await pg.unroute("**/toolchain"); await pg.unroute("**/api/cad")
    await pg.evaluate("() => { delete state.tool_recs; skillCardState = null; skillRender(); }")
    assert asked and "/nodes/nB/" in asked[0], f"installs with {asked}"

async def card_text(pg):
    # A card with a description typed in it: another skill, or another request, took its place and the text was gone.
    await go(pg, "#/chat", "page === 'chat'")
    await pg.route("**/api/cad", answer({"models": [], "model_nodes": [], "render_nodes": ["x"], "note": ""}))
    async def card(text):
        await pg.fill("#chat-text", ""); await pg.evaluate("(t) => skillOpenCard('cad', t, true, true)", text); await pg.fill("#sk-prompt", text + ", 40 mm wide")
    await card("a hook"); await pg.click("#chat-plus"); await pg.click("[data-sk-menu=image]"); await pg.wait_for_timeout(200)
    one = await pg.input_value("#chat-text"); await pg.evaluate("() => skillSet(null)")
    await card("a clip"); await pg.fill("#chat-text", "Design a 3D printable knob"); await pg.press("#chat-text", "Enter"); await pg.wait_for_timeout(400)
    two = await pg.evaluate("() => [$('chat-text').value, ($('sk-prompt') || {}).value]")
    await pg.unroute("**/api/cad"); await pg.evaluate("() => { skillCardState = null; $('chat-text').value = ''; skillRender(); }")
    assert "a hook, 40 mm wide" in one, f"after choosing another skill the box holds {one!r}"
    assert "a clip, 40 mm wide" in two[0] and "knob" in two[1], f"after another request: {two}"

# ---------- attachments, storage ----------
async def paste_dialog(pg):
    # A pasted text was open for editing when a link before it failed: Save changed another text, or none.
    await go(pg, "#/chat", "page === 'chat' && !chatCur"); await pg.evaluate("() => chatImg.clear()")
    async def slow(r): await asyncio.sleep(1.2); await answer({"error": "that page does not answer"}, 502)(r)
    await pg.route("**/api/chats/doc-url", slow)
    await pg.evaluate("""() => { chatImg.addLink('https://example.local/x'); const d = new DataTransfer(); d.setData('text/plain', 'line\\n'.repeat(100));
      const e = new ClipboardEvent('paste', { clipboardData: d, bubbles: true, cancelable: true }); if (!e.clipboardData.getData('text/plain')) e.clipboardData.setData('text/plain', 'line\\n'.repeat(100)); $('chat-text').dispatchEvent(e); }""")
    await pg.click("#chat-imgs .doc-chip.pasted"); await pg.fill("#paste-text", "my own words")
    await until(pg, "!chatImg.busy()"); await pg.click("#paste-save"); await pg.wait_for_timeout(200)
    got = await pg.evaluate("() => chatImg.docs().map((d) => atob(d.data.split(',')[1]))")
    await pg.unroute("**/api/chats/doc-url"); await pg.evaluate("() => chatImg.clear()")
    assert got == ["my own words"], f"attached: {[x[:30] for x in got]}"

async def storage_chats(pg):
    # The list of chats could not be read once, and the error stayed for good although it was read again.
    await go(pg, "#/settings", "page === 'settings' && !!settings"); await pg.wait_for_timeout(300)
    await pg.evaluate("() => loadStorageChats()")
    good = await pg.evaluate("() => $('st-chats').innerHTML")
    await pg.route("**/api/storage/chats", answer({"error": "busy just now"}, 500)); await pg.evaluate("() => loadStorageChats()")
    bad = await pg.evaluate("() => $('st-chats').textContent")
    await pg.unroute("**/api/storage/chats"); await pg.evaluate("() => loadStorageChats()")
    now = await pg.evaluate("() => $('st-chats').innerHTML")
    # Clear with no number of days in the box did nothing and said nothing.
    said = await pg.evaluate("async () => { const was = $('st-runs-days').value; $('st-runs-days').value = ''; $('toast').textContent = ''; await $('st-runs-old').onclick(); $('st-runs-days').value = was; return $('toast').textContent; }")
    assert "busy just now" in bad and now == good, f"still on screen: {now[:80]}"
    assert "days" in said, "Clear without a number of days says nothing"

async def copied_word(pg):
    # Copy in a node's log said "Copied" also when the browser had refused.
    said = await pg.evaluate("""async () => { const real = copyText; copyText = async () => { throw new Error('the browser blocked copying'); };
      try { $('toast').textContent = ''; await $('logs-copy').onclick(); await new Promise((r) => setTimeout(r, 50)); return $('toast').textContent; } finally { copyText = real; } }""")
    assert said.startswith("Not copied"), f"it says {said!r}"

async def wipe(pg): # what a run that broke off left behind
    await pg.evaluate("""async () => { const mine = (x) => (x.name || x.text || '').toLowerCase().startsWith('again');
      for (const [kind, list] of [['stash', (await api('/api/stash?all=1')).stashes], ['memory', (await api('/api/memory')).memories], ['skills', (await api('/api/skills')).skills], ['projects', await api('/api/projects')]])
        for (const x of (list || []).filter(mine)) await api(`/api/${kind}/${x.id}`, { method: 'DELETE' }); }""")

STEPS = (paste_text, upload_line, folder_gone, folder_switch, passage_order, hits_after_remove, embed_offer, folder_chip, stl_files, picture_again, viewer_back, image_reuse, image_limits, cad_typed,
         memory_project, memory_edit, memory_card, skill_save, skill_off, skills_down, skill_guard, skill_menu_again, card_node, card_text, paste_dialog, storage_chats, copied_word)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox"])
        pg = await (await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860})).new_page()
        errs = []; pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text"); await until(pg, "!!state")
        await wipe(pg)
        for step in STEPS:
            await step(pg)
        await wipe(pg)
        assert not errs, errs
        print("again_art ok"); await b.close()

if __name__ == "__main__":
    asyncio.run(main())
