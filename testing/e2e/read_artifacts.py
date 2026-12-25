# Artifacts, attachments, the file viewer, the preview panel, Markdown and the connector settings: what a read of their code
# found on 2026-12-25 (needs `run.sh up` first; set OUTPOST_E2E_DIR). Slow and refused answers are made with page.route. Each
# part is one check; all of them run, and the exit code is 1 when one fails. It deletes the folders, chats, projects and the
# task that it makes.
import asyncio, os, sys, time
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
API = """async ([p, m, b]) => { const r = await fetch(p, { method: m, credentials: 'same-origin', headers: { 'Content-Type': 'application/json' }, body: b ? JSON.stringify(b) : undefined }); return r.json().catch(() => null); }"""
DROP = """([sel, name, type]) => { const dt = new DataTransfer(); dt.items.add(new File(['hello world, a short note'], name, { type }));
  document.querySelector(sel).dispatchEvent(new DragEvent('drop', { bubbles: true, cancelable: true, dataTransfer: dt })); }"""
FENCE = "`" * 3
bad, T0 = [], time.time()


def check(name, ok, got=""):
    print(("ok   " if ok else "FAIL ") + name + ("" if ok else f": {got}"), flush=True)
    if not ok:
        bad.append(name)


async def until(f, secs=8.0):
    """Waits until f() (a coroutine function) gives something true; returns the last answer."""
    end = time.time() + secs
    while True:
        got = await f()
        if got or time.time() > end:
            return got
        await asyncio.sleep(0.05)


async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox"])
        pg = await b.new_page(ignore_https_errors=True, viewport={"width": 1360, "height": 900})
        pg.set_default_timeout(8000)
        errors = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        js = pg.evaluate

        async def api(path, method="GET", body=None):
            return await js(API, [path, method, body])

        async def go(h):
            await js("(h) => { location.hash = h; }", h)

        made = {"stash": [], "chats": [], "projects": [], "tasks": []}

        async def make(kind, body):
            r = await api("/api/" + kind, "POST", body)
            made[kind].append(r["id"])
            return r["id"]

        async def show_chat(i):
            await go("#/chat/" + i)
            assert await until(lambda: js("(i) => !!chatCur && chatCur.id === i && !chatCur.busy", i), 20), "the chat did not load"

        await pg.goto(U + "/")
        await pg.fill("#pw", open(E + "pw.txt").read().strip())
        await pg.click("#login-form button[type=submit]")
        await pg.wait_for_selector("#chat-text")

        # ---- Markdown and preview cards: no page needed ----
        async def markdown():
            h = await js("(s) => md(s)", f"- x\n\n\t{FENCE}make\n\tall:\n\t\techo hi\n\t{FENCE}")
            check("a code block keeps its tabs", "all:\n\techo hi" in h, h)
            h = await js("(s) => md(s)", "See “https://example.com/a” and 请访问https://example.com/b，然后")
            check("an address ends at a curly quote and at Chinese punctuation", 'href="https://example.com/a"' in h and 'href="https://example.com/b"' in h, h)
            h = await js("(s) => md(s)", "[![build](https://e.com/b.svg)](https://e.com/ci) [[1]](https://e.com/a) **one\ntwo** **A** and **B**")
            safe = await js("(s) => md(s)", "[[a]](javascript:alert(1)) [![x](https://e.com/i)](javascript:alert(1)) [![<img src=x>](https://e.com/i)](https://e.com/\"onclick=x)")
            safe = 'href="javascript' not in safe.lower() and "<img" not in safe and '"onclick' not in safe
            check("badges, [[1]](address) and bold over a line break, and no javascript: address or raw HTML that way", safe and '>build</a>' in h and '>[1]</a>' in h and "<strong>one<br>two</strong>" in h and "<strong>A</strong> and" in h, h)
            ms = await js("""() => { const t = performance.now(), n = 20000; md('- a' + '\\n'.repeat(n) + '  b'); md('[x](' + ' '.repeat(n) + 'a'); md('a|b\\n|-' + ' '.repeat(n) + 'x'); md('http://a' + ')'.repeat(n)); return performance.now() - t; }""")
            check("long runs of blank lines, spaces and brackets are quick", ms < 400, f"{ms:.0f} ms")
            r = await js("(l) => l.map((s) => pvFind(s).map((x) => x.text))", [
                f"````markdown\n# Doc\n{'word ' * 100}\n{FENCE}sh\nls\n{FENCE}\nend\n````",
                "~~~html\n<!doctype html><p>x\n~~~",
                f"{FENCE}html\n<!doctype html><script>const s = \"{FENCE}\";</script>\n<p>end\n{FENCE}"])
            check("a card for four backticks and for ~~~", len(r[0]) == 1 and r[0][0].endswith("end\n") and len(r[1]) == 1, r[:2])
            check("a page with ``` in its script is whole on its card", len(r[2]) == 1 and r[2][0].endswith("<p>end\n"), r[2])

        # ---- Artifacts ----
        async def artifacts():
            a, c = await make("stash", {"name": "read-art-A"}), await make("stash", {"name": "read-art-B"})
            names = lambda i: js("async (i) => (await (await fetch('/api/stash/' + i)).json()).resources.map((r) => r.name)", i)
            await go("#/artifacts/" + a)
            await pg.wait_for_selector("#sh-drop")
            seen = []
            pg.on("request", lambda r: seen.append(1) if "/resources?name=dbl.txt" in r.url else None)
            await js(DROP, ["#sh-drop", "dbl.txt", "text/plain"])
            await until(lambda: names(a))
            await until(lambda: js("() => /^Added 1 file/.test(document.getElementById('toast').textContent)"))
            check("a file dropped on the box is uploaded once", len(seen) == 1 and await names(a) == ["dbl.txt"], (len(seen), await names(a)))

            # leaving for a chat while a file uploads
            chat = await make("chats", {"text": "read artifacts one", "node": "auto"})
            hold = asyncio.Event()

            async def slow(r):
                await hold.wait()
                await r.continue_()
            await pg.route("**/resources?name=*", slow)
            await pg.set_input_files("#sh-file", {"name": "slow.txt", "mimeType": "text/plain", "buffer": b"abc def"})
            await pg.wait_for_selector("text=Uploading 1 of 1")
            await show_chat(chat)
            await js("() => { document.getElementById('toast').textContent = ''; }")
            hold.set()
            await until(lambda: js("() => /^Added 1 file/.test(document.getElementById('toast').textContent)"))
            left = await until(lambda: js("() => !location.hash.startsWith('#/chat/')"), 1)
            check("an upload that ends does not take the person out of a chat", not left, pg.url)
            await pg.unroute("**/resources?name=*")

            # searches that overtake each other
            holds = {}

            async def find(r):
                q = r.request.post_data_json["q"]
                if q in holds:
                    await holds[q].wait()
                if q == "wrong":
                    return await r.fulfill(status=502, json={"error": "embedding failed"})
                await r.fulfill(json={"hits": [{"stash": a, "index": 0, "n": 1, "t": "HIT for " + q, "score": 0.5, "resource": "r-" + q}], "note": ""})
            await pg.route("**/search", find)
            hits = lambda: pg.inner_text("#sh-d-hits")

            async def ask(q):
                await pg.fill("#sh-q-in", q)
                await pg.press("#sh-q-in", "Enter")

            async def answered(q):
                async with pg.expect_response(lambda r: r.url.endswith("/search") and r.request.post_data_json["q"] == q):
                    holds[q].set()
                await js("() => new Promise((r) => setTimeout(r, 50))")
            await go("#/artifacts/" + a)
            await pg.wait_for_selector("#sh-q-in")
            holds["first"] = asyncio.Event()
            await ask("first")
            await js("() => shRender()")
            check("Searching… stays while the page is drawn again", "Searching" in await hits(), await hits())
            await ask("second")
            await pg.wait_for_selector("#sh-d-hits >> text=r-second")
            await answered("first")
            check("an older search does not replace a newer one", "r-second" in await hits(), await hits())
            await ask("wrong")
            await pg.wait_for_selector("#sh-d-hits .error-msg")
            await js("() => shRender()")
            check("the error of a search stays", "embedding failed" in await hits(), await hits())
            holds["other"] = asyncio.Event()
            await ask("other")
            await go("#/artifacts/" + c)
            await pg.wait_for_selector("#sh-root h1 >> text=read-art-B")
            await answered("other")
            check("a search does not show in another folder", "r-other" not in await hits(), await hits())
            await pg.unroute("**/search")

            # passage size: No puts it back
            await go("#/artifacts/" + a)
            await pg.wait_for_selector("#sh-root h1 >> text=read-art-A")
            await pg.click("#sh-adv summary")
            await pg.focus("#sh-size")
            await pg.select_option("#sh-size", "1200")
            await pg.click("#ask-no")
            back = await until(lambda: js("() => document.getElementById('sh-size').value === '800'"), 1)
            check("Cancel puts the passage size back", back, await pg.input_value("#sh-size"))

            # two folders ticked within one slow answer
            await js("(i) => fetch('/api/stash/' + i + '/resources?name=z.txt', { method: 'POST', body: 'hello there' })", c)
            await show_chat(chat)
            hold2 = asyncio.Event()

            async def slow2(r):
                await hold2.wait()
                await r.continue_()
            await pg.route("**/api/chats/*/stash", slow2)
            await js("() => shPickOpen()")
            for i in (a, c):
                await pg.click(f'[data-sh-pick="{i}"]')
            hold2.set()

            async def both():
                got = (await api("/api/chats/" + chat)).get("stashes") or []
                return a in got and c in got
            kept = await until(both, 3)
            await pg.unroute("**/api/chats/*/stash")
            # a refusal puts the box back
            await pg.route("**/api/chats/*/stash", lambda r: r.fulfill(status=500, json={"error": "not saved"}))
            await pg.click(f'[data-sh-pick="{a}"]')
            again = await until(lambda: js("(i) => document.querySelector(`[data-sh-pick=\"${i}\"]`).checked", a), 3)
            check("two folders ticked quickly are both kept, and a refused change puts the tick back", kept and again, (kept, again))
            await pg.unroute("**/api/chats/*/stash")
            await pg.keyboard.press("Escape")

        # ---- attachments ----
        async def attachments():
            chat = made["chats"][0]
            await show_chat(chat)
            sent = []

            async def msg(r):
                sent.append(r.request.post_data_json)
                await r.fulfill(status=500, json={"error": "stub"})
            await pg.route("**/api/chats/*/messages", msg)
            # the browser reads files only when told to
            await js("""() => { const p = FileReader.prototype, was = p.readAsDataURL; window._wait = []; window._read = () => { p.readAsDataURL = was; window._wait.splice(0).forEach((f) => f()); };
              p.readAsDataURL = function (f) { window._wait.push(() => was.call(this, f)); }; }""")
            await pg.fill("#chat-text", "what is in this file?")
            await pg.set_input_files("#chat-file", {"name": "big.txt", "mimeType": "text/plain", "buffer": b"some text"})
            await until(lambda: js("() => window._wait.length === 1"))
            await js("() => chatSend()")
            check("a message waits for a file that is still being read", not sent, sent)
            chip = await until(lambda: js("() => /big.txt/.test(document.getElementById('chat-imgs').textContent)"), 2)
            await js("() => window._read()")
            there = await until(lambda: js("() => chatImg.docs().length === 1 && !chatImg.busy()"), 3)
            check("the file shows while it is read, and is there afterwards", chip and there, (chip, there))
            await js("() => chatImg.clear()")
            await pg.unroute("**/api/chats/*/messages")

            hold = asyncio.Event()

            async def link(r):
                await hold.wait()
                await r.fulfill(json={"name": "page.txt", "size": 5, "data": "data:text/plain;base64,aGVsbG8=", "web": "https://a.example.local"})
            await pg.route("**/api/chats/doc-url", link)
            await js("() => { chatImg.addLink('https://a.example.local/page'); }")
            busy = await js("() => chatImg.busy()")
            await js("() => chatImg.clear()")
            async with pg.expect_response("**/api/chats/doc-url"):
                hold.set()
            await js("() => new Promise((r) => setTimeout(r, 50))")
            check("a link that arrives after the box was cleared is dropped", busy and await js("() => chatImg.docs().length") == 0, (busy, await js("() => chatImg.docs().length")))
            await pg.unroute("**/api/chats/doc-url")
            await js("() => { chatImg.clear(); document.getElementById('chat-text').value = ''; document.getElementById('toast').textContent = ''; }")

            await js(DROP, ["#chat-text", "setup.exe", "application/x-msdownload"])
            check("a dropped file that is not read is explained", await until(lambda: js("() => /setup.exe is not/.test(document.getElementById('toast').textContent)"), 1), "no message")
            px = await js("""async () => { const n = 1300, c = document.createElement('canvas'); c.width = c.height = n; const g = c.getContext('2d'), d = g.createImageData(n, n);
              for (let i = 0; i < d.data.length; i += 65536) crypto.getRandomValues(d.data.subarray(i, i + 65536));
              for (let i = 3; i < d.data.length; i += 4) d.data[i] = 255;
              for (let y = 0; y < 100; y++) for (let x = 0; x < 100; x++) d.data[(y * n + x) * 4 + 3] = 0;
              g.putImageData(d, 0, 0); const b = await new Promise((r) => c.toBlob(r, 'image/png')), got = await readImage(new File([b], 'logo.png', { type: 'image/png' }));
              const m = new Image(); await new Promise((r) => { m.onload = r; m.src = got.data; }); g.clearRect(0, 0, n, n); g.drawImage(m, 0, 0); return [b.size, got.name, ...g.getImageData(40, 40, 1, 1).data]; }""")
            check("a big transparent PNG gets a white background", px[0] > 4 * 1024 * 1024 and px[1] == "logo.jpg" and min(px[2:5]) > 240, px)

            # the same check in a task's reply
            task = await make("tasks", {"prompt": "read artifacts task"})
            await go(f"#/tasks/{task}/full")
            await until(lambda: js("(i) => curTask() === i && !!taskDetail && taskDetail.id === i", task))
            got = []

            async def tmsg(r):
                got.append(1)
                await r.fulfill(status=500, json={"error": "stub"})
            await pg.route("**/api/tasks/*/messages", tmsg)
            await js("""async () => { const p = FileReader.prototype, was = p.readAsDataURL; p.readAsDataURL = () => {};
              const dt = new DataTransfer(); dt.items.add(new File(['x'], 'p.png', { type: 'image/png' })); const i = document.getElementById('tm-file'); i.files = dt.files; i.dispatchEvent(new Event('change'));
              document.getElementById('tm-text').value = 'look at this'; await sendTaskMessage(); p.readAsDataURL = was; document.getElementById('tm-text').value = ''; tmImg.clear(); }""")
            check("a task reply waits for an image that is still being read", not got, got)
            await pg.unroute("**/api/tasks/*/messages")

        # ---- the preview panel ----
        async def preview():
            chat = made["chats"][0]
            shown = lambda: pg.locator("#pv-panel").is_visible()
            await show_chat(chat)
            await js("() => pvFile('a.html', '<html><body>x</body></html>')")
            await go(f"#/chat/{chat}/research")
            await until(lambda: js("() => paneRes !== null"))
            same = await shown()
            await go("#/nodes")
            gone = await until(lambda: js("() => document.getElementById('pv-panel').classList.contains('hidden')"), 1)
            check("the panel stays while the same chat is open and closes on another page", same and gone, (same, gone))
            await js("() => { pvClose(); pvClose(); }")
            one, two = await make("projects", {"name": "read-art-one"}), await make("projects", {"name": "read-art-two"})
            await go("#/projects/" + two)
            await until(lambda: js("(l) => page === 'project' && l.every((i) => projects.some((p) => p.id === i))", [one, two]))
            await js("() => { pvFile('a.html', '<html><body>x</body></html>'); pvSaveOpen(); }")
            await pg.select_option("#pv-save-proj", one)
            await js("() => { closeModal('modal-pv-save'); pvSaveOpen(); }")
            check("Save to project offers the open project again", await pg.input_value("#pv-save-proj") == two, "the last choice")
            await js("() => pvClose()")
            check("closing the panel closes its dialog", await pg.locator("#modal-pv-save").is_hidden(), "open")
            await js("() => closeModal('modal-pv-save')")

        # ---- the file viewer ----
        async def viewer():
            a = made["stash"][0]
            await js("(i) => fetch('/api/stash/' + i + '/resources?name=long.log', { method: 'POST', body: Array.from({ length: 900 }, (_, k) => 'line ' + k).join('\\n') })", a)
            await js("(i) => fetch('/api/stash/' + i + '/resources?name=long.csv', { method: 'POST', body: Array.from({ length: 900 }, (_, k) => 'a,b,' + k).join('\\n') })", a)
            await go("#/artifacts/" + a)
            for name, sel in (("long.log", ".fv-code"), ("long.csv", ".fv-table")):
                await pg.click(f'a[data-view][title="{name}"]')
                await pg.wait_for_selector("#fileview " + sel)
                await pg.keyboard.press("PageDown")
                top = await until(lambda: js("(s) => document.querySelector('#fileview ' + s).scrollTop", sel), 1.5)
                check(f"Page Down scrolls {name}", top > 0, top)
                for _ in range(12):  # Tab goes round and comes back to the text
                    await pg.keyboard.press("Tab")
                    if await js("(s) => document.activeElement.matches(s)", sel):
                        break
                check(f"Tab reaches {name}", await js("(s) => document.activeElement.matches(s)", sel), "never")
                await pg.keyboard.press("Escape")

        # ---- Nodes: logs, Check cluster, Test links ----
        async def nodes():
            await go("#/nodes")
            hold = asyncio.Event()

            async def logs(r):
                src = "llama" if "source=llama" in r.request.url else "node"
                if src == "node":
                    await hold.wait()
                await r.fulfill(json={"source": src, "text": "LOG OF " + src})
            await until(lambda: js("() => !!state && state.nodes.length > 0"))
            await pg.route("**/logs?*", logs)
            await js("() => { document.getElementById('logs-follow').checked = false; openLogs(state.nodes[0].id); }")
            await pg.select_option("#logs-src", "llama")
            await pg.wait_for_selector("#logs-out >> text=LOG OF llama")
            async with pg.expect_response(lambda r: "source=node" in r.url or "/logs" in r.url and "llama" not in r.url):
                hold.set()
            await js("() => new Promise((r) => setTimeout(r, 50))")
            check("the log on screen is of the chosen source", await pg.inner_text("#logs-out") == "LOG OF llama", await pg.inner_text("#logs-out"))
            await js("() => closeModal('modal-logs')")
            await pg.unroute("**/logs?*")

            n = {"check": 0, "links": 0}
            row = {"id": "a", "name": "n1", "online": True, "steps": {}}

            async def answer(r, kind, extra):
                n[kind] += 1
                if n[kind] == 2:
                    return await r.abort()
                await r.fulfill(json={"running": n[kind] == 1, **extra})
            await pg.route("**/api/cluster/check", lambda r: answer(r, "check", {"started": "2026-12-25T00:00:00Z", "rows": [row]}))
            await pg.route("**/api/links", lambda r: answer(r, "links", {"links": []}))
            await js("() => document.getElementById('btn-check').click()")
            alive = lambda i: js("(i) => !document.getElementById(i).disabled", i)
            await until(lambda: js("() => document.getElementById('check-again').disabled && document.getElementById('check-links-test').disabled"), 3)
            check("Check cluster asks again after a failed answer", await until(lambda: alive("check-again"), 6), "the button stays off")
            check("Test links asks again after a failed answer", await until(lambda: alive("check-links-test"), 6), "the button stays off")
            await js("() => closeModal('modal-check')")
            await pg.unroute("**/api/cluster/check")
            await pg.unroute("**/api/links")

        # ---- connectors in a chat ----
        async def connectors():
            chat = made["chats"][0]
            mine = [{"id": "cx", "name": "Notes", "tools": 3}, {"id": "cy", "name": "Files", "tools": 1}]
            up = {"ok": False}

            async def one(r):
                if r.request.method != "GET":
                    return await r.continue_()
                resp = await r.fetch()
                j = await resp.json()
                j["connectors"] = ["cx"]
                await r.fulfill(response=resp, json=j)
            await pg.route("**/api/chats/" + chat, one)
            await pg.route("**/api/me/connectors", lambda r: r.fulfill(json=mine) if up["ok"] else r.abort())
            await js("() => { cnMine = null; }")
            await go("#/chat")
            await until(lambda: js("() => !chatCur"))
            await pg.click("#chat-plus")  # the first request for the list fails
            await js("() => new Promise((r) => setTimeout(r, 100))")
            await pg.keyboard.press("Escape")
            up["ok"] = True
            await pg.click("#chat-plus")
            check("Connectors is in the ＋ menu after one failed request", await until(lambda: js("() => /Connectors/.test(document.getElementById('chat-plus-menu').textContent)"), 2), "missing")
            await pg.keyboard.press("Escape")
            await js("() => { cnMine = null; if (typeof cnMineBad !== 'undefined') cnMineBad = 0; }")
            await show_chat(chat)
            check("a chat's connectors show without opening ＋", await until(lambda: js("() => /Notes/.test(document.getElementById('chat-chips').textContent)"), 2), await pg.inner_text("#chat-chips"))
            hold, asked = asyncio.Event(), []

            async def save(r):
                asked.append(r.request.post_data_json["ids"])
                await hold.wait()
                await r.fulfill(json={"connectors": asked[-1]})
            await pg.route("**/api/chats/*/connectors", save)
            await js("() => { chatCur.connectors = []; if (!cnMine) return cnLoadMine(); }")
            await js("() => cnPickOpen()")
            for i in ("cx", "cy"):
                await pg.click(f'[data-cn-pick="{i}"]')
            hold.set()
            await until(lambda: js("() => chatCur.connectors.length === 2"), 2)
            check("two connectors ticked quickly are both kept", sorted(asked[-1]) == ["cx", "cy"], asked)
            await pg.keyboard.press("Escape")
            for u in ("**/api/chats/" + chat, "**/api/me/connectors", "**/api/chats/*/connectors"):
                await pg.unroute(u)
            await js("() => { cnMine = null; }")

        # ---- Settings ----
        async def settings():
            ha = [{"id": "h1", "name": "git", "kind": "gitea", "base_url": "https://git.example.local/api/v1", "header_name": "Authorization", "chat": True, "ask_reads": False, "tested": "2026-12-25T00:00:00Z"}]
            ss = [{"id": "s1", "name": "web", "host": "192.0.2.9", "port": 22, "user": "admin", "auth": "password", "trusted": True, "fingerprint": "x", "key_type": "ssh-ed25519", "chat": True, "tested": "2026-12-25T00:00:00Z"}]
            fail = {"on": True}
            adds, hold, stored = [], asyncio.Event(), []

            async def add(r):
                if r.request.method != "POST":
                    return await r.fulfill(json=[])
                adds.append(1)
                await hold.wait()
                await r.fulfill(json={"id": f"c{len(adds)}", "name": "n", "url": "https://a.example.local", "policies": {}, "tools": [], "oauth": {}})

            async def storage(r):
                if r.request.method == "POST":
                    stored.append(r.request.post_data_json)
                await r.fulfill(json={"free": 10**10, "total": 10**11, "parts": {}, "cleanup_days": 0 if stored else 30, "cleanup_builds": False, "reclaimable": 0})
            await pg.route("**/api/http-apis", lambda r: r.fulfill(json=ha))
            await pg.route("**/api/ssh-servers", lambda r: r.fulfill(json=ss))
            await pg.route("**/api/http-apis/h1", lambda r: r.fulfill(json=ha[0]))
            await pg.route("**/api/ssh-servers/s1", lambda r: r.fulfill(status=500, json={"error": "could not save"}) if fail["on"] else r.fulfill(json=ss[0]))
            await pg.route("**/api/connectors", add)
            await pg.route("**/api/storage", storage)
            await go("#/settings")
            await until(lambda: js("() => !!document.querySelector('[data-ha-row]') && !!document.querySelector('[data-ss-row]')"))
            await js("() => { document.querySelectorAll('[data-ha-row], [data-ss-row]').forEach((d) => { d.open = true; }); }")
            await js("() => { document.querySelector('[data-ha-tok]').value = 'typed-token'; }")
            async with pg.expect_response("**/api/http-apis/h1"):
                await js("() => document.querySelector('[data-ha-set=ask_reads]').click()")
            await js("() => new Promise((r) => setTimeout(r, 100))")
            r = await js("() => [document.querySelector('[data-ha-tok]').value, document.querySelector('[data-ha-row]').open]")
            check("a typed token stays when a box is ticked, in its open row", r == ["typed-token", True], r)
            await js("() => { document.querySelector('[data-ss-pw]').value = 'typed-pw'; }")
            async with pg.expect_response("**/api/ssh-servers"):  # read again after the refusal
                await js("() => document.querySelector('[data-ss-act=password]').click()")
            await js("() => new Promise((r) => setTimeout(r, 100))")
            kept = await js("() => document.querySelector('[data-ss-pw]').value")
            fail["on"] = False
            await js("() => document.querySelector('[data-ss-act=password]').click()")
            await until(lambda: js("() => /Password saved/.test(document.getElementById('toast').textContent)"))
            left = await js("() => document.querySelector('[data-ss-pw]').value")
            check("a password stays in its box when refused and leaves it when saved", kept == "typed-pw" and left == "", (kept, left))

            await js("""() => { document.getElementById('cn-name').value = 'n'; document.getElementById('cn-url').value = 'https://a.example.local'; document.getElementById('cn-add').click(); document.getElementById('cn-add').click(); }""")
            await until(lambda: asyncio.sleep(0, len(adds) > 0))
            hold.set()
            on = await until(lambda: js("() => !document.getElementById('cn-add').disabled && document.getElementById('cn-name').value === ''"), 3)
            check("a second press of Add does not add a connector twice", len(adds) == 1 and on, (len(adds), on))

            await js("() => loadStorage()")
            await js("() => { document.getElementById('st-days').value = ''; }")
            r = await js("async () => [await saveStorage(false), document.getElementById('st-on').checked, document.getElementById('toast').textContent]")
            check("clean-up without a number of days is not saved", not stored and r[0] is not True and r[1] and "days" in r[2], (stored, r))
            for u in ("http-apis", "ssh-servers", "http-apis/h1", "ssh-servers/s1", "connectors", "storage"):
                await pg.unroute("**/api/" + u)
            await js("() => { cnAdmin = []; haList = []; ssList = []; cnRender(); haRender(); ssRender(); Guard.settingsReset(); loadStorage(); }")

        try:
            for part in (markdown, artifacts, attachments, preview, viewer, nodes, connectors, settings):
                try:
                    await part()
                except Exception as e:
                    check(part.__name__, False, "stopped: " + str(e)[:300])
                    await pg.unroute_all(behavior="ignoreErrors")
        finally:
            await pg.unroute_all(behavior="ignoreErrors")
            for t in made["tasks"]:
                await api(f"/api/tasks/{t}/cancel", "POST")
            for kind in ("tasks", "chats", "projects", "stash"):
                for i in made[kind]:
                    await api(f"/api/{kind}/{i}", "DELETE")
        check("no script errors", not errors, errors)
        await b.close()
    print(f"{time.time() - T0:.0f} s")
    if bad:
        print("read_artifacts: FAILED:", "; ".join(bad))
        sys.exit(1)
    print("read_artifacts: ok")

asyncio.run(main())
