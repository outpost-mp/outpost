# Models, Usage, Updates and setup wizard: answers that come late, and typed text that was lost.
# Slow, failed and rare answers are made in the browser (page.route), so the rig needs no model and no newer release.
# With names after it, only those steps run: again_models.py hf_late join_code
import asyncio, json, os, re, sys
from datetime import datetime, timedelta, timezone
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

async def go(pg, page):
    await pg.goto(U + "/#/" + page); await until(pg, f"page === '{page}' && !!state && !!models")

async def answer(route, body, wait=0, status=200):
    if wait:
        await asyncio.sleep(wait)
    try:
        await route.fulfill(status=status, content_type="application/json", body=json.dumps(body))
    except Exception:
        pass  # the page went on without it

def path_is(p):
    return lambda url: re.sub(r"[?#].*", "", url) == U + p

# ---------- Usage ----------
async def usage_typed(pg):
    # A cap typed but not saved yet was replaced by the saved one at the next poll, or by saving the price beside it.
    async def patch(route):
        r = await route.fetch(); d = await r.json()
        d["energy"] = {"kwh": 4.2, "price_per_kwh": 0, "cost": 0, "nodes": [], "days": []}; d["cap_usd"] = d["cap_usd"] or 5
        await route.fulfill(response=r, body=json.dumps(d))
    await pg.route(path_is("/api/spending"), patch)
    await pg.route(path_is("/api/spending/power-price"), lambda r: answer(r, {}))
    await go(pg, "spending"); await pg.wait_for_selector("#sp-energy:not(.hidden)"); await until(pg, "$('sp-cap').value !== ''")
    await pg.fill("#sp-cap", "42"); await pg.focus("#sp-kwh")
    await pg.evaluate("loadSpending()")
    assert await pg.input_value("#sp-cap") == "42", "the typed cap became " + await pg.input_value("#sp-cap")
    await pg.fill("#sp-kwh", "0.3"); await pg.focus("#sp-cap"); await pg.evaluate("loadSpending()")
    assert await pg.input_value("#sp-kwh") == "0.3", "the typed price is gone"
    await pg.click("#sp-kwh-save"); await until(pg, "$('sp-kwh-msg').textContent.startsWith('Saved')")
    assert await pg.input_value("#sp-cap") == "42", "saving the price took the typed cap"

async def usage_late(pg):
    # A poll asked before the cap was saved and answered after it put the old cap back on the page and in the box.
    await go(pg, "spending"); was = await pg.evaluate("api('/api/spending').then((d) => d.cap_usd)")
    await pg.evaluate("post('/api/spending/cap', { cap_usd: 11 })")
    try:
        await pg.evaluate("loadSpending()"); await until(pg, "$('sp-cap').value === '11'")
        async def slow(route):
            r = await route.fetch(); await asyncio.sleep(1.5); await route.fulfill(response=r)
        await pg.route(path_is("/api/spending"), slow, times=1)
        await pg.evaluate("() => { window.lateLoad = loadSpending(); }"); await pg.wait_for_timeout(400)
        await pg.fill("#sp-cap", "17"); await pg.click("#sp-cap-save"); await until(pg, "$('sp-cap-msg').textContent.startsWith('Saved')")
        await pg.evaluate("window.lateLoad")
        assert await pg.input_value("#sp-cap") == "17" and "$17" in await pg.inner_text("#sp-tiles"), \
            f"saved 17, the page shows {await pg.input_value('#sp-cap')}: {await pg.inner_text('#sp-tiles')}"
    finally:
        await pg.evaluate("(v) => post('/api/spending/cap', { cap_usd: v })", was)

async def usage_user(pg):
    # A plain user was told that the nodes had answered nothing this month, whatever they had answered.
    await pg.route(path_is("/api/spending"), lambda r: user_view(r))
    async def user_view(route):
        r = await route.fetch(); d = await r.json()
        d.update(cap_hidden=True, energy=None, cap_usd=0, local={"calls": 0, "in": 0, "out": 0, "cached": 0, "avg_tps": 0, "days": []}, tokens=[])
        await route.fulfill(response=r, body=json.dumps(d))
    await go(pg, "spending"); await until(pg, "spendData && spendData.cap_hidden && $('sp-tiles').textContent !== ''")
    assert "No answers from your nodes" not in await pg.inner_text("#sp-tiles"), await pg.inner_text("#sp-tiles")

# ---------- Models: add a model ----------
async def hf_late(pg):
    # List files for one repo, then for another: the slow first answer took the place of the second one's files.
    async def files(route):
        a = "one" in route.request.url
        await answer(route, {"repo": "a/one" if a else "b/two", "mmproj": [], "groups": [{"name": "one-Q4" if a else "two-Q4", "files": ["x.gguf"], "bytes": 5, "fits": []}]}, 1.2 if a else 0)
    await pg.route(path_is("/api/hf/files"), files)
    await go(pg, "models"); await pg.click("#madd-t-hf")
    await pg.fill("#hf-repo", "a/one"); await pg.click("#hf-list"); await pg.fill("#hf-repo", "b/two"); await pg.click("#hf-list")
    await pg.wait_for_timeout(1700)
    assert "two-Q4" in await pg.inner_text("#hf-files") and await pg.evaluate("hfRepo") == "b/two", "asked for b/two, shown: " + await pg.inner_text("#hf-files")

def probe(name):
    return {"file": name + ".gguf", "host": "example.com", "name": name, "bytes": 5, "disk_free": 9, "parts": [name + ".gguf"], "fits": []}

async def url_late(pg):
    # The same for Check on a web address.
    async def check(route):
        a = "one" in route.request.post_data
        await answer(route, probe("one" if a else "two"), 1.2 if a else 0)
    await pg.route(path_is("/api/models/url-check"), check)
    await go(pg, "models"); await pg.click("#madd-t-url")
    await pg.fill("#url-link", "https://example.com/one.gguf"); await pg.click("#url-check")
    await pg.fill("#url-link", "https://example.com/two.gguf"); await pg.click("#url-check")
    await pg.wait_for_timeout(1700)
    assert "two.gguf" in await pg.inner_text("#url-result"), "asked for two.gguf, shown: " + await pg.inner_text("#url-result")

async def url_add(pg):
    # Download to controller: pressed twice it was sent twice, and the next link, typed while it was being added, was wiped.
    sent = []
    await pg.route(path_is("/api/models/url-check"), lambda r: answer(r, probe("one")))
    async def add(route):
        if route.request.method != "POST":
            await route.continue_(); return
        sent.append(1); await answer(route, {}, 1)
    await pg.route(path_is("/api/models"), add)
    await go(pg, "models"); await pg.click("#madd-t-url")
    await pg.fill("#url-link", "https://example.com/one.gguf"); await pg.click("#url-check"); await pg.wait_for_selector("#url-go")
    await pg.evaluate("() => { $('url-go').click(); $('url-go').click(); }")
    await pg.fill("#url-link", "https://example.com/next.gguf"); await pg.wait_for_timeout(1500)
    link = await pg.input_value("#url-link")
    assert len(sent) == 1 and link == "https://example.com/next.gguf", f"sent {len(sent)} times, the next link is now {link!r}"

async def upload_next(pg):
    # The next file, chosen while one uploads, was gone when that upload ended.
    await pg.route(path_is("/api/models/upload"), lambda r: answer(r, {"name": "one", "files": ["one.gguf"], "have": [0], "chunk": 1000}))
    await pg.route(re.compile(r"/api/models/one/upload/"), lambda r: answer(r, {"have": 4}, 1))
    await go(pg, "models"); await pg.click("#madd-t-up")
    f = lambda n: {"name": n, "mimeType": "application/octet-stream", "buffer": b"GGUF"}
    await pg.set_input_files("#up-files", f("one.gguf")); await pg.click("#up-start"); await pg.wait_for_timeout(300)
    await pg.set_input_files("#up-files", f("two.gguf")); await pg.fill("#up-name", "second")
    await until(pg, "$('up-status').textContent.startsWith('Uploaded')")
    got = await pg.evaluate("[[...$('up-files').files].map((x) => x.name).join(), $('up-name').value]")
    assert got == ["two.gguf", "second"], got
    await pg.route(re.compile(r"/api/models/one/upload/"), lambda r: answer(r, {"have": 4}))
    await pg.set_input_files("#up-files", f("one.gguf")); await pg.click("#up-start")  # nothing else chosen: the boxes empty as before
    await until(pg, "$('up-start').disabled === false && !$('up-files').files.length && $('up-name').value === ''")

# ---------- Models: dialogs ----------
def model(name, **kw):
    return dict({"name": name, "label": name, "repo": "x/" + name, "files": [name + ".gguf"], "bytes_total": 5, "bytes_done": 5, "status": "ready", "storage": "direct"}, **kw)

async def two_models(pg):
    async def patch(route):
        if route.request.method != "GET":
            await route.continue_(); return
        r = await route.fetch(headers={k: v for k, v in route.request.headers.items() if k != "if-none-match"}); d = await r.json()
        d["models"] = [model("again-one"), model("again-two")]
        await answer(route, d)
    await pg.route(path_is("/api/models"), patch)
    await go(pg, "models"); await until(pg, "!!document.querySelector('[data-act=model-sampling][data-name=again-two]')")

async def test_case_collision_rejection(pg):
    # Two files that differ only in capitalization must be refused, and the model must not enter the library.
    await go(pg, "models"); await pg.click("#madd-t-up")
    f = lambda n: {"name": n, "mimeType": "application/octet-stream", "buffer": b"GGUF"}
    await pg.set_input_files("#up-files", [f("Model.gguf"), f("model.gguf")])
    await pg.click("#up-start")
    await until(pg, "$('up-status').textContent.includes('case-colliding') || $('up-status').textContent.includes('case-insensitive')")
    assert "case-colliding" in await pg.text_content("#up-status") or "case-insensitive" in await pg.text_content("#up-status"), await pg.text_content("#up-status")
    assert not await pg.evaluate("() => fetch('/api/models').then(r => r.json()).then(d => d.models.some(m => m.files.some(f => f.name.toLowerCase() === 'model.gguf')))"), "model was added to the library"
    await pg.unroute_all()

async def sampling_other(pg):
    # Save for one model, then open another's settings: the first answer closed the second dialog with what was typed in it.
    await two_models(pg)
    await pg.route(path_is("/api/models/again-one/sampling"), lambda r: answer(r, {}, 1))
    menu = lambda n: pg.evaluate("(n) => document.querySelector(`[data-act=model-sampling][data-name=${n}]`).click()", n)
    await menu("again-one"); await pg.fill("#smp-temperature", "0.9"); await pg.click("#smp-save"); await pg.click("#modal-sampling [data-close]")
    await menu("again-two"); await pg.fill("#smp-temperature", "0.3"); await pg.wait_for_timeout(1500)
    assert await pg.evaluate("!$('modal-sampling').classList.contains('hidden') && $('smp-temperature').value === '0.3'"), "the other model's dialog was closed"
    await pg.click("#modal-sampling [data-close]")

async def tier_kept(pg):
    # A strength picked in the list jumped back to the old one when the list was drawn before the next model list came.
    await two_models(pg)
    await pg.route(path_is("/api/models/again-one/tier"), lambda r: answer(r, {}))
    await pg.click("#models-list tr:has([data-tier=again-one]) details.menu > summary"); await pg.select_option("[data-tier=again-one]", "small"); await until(pg, "$('toast').textContent === 'Tier saved'")
    await pg.evaluate("() => { models.last_used = { 'again-two': new Date().toISOString() }; renderModels(); }")
    assert await pg.input_value("[data-tier=again-one]") == "small", "back to: " + await pg.input_value("[data-tier=again-one]")

async def clean_closed(pg):
    # Clean up: copies that could not be deleted were told only in the dialog, which was closed by then.
    await pg.route(path_is("/api/model-cleanup"), lambda r: answer(r, {"since": "2026-01-01T00:00:00Z", "places": [{"id": "", "name": "Controller", "bytes": 5, "items": [{"name": "m", "bytes": 5}]}]})
                   if r.request.method == "GET" else answer(r, {"skipped": ["m on Controller: in use"]}, 1))
    await go(pg, "models"); await pg.click("#clean-all-open"); await until(pg, "!$('clean-all-go').disabled")
    await pg.click("#clean-all-go"); await pg.click("#modal-clean-all [data-close]"); await pg.wait_for_timeout(1600)
    assert "in use" in await pg.inner_text("#toast"), "nobody was told: " + repr(await pg.text_content("#toast"))

# ---------- Updates ----------
async def cancel_seen(pg):
    # The controller's clock 30 s behind: an update cancelled right away was taken for an old one, and the page said
    # "Controller restarting…" for a minute and a half, then that it had not come back.
    iso = lambda s: (datetime.now(timezone.utc) + timedelta(seconds=s)).isoformat()
    hold = {"state": "waiting", "text": "Waiting for 1 transfer", "waiting": ["a download"], "started": iso(-30), "version": "99.0.0"}
    async def st(route):
        r = await route.fetch(); d = await r.json(); d["restart_hold"] = hold; await answer(route, d)
    await go(pg, "nodes")
    await pg.evaluate("() => { statePolling(false); clearInterval(stateTimer); }")  # the test's answers are the only ones
    await pg.route(path_is("/api/state"), st)
    await pg.route(path_is("/api/controller/update"), lambda r: answer(r, {"waiting": ["a download"]}))
    await pg.evaluate("() => { state.controller_update_to = '99.0.0'; updateController(); }")
    await pg.click("#ask-yes, #modal-ask button.primary, #modal-ask button.danger"); await pg.wait_for_timeout(1500)
    hold.update(state="cancelled", ended=iso(-28)); await pg.wait_for_timeout(2000)
    assert not await pg.evaluate("ctlUpdating") and "restarting" not in (await pg.text_content("#toast")).lower(), "still updating: " + await pg.text_content("#toast")

async def waits_said(pg):
    # Update everything, the controller waits for a transfer: its row said "installing and restarting" all the while.
    now = datetime.now(timezone.utc).isoformat()
    async def st(route):
        r = await route.fetch(); d = await r.json()
        d["restart_hold"] = {"state": "waiting", "text": "Waiting for 1 transfer", "waiting": ["a download"], "started": now, "version": "99.0.0"}
        d["update_everything"] = {"state": "controller", "text": "Waiting for 1 transfer", "started": now}; d["controller_update_to"] = "99.0.0"
        await answer(route, d)
    await go(pg, "nodes")
    await pg.evaluate("() => { statePolling(false); clearInterval(stateTimer); updPanel = true; }")
    await pg.route(path_is("/api/state"), st)
    await pg.evaluate("refresh()"); await pg.wait_for_timeout(1500); await pg.evaluate("renderUpdates()")
    assert "restarting" not in await pg.inner_text("#upd-table"), await pg.inner_text("#upd-table")

async def upload_failed(pg):
    # Of several builds dropped at once, one that was refused was named for two seconds and then replaced by "uploaded".
    n = []
    async def rel(route):
        n.append(1)
        if len(n) == 1: await answer(route, {"error": "not an Outpost program"}, status=400)
        else: await answer(route, {"platform": "linux-arm64", "version": "9.9.9"})
    await pg.route(path_is("/api/releases"), rel)
    await go(pg, "nodes")
    f = lambda n: {"name": n, "mimeType": "application/octet-stream", "buffer": b"x"}
    await pg.set_input_files("#drop-input", [f("bad.bin"), f("good.bin")])
    await pg.wait_for_timeout(4500)
    assert len(n) == 2 and "bad.bin" in await pg.text_content("#toast"), "at the end the page says: " + await pg.text_content("#toast")

async def drop_user(pg):
    # A plain user dragging a file over the Nodes page was offered to upload a release, which is refused.
    await go(pg, "nodes")
    drag = """(role) => { const was = me.role; me.role = role; const d = new DataTransfer(); d.items.add(new File(['x'], 'x.bin'));
      window.dispatchEvent(new DragEvent('dragenter', { dataTransfer: d, cancelable: true })); const seen = !$('drop-overlay').classList.contains('hidden');
      window.dispatchEvent(new DragEvent('dragleave', { dataTransfer: d })); me.role = was; return seen; }"""
    assert await pg.evaluate(drag, "admin"), "an admin gets no drop zone"
    assert not await pg.evaluate(drag, "user"), "a plain user is offered the upload"

# ---------- setup wizard ----------
async def wizard(pg, step, adv=False):
    await go(pg, "settings")
    await pg.evaluate("(a) => wizOpen(null, true, a)", adv); await until(pg, "!!wiz")
    await pg.evaluate("(s) => wizGo(s)", step)

async def close_wizard(pg):
    await pg.evaluate("wizClose()"); await until(pg, "!wiz")

async def wiz_token_kept(pg):
    # A Hugging Face token typed in the wizard was gone after Back and Next, and when the network folders answered late.
    async def slow(route):
        await answer(route, {"shares": [{"id": "s1", "name": "nas", "path": "/mnt/nas", "state": "ok", "models": 0}], "os": "linux"}, 1.5)
    await pg.route(path_is("/api/model-shares"), slow)
    async def fill():
        await pg.evaluate("() => { $('wz-hf').closest('details').open = true; }"); await pg.fill("#wz-hf", "hf_typed")
    await wizard(pg, 2); await fill(); await pg.wait_for_timeout(1900)
    late = await pg.input_value("#wz-hf")
    await fill(); await pg.click("[data-wz=back]"); await pg.click("[data-wz=next]"); await pg.wait_for_selector("#wz-hf", state="attached")
    back = await pg.input_value("#wz-hf")
    await close_wizard(pg)
    assert late == "hf_typed" and back == "hf_typed", f"after the late answer {late!r}, after Back and Next {back!r}"

async def wiz_skip_where(pg):
    # Skip on "Where models live": Back then showed the choice that was never saved.
    await wizard(pg, 2); was = await pg.evaluate("wiz.where"); other = "nodes" if was == "keep" else "keep"
    await pg.check(f"input[name=wz-keep][value={other}]"); await pg.click("[data-wz=skip]"); await pg.click("[data-wz=back]")
    now = await pg.evaluate("document.querySelector('input[name=wz-keep]:checked').value")
    await close_wizard(pg)
    assert now == was, f"saved: {was}, shown: {now}"

async def wiz_next_skip(pg):
    # Next, and Skip while that was still saving: the step after it was passed without being seen, and ticked as done.
    async def slow(route):
        if route.request.method == "POST": await answer(route, {"instance_name": "x", "limited": False}, 1)
        else: await route.continue_()
    await pg.route(path_is("/api/settings"), slow)
    await wizard(pg, 1); await pg.fill("#wz-name", "Another name"); await pg.click("[data-wz=next]"); await pg.click("[data-wz=skip]")
    await pg.wait_for_timeout(1500)
    step, done = await pg.evaluate("[wiz.step, [...wiz.done]]")
    await close_wizard(pg); await pg.evaluate("loadMe()")
    assert step == 2 and 2 not in done, f"on step {step}, done: {done}"

async def join_code(pg):
    # One failed request for the join code left the error in the command box for good, and Copy copied it.
    await wizard(pg, 3); await until(pg, "/join|token|https/.test($('wz-cmd').textContent)")
    cmd = await pg.text_content("#wz-cmd")
    fail = lambda r: answer(r, {"error": "the disk is full"}, status=500)
    await pg.route(re.compile(r"/api/tokens"), fail); await until(pg, "$('wz-cmd').textContent.includes('disk is full')")
    await pg.evaluate("() => { window.copied = ''; window.copyText = async (t) => { copied = t; }; }"); await pg.click("[data-wz=copy]")
    copied = await pg.evaluate("window.copied")
    await pg.unroute_all()
    await pg.wait_for_timeout(3000)
    now = await pg.text_content("#wz-cmd"); await close_wizard(pg)
    assert "disk is full" not in copied, "Copy copied: " + copied
    assert now == cmd, "the box still says: " + now

async def wiz_load_again(pg):
    # Load failed the same way a second time: the button stayed grey, so there was no third try.
    await pg.route(re.compile(r"/api/nodes/[^/]+/load-options"), lambda r: answer(r, {"options": [{"name": "m", "label": "M", "bytes": 5, "rank": 1, "in_library": True}]}))
    await pg.route(re.compile(r"/api/nodes/[^/]+/load$"), lambda r: answer(r, {}))
    async def st(route):
        r = await route.fetch(); d = await r.json(); n = d["nodes"][0]; n["heartbeat"]["loaded_model"] = ""; d["nodes"] = [n]
        d["ops"] = {n["id"]: {"op": "model.load", "state": "failed", "error": "out of memory", "updated": datetime.now(timezone.utc).isoformat()}}
        await answer(route, d)
    await wizard(pg, 1)
    await pg.evaluate("() => { statePolling(false); clearInterval(stateTimer); }"); await pg.route(path_is("/api/state"), st)
    await pg.evaluate("refresh()"); await pg.evaluate("wizGo(4)"); await pg.wait_for_selector("[data-wz-load]")
    await pg.click("[data-wz-load]"); await pg.wait_for_timeout(4500)
    off = await pg.evaluate("document.querySelector('[data-wz-load]').disabled"); await close_wizard(pg)
    assert not off, "Load stays disabled"

async def wiz_local_closed(pg):
    # Finish later right after ticking "run models on this controller too": a line of program text came up as a message.
    async def slow(route):
        if route.request.method == "POST": await answer(route, {"local_node": True}, 1)
        else: await route.continue_()
    await pg.route(path_is("/api/settings"), slow)
    await wizard(pg, 3); await pg.click("#wz-local"); await pg.click("[data-wz=later]"); await pg.wait_for_timeout(1500)
    t = await pg.text_content("#toast")
    assert "Starting a node" in t or "Stopping the node" in t, "the message is: " + t

async def adv_kept(pg):
    # Advanced setup: a key typed in Cloud and web was gone after Back and Next, and what was typed ahead after Back and Skip.
    await pg.route(path_is("/api/settings"), lambda r: r.continue_() if r.request.method == "GET" else answer(r, {"limited": False}))
    await wizard(pg, 2, True); await pg.fill("#wza-claude", "sk-ant-typed"); await pg.click("[data-wz=back]"); await pg.click("[data-wz=next]")
    await pg.wait_for_selector("#wza-claude"); key = await pg.input_value("#wza-claude")
    await pg.fill("#wza-claude", "sk-ant-typed"); await pg.click("[data-wz=back]"); await pg.click("[data-wz=skip]")
    await pg.wait_for_selector("#wza-claude"); skipped = await pg.input_value("#wza-claude")
    await pg.click("[data-wz=skip]"); await pg.click("[data-wz=back]"); await pg.wait_for_selector("#wza-claude"); own = await pg.input_value("#wza-claude")
    await close_wizard(pg)
    assert key == "sk-ant-typed" and skipped == "sk-ant-typed", f"after Next {key!r}, after Skip {skipped!r}"
    assert own == "", "a skipped step keeps what was typed"

STEPS = [usage_typed, usage_late, usage_user, hf_late, url_late, url_add, upload_next, test_case_collision_rejection, sampling_other, tier_kept, clean_closed, cancel_seen, waits_said,
         upload_failed, drop_user, wiz_token_kept, wiz_skip_where, wiz_next_skip, join_code, wiz_load_again, wiz_local_closed, adv_kept]

async def main():
    bad = []
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox"])
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860})
        pg = await ctx.new_page()
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text"); await pg.close()
        for step in STEPS:
            if len(sys.argv) > 1 and step.__name__ not in sys.argv[1:]:
                continue
            pg = await ctx.new_page()  # each step on a page of its own: some stop its polling
            errs = []; pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            try:
                await step(pg); assert not errs, errs
            except Exception as e:
                bad.append(step.__name__); print(f"FAIL {step.__name__}: {str(e)[:300]}", flush=True)
            await pg.unroute_all(behavior="ignoreErrors"); await pg.close()
        await b.close()
    assert not bad, bad
    print("again_models ok")
asyncio.run(main())
