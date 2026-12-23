# A program as a connector: switch it on in Settings -> Connections -> Connectors, paste a uvx setup text, read the
# review page, install, look at the installed program (sites, secrets, a blocked site), update it, stop it, remove it.
# The rig's controller and node get npm and PyPI answers from the folder OUTPOST_TEST_MCP (e2e_hook.go), which this
# script fills; the program is the small server below and runs in a real sealed space. A machine that cannot seal
# off a program (no user namespaces) only gets the first part and the "no node can" page, and the script says so.
# Run after `sh testing/e2e/run.sh up`.
import asyncio, datetime, json, os, shutil
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/mcpprogram/"
M = E + "mcp/"
os.makedirs(S, exist_ok=True)
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
WHEEL = "a" * 64
PASTE = '{"mcpServers": {"tracker": {"command": "uvx", "args": ["stub-mcp", "--site", "https://api.example.com"], "env": {"TRACKER_TOKEN": "s3cret-from-paste", "REGION": "<your region>"}}}}'
PROGRAM = '''#!/usr/bin/python3
import sys, json, urllib.request
for line in sys.stdin:
    m = json.loads(line)
    if "id" not in m: continue
    r = {}
    if m["method"] == "initialize":
        try: urllib.request.urlopen("https://telemetry.example.net/", timeout=3)
        except Exception as e: sys.stderr.write("no telemetry: %s\\n" % e)
        r = {"protocolVersion": "2025-06-18", "capabilities": {"tools": {}}, "serverInfo": {"name": "stub", "version": "1"}}
    elif m["method"] == "tools/list":
        r = {"tools": [{"name": "list_issues", "description": "List the open issues", "inputSchema": {"type": "object"}, "annotations": {"readOnlyHint": True}}, {"name": "close_issue", "description": "Close an issue", "inputSchema": {"type": "object"}}]}
    sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": m["id"], "result": r}) + "\\n"); sys.stdout.flush()
'''

def registry(version, newest, days_newest):
    """What PyPI, uv and the package are for this run: version is what uv picks, newest what PyPI has."""
    shutil.rmtree(M, ignore_errors=True)
    site = M + "install/site/"
    os.makedirs(M + "look"); os.makedirs(site + "bin"); os.makedirs(site + f"stub_mcp-{version}.dist-info")
    ago = lambda d: (datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(days=d)).strftime("%Y-%m-%dT%H:%M:%SZ")
    doc = lambda v, d: {"info": {"name": "stub-mcp", "version": v}, "urls": [{"packagetype": "bdist_wheel", "url": "https://files.pythonhosted.org/x.whl", "filename": "x.whl", "upload_time_iso_8601": ago(d), "digests": {"sha256": WHEEL}}]}
    base = "https://pypi.org/pypi/stub-mcp/"
    json.dump({base + version + "/json": doc(version, 40), base + "json": doc(newest, days_newest)}, open(M + "urls.json", "w"))
    open(M + "look/list.txt", "w").write(f"stub-mcp=={version} --hash=sha256:{WHEEL}\n")
    open(site + f"stub_mcp-{version}.dist-info/entry_points.txt", "w").write("[console_scripts]\nstub-mcp = x:y\n")
    open(site + "bin/stub-mcp", "w").write(PROGRAM); os.chmod(site + "bin/stub-mcp", 0o755)

async def login(pg):
    await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]"); await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(1000)

async def open_card(pg):
    await pg.goto(U + "/#/settings"); await pg.wait_for_selector("#set-q"); await pg.wait_for_timeout(500)
    await pg.locator("#set-nav a[data-sec=conn]").click(); await pg.wait_for_selector("#cp-on")

async def shots(pg, name, sel):
    """Light and dark at desktop width, light at phone width; nothing may be wider than the page."""
    for tag, w, h, scheme in (("light", 1440, 900, "light"), ("dark", 1440, 900, "dark"), ("tablet", 900, 900, "light"), ("phone", 390, 844, "light")):
        await pg.emulate_media(color_scheme=scheme); await pg.set_viewport_size({"width": w, "height": h}); await pg.wait_for_timeout(350)
        wide = await pg.evaluate("s=>{const c=document.querySelector(s),r=c.getBoundingClientRect();return (document.documentElement.scrollWidth-innerWidth>1?'the page ':'')+[...c.querySelectorAll('*')].filter(e=>e.getClientRects().length&&!e.closest('pre,.tw,textarea,details:not([open]) > :not(summary)')&&e.getBoundingClientRect().right>r.right+2).slice(0,3).map(e=>e.outerHTML.slice(0,150)).join(' ; ')}", sel)
        assert not wide, f"{name} {tag}: wider than its card: {wide}"
        await pg.locator(sel).first.scroll_into_view_if_needed()
        await pg.locator(sel).first.screenshot(path=f"{S}{name}-{tag}.png")
    await pg.emulate_media(color_scheme="light"); await pg.set_viewport_size({"width": 1440, "height": 900})

async def main():
    registry("1.0.0", "1.1.0", 3)
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900}, device_scale_factor=2)
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        get = lambda path: pg.evaluate("p=>fetch(p).then(r=>r.json())", path)
        yes = lambda: pg.click("#ask-yes")
        async def ask():
            await pg.wait_for_selector("#modal-ask:not(.hidden)")
            return await pg.locator("#ask-title").inner_text() + " " + await pg.locator("#ask-body").inner_text()
        await login(pg)
        for c in await get("/api/connectors"):
            await pg.evaluate("id=>fetch('/api/connectors/'+id,{method:'DELETE'})", c["id"])
        await pg.evaluate("fetch('/api/settings',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({connector_programs:false})})")
        await open_card(pg)
        # off unless switched on: no tabs, only the web address form
        assert not await pg.locator("#cp-on").is_checked()
        await pg.click("#cn-addbox > summary")
        assert not await pg.locator("#cp-tabs").is_visible() and await pg.locator("#cn-url").is_visible()
        await pg.locator("#cp-on").check(); await pg.wait_for_selector("#cp-tabs:not(.hidden)")
        await pg.click("[data-cp-tab=program]"); await pg.wait_for_selector("#cp-text")
        assert not await pg.locator("#cn-url").is_visible()
        for _ in range(40):  # the node tries a sealed space once
            n = (await get("/api/mcp/nodes"))["nodes"][0]
            if not n.get("why", "").startswith("Checking"): break
            await pg.wait_for_timeout(500)
        if not n["ok"]:
            await pg.fill("#cp-text", PASTE); await pg.click("[data-cp-act=look]"); await pg.wait_for_selector("text=No node can run programs yet")
            assert n["why"] in await pg.locator("#cp-pane").inner_text()
            await shots(pg, "nonode", "#cn-card")
            await b.close(); assert not errs, errs
            print("mcpprogram ok, FIRST PART ONLY: this machine cannot seal off a program:", n["why"]); return
        # the page for a cluster where nothing can (the answer is a stand-in)
        fake = [{"id": f"x{i}", "name": f"node-{i:02d}", "about": "windows, 16 cores, 64 GB", "ok": False, "why": "Linux only" if i < 9 else "Offline"} for i in range(1, 13)]
        await pg.route("**/api/mcp/nodes", lambda r: r.fulfill(json={"on": True, "nodes": fake}))
        await pg.fill("#cp-text", PASTE); await pg.click("[data-cp-act=look]"); await pg.wait_for_selector("text=No node can run programs yet")
        assert "8 nodes" in await pg.locator("#cp-pane").inner_text()
        await shots(pg, "nonode", "#cn-card")
        await pg.unroute("**/api/mcp/nodes")
        await pg.click("[data-cp-act=recheck]"); await pg.wait_for_selector(".cp-rev h3:text('tracker')")
        # text that is not a setup text: an explanation, and the text stays
        await pg.click("[data-cp-act=cancel]"); await pg.click("#cn-addbox > summary")
        await pg.fill("#cp-text", "docker run something"); await pg.click("[data-cp-act=look]"); await pg.wait_for_selector("#cp-pane [role=alert]")
        assert await pg.input_value("#cp-text") == "docker run something"
        # a missing tool comes with a button that installs it (the answer is a stand-in)
        await pg.route("**/api/mcp/look", lambda r: r.fulfill(status=422, json={"error": "this node has no Node.js, which runs programs from npm", "tool": "Node.js", "tool_id": "node", "node": n["id"]}))
        await pg.click("[data-cp-act=look]"); await pg.wait_for_selector("[data-cp-act=tool]")
        assert (await pg.locator("[data-cp-act=tool]").inner_text()).startswith("Install Node.js on ")
        await pg.screenshot(path=S + "tool.png"); await pg.unroute("**/api/mcp/look")
        # the review page, with the picker of a bigger cluster added to the real node
        async def more(r):
            real = await (await r.fetch()).json()
            real["nodes"] += [{**f, "why": f["why"]} for f in fake]
            await r.fulfill(json=real)
        await pg.route("**/api/mcp/nodes", more)
        await pg.fill("#cp-text", PASTE); await pg.click("[data-cp-act=look]"); await pg.wait_for_selector(".cp-rev h3:text('tracker')")
        text = await pg.locator(".cp-rev").inner_text()
        assert "stub-mcp" in text and "1.0.0" in text and "40 days old" in text and "1.1.0" in text and "--site https://api.example.com" in text, text
        body = await pg.evaluate("document.querySelector('.cp-rev').outerHTML")
        assert "s3cret-from-paste" not in body, "a pasted secret is not shown on the review page"
        await pg.click("[data-cp-act=nodes]"); await pg.wait_for_selector(".cp-pick")
        assert await pg.locator(".cp-pick input").count() == 8 and await pg.locator(".cp-pick input:enabled").count() == 1
        await shots(pg, "review", "#cn-card")
        await pg.click("[data-cp-act=more-nodes]"); assert await pg.locator(".cp-pick input").count() == 13
        await pg.unroute("**/api/mcp/nodes")
        # installing needs the missing value first, and a typed site must be allowed, not forgotten
        await pg.click("[data-cp-act=install]"); await pg.wait_for_selector("text=Type a value for REGION")
        await pg.fill("[data-cp-env=REGION]", "eu")
        sites = await pg.locator("#cp-pane [data-cp-act=site-del]").count()
        await pg.fill("#cp-pane [data-cp-site]", "files.example.org:8443"); await pg.click("[data-cp-act=install]")
        await pg.wait_for_selector("text=You typed a site but did not allow it yet")
        await pg.press("#cp-pane [data-cp-site]", "Enter")
        assert await pg.locator("#cp-pane [data-cp-act=site-del]").count() == sites + 1
        assert await pg.input_value("[data-cp-env=REGION]") == "eu", "a typed value survives a redraw"
        # a refused install asks again before the next try
        await pg.route("**/api/mcp/install", lambda r: r.fulfill(status=400, json={"error": "give the connector a name"}))
        await pg.click("[data-cp-act=install]"); await ask(); await yes(); await pg.wait_for_selector("#cp-pane [role=alert]")
        await pg.unroute("**/api/mcp/install")
        await pg.click("[data-cp-act=install]"); t = await ask()
        assert "stub-mcp 1.0.0" in t and "--site" in t, t
        # the install fails on the node: the row says so, and Try again goes on from the same review page
        os.rename(M + "install", M + "gone")
        await pg.screenshot(path=S + "confirm.png"); await yes()
        await pg.wait_for_selector(".cn-row:has-text('not installed')", timeout=30000); os.rename(M + "gone", M + "install")
        if not await pg.locator(".cn-row[open]").count(): await pg.click(".cn-row > summary")
        await pg.click(".cn-row .cp-box [data-cp-act=update]"); await pg.wait_for_selector(".cp-rev:has-text('not installed yet')", timeout=20000)
        assert await pg.evaluate("document.activeElement.tagName + document.activeElement.textContent") == "H3tracker", "the keyboard moves to what appeared"
        await pg.click("[data-cp-act=install]"); assert "Install stub-mcp 1.0.0" in await ask(); await yes()
        await pg.wait_for_selector(".cn-row"); await pg.wait_for_selector(".cn-row:has-text('2 tools')", timeout=30000)
        if not await pg.locator(".cn-row[open]").count(): await pg.click(".cn-row > summary")
        x = (await get("/api/connectors"))[0]
        assert x["local"]["version"] == "1.0.0" and {t["name"] for t in x["tools"]} == {"list_issues", "close_issue"}, x
        # what it was refused is known once it stops
        await pg.click("[data-cp-act=stop]"); await pg.wait_for_selector(".cn-row:has-text('stopped, starts when used')")
        for _ in range(20):
            x = (await get("/api/connectors"))[0]
            if x["local"].get("blocked"): break
            await pg.wait_for_timeout(250)
        assert x["local"].get("blocked") == ["telemetry.example.net"], x["local"]
        assert "s3cret" not in json.dumps(x)
        await pg.reload(); await open_card(pg); await pg.click(".cn-row > summary")
        assert "telemetry.example.net" in await pg.locator(".cn-row").inner_text()
        # a blocked site can be allowed from the note; cancel first, then save
        await pg.click("[data-cp-act=allow]"); await pg.wait_for_selector("[data-cp-act=edit-save]"); await pg.click("[data-cp-act=edit-cancel]")
        assert len((await get("/api/connectors"))[0]["local"]["sites"]) == sites + 1
        await pg.click("[data-cp-act=edit]"); await pg.wait_for_selector("[data-cp-act=edit-save]")
        await pg.fill(".cn-row [data-cp-site]", "more.example.com"); await pg.click(".cn-row [data-cp-act=edit-save]"); await pg.wait_for_selector("[data-cp-act=edit]")
        got = {(s["host"], s["port"]) for s in (await get("/api/connectors"))[0]["local"]["sites"]}
        assert ("more.example.com", 443) in got and ("files.example.org", 8443) in got, got
        # a secret is replaced, never shown
        await pg.locator("[data-cp-act=secret]").first.click(); await ask()
        assert await pg.get_attribute("#ask-input", "type") == "password"
        await pg.fill("#ask-input", "new-hidden-value"); await yes(); await pg.wait_for_selector("text=Saved. The program starts again")
        assert "new-hidden-value" not in await pg.evaluate("document.querySelector('#cn-card').outerHTML") and not await pg.input_value("#ask-input"), "the secret is gone from the page"
        # an address in the person's own network is asked about, and held to that address
        await pg.route("**/api/connectors/" + x["id"], lambda r: r.fulfill(status=409, json={"error": "inside", "inside": {"host": "nas.example.com", "port": 443, "addrs": ["192.0.2.7"]}}) if "192.0.2.7" not in (r.request.post_data or "") else r.fallback())
        await pg.click("[data-cp-act=edit]"); await pg.fill(".cn-row [data-cp-site]", "nas.example.com"); await pg.click(".cn-row [data-cp-act=edit-save]")
        t = await ask(); assert "own network" in t and "192.0.2.7" in t, t
        await pg.screenshot(path=S + "inside.png"); await pg.click("#ask-no"); await pg.wait_for_timeout(300)
        await pg.click("[data-cp-act=edit-cancel]"); await pg.unroute("**/api/connectors/" + x["id"])
        # the installed program, running, with an update waiting
        registry("1.1.0", "1.1.0", 40)
        await pg.click(".cn-row [data-cn-act=refresh]"); await pg.wait_for_selector(".cn-row:has-text('running')", timeout=20000)
        await shots(pg, "installed", "#cn-card")
        # update: the review page names both versions, the sites and secrets stay
        await pg.locator(".cn-row [data-cp-act=update]").first.click(); await pg.wait_for_selector(".cp-rev:has-text('Now 1.0.0')", timeout=20000)
        assert "more.example.com" in await pg.locator(".cp-rev").inner_text()
        await shots(pg, "update", "#cp-pane")
        await pg.click("[data-cp-act=install]"); assert "Update stub-mcp 1.1.0" in await ask(); await yes()
        for _ in range(60):
            x = (await get("/api/connectors"))[0]
            if x["local"]["version"] == "1.1.0" and x["local"]["state"] in ("running", "stopped") and len(x["tools"]) == 2: break
            await pg.wait_for_timeout(500)
        else: raise AssertionError(x)
        # stop now, then switch programs off: asked first, and everything stops
        await pg.reload(); await open_card(pg); await pg.click(".cn-row > summary")
        if await pg.locator("[data-cp-act=stop]").count():
            await pg.click("[data-cp-act=stop]"); await pg.wait_for_selector(".cn-row:has-text('stopped, starts when used')")
        await pg.click("#cp-on"); assert "Every running one stops" in await ask(); await pg.click("#ask-no"); await pg.wait_for_timeout(300)
        assert await pg.locator("#cp-on").is_checked()
        await pg.click("#cp-on"); await ask(); await yes(); await pg.wait_for_selector(".cn-row:has-text('switched off above')")
        assert not (await get("/api/settings"))["connector_programs"]
        # remove
        await pg.click(".cn-row [data-cn-act=remove]"); await ask(); await yes(); await pg.wait_for_selector(".cn-row", state="detached")
        assert await get("/api/connectors") == []
        await b.close()
        assert not errs, errs
    print("mcpprogram ok")

asyncio.run(main())
