"""Laptops on battery (cmd/outpost/node_rest.go). On the real rig node, with run/power.json standing in for the battery:
unplugged for half a minute it pauses by itself, Work anyway lets it work, plugging it in ends both, and the setting
Pauses on battery turns it off. Then 12 simulated nodes (one on battery, one told to work on battery, one too hot, one
with a game running) in dark, light and phone width; set LAPTOP_OUT for screenshots. Run against the rig, about a minute
and a half."""
import asyncio, json, os, sys
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from manynodes import many
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
OUT = os.environ.get("LAPTOP_OUT")
U = "https://127.0.0.1:18460"
SCALE = 2 if OUT else 1
if OUT: os.makedirs(OUT, exist_ok=True)

def power(**p):
    tmp = E + "power.json.tmp"
    with open(tmp, "w") as f: json.dump(p, f)
    os.replace(tmp, E + "power.json")

def dress(st):
    st = many(st, 12)
    gpu = [{"vendor": "nvidia", "name": "NVIDIA GeForce RTX 4070 Laptop GPU", "vram_bytes": 8 << 30, "backend": "cuda"}]
    for i, name, hb in [
            (1, "travel-laptop", {"paused": True, "paused_by": "battery", "battery": {"percent": 63, "on_battery": True}}),
            (2, "work-laptop", {"battery": {"percent": 88, "on_battery": True, "bypass": True}}),
            (3, "old-laptop", {"paused": True, "paused_by": "heat", "battery": {"percent": 100, "hot": True}}),
            (4, "desk-pc", {"gpu_yielding": True, "gpu_game": True, "inference_ready": False, "loaded_model": "qwen3-coder-30b"})]:
        n = st["nodes"][i]; n["name"] = name; n["online"] = True; n["hello"]["gpus"] = gpu
        n["heartbeat"].update(vram_used_bytes=[3 << 30], gpu_util_pct=[4], **hb)
        n["running_jobs"] = 1 if i == 1 else 0
    return st

async def login(b, scheme, w, h, sim=False):
    ctx = await b.new_context(ignore_https_errors=True, viewport={"width": w, "height": h}, color_scheme=scheme, device_scale_factor=SCALE)
    if sim:
        async def state(route):
            r = await route.fetch(); s = json.loads(await r.body())
            await route.fulfill(response=r, body=json.dumps(dress(s) if "nodes" in s else s))
        await ctx.route("**/api/state", state)
        await ctx.route("**/api/state/events*", lambda r: r.abort())
    pg = await ctx.new_page(); errs = []
    pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
    await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
    await pg.wait_for_selector("#chat-text", timeout=15000)
    return ctx, pg, errs

async def main():
    drawer = "#node-drawer:not(.hidden)"
    async def says(pg, text, gone=False, ms=70000):
        await pg.wait_for_function("([t, gone]) => document.querySelector('#node-drawer').textContent.includes(t) !== gone", arg=[text, gone], timeout=ms)
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None)
        ctx, pg, errs = await login(b, "dark", 1440, 900)
        try:
            power(Laptop=True, Percent=71)
            await pg.goto(U + "/#/nodes"); await pg.click("#nodes .nv-row"); await pg.wait_for_selector(drawer)
            await pg.wait_for_function("() => fetch('/api/state').then(r => r.json()).then(s => !!s.nodes[0].heartbeat.battery)", timeout=30000)
            power(Laptop=True, OnBattery=True, Percent=70)
            await says(pg, "On battery 70%: it takes no new work until it is plugged in.")
            await pg.click("#node-drawer .nv-note [data-act=node-resume]")
            await says(pg, "Working on battery 70% because you allowed it", ms=20000)
            st = await pg.evaluate("() => fetch('/api/state').then(r => r.json())")
            assert not st["nodes"][0]["heartbeat"].get("paused"), st["nodes"][0]["heartbeat"]
            # The setting: off, then back to the default from the list of changed settings.
            await pg.click("#node-drawer .nset-all"); await pg.click("#nset-body [data-act=battery]")
            await pg.wait_for_selector("#nset-body [data-act=battery][aria-checked=false]", timeout=15000)
            await pg.keyboard.press("Escape"); await says(pg, "Pauses on battery: Off", ms=15000)
            await pg.click("#node-drawer [data-act=nset-reset][data-key=battery]")
            await says(pg, "Pauses on battery: Off", gone=True, ms=15000)
            power(Laptop=True, Percent=72)
            await says(pg, "Working on battery", gone=True, ms=30000)
            assert not errs, errs
        finally:
            os.remove(E + "power.json") if os.path.exists(E + "power.json") else None
        await ctx.close()

        async def look(name, scheme, w, h):
            ctx, pg, errs = await login(b, scheme, w, h, sim=True)
            async def shot(what):
                if OUT: await pg.wait_for_timeout(500); await pg.screenshot(path=f"{OUT}/{what}-{name}.png")
            await pg.goto(U + "/#/nodes"); await pg.wait_for_selector("#nodes .nv-row[data-id]")
            text = await pg.inner_text("#nodes")
            for want in ["travel-laptop", "on battery", "too hot", "game running"]: assert want in text.lower(), (want, text[:1500])
            await shot("list")
            row = "[...document.querySelectorAll('#nodes .nv-row[data-id]')].find((r) => r.textContent.includes('travel-laptop'))"
            assert not await pg.evaluate(f"() => {row}.querySelector('.dot').classList.contains('on')"), "a laptop resting on battery is not shown as working"
            if w < 600: assert await pg.evaluate(f"() => {{ const n = {row}.querySelector('b'); return n.scrollWidth <= n.clientWidth + 1 || !n.clientWidth; }}"), "the node's name is cut on a phone"
            for node, what, want in [("travel-laptop", "paused", "On battery 63%: it finishes its 1 running job and takes no new work"),
                                     ("work-laptop", "bypassed", "Working on battery 88%"), ("desk-pc", "game", "qwen3-coder-30b · game running")]:
                await pg.click(f"#nodes .nv-row[data-id]:has-text('{node}')"); await pg.wait_for_selector(drawer)
                await says(pg, want, ms=8000); await shot(what)
                if what == "paused":
                    assert await pg.locator("#node-drawer [data-act=node-resume]", has_text="Work anyway").count(), "no way round the pause"
                    await pg.click("#node-drawer .nset-all"); await pg.wait_for_selector("#nset-body [data-act=battery]")
                    await pg.fill("#nset-q", "battery"); await shot("setting")
                    await pg.keyboard.press("Escape"); await pg.wait_for_selector("#modal-nset.hidden", state="attached")
                    if await pg.locator("#nset-q").is_visible(): await pg.keyboard.press("Escape")
                await pg.keyboard.press("Escape"); await pg.wait_for_selector("#node-drawer.hidden", state="attached")
            assert not errs, errs
            await ctx.close()
        await asyncio.gather(look("light", "light", 1440, 900), look("dark", "dark", 1440, 900), look("phone", "dark", 390, 844))
        await b.close()
    print("laptop: ok")
asyncio.run(main())
