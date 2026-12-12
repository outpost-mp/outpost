"""Node details panel and All settings window (web/nodesettings.js). On the real rig node: the panel's quick settings,
Changed from the defaults with Reset, the window (address, search, Changed switch, Esc), Allow commands from the window,
the deep link #/nodes/<id>/settings?focus=exec, and the Settings table (#/nodes?view=settings&focus=exec, Set… on ticked
nodes, a cell opening the window). Then 12 simulated nodes for screenshots in dark, light and phone
width (set NODESET_OUT for them). Run against the rig (sh testing/e2e/run.sh up)."""
import asyncio, os, json, sys
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from manynodes import many
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
OUT = os.environ.get("NODESET_OUT")
U = "https://127.0.0.1:18460"
GET = "(u) => fetch(u).then(r => r.json())"
POST = "([u, b]) => fetch(u, {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(b)}).then(r => r.status)"
if OUT: os.makedirs(OUT, exist_ok=True)

async def shot(pg, name):
    if OUT: await pg.screenshot(path=f"{OUT}/{name}.png")

async def login(b, scheme, w, h, sim=False):
    ctx = await b.new_context(ignore_https_errors=True, viewport={"width": w, "height": h}, color_scheme=scheme)
    if sim:  # before the page loads, so the very first state is the simulated one
        async def state(route):
            r = await route.fetch(); s = json.loads(await r.body())
            await route.fulfill(response=r, body=json.dumps(dress(s) if "nodes" in s else s))
        await ctx.route("**/api/state", state)
        await ctx.route("**/api/state/events*", lambda r: r.abort())
    pg = await ctx.new_page()
    errs = []
    pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
    await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
    await pg.wait_for_selector("#chat-text", timeout=15000)
    return ctx, pg, errs

def dress(st):
    """Twelve nodes; the second is a GPU node with changed settings, vLLM installable and chat caches."""
    st = many(st, 12)
    x = st["nodes"][1]; h = x["hello"]; hb = x["heartbeat"]
    h["gpus"] = [{"vendor": "nvidia", "name": "NVIDIA GeForce RTX 4090", "vram_bytes": 24 << 30, "backend": "cuda"}]
    hb["vram_used_bytes"] = [17 << 30]; hb["gpu_util_pct"] = [71]
    h["engines"] = [{"name": "vllm", "eligible": True}]
    h["features"] = list(set((h.get("features") or []) + ["engine.attach", "storage.limit"]))
    x.update(keep_free_vram_gb=4, storage_limit_gb=500, exec_enabled=True, labels=["gpu", "coder"])
    s = hb.setdefault("storage", {})
    s.update(total=412 << 30, models=380 << 30, chat_caches=18 << 30, runtimes=6 << 30, packages=5 << 30, other=3 << 30, disk_free=1100 << 30)
    return st

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None)
        # 1. The real node.
        ctx, pg, errs = await login(b, "dark", 1440, 900)
        st = await pg.evaluate(GET, "/api/state"); n = st["nodes"][0]; nid = n["id"]; was_exec = bool(n.get("exec_enabled"))
        assert await pg.evaluate(POST, [f"/api/nodes/{nid}/settings", {"idle_unload": "45m", "exec_enabled": False}]) == 200
        await pg.goto(U + "/#/nodes"); await pg.wait_for_selector("#nodes .nv-row")
        await pg.click("#nodes .nv-row"); await pg.wait_for_selector("#node-drawer:not(.hidden)")
        await pg.wait_for_function("() => document.querySelector('#node-drawer').textContent.includes('Unloads when idle: 45m')", timeout=10000)
        d = await pg.inner_text("#node-drawer")
        assert "quick settings" in d.lower() and "Allow commands" in d and "All settings" in d, d[:800]
        assert "Unloads when idle: 45m" in d, "a changed setting shows under Changed from the defaults"
        # Reset puts the default back
        await pg.click("#node-drawer [data-act=nset-reset][data-key=idle]")
        await pg.wait_for_function(f"() => fetch('/api/state').then(r => r.json()).then(s => !s.nodes.find(n => n.id === '{nid}').idle_unload)", timeout=10000)
        await pg.wait_for_function("() => !document.querySelector('#node-drawer').textContent.includes('Unloads when idle: 45m')", timeout=10000)
        # All settings window: address, sections, search, Changed switch
        await pg.click("#node-drawer .nset-all"); await pg.wait_for_selector("#modal-nset:not(.hidden)")
        assert pg.url.endswith(f"#/nodes/{nid}/settings"), pg.url
        body = await pg.inner_text("#nset-body")
        for sec in ["Model", "Power and hours", "Commands", "Storage", "Engine", "Identity"]: assert sec in body, (sec, body[:600])
        await pg.fill("#nset-q", "idle")
        await pg.wait_for_function("() => /match “idle”/.test(document.querySelector('#nset-body').textContent)")
        rows = await pg.locator("#nset-body .nset-row").all_inner_texts()
        assert rows and all("idle" in r.lower() for r in rows), rows
        assert any("Unloads when idle" in r for r in rows), rows
        await pg.fill("#nset-q", "")
        # Allow commands from the window (a switch), then the Changed view lists it
        await pg.click("#nset-body .nset-row[data-key=exec] .nset-sw")
        await pg.wait_for_function(f"() => fetch('/api/state').then(r => r.json()).then(s => s.nodes.find(n => n.id === '{nid}').exec_enabled)", timeout=10000)
        await pg.wait_for_selector("#nset-body .nset-row[data-key=sandbox]")
        await pg.click("#nset-only [data-on='1']")
        await pg.wait_for_function("() => document.querySelector('#nset-body .nset-row[data-key=exec]') && !document.querySelector('#nset-body .nset-row[data-key=name]')")
        await pg.click("#nset-only [data-on='']")
        # Esc closes it and the address goes back to the Nodes page
        await pg.keyboard.press("Escape"); await pg.wait_for_selector("#modal-nset.hidden", state="attached")
        assert pg.url.endswith("#/nodes"), pg.url
        # Deep link: a fresh page opened at #/nodes/<id>/settings?focus=exec marks Allow commands
        await pg.goto(U + "/#/chat"); await pg.wait_for_timeout(300)
        await pg.goto(U + f"/#/nodes/{nid}/settings?focus=exec"); await pg.wait_for_selector("#modal-nset:not(.hidden)")
        await pg.wait_for_selector("#nset-body .nset-row.focus[data-key=exec]")
        await pg.reload(); await pg.wait_for_selector("#nset-body .nset-row.focus[data-key=exec]", timeout=15000)
        await pg.click("#modal-nset [data-act=nset-close]"); await pg.wait_for_selector("#modal-nset.hidden", state="attached")
        # Settings table: the address marks a column, a cell opens the window, Set… changes the ticked nodes
        await pg.goto(U + "/#/nodes?view=settings&focus=exec"); await pg.wait_for_selector("#nodes table.nst th.nst-focus[data-col=exec]")
        await pg.wait_for_function("() => location.hash === '#/nodes'")
        await pg.check("#nodes table.nst .nk-box"); await pg.click("#node-bulk [data-nk=set]"); await pg.wait_for_selector("#modal-nkset:not(.hidden)")
        await pg.select_option("#nkset-key", "idle"); await pg.fill("#nkset-val", "20m"); await pg.click("#nkset-go")
        await pg.wait_for_function(f"() => fetch('/api/state').then(r => r.json()).then(s => s.nodes.find(n => n.id === '{nid}').idle_unload === '20m')", timeout=10000)
        await pg.wait_for_function("() => /20m/.test(document.querySelector('#nodes table.nst td[data-focus=idle] b')?.textContent || '')", timeout=10000)
        await pg.check("#nodes table.nst .nk-box"); await pg.click("#node-bulk [data-nk=set]"); await pg.wait_for_selector("#modal-nkset:not(.hidden)")
        await pg.select_option("#nkset-key", "idle"); await pg.click("#nkset-reset")
        await pg.wait_for_function(f"() => fetch('/api/state').then(r => r.json()).then(s => !s.nodes.find(n => n.id === '{nid}').idle_unload)", timeout=10000)
        await pg.click("#nodes table.nst td[data-focus=sandbox]"); await pg.wait_for_selector("#nset-body .nset-row.focus[data-key=sandbox]")
        await pg.keyboard.press("Escape")
        await pg.click("#node-view-toggle [data-node-view=list]"); await pg.wait_for_selector("#nodes .nv-row[data-id]")
        assert await pg.evaluate(POST, [f"/api/nodes/{nid}/settings", {"exec_enabled": was_exec}]) == 200
        assert not errs, errs
        await ctx.close()
        # 2. Twelve simulated nodes: screenshots.
        for name, scheme, w, h in [("dark", "dark", 1440, 900), ("light", "light", 1440, 900), ("phone", "dark", 390, 844)]:
            ctx, pg, errs = await login(b, scheme, w, h, sim=True)
            await pg.goto(U + "/#/nodes"); await pg.wait_for_selector("#nodes .nv-row[data-id]"); await pg.wait_for_timeout(800)
            sim = nid + "x1"  # many() names the copies <id>x<i>
            await pg.click(f"#nodes .nv-row[data-id='{sim}']"); await pg.wait_for_selector("#node-drawer:not(.hidden)"); await pg.wait_for_timeout(500)
            txt = await pg.inner_text("#node-drawer")
            assert "Keep memory free for other programs: 4 GB GPU" in txt and "Storage use and limit" in txt, txt[-900:]
            await shot(pg, f"panel-{name}")
            await pg.click("#node-drawer .nset-all"); await pg.wait_for_selector("#modal-nset:not(.hidden)"); await pg.wait_for_timeout(400)
            assert "Install vLLM" in await pg.inner_text("#nset-body")
            await shot(pg, f"window-{name}")
            await pg.fill("#nset-q", "idle"); await pg.wait_for_timeout(300)
            await shot(pg, f"search-{name}")
            await pg.fill("#nset-q", "")
            await pg.click("#nset-nav [data-sec=engine]"); await pg.wait_for_timeout(600)
            await shot(pg, f"engine-{name}")
            if scheme != "dark" or w < 500: pass
            else:
                await pg.keyboard.press("Escape"); await pg.wait_for_timeout(200); await pg.keyboard.press("Escape")  # the window, then the panel
                await pg.wait_for_selector("#node-drawer.hidden", state="attached")
                await pg.click("#node-view-toggle [data-node-view=settings]"); await pg.wait_for_selector("#nodes table.nst")
                for i in (2, 3, 5): await pg.locator("#nodes table.nst .nk-box").nth(i).check()
                await shot(pg, "table-dark")
                await pg.click("#node-bulk [data-nk=set]"); await pg.wait_for_selector("#modal-nkset:not(.hidden)")
                await pg.select_option("#nkset-key", "idle"); await pg.fill("#nkset-val", "30m"); await pg.wait_for_timeout(200)
                await shot(pg, "bulkset-dark")
                await pg.click("#modal-nkset [data-close]")
                await pg.click("#node-view-toggle [data-node-view=list]")
            assert not errs, errs
            await ctx.close()
        await b.close()
        print("nodesettings ok")

asyncio.run(main())
