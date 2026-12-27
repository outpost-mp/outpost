"""Browser pass, today's UI: first-task load progress row, sleep line, llama.cpp settled line, Web search card, MoE load option.
State is edited in the browser (route on /api/state), so no real model work is needed. Run against the rig."""
import asyncio, os, json, sys, copy
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
OUT = os.environ.get("BROWSERPASS_OUT", E + "pass") + "/"
os.makedirs(OUT, exist_ok=True)
U = "https://127.0.0.1:18460"
MODES = [("dark", "dark", 1360, 850), ("light", "light", 1360, 850), ("phone", "dark", 390, 844)]
SETTLED = {"build": "b9120", "since": "2026-12-02T10:00:00Z", "moves_at": "2026-12-12T10:00:00Z"}
TRIAL = {"build": "b9120", "trial": "b9188", "trial_node": "vm", "proven": True, "follows_at": "2026-12-12T10:00:00Z", "failed": ["b9150"]}
STATE = {"mode": "loading"}  # which scene the route serves

def scene(st):
    n = st["nodes"][0]; hb = n["heartbeat"]; h = n["hello"]
    m = STATE["mode"]
    if m == "loading":
        hb["loaded_model"] = ""; hb["inference_ready"] = False; h["loaded_model"] = ""
        st["ops"] = {n["id"]: {"op": "model.fetch", "target": "qwen3-coder-30b-a3b", "state": "running", "bytes_done": 7.2e9, "bytes_total": 17.3e9, "updated": "2999-01-01T00:00:00Z"}}
    elif m == "starting":
        hb["inference_ready"] = False
        st["ops"] = {n["id"]: {"op": "model.load", "target": "qwen3-coder-30b-a3b", "state": "loading", "updated": "2999-01-01T00:00:00Z"}}
    elif m == "moe":
        h["gpus"] = [{"name": "NVIDIA GeForce RTX 2080 SUPER", "vram_bytes": 8 * 2**30, "backend": "cuda"}]
        h["moe_checks"] = [{"model": "qwen3-coder-30b-a3b", "winner": "split", "tps": 21.0, "base_tps": 6.0}, {"model": "gpt-oss-120b", "winner": "fit", "tps": 9.0, "base_tps": 8.0}, {"model": "glm-4.5-air", "winner": "cache", "tps": 14.4, "base_tps": 9.0}, {"model": "deepseek-v3", "winner": "split", "tps": 3, "base_tps": 1}]
    elif m == "settled":
        pass
    elif m == "sleep":
        h["can_sleep"] = True; h["sleep_note"] = ""; n["sleep_after"] = "30m"
        n2 = copy.deepcopy(n); n2["id"] += "z"; n2["name"] = "napper"; n2["online"] = False; n2["asleep_since"] = "2026-12-09T15:00:00Z"; n2["can_wake"] = True; n2["sleep_after"] = "30m"
        n3 = copy.deepcopy(n2); n3["id"] += "y"; n3["name"] = "sleepy"; n3["waking"] = True
        n4 = copy.deepcopy(n2); n4["id"] += "x"; n4["name"] = "stuck"; n4["wake_failed"] = True
        st["nodes"] += [n2, n3, n4]
    return st

def tolerant(fn):
    async def run(route):
        try: await fn(route)
        except Exception as e:
            if "disposed" not in str(e) and "closed" not in str(e) and "aborted" not in str(e).lower(): raise
    return run

async def main():
    findings = []
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None)
        for name, scheme, w, h in MODES:
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": w, "height": h}, color_scheme=scheme)
            pg = await ctx.new_page(); errs = []
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append("pageerror: " + str(e)))
            async def state_route(route):
                r = await route.fetch(); st = json.loads(await r.body())
                await route.fulfill(response=r, body=json.dumps(scene(st) if st.get("nodes") else st))
            async def settled_route(route):
                await route.fulfill(status=200, content_type="application/json", body=json.dumps({"settled": TRIAL if STATE["mode"] == "trial" else SETTLED}))
            await pg.route("**/api/state/events*", lambda r: r.abort())
            await pg.route("**/api/state", tolerant(state_route))
            async def models_route(route):
                r = await route.fetch(headers={**route.request.headers, "if-none-match": ""}); d = json.loads(await r.body())
                if STATE["mode"] == "moe":
                    for m in d.get("models", [])[:1]:
                        m["shape"] = {"arch": "qwen3moe", "layers": 48, "train_ctx": 32768, "full_bytes_per_token": 98304, "swa_bytes_per_token": 0, "active_frac": 0.1, "expert_bytes": 15 * 2**30}
                        m["bytes_total"] = 17 * 2**30
                await route.fulfill(response=r, body=json.dumps(d))
            await pg.route("**/api/models", tolerant(models_route))
            await pg.route("**/api/runtime/check", settled_route)
            await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#chat-text", timeout=15000)
            async def shot(tag, sel=None):
                await pg.wait_for_timeout(1500)
                await pg.screenshot(path=f"{OUT}{tag}-{name}.png")
                ov = await pg.evaluate("document.documentElement.scrollWidth - document.documentElement.clientWidth")
                if ov > 1: findings.append(f"{tag} {name}: sideways overflow {ov}px")
            STATE["mode"] = "loading"; await pg.goto(U + "/#/chat"); await pg.reload(); await pg.wait_for_selector("#chat-text"); await pg.wait_for_timeout(2500); await shot("new-load-progress")
            STATE["mode"] = "starting"; await pg.reload(); await pg.wait_for_timeout(2500); await shot("new-load-starting")
            STATE["mode"] = "sleep"; await pg.goto(U + "/#/nodes"); await pg.reload(); await pg.wait_for_timeout(2500); await shot("new-sleep-list")
            # the sleep line in a node's details, and the llama.cpp line in the Updates panel (settled build, then a build on trial)
            STATE["mode"] = "sleep"
            await pg.locator(".nv-row").first.click(); await pg.wait_for_timeout(800); await shot("new-sleep-details")
            for mode in ("settled", "trial"):
                STATE["mode"] = mode; await pg.goto(U + "/#/nodes"); await pg.reload(); await pg.wait_for_timeout(1500)
                await pg.evaluate("llamaFetched = 0; updPanel = true; loadLlamaSettled()"); await pg.wait_for_timeout(500)
                await pg.evaluate("document.querySelector('#upd-panel, .upd-bar').scrollIntoView({ block: 'nearest' })")   # the bar is drawn anew every second
                await shot("new-llama-" + mode)
            # Web search card and the Settings notifications heartbeat (labels changed in #525)
            await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(1000)
            await pg.evaluate("document.querySelector('#set-nav a[data-sec=keys]').click()"); await pg.wait_for_timeout(500)
            await pg.locator("#set-searxng").scroll_into_view_if_needed(); await shot("new-websearch-card")
            # MoE: Experts in system RAM in the Load dialog, and the node's check lines in its details
            STATE["mode"] = "moe"; await pg.goto(U + "/#/nodes"); await pg.reload(); await pg.wait_for_timeout(2000)
            await pg.locator(".nv-row").first.click(); await pg.wait_for_timeout(800); await shot("new-moe-node-card")
            await pg.keyboard.press("Escape")
            await pg.evaluate("openLoad(state.nodes[0].id)"); await pg.wait_for_timeout(800)
            await pg.select_option("#load-moe", "n"); await pg.wait_for_timeout(500)
            await pg.locator("#load-moe-wrap").scroll_into_view_if_needed(); await shot("new-moe-load")
            await pg.keyboard.press("Escape")
            # plan cards (#515): a subtask that works with tools (edit_file), and the one-agent fallback card
            STATE["mode"] = "plain"; await pg.goto(U + "/#/chat"); await pg.reload(); await pg.wait_for_selector("#pj-mode"); await pg.click('#pj-mode [data-mode="task"]')
            await pg.fill("#chat-text", "Write hello.py that prints hello world."); await pg.click("#chat-send"); await pg.wait_for_selector(".pj-tline", timeout=30000)
            tid = await pg.evaluate("fetch('/api/tasks').then(r=>r.json()).then(l=>(l.tasks||l)[0].id)")
            async def task_route(route):
                r = await route.fetch(); d = json.loads(await r.body())
                for m in d.get("messages", []):
                    pl = m.get("plan")
                    if pl and STATE["mode"] in ("edits", "fallback"):
                        if STATE["mode"] == "edits":
                            for sub in pl.get("subtasks", [])[:1]: sub["kind"] = "investigate"; sub["edits"] = True
                        else:
                            pl["fallback"] = True; pl["subtasks"] = pl.get("subtasks", [])[:1]; pl["note"] = "The planner could not make a usable plan."
                await route.fulfill(response=r, body=json.dumps(d))
            await pg.route(f"**/api/tasks/{tid}", tolerant(task_route))
            for mode in ("edits", "fallback"):
                STATE["mode"] = mode; await pg.goto(U + f"/#/tasks/{tid}/full"); await pg.reload(); await pg.wait_for_selector(".card-actions", timeout=20000); await pg.wait_for_timeout(1000)
                await shot("new-plan-" + mode)
            STATE["mode"] = "plain"
            # the one live line while the answer is written (opens to show the words so far), and a message queued while it is written (kept across a reload)
            STATE["mode"] = "plain"; await pg.goto(U + "/#/chat"); await pg.reload(); await pg.wait_for_selector(".mcard"); await pg.locator(".mcard").nth(0).click()
            await pg.fill("#chat-text", "slow write test: how do hash maps work?"); await pg.keyboard.press("Control+Enter")
            await pg.wait_for_selector("#chat-live .live-one .wfold-body", state="attached", timeout=40000); await pg.wait_for_timeout(1200); await shot("new-write-fold")
            await pg.click("#chat-live .live-one > summary"); await pg.wait_for_timeout(1500); await shot("new-write-fold-open")
            await pg.fill("#chat-text", "A second question that waits"); await pg.keyboard.press("Control+Enter"); await pg.wait_for_timeout(600)
            await pg.reload(); await pg.wait_for_selector("#chat-text"); await pg.wait_for_timeout(1500)
            kept = await pg.locator("#chat-text").input_value() + " " + await pg.locator("body").inner_text()
            if "A second question that waits" not in kept: findings.append(f"{name}: the queued message was not restored after a reload")
            await shot("new-queued-restored")
            await pg.wait_for_selector(".chat-answer .chat-text >> nth=1", timeout=60000)
            for e in errs: findings.append(f"{name}: {e}")
            await ctx.close()
        await b.close()
    print("\n".join(findings) or "no findings")
    if findings: raise SystemExit(1)
asyncio.run(main())
