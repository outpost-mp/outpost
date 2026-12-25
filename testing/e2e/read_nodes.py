# Checks for the bugs found by reading the Nodes, Models, New image and New 3D model pages (docs/roadmap/web-read-nodes.md):
# choices that a redraw dropped, slow answers that landed in another node's or model's dialog, and lists that said
# something untrue. Every answer that matters is made up here (page.route), so nothing on the rig is changed.
# Run after `sh testing/e2e/run.sh up`.
import asyncio, datetime, json, os, sys
from playwright.async_api import async_playwright
from pwlaunch import BROWSER, launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
bad, errs = [], []

def ts(ago=0):
    return (datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(seconds=ago)).strftime("%Y-%m-%dT%H:%M:%SZ")

def check(name, ok, got=""):
    print(("ok   " if ok else "FAIL ") + name + ("" if ok else f"   got {got!r}"))
    if not ok: bad.append(name)

class Rig:
    """What the made-up controller answers; the checks change it."""
    def __init__(self):
        self.n, self.cpu, self.edit, self.posts, self.hold, self.replies = 12, 10, None, [], {}, {}
    def gate(self, key):  # answers whose address ends in key wait until the event is set
        self.hold[key] = asyncio.Event(); return self.hold[key]

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None)
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900})
        pg = await ctx.new_page()
        pg.set_default_timeout(5000)
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#side-tasks")
        real = await pg.evaluate("api('/api/state')")
        rig = Rig()

        async def j(route, o, status=200):
            try: await route.fulfill(status=status, json=o)
            except Exception: pass  # the page was reloaded or closed meanwhile
        def cluster():
            st = json.loads(json.dumps(real)); one = st["nodes"][0]; out = []
            for i in range(rig.n):
                x = json.loads(json.dumps(one)); x.update(id=f"nd_t{i}", name=f"t-{i:02d}", online=True, local=False); x.pop("health", None)
                x.setdefault("heartbeat", {})["cpu_pct"] = rig.cpu + i % 5
                x["hello"]["features"] = list(set((x["hello"].get("features") or []) + ["node.pause"]))
                out.append(x)
            st["nodes"] = out; st["ops"] = {}
            st["tool_recs"] = [{"tool": "go", "label": "Go", "why": "w", "size": "70 MB", "nodes": [{"id": f"nd_t{i}", "name": f"t-{i:02d}"} for i in range(3)]}]
            if rig.edit: rig.edit(st)
            return st
        async def nodes(route):
            u, m = route.request.url[len(U):].split("?")[0], route.request.method
            if m != "GET": rig.posts.append((u, route.request.post_data))
            for k, ev in list(rig.hold.items()):
                if u.endswith(k): await ev.wait()
            for k, (code, o) in rig.replies.items():
                if u.endswith(k) and not (k.endswith("/tune") and m != "GET"): return await j(route, o, code)
            await j(route, {"options": [], "build_ok": True, "target_tps": 8} if u.endswith("/load-options") else {"run": None} if u.endswith("/tune") else {"events": []} if u.endswith("/events") else {"ok": True})
        await ctx.route("**/api/state", lambda r: j(r, cluster()))
        await ctx.route("**/api/state/events*", lambda r: r.abort())
        await ctx.route("**/api/nodes/**", nodes)

        ev = pg.evaluate
        async def draw():
            rig.cpu += 3; await ev("refresh()")
        async def until(js, ms=4000):  # not wait_for_function: the page's content policy refuses its eval
            for _ in range(ms // 40):
                try:
                    if await ev(js): return True
                except Exception: pass  # the page is being loaded again
                await asyncio.sleep(.04)
            return False
        async def posted(end, count=1):
            for _ in range(100):
                if len([u for u, _ in rig.posts if u.endswith(end)]) >= count: return True
                await asyncio.sleep(.03)
            return False
        async def part(f):  # one check that cannot go on must not hide the others
            try: await f()
            except Exception as e: check(f.__name__, False, str(e).split("\n")[0][:200])
            rig.edit = None; rig.replies.clear()
            for x in rig.hold.values(): x.set()
            rig.hold.clear()
            await ev("() => document.querySelectorAll('.overlay:not(.hidden)').forEach((o) => closeModal(o.id))")

        # ---- Nodes ----
        async def tool_banner():
            await pg.select_option("[data-rec-node=go]", "nd_t2"); await draw()
            got = await pg.input_value("[data-rec-node=go]"); await pg.click("[data-act=rec-install]"); await posted("/toolchain")
            check("NODES-1 the tool banner keeps the node picked", got == "nd_t2" and rig.posts[-1][0] == "/api/nodes/nd_t2/toolchain", (got, rig.posts[-1:]))
        async def attach():
            go = rig.gate("nd_t0/attach")
            await ev("openAttach('nd_t0')"); await pg.fill("#attach-url", "http://192.0.2.9:8000"); await pg.click("#attach-go"); await posted("/attach")
            await ev("closeModal('modal-attach'); openAttach('nd_t1')")
            free = await pg.is_enabled("#attach-go") and await pg.inner_text("#attach-go") == "Attach"
            await pg.fill("#attach-key", "typed"); go.set()
            await until("[...document.querySelectorAll('.toast, #toast, #toasts')].some((t) => /Attached/.test(t.textContent))"); await draw()
            check("NODES-2 a late answer leaves another node's Attach dialog alone", free and await pg.is_visible("#modal-attach") and await pg.input_value("#attach-key") == "typed", free)
            rig.hold.clear(); go = rig.gate("nd_t1/attach"); rig.replies["nd_t1/attach"] = (502, {"error": "wrong address"})
            await pg.click("#attach-go"); await posted("nd_t1/attach")
            await ev("closeModal('modal-attach'); openAttach('nd_t2')"); go.set()
            await until("document.body.innerText.includes('wrong address')")
            check("NODES-2 an error of another node is not shown in the dialog", await pg.is_hidden("#attach-err"), "shown")
        async def jobs():
            def f(st): st["jobs"] = [{"id": f"j{k}", "node_id": f"nd_t{k % 4}", "node_name": "x", "command": "c", "status": "succeeded", "created": ts()} for k in range(50)]
            rig.edit = f; await draw(); t = await ev("nodeJobs(nodeById('nd_t9'))")
            check("NODES-3 the list says what it covers", "No recent jobs on this node" in t, t[-120:])
            t = await ev("() => { const w = me; me = {...me, role: 'user'}; try { return nodeJobs(nodeById('nd_t1')); } finally { me = w; } }")
            check("NODES-3 a plain user gets no empty job list", "Recent jobs" not in t, t[:80])
        async def load_gone():
            def f(st): st["nodes"][3].update(load_prefs={"name": "deleted-model", "ctx": 65536, "extra_args": ["--foo", "1"]}, load_profiles=[{"name": "Old", "load": {"name": "deleted-model", "ctx": 65536, "extra_args": ["--foo", "1"]}}])
            rig.edit = f; await draw()
            got = await ev("() => { models.models = [{ name: 'other-model', label: 'Other', status: 'ready', bytes_total: 2e9, ctx: 8192, storage: 'direct' }]; openLoad('nd_t3'); return [$('load-model').value, $('load-ctx').value, $('load-extra').value]; }")
            check("NODES-4 no settings of a removed model on another one", got == ["other-model", "8192", ""], got)
            got = await ev("() => { $('load-prof').value = 'Old'; $('load-prof').onchange(); return [$('load-extra').value, $('load-err').classList.contains('hidden') ? '' : $('load-err').textContent]; }")
            check("NODES-4 a saved setting says its model is gone", got[0] == "" and "deleted-model" in got[1], got)
        async def tune():
            rig.replies["nd_t5/tune"] = (200, {"run": {"model": "m", "state": "running", "started": ts()}})
            rig.replies["nd_t6/tune"] = (200, {"run": {"model": "m", "state": "failed", "error": "old news", "started": ts(9000), "ended": ts(8000)}})
            await ev("openLoad('nd_t5')")
            check("NODES-5 a running tune shows with its Stop", await until("!$('load-tune-panel').classList.contains('hidden') && !!$('tune-stop') && !!tuneTimer"))
            await ev("openLoad('nd_t6')"); await ev("tunePoll()")
            check("NODES-5 an old result does not come back", await pg.is_hidden("#load-tune-panel") and not await ev("!!tuneTimer"), await pg.inner_text("#load-tune-panel"))
        async def red():
            def f(st):
                st["nodes"][1].update(health="red", health_note="dropped 15 times"); st["nodes"][1]["heartbeat"].update(loaded_model="m", inference_ready=True, inference_busy=0)
                st["nodes"][2]["heartbeat"].update(loaded_model="m", inference_ready=False, llama_error="crashed")
            rig.edit = f; await draw()
            got = await ev("['nd_t1', 'nd_t2'].map((i) => nodeStatus(nodeById(i), nodeFacts(nodeById(i)))[0])")
            check("NODES-6 an unreliable node that works is not Failed", got == ["Ready", "Failed"], got)
        async def best():
            await ev("openBest('nd_t1')"); await pg.wait_for_selector("#best-list .note"); await pg.click("#best-all")
            check("NODES-7 See all models opens Load", await until("!$('modal-load').classList.contains('hidden')", 1500))
        async def pause():
            def f(st): st["nodes"][1]["running_jobs"] = 2
            rig.edit = f; await draw(); await ev("openNodeSettings('nd_t1', 'pause')")
            s = "#nset-body select[data-pause]"
            await pg.select_option(s, "now"); await pg.click("#ask-no"); await draw()
            check("NODES-8 the pause list goes back after Cancel", await pg.input_value(s) == "", await pg.input_value(s))
        async def ticks():
            await ev("() => { nkPicked.clear(); nkPicked.add('nd_t4'); window._run = nkRun('X', [nodeById('nd_t4')], () => new Promise((r) => { window._go = r; })); }")
            await pg.click("#nodes [data-nk=one][data-id=nd_t6]"); await ev("_go(); _run")
            got = await ev("[...nkPicked]"); await ev("nkPicked.clear(); nkResult = ''; renderNodes()")
            check("NODES-10 ticks made during a run stay", got == ["nd_t6"], got)
        async def words():
            got = await ev("(() => { poolLinks = [{from: 'a', to: 'b', mbps: 90, rtt_ms: 5, at: '2026-12-01T00:00:00Z'}, {from: 'b', to: 'a', mbps: 9000, rtt_ms: .2, at: '2026-12-02T00:00:00Z'}]; return poolLink('b', 'a').mbps; })()")
            check("NODES-11 the newest link test counts", got == 9000, got)
            got = await ev("""() => { const real = state.ops; try { return ['engine', 'engine.attach', 'model.adopt', 'model.verify', 'runtime.sd'].filter((op) => {
              state.ops = { nd_t1: { op, state: 'failed', error: 'why', updated: new Date(srvNow()).toISOString() } }; return opView(nodeById('nd_t1')).includes(op + ' failed'); }); } finally { state.ops = real; } }""")
            check("NODES-13 operations have words", got == [], got)
        async def draft():
            def f(st): st["nodes"][1]["load_prefs"] = {"name": "big", "draft": "d1", "ctx": 8192}
            rig.edit = f; await draw()
            await ev("() => { const m = (name, b) => ({ name, status: 'ready', bytes_total: b, ctx: 8192, storage: 'direct' }); models.models = [m('big', 9e9), m('d1', 1e9), m('d2', 2e9)]; openLoad('nd_t1'); }")
            got = [await pg.input_value("#load-draft")]
            for v in ["d2", ""]:
                await ev("(v) => { $('load-draft').value = v; $('load-draft').dispatchEvent(new Event('change')); onLoadModelChange(8192); }", v); got.append(await pg.input_value("#load-draft"))
            check("NODES-12 None stays chosen as draft model", got == ["d1", "d2", ""], got)
        async def stale_update():
            def f(st):
                for n in st["nodes"]: n.pop("update_to", None); n.pop("update", None)
                st["nodes"][1].update(update_to="9.9.9", update={"version": "9.9.9", "state": "downloading", "updated": ts(43200)})
                st["nodes"][2].update(update_to="9.9.9", update={"version": "9.9.9", "state": "downloading", "updated": ts(5)})
            rig.edit = f; await draw(); await ev("updPanel = true; updIndiv = true; ['offline', ...updGroups(state.nodes).map((g) => g[0])].forEach((k) => { updOpen.add(k); updAll.add(k); }); renderUpdates()")
            got = [await ev("updateCounts().nodes"), await ev("[...document.querySelectorAll('#upd-table [data-act=node-update]')].map((x) => x.dataset.id)")]
            await ev("updPanel = null; updIndiv = false; renderUpdates()")
            check("MODELS-6 an update cut off long ago can be started again", got == [1, ["nd_t1"]], got)
        async def last_node():
            rig.n = 1; await draw(); await ev("nodeDrawer = 'nd_t0'; nkPicked.add('nd_t0'); renderNodes()"); rig.n = 0; await draw()
            got = [await pg.is_visible("#node-drawer"), await pg.is_visible("#node-bulk")]; rig.n = 12; await ev("nodeDrawer = null; nkPicked.clear()"); await draw()
            check("NODES-9 the details close with the last node", got == [False, False], got)

        await pg.goto(U + "/#/nodes"); await pg.reload()  # the state stream opened at sign-in still brings the real nodes
        await pg.wait_for_selector("#nodes .nv-row[data-id=nd_t11]")
        for f in [tool_banner, attach, jobs, load_gone, tune, red, best, pause, ticks, words, draft, stale_update, last_node]: await part(f)

        # ---- Models ----
        lib = await ev("api('/api/models')"); base = await ev("api('/api/placement')")
        M = lambda name, **k: dict({"name": name, "status": "ready", "bytes_total": 1000, "bytes_done": 1000, "storage": "direct", "ctx": 8192}, **k)
        lib["models"] = [M("chat-a"), M("see-b", vision=True), M("embed-c", embedding=True), M("hear-d", speech=True), M("late-e", status="downloading", bytes_done=1)]
        lib["fits"] = {n: [{"node_id": "nd_t1", "name": "t-01", "fit": "vram", "online": True, "can_load": True, "need_bytes": 1}] for n in ["chat-a", "see-b"]}
        await ctx.route("**/api/models", lambda r: j(r, lib))
        cur = json.loads(json.dumps(base)); saves, refuse = [], []
        for r in cur["roles"]: r.update(keep="always", model="", fallbacks=[])
        async def place(route):
            if route.request.method == "POST":
                d = json.loads(route.request.post_data); saves.append(d); await asyncio.sleep(.4)
                if refuse: return await j(route, {"error": refuse.pop()}, 400)
                for n in d.get("roles", []):
                    next(o for o in cur["roles"] if o["role"] == n["role"]).update(n)
            await j(route, json.loads(json.dumps(cur)))
        await ctx.route("**/api/placement", place)
        role = lambda r: next(o for o in cur["roles"] if o["role"] == r)
        opts = lambda r: pg.eval_on_selector_all(f"[data-place-model={r}] option", "(e) => e.map((x) => x.value)")

        async def ready_models():
            await pg.goto(U + "/#/models"); await ev("refresh()"); await ev("loadPlacement(true)"); await pg.wait_for_selector("[data-place-keep=coding]")
            await pg.select_option("[data-place-keep=coding]", "demand"); await pg.select_option("[data-place-keep=general]", "demand")
            for _ in range(60):
                if len(saves) == 2 and role("general")["keep"] == "demand": break
                await asyncio.sleep(.05)
            check("MODELS-2 two quick changes are both kept", [role("coding")["keep"], role("general")["keep"]] == ["demand", "demand"], saves)
            saves.clear(); refuse.append("not this one"); await until("!placementBusy")
            await pg.select_option("[data-place-keep=coding]", "always"); await pg.select_option("[data-place-keep=vision]", "demand")
            ok = await until("document.querySelector('[data-place-keep=coding]').value === 'demand' && document.querySelector('[data-place-keep=vision]').value === 'demand'")
            for _ in range(60):
                if role("vision")["keep"] == "demand": break
                await asyncio.sleep(.05)
            await until("typeof placeWait === 'undefined' || !placeWait.length")
            check("MODELS-2 a refused change goes back, the next one is kept", ok and role("vision")["keep"] == "demand" and role("coding")["keep"] == "demand", saves)
            got = [await opts("coding"), await opts("vision")]
            check("MODELS-4 a role offers only models it can use", got == [["", "chat-a", "see-b"], ["", "see-b"]], got)
            role("coding")["model"] = "late-e"; await ev("loadPlacement(true)"); await until("placement.roles.some((r) => r.model === 'late-e')")
            check("MODELS-5 a model still downloading shows as the choice", await pg.input_value("[data-place-model=coding]") == "late-e", await pg.input_value("[data-place-model=coding]"))
        async def pick_dialog():
            go = rig.gate("nd_t1/load"); rig.replies["nd_t1/load"] = (507, {"error": "disk full on t-01"}); n = len(rig.posts)
            await ev("openPick('chat-a', false)"); await ev("() => { const x = document.querySelector('[data-pick-node]'); x.click(); x.click(); }"); await posted("nd_t1/load")
            await ev("closeModal('modal-pick'); openPick('see-b', false)"); go.set(); await until("document.body.innerText.includes('disk full on t-01')")
            sent = [u for u, _ in rig.posts[n:] if u.endswith("/load")]
            check("MODELS-12 a double click loads once", len(sent) == 1, sent)
            check("MODELS-12 an error stays out of another model's dialog", await pg.is_visible("#modal-pick") and await pg.is_hidden("#pick-err"), await pg.inner_text("#pick-err"))
        async def catalog():
            got = await ev("""() => { catFilter = 'all'; catAll = false; renderModels(); const d = document.querySelector('#catalog .split-more'); d.open = true; const id = d.querySelector('[data-id]').dataset.id;
              const other = models.catalog.find((c) => c.id !== id && document.querySelector(`#catalog [data-id="${c.id}"]`)).id, was = models.models, h = $('catalog').innerHTML;
              models.models = was.concat([{ name: other, status: 'downloading', bytes_done: 1, bytes_total: 100, storage: 'controller' }]); renderModels();
              const now = document.querySelector(`#catalog .split-more [data-id="${id}"]`).closest('details').open; const drawn = $('catalog').innerHTML !== h; models.models = was; renderModels(); return [drawn, now]; }""")
            check("MODELS-13 the menu stays open while another model downloads", got == [True, True], got)
            got = await ev("() => { document.body.classList.add('is-user'); try { return ['[data-act=cat-all]', '#try-open'].map((s) => getComputedStyle(document.querySelector(s)).pointerEvents); } finally { document.body.classList.remove('is-user'); } }")
            check("MODELS-18 plain users can press both buttons", got == ["auto", "auto"], got)
        async def sampler():
            sent = []
            async def h(route): sent.append(route.request.post_data); await j(route, {"ok": True})
            await ctx.route("**/api/models/*/sampling", h)
            await ev("$('smp-model').dataset.name = 'chat-a'; $('smp-err').classList.add('hidden'); openModal('modal-sampling')")
            await pg.focus("#smp-temperature"); await pg.keyboard.type("0.7-"); odd = await ev("$('smp-temperature').validity.badInput"); await pg.click("#smp-save")
            await until("!$('smp-err').classList.contains('hidden') || $('modal-sampling').classList.contains('hidden')")
            if odd:  # Safari never lets the second sign into the box: there the number was saved at once
                check("MODELS-14 text that is no number is not saved as empty", sent == [] and await pg.is_visible("#smp-err"), sent); await pg.fill("#smp-temperature", "0.7"); await pg.click("#smp-save")
            await until("$('modal-sampling').classList.contains('hidden')")
            check("MODELS-14 a number still saves", sent[-1:] == ['{"temperature":0.7}'], sent)
        async def try_out():
            mode = {"m": "ok"}; seen = []
            item = {"title": "T", "prompt": "q", "original": {"text": "a"}, "candidate": {"status": "working"}}
            async def h(route):
                if route.request.method == "DELETE": return await j(route, {"ok": True})
                m = mode["m"]; seen.append(m)
                if m == "err": return await j(route, {"error": "The controller is busy"}, 500)
                if m == "slow": await asyncio.sleep(.6)
                await j(route, {"id": "t1", "node": "vm", "model": "m", "items": [item], "done": False}); seen.append(m + " answered")
            await ctx.route("**/api/tryouts", lambda r: j(r, {"id": "t1"})); await ctx.route("**/api/tryouts/*", h)
            def f(st): st["nodes"][1]["heartbeat"].update(loaded_model="m", inference_ready=True)
            rig.edit = f; await draw(); await ev("tryOpen()"); mode["m"] = "err"; await pg.click("#try-run"); await pg.wait_for_selector("#try-err:not(.hidden)")
            mode["m"] = "ok"; await ev("tryPoll()"); await pg.wait_for_selector("#try-items .try-item")
            check("MODELS-8 the error goes once the try-out answers again", await pg.is_hidden("#try-err"), "still shown")
            mode["m"] = "slow"; await ev("void tryPoll()")
            while "slow" not in seen: await asyncio.sleep(.02)
            await pg.click("#try-stop")
            while "slow answered" not in seen: await asyncio.sleep(.02)
            await asyncio.sleep(.2)
            got = [await pg.is_enabled("#try-run"), await pg.is_hidden("#try-stop"), await pg.locator("#try-items .try-item").count()]
            check("MODELS-7 Stop leaves Start usable", got == [True, True, 0], got)
        async def clean_up():
            say = [(500, {"error": "no answer from here"}), (200, {"places": [], "others": 1, "since": "2026-01-01T00:00:00Z"})]
            await ctx.route("**/api/model-cleanup*", lambda r: j(r, *reversed(say.pop(0))))
            await ev("openCleanAll()"); first = await pg.is_visible("#clean-all-err"); await pg.select_option("#clean-all-days", "7"); await until("/Nothing has gone/.test($('clean-all-list').textContent)")
            check("MODELS-8 the clean up error goes with the next age", first and await pg.is_hidden("#clean-all-err"), first)
        for f in [ready_models, pick_dialog, catalog, sampler, try_out, clean_up]: await part(f)

        # ---- New image ----
        def gen(i, q="", **k): return dict({"id": i, "kind": "image", "model": "im-a", "label": "M", "prompt": "result for " + q, "width": 512, "height": 512, "steps": 20, "cfg": 5, "count": 2, "created": ts(2), "status": "done", "items": []}, **k)
        gens, slow = [gen("v1", kind="video", frames=33, fps=16, items=[{"index": 0, "status": "done", "seed": 1}]), gen("p1", "a")], {}
        node = lambda name, online: {"id": name, "name": name, "online": online, "can_run": False, "fit": "vram", "has_model": False}
        im = lambda i, *ns: {"id": i, "kind": "image", "label": i, "about": "", "license": "x", "accepted": True, "bytes": 1, "steps": 4, "cfg": 1, "nodes": list(ns)}
        async def images(route):
            u = route.request.url; q = u.split("q=")[1] if "q=" in u else ""
            if q in slow: await slow[q].wait()
            await j(route, {"generations": [gen("g" + q, q)] if q else gens})
        await ctx.route("**/api/images?*", images)
        await ctx.route("**/api/images/models", lambda r: j(r, {"models": [im("im-a", node("off-node", False)), im("im-b", node("on-node", True))]}))
        await ctx.route("**/api/images/*/files/*", lambda r: r.fulfill(status=404))
        async def video():
            await pg.wait_for_selector("#img-results video"); t = await ev("() => { document.querySelector('#img-results video')._mine = 1; return document.querySelector('#img-results .sub').textContent; }")
            await until(f"ago('{gens[0]['created']}') !== {json.dumps(t)}.match(/\\d+\\w ago/)?.[0]"); await ev("imgPoll()")
            got = await ev("[!!document.querySelector('#img-results video')._mine, document.querySelector('#img-results .sub').textContent]")
            check("MODELS-1 the video stays in place while its age counts on", got[0] and "ago" in got[1] and got[1] != t, got)
        async def reuse():
            await pg.click("#img-opt-toggle"); await pg.fill("#img-steps", "77"); await pg.fill("#img-cfg", "9"); await pg.click("[data-act=reuse][data-id=p1]")
            got = [await pg.input_value(s) for s in ["#img-steps", "#img-cfg", "#img-count"]]
            check("MODELS-15 Use prompt brings the settings back", got == ["20", "5", "2"], got)
            await pg.select_option("#img-model", "im-b"); await pg.select_option("#img-size", "768x768"); await pg.click("#img-k-image")
            got = [await pg.input_value("#img-model"), await pg.input_value("#img-size")]
            check("MODELS-16 pressing Image again resets nothing", got == ["im-b", "768x768"], got)
            t = [x for x in await pg.eval_on_selector_all("#img-models .gen-model", "(e) => e.map((x) => x.textContent)") if "im-a" in x][0]
            check("MODELS-21 a node that is off is not named as fitting", "fits no online node" in t, t[-200:])
        async def search():
            slow["a"] = asyncio.Event()
            async with pg.expect_request("**/api/images?*q=a"): await pg.fill("#img-search", "a")
            await pg.fill("#img-search", "ab"); await pg.wait_for_selector("#img-results .gen-prompt >> text=result for ab")
            async with pg.expect_response("**/api/images?*q=a"): slow["a"].set()
            await asyncio.sleep(.2); got = await pg.inner_text("#img-results .gen-prompt >> nth=0"); await ev("imgQuery = $('img-search').value = ''")
            check("MODELS-17 an older search does not replace the newer one", got == "result for ab", got)
        if BROWSER == "webkit": gens.pop(0)  # Playwright's WebKit has no video support on Linux and crashes on the tag
        await pg.goto(U + "/#/image")
        for f in [reuse, search] if BROWSER == "webkit" else [video, reuse, search]: await part(f)

        # ---- New 3D model ----
        cad = lambda i: {"id": i, "title": "Part " + i, "prompt": i, "status": "done", "created": ts(60), "updated": ts(60), "max_rounds": 4, "round": 1, "version": 1, "tris": 0}
        lst, asks, late = [cad("A"), cad("B")], [], {}
        async def cads(route):
            path = route.request.url.split("/api/cad")[1]
            if route.request.method == "POST":
                if path: asks.append(path); return await j(route, {"model": cad("B"), "code": ""}, 202)
                lst.insert(0, cad("N")); return await j(route, {"model": cad("N"), "code": ""}, 201)
            body = {"models": list(lst), "model_nodes": [], "render_nodes": ["x"], "note": ""} if path == "" else {"model": cad(path[1:]), "code": "cube();"}
            if path in late: await late.pop(path).wait()
            await j(route, body)
        for g in ["", "/*", "/*/*"]: await ctx.route("**/api/cad" + g, cads)
        async def three_d():
            title = "document.querySelector('#cad-r-title')?.textContent"
            await pg.goto(U + "/#/cad"); await until(title + " === 'Part A'"); await pg.click("[data-cad=pick][data-id=B]"); await until(title + " === 'Part B'")
            gate = late["/A"] = asyncio.Event()
            async with pg.expect_request("**/api/cad/A"): await pg.click("[data-cad=pick][data-id=A]")
            await ev("cadSel = 'B'; cadPoll()"); await until(title + " === 'Part B'"); await pg.fill("#cad-ask-text", "make it taller")
            async with pg.expect_response("**/api/cad/A"): gate.set()
            await asyncio.sleep(.2); got = [await ev(title), await pg.input_value("#cad-ask-text")]
            check("MODELS-9 a late answer does not replace the model picked", got == ["Part B", "make it taller"], got)
            await ev("cadPoll()"); await until("!!document.querySelector('#cad-ask-text')")
            await pg.fill("#cad-ask-text", "にほん"); await ev("$('cad-ask-text').dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', isComposing: true, bubbles: true, cancelable: true }))"); await asyncio.sleep(.2)
            check("MODELS-11 Enter while choosing a word sends nothing", asks == [], asks)
            gate = late[""] = asyncio.Event()
            async with pg.expect_request("**/api/cad"): await ev("void cadPoll()")
            await pg.fill("#cad-prompt", "new thing"); await pg.click("#cad-go"); await until(title + " === 'Part N'"); gate.set(); await asyncio.sleep(.4)
            check("MODELS-10 the design just started stays shown", await ev(title) == "Part N", await ev(title))
        async def theme():
            ok = await ev("""() => { const c = document.createElement('canvas'); c.id = 'tc'; c.style.width = '200px'; document.body.append(c); window.tv = Viewer3D(c); if (!tv) return false;
              tv.load(new TextEncoder().encode('solid x\\nvertex 0 0 0\\nvertex 10 0 0\\nvertex 0 10 0\\nendsolid').buffer);
              window.px = () => { const d = document.createElement('canvas'); d.width = c.width; d.height = c.height; const x = d.getContext('2d'); x.drawImage(c, 0, 0); return [...x.getImageData(0, 0, d.width, d.height).data].reduce((a, b, i) => (a * 31 + b * (i % 251)) % 1e9, 0); }; return true; }""")
            if not ok: return print("skip MODELS-19: this browser has no WebGL")
            await ev("new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))"); light = await ev("px()"); await pg.emulate_media(color_scheme="dark")
            check("MODELS-19 the 3D view follows the system's dark mode", await until(f"px() !== {light}", 1500)); await ev("tv.dispose(); $('tc').remove()"); await pg.emulate_media(color_scheme="light")
        for f in [three_d, theme]: await part(f)

        # ---- a picture attached in Chat while the controller restarts (last: it ends in a reload) ----
        async def comes_back():
            await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#chat-text"); await ev("() => { window._same = 1; $('chat-imgs').append(document.createElement('i')); }")
            def f(st): st["version"] = "9.9.9"
            rig.edit = f; ok = False
            try: await ev("waitControllerBack('9.9.9', 'update')"); await asyncio.sleep(1); ok = await ev("window._same === 1 && !ctlUpdating")
            except Exception: pass  # the page went away under the call
            check("MODELS-20 an attached picture outlives the controller's restart", ok, "the page was loaded again")
            await ev("() => { $('chat-imgs').textContent = ''; for (const i of ['img-prompt', 'cad-prompt', 'chat-text']) $(i).value = ''; void refresh(); }")
            check("MODELS-20 the page loads again once nothing is unsent", await until("window._same !== 1"))
        await part(comes_back)
        await b.close()
    if errs: print("page errors:", errs)
    if bad or errs: print(f"read_nodes: {len(bad)} failed"); sys.exit(1)
    print("read_nodes: ok")

asyncio.run(main())
