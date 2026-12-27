# Nodes page, a node's details, All settings and the Load, Pick best, Hours and Clean up dialogs: what the second full read of the
# code found. Each check says what the person saw. The nodes are made up in the browser from the rig's one, and nothing that
# changes it is let through.
import asyncio, json, os, sys
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from manynodes import many
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
JS = "application/json"
GB = 1 << 30
look = {"n": 4, "dress": None}  # how many nodes the page is told of, and what is different about them
posts = []                      # what the page sent to change something

async def until(pg, expr, ms=10000):
    for _ in range(ms // 100):
        if await pg.evaluate(expr):
            return
        await pg.wait_for_timeout(100)
    raise AssertionError("timed out: " + expr)

async def state(route):
    r = await route.fetch(); s = json.loads(await r.body())
    if "nodes" in s:
        s = many(s, look["n"])
        for i, x in enumerate(s["nodes"]):
            x["name"], x["online"], x["update_to"] = f"node-{i}", True, ""
        if look["dress"]: look["dress"](s)
    await route.fulfill(response=r, body=json.dumps(s))

async def show(pg, n=4, dress=None, at="#/nodes"):
    look.update(n=n, dress=dress); posts.clear()
    await pg.evaluate("(h) => { nodeView = 'list'; nodeDrawer = null; nodeQuery = ''; nodeChip = 'all'; nkPicked.clear(); nkResult = ''; location.hash = h; }", at)
    await pg.evaluate("() => refresh()"); await until(pg, f"page === 'nodes' && state.nodes.length === {n}")
    await pg.wait_for_timeout(150)

nid = "(i) => state.nodes[i].id"
shut = "(id) => $(id).classList.contains('hidden')"

async def changes(route):
    # Every change is answered here; the rig's node never hears of it.
    if route.request.method == "GET": await route.fallback(); return
    posts.append((route.request.method, route.request.url.split("/api/")[1], route.request.post_data_json if route.request.post_data else None))
    await route.fulfill(status=200, content_type=JS, body='{"ok":true}')

class Held:
    # Holds the answer to a change until go() is called.
    def __init__(self, status=200, body=None): self.ev, self.hits, self.status, self.body = asyncio.Event(), 0, status, body or {"ok": True}
    async def __call__(self, r):
        if r.request.method == "GET": await r.fallback(); return
        self.hits += 1; await self.ev.wait()
        await r.fulfill(status=self.status, content_type=JS, body=json.dumps(self.body))
    async def hit(self, pg):
        for _ in range(100):
            if self.hits: return
            await pg.wait_for_timeout(50)
        raise AssertionError("nothing was sent")

async def late_answers(pg):
    # Load pressed for one node, the dialog closed and opened for another: the first answer closed it, or put its error there.
    await show(pg); a, b = await pg.evaluate(nid, 0), await pg.evaluate(nid, 1); bad = []
    for what, open_, go, modal, err, path in (
            ("load", "openLoad", "#load-go", "modal-load", "load-err", "load"),
            ("hours", "openHours", "#hours-go", "modal-hours", "hours-err", "settings"),
            ("clean up", "openClean", "#clean-go", "modal-clean", "clean-err", "models/cleanup")):
        for status, body in ((200, None), (409, {"error": "the first node is busy"})):
            h = Held(status, body); pat = f"**/api/nodes/{a}/{path}"; await pg.route(pat, h)
            await pg.evaluate(f"(id) => {open_}(id)", a)
            if what == "clean up": await pg.evaluate("() => { $('clean-partial').checked = true; updateClean(); }")
            await pg.click(go); await h.hit(pg); await pg.keyboard.press("Escape")
            await pg.evaluate(f"(id) => {open_}(id)", b); h.ev.set(); await pg.wait_for_timeout(400)
            if await pg.evaluate(shut, modal): bad.append(f"{what}: the other node's dialog was closed")
            elif not await pg.evaluate(shut, err): bad.append(f"{what}: the other node's dialog says {await pg.inner_text('#' + err)!r}")
            elif status != 200 and "busy" not in await pg.inner_text("#toast"): bad.append(f"{what}: the error was not told")
            await pg.unroute(pat); await pg.evaluate("(m) => closeModal(m)", modal)
    assert not bad, bad

def tuned(s):
    m = (s["nodes"][0].get("heartbeat") or {}).get("loaded_model") or s["nodes"][0]["load_prefs"]["name"]
    s["nodes"][0]["load_profiles"] = [{"name": "Tuned", "load": {"name": m, "ctx": 4096, "gpu_layers": "", "threads": 0, "parallel": 8}}]
    s["pooling_enabled"] = True

async def tuned_calls(pg):
    # Tuning found that 8 calls at once is best: with its saved settings the dialog showed nothing there and loaded for 1.
    await show(pg, dress=tuned); await pg.evaluate("() => openLoad(state.nodes[0].id)")
    await pg.select_option("#load-prof", "Tuned"); shown = await pg.input_value("#load-slots")
    await pg.click("#load-go"); await until(pg, "$('modal-load').classList.contains('hidden')")
    sent = [p[2]["parallel"] for p in posts if p[1].endswith("/load")]
    assert shown == "4" and sent == [4], f"calls at once: shown {shown!r}, sent {sent}"

async def pool_kept(pg):
    # Helpers ticked, then saved settings chosen: the ticks were gone, and the model was loaded on this node alone.
    await show(pg, dress=tuned); await pg.evaluate("() => openLoad(state.nodes[0].id)")
    await pg.click("#load-pool-wrap > summary"); await pg.check("#load-pool .pool-cb >> nth=0"); await pg.select_option("#load-prof", "Tuned")
    n = await pg.locator("#load-pool .pool-cb:checked").count(); await pg.evaluate("() => closeModal('modal-load')")
    assert n == 1, f"{n} helpers ticked"
    await pg.evaluate("() => openLoad(state.nodes[0].id)"); n = await pg.locator("#load-pool .pool-cb:checked").count()
    await pg.evaluate("() => closeModal('modal-load')"); assert n == 0, "a tick of last time is still there"

async def pool_links(pg):
    # The links had been measured, but ticking a helper said "not tested" and asked to test them.
    await show(pg, dress=tuned); a, b = await pg.evaluate(nid, 0), await pg.evaluate(nid, 1)
    async def links(r): await r.fulfill(status=200, content_type=JS, body=json.dumps({"running": False, "links": [{"from": a, "to": b, "mbps": 940, "rtt_ms": 0.4, "at": "2026-12-26T00:00:00Z"}]}))
    await pg.route("**/api/links", links); await pg.evaluate("() => openLoad(state.nodes[0].id)")
    await pg.click("#load-pool-wrap > summary"); await pg.check(f"#load-pool .pool-cb[value='{b}']"); await pg.wait_for_timeout(500)
    t = await pg.inner_text("#load-pool-preview"); await pg.evaluate("() => closeModal('modal-load')"); await pg.unroute("**/api/links")
    assert "not tested" not in t and "copy about" in t, t

async def unread_number(pg):
    # A context size the browser cannot read as a number (32e): the model was loaded with another size and nothing was said.
    await show(pg); await pg.evaluate("() => openLoad(state.nodes[0].id)")
    await pg.click("#load-ctx"); await pg.keyboard.press("ControlOrMeta+a"); await pg.keyboard.type("32e")
    assert await pg.evaluate("$('load-ctx').validity.badInput")
    await pg.click("#load-go"); await pg.wait_for_timeout(300)
    sent = [p for p in posts if p[1].endswith("/load")]; said = "" if await pg.evaluate(shut, "load-err") else await pg.inner_text("#load-err")
    await pg.evaluate("() => closeModal('modal-load')"); assert not sent and "Context size" in said, f"sent {sent}, said {said!r}"

async def target_box(pg):
    # The target speed box emptied to type another number: 8 was saved for the node at once.
    await show(pg); await pg.evaluate("() => openLoad(state.nodes[0].id)")
    await pg.fill("#load-tps-n", ""); await pg.wait_for_timeout(600)
    sent = [p[2] for p in posts]; await pg.fill("#load-tps-n", "20"); await pg.wait_for_timeout(600)
    assert not sent, f"saved while the box was empty: {sent}"
    assert [p[2] for p in posts] == [{"target_tps": 20}], posts
    # Two targets in a row, and the answer for the first came last: the line under the slider was about the first.
    async def opts(r):
        t = r.request.url.split("target_tps=")[-1]
        if t == "4": await asyncio.sleep(1)
        await r.fulfill(status=200, content_type=JS, body=json.dumps({"build_ok": True, "options": [{"rank": 1, "name": "m", "label": "Model for " + t, "est_tok_s": 50}]}))
    await pg.route("**/load-options*", opts)
    await pg.fill("#load-tps-n", "4"); await pg.wait_for_timeout(400); await pg.fill("#load-tps-n", "16"); await pg.wait_for_timeout(1500)
    t = await pg.inner_text("#load-tps-hint"); await pg.unroute("**/load-options*"); await pg.evaluate("() => closeModal('modal-load')")
    assert "Model for 16" in t, t

async def best_error(pg):
    # Pick best could not ask the controller: the error stood under "Checking what fits…", which never ended.
    await show(pg)
    async def no(r): await r.fulfill(status=500, content_type=JS, body='{"error":"no luck"}')
    await pg.route("**/load-options*", no); await pg.evaluate("() => { openBest(state.nodes[0].id); }"); await until(pg, "!$('best-err').classList.contains('hidden')")
    t = await pg.inner_text("#best-list"); await pg.unroute("**/load-options*"); await pg.evaluate("() => closeModal('modal-best')")
    assert "Checking" not in t, t

async def charts_error(pg):
    # The charts of 24 hours could not be read: the page said they start after a minute of heartbeats, for two minutes.
    await show(pg); down = True; asked = 0
    async def hist(r):
        nonlocal asked
        if "24h" not in r.request.url: await r.fallback(); return
        asked += 1
        if down: await r.fulfill(status=500, content_type=JS, body='{"error":"no luck"}')
        else: await r.fulfill(status=200, content_type=JS, body=json.dumps({"step": 300, "nodes": {await pg.evaluate(nid, 0): [{"t": 1798000000 + k * 300, "cpu": 5, "ram": 5, "gpu": -1, "vram": -1, "temp": -1, "tps": -1, "ft": -1, "pp": -1} for k in range(9)]}}))
    await pg.route("**/api/node-history*", hist)
    await pg.evaluate("() => { histOpen = true; openNodeDrawer(state.nodes[0].id); }"); await pg.click("#node-drawer [data-hist-range='24h']"); await pg.wait_for_timeout(600)
    t = await pg.inner_text("#node-drawer .hist-box"); down = False; again = asked
    try: await until(pg, "document.querySelectorAll('#node-drawer .hist-row').length > 0", 25000)
    except AssertionError: again = -1
    await pg.click("#node-drawer [data-hist-range='1h']"); await pg.unroute("**/api/node-history*"); await pg.evaluate("() => { histOpen = false; closeNodeDrawer(); }")
    assert "no luck" in t.lower() and "after a minute" not in t, t
    assert again > 0, "it was not asked for again"

async def tune_gone(pg):
    # The controller restarted while it tuned: the dialog said "Tuning…" for ever, with a Stop that did nothing.
    await show(pg); run = {"model": "m", "state": "running", "started": "2026-12-26T00:00:00Z"}
    async def tune(r): await r.fulfill(status=200, content_type=JS, body=json.dumps({"run": run}))
    await pg.route("**/tune", tune); await pg.evaluate("() => openLoad(state.nodes[0].id)"); await until(pg, "!!$('tune-stop')")
    run = None; await pg.wait_for_timeout(4000)
    t = await pg.inner_text("#load-tune-panel") if not await pg.evaluate(shut, "load-tune-panel") else ""
    on = await pg.evaluate("!!tuneTimer"); await pg.unroute("**/tune"); await pg.evaluate("() => { tuneStop(); $('load-tune-panel').classList.add('hidden'); closeModal('modal-load'); }")
    assert "did not finish" in t and not on, f"{t!r}, still asking: {on}"

def served(s):
    x = s["nodes"][1]; x["heartbeat"].update(engine="Strata", engine_managed=False, loaded_model="their-model", inference_ready=True)
    x["hello"]["attach"] = {"url": "http://127.0.0.1:9000", "label": "Strata"}

async def attached(pg):
    # A node with a model server of its own: its row offered Pick best and Change…, and Unload took it along. The controller refuses all three.
    await show(pg, dress=served)
    row = f".nv-row[data-id='{await pg.evaluate(nid, 1)}']"; t = await pg.inner_text(f"#nodes {row} .nv-acts")
    await pg.evaluate("() => { state.nodes.slice(0, 2).forEach((n) => nkPicked.add(n.id)); renderNodes(); }")
    n = await pg.evaluate("nkPlan(nkPickedNodes()).unload.map((n) => n.name)"); await pg.evaluate("() => { nkPicked.clear(); renderNodes(); }")
    assert "Change" not in t and "Pick best" not in t, f"buttons in its row: {t!r}"
    assert n == ["node-0"], f"Unload model goes to {n}"

async def bulk_number(pg):
    # Storage limit "1 TB" for several nodes: a limit of 1 GB was set.
    await show(pg)
    for key, typed, want in (("usage", "1 TB", None), ("usage", "1,5", {"storage_limit_gb": 1.5}), ("speed", "12 or so", None), ("usage", "", None)):
        posts.clear(); await pg.evaluate("() => { nkPicked.add(state.nodes[0].id); nkResult = ''; renderNodes(); }"); await pg.click("#node-bulk [data-nk=set]")
        await pg.select_option("#nkset-key", key); await pg.fill("#nkset-val", typed); await pg.click("#nkset-go"); await pg.wait_for_timeout(300)
        sent = [p[2] for p in posts]; await pg.evaluate("() => { closeModal('modal-nkset'); nkPicked.clear(); nkResult = ''; renderNodes(); }")
        assert sent == ([want] if want else []), f"{key} {typed!r}: sent {sent}"
    # The same for one node's target speed: "8,5" was taken for 8, the default.
    posts.clear(); await pg.evaluate("() => { nsetSetTps(state.nodes[0].id); }"); await pg.fill("#ask-input", "8,5"); await pg.click("#ask-yes"); await pg.wait_for_timeout(300)
    assert [p[2] for p in posts] == [{"target_tps": 8.5}], posts

def fetching(s):
    s["nodes"][0].pop("health", None)   # scripts before this one can leave the rig's node marked shaky, and that is said first
    s["ops"] = {s["nodes"][0]["id"]: {"op": "model.fetch", "target": "big", "state": "downloading", "bytes_done": GB, "bytes_total": 4 * GB, "updated": "2099-01-01T00:00:00Z"}}

async def row_words(pg):
    # A node that downloads a model: its line in the list ended in "Pause", the word on a button that is not there.
    await show(pg, dress=fetching); t = (await pg.inner_text("#nodes .nv-row .nv-wrap >> nth=0")).strip()
    assert t.startswith("Downloading from Hugging Face") and "Pause" not in t, t

async def search_esc(pg):
    # Esc in the search box above the list empties it. It also closed the details that were open.
    await show(pg, 12); await pg.evaluate("() => openNodeDrawer(state.nodes[0].id)")
    await pg.click("#nf-q"); await pg.keyboard.type("node"); await pg.keyboard.press("Escape"); await pg.wait_for_timeout(100)
    got = await pg.evaluate("[$('nf-q').value, nodeDrawer === state.nodes[0].id]")
    assert got == ["", True], got
    await pg.keyboard.press("Escape"); assert await pg.evaluate("nodeDrawer === null"), "a second Esc does not close them"

async def step_keys(pg):
    # Next node pressed twice from the keyboard: the second Enter closed the details, and in All settings it did nothing.
    await show(pg); await pg.evaluate("() => openNodeDrawer(nodeOrder[0])")
    await pg.focus("#node-drawer [aria-label='Next node']"); await pg.keyboard.press("Enter"); await pg.wait_for_timeout(150); await pg.keyboard.press("Enter"); await pg.wait_for_timeout(150)
    at = await pg.evaluate("nodeOrder.indexOf(nodeDrawer)")
    await pg.evaluate("() => openNodeSettings(nodeOrder[0])"); await until(pg, "!$('modal-nset').classList.contains('hidden')")
    await pg.focus("#nset-head [aria-label='Next node']"); await pg.keyboard.press("Enter"); await pg.wait_for_timeout(150); await pg.keyboard.press("Enter"); await pg.wait_for_timeout(150)
    win = await pg.evaluate("nodeOrder.indexOf(nset.id)"); await pg.evaluate("() => { closeModal('modal-nset'); nodeDrawer = null; renderNodes(); }")
    assert [at, win] == [2, 2], f"after two presses: node {at} in the details, {win} in the window"

def full(s):
    a, b = s["nodes"][0], s["nodes"][1]
    for x in (a, b): x["heartbeat"]["storage"] = {"total": 9 * GB, "models": 8 * GB, "packages": 0, "runtimes": GB, "other": 0, "disk_free": 0, "disk_total": 100 * GB}
    a["hello"]["models_free_bytes"] = 0; b["hello"]["models_free_bytes"] = 300 * GB
    a["addr"] = "[fd00::12]:40312"; b["addr"] = "192.0.2.7:40312"

async def full_disk(pg):
    # Low disk was told at 9 GB free, but not when nothing was left.
    await show(pg, dress=full); t = await pg.evaluate("state.nodes.slice(0, 2).map((n) => nodeFacts(n).issues.some((i) => i.short === 'Low disk'))")
    assert t == [True, False], f"Low disk for a full disk and one with room: {t}"

async def address(pg):
    # A node that connected over IPv6 was shown with the address "[fd00".
    await show(pg, dress=full); t = await pg.evaluate("() => { const row = document.querySelectorAll('#nodes .nv-row')[0].closest('#nodes').textContent, n = state.nodes[0]; return [row, nodeCard(n, true), nsetRows(n).find((r) => r.key === 'machine').val].map((x) => /fd00::12/.test(x)).concat(/192\\.0\\.2\\.7(?!:)/.test(row)); }")
    assert t == [True, True, True, True], t

async def user_more(pg):
    # A plain user on a cluster of more than a hundred nodes: Show more was greyed out, so the rest could not be seen.
    await show(pg, 130); await pg.evaluate("() => document.body.classList.add('is-user')")
    css = await pg.evaluate("getComputedStyle(document.querySelector('#nodes [data-act=node-more]')).pointerEvents"); await pg.evaluate("() => document.body.classList.remove('is-user')")
    assert css != "none", "Show more cannot be pressed"

STEPS = [late_answers, tuned_calls, pool_kept, pool_links, unread_number, target_box, best_error, charts_error, tune_gone, attached, bulk_number, row_words, search_esc, step_keys, full_disk, address, user_more]

async def main():
    only = os.environ.get("ONLY", "").split(",") if os.environ.get("ONLY") else None
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox"])
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1360, "height": 900})
        pg = await ctx.new_page(); errs, bad = [], []; pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text"); await until(pg, "!!state && !!models && !!me.id")
        await ctx.route("**/api/state", state); await ctx.route("**/api/state/events*", lambda r: r.abort())
        for pat in ("**/api/nodes/**", "**/api/links/**"): await ctx.route(pat, changes)
        await pg.reload(); await until(pg, "!!state && !!models && !!me.id && !stateES", 30000)
        for step in STEPS:
            if only and step.__name__ not in only: continue
            try: await step(pg)
            except Exception as e: bad.append(step.__name__); print("FAIL", step.__name__ + ":", str(e)[:500].replace("\n", " "))
            await pg.unroute_all(behavior="ignoreErrors")
            await pg.evaluate("() => { document.querySelectorAll('.overlay:not(.hidden)').forEach((o) => o.id === 'modal-ask' ? askFinish(false) : closeModal(o.id)); }")
        await b.close()
        assert not errs and not bad, (bad, errs)
        print("again_nodes ok")
asyncio.run(main())
