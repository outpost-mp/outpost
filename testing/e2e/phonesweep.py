# Phone sweep: every main page at 390 and 430 px wide, light and dark, checked for sideways overflow (the page
# scrolls sideways, or a visible control sits past the screen's edge), page errors, the drawer (opens, Esc, Back and
# the scrim close it, picking an item closes it and Back then returns in one press), a chat that streams an answer, and dialogs that fit the screen.
# Run after `sh testing/e2e/run.sh up`. SHOTS=<dir> also saves a screenshot of each page (at 2x).
# OUTPOST_E2E_BROWSER=webkit runs it in WebKit (iPhone Safari's engine).
import asyncio, os, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise, BROWSER
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
SHOTS = os.environ.get("SHOTS", "")
POST = """async ([p, b]) => { const r = await fetch(p, {method: 'POST', credentials: 'same-origin', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(b)}); return r.json(); }"""

# OVER lists visible elements that reach past the screen's left or right edge and are not clipped by a scroll box
# or a hidden-overflow box that itself fits. Only the outermost such element is named, so a closed drawer counts once.
OVER = r"""() => {
  const vw = document.documentElement.clientWidth, out = [];
  const name = (e) => e.tagName.toLowerCase() + (e.id ? '#' + e.id : '') + (e.className && typeof e.className === 'string' ? '.' + e.className.trim().split(/\s+/).slice(0, 3).join('.') : '');
  const shown = (e) => { for (let p = e; p && p !== document.body; p = p.parentElement) { const s = getComputedStyle(p); if (s.display === 'none' || s.visibility === 'hidden' || s.opacity === '0') return false; if (p.classList.contains('hidden')) return false; } return true; };
  const clipped = (e) => { for (let p = e.parentElement; p && p !== document.body; p = p.parentElement) { const s = getComputedStyle(p); if (s.overflowX !== 'visible') { const r = p.getBoundingClientRect(); if (r.right <= vw + 1 && r.left >= -1) return true; } } return false; };
  const off = (e) => { const r = e.getBoundingClientRect(); return r.width > 0 && r.height > 0 && r.right > 0 && r.left < vw && (r.right > vw + 1 || r.left < -1); };  // wholly off screen is a closed drawer, not overflow
  for (const e of document.querySelectorAll('body *')) {
    if (!off(e) || !shown(e) || clipped(e)) continue;
    if (e.parentElement && e.parentElement !== document.body && off(e.parentElement) && shown(e.parentElement)) continue;
    const r = e.getBoundingClientRect();
    out.push(name(e) + ' [' + Math.round(r.left) + '..' + Math.round(r.right) + '] ' + (e.textContent || '').replace(/\s+/g, ' ').trim().slice(0, 40));
  }
  return {sw: document.documentElement.scrollWidth, vw, out: out.slice(0, 12)};
}"""

# FITS names the shown menus, dialogs and drawers that reach past any edge of the screen.
FITS = r"""() => {
  const vw = document.documentElement.clientWidth, vh = window.innerHeight, out = [];
  for (const e of document.querySelectorAll('.overlay:not(.hidden) .modal, .overlay:not(.hidden) .box, [role=menu]:not(.hidden), .ctx-menu:not(.hidden), #node-drawer, .menu-list, .nd')) {
    const r = e.getBoundingClientRect(), s = getComputedStyle(e);
    if (!r.width || !r.height || s.display === 'none' || s.visibility === 'hidden') continue;
    if (r.left < -1 || r.top < -1 || r.right > vw + 1 || (r.bottom > vh + 1 && s.overflowY === 'visible'))
      out.push((e.id || e.className) + ' [' + [r.left, r.top, r.right, r.bottom].map(Math.round) + ']');
  }
  return out;
}"""

PAGES = ["#/chat", "#/chat/{chat}", "#/projects", "#/projects/{proj}", "#/nodes", "#/models", "#/settings", "#/skills",
         "#/scheduled", "#/spending", "#/users", "#/artifacts", "#/cad", "#/image"]


async def login(pg):
    await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
    await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(1500)


async def main():
    problems = []
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        ids = {}
        for width in (390, 430):
            for scheme in ("dark", "light"):
                tag = f"{BROWSER}-{width}-{scheme}"
                ctx = await b.new_context(ignore_https_errors=True, viewport={"width": width, "height": 844}, color_scheme=scheme,
                                          is_mobile=BROWSER != "firefox", has_touch=True, device_scale_factor=2 if SHOTS else 1)
                pg = await ctx.new_page(); errs = []
                pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
                await login(pg)
                if not ids:
                    ids["node"] = await pg.evaluate("fetch('/api/state').then(r => r.json()).then(s => s.nodes[0].name || s.nodes[0].hello.hostname)")
                    # a chat with a streamed answer, and a project, to look at
                    await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#chat-text")
                    await pg.fill("#chat-text", "Write a short Python function that adds two numbers, with a code block.")
                    await pg.click("#chat-send")
                    await pg.wait_for_selector(".chat-answer .chat-text", timeout=60000); await pg.wait_for_timeout(2500)
                    ids["chat"] = pg.url.split("#/chat/")[-1].split("?")[0]
                    ids["proj"] = (await pg.evaluate(POST, ["/api/projects", {"name": "Phone sweep project with a fairly long name"}]))["id"]
                    sb = await pg.locator("#chat-send").bounding_box()
                    if not sb or sb["y"] + sb["height"] > 844 + 1:
                        problems.append(f"{tag} chat: the composer is below the screen: {sb}")
                for route in PAGES:
                    r = route.format(**ids)
                    await pg.goto(U + "/" + r); await pg.wait_for_timeout(1300)
                    res = await pg.evaluate(OVER)
                    if res["sw"] > res["vw"] + 1 or res["out"]:
                        problems.append(f"{tag} {r}: scrollWidth {res['sw']} > {res['vw']}: " + "; ".join(res["out"]))
                    if SHOTS:
                        os.makedirs(SHOTS, exist_ok=True)
                        await pg.screenshot(path=f"{SHOTS}/{tag}-{route.strip('#/').replace('/', '_').replace('{', '').replace('}', '')}.png")
                # the drawer: opens, Esc closes it, the scrim closes it, picking a chat closes it
                await pg.goto(U + "/#/nodes"); await pg.wait_for_timeout(800)
                await pg.click("#side-open"); await pg.wait_for_timeout(400)
                if not await pg.locator("#side.open").count():
                    problems.append(f"{tag} drawer did not open")
                await pg.keyboard.press("Escape"); await pg.wait_for_timeout(400)
                if await pg.locator("#side.open").count():
                    problems.append(f"{tag} Esc leaves the drawer open")
                    await pg.click("#scrim", position={"x": width - 10, "y": 400}); await pg.wait_for_timeout(400)
                await pg.click("#side-open"); await pg.wait_for_timeout(400)
                await pg.click("#scrim", position={"x": width - 10, "y": 400}); await pg.wait_for_timeout(400)
                if await pg.locator("#side.open").count():
                    problems.append(f"{tag} tapping beside the drawer leaves it open")
                await pg.click("#side-open"); await pg.wait_for_timeout(400)
                await pg.locator("#side-tasks .side-chat a").first.click(); await pg.wait_for_timeout(1000)
                if await pg.locator("#side.open").count():
                    problems.append(f"{tag} picking a chat leaves the drawer open")
                # menus and dialogs: each one opened fits the screen, has no sideways overflow, and Esc closes it
                async def check(what, shown):
                    await pg.wait_for_timeout(500)
                    res, fit = await pg.evaluate(OVER), await pg.evaluate(FITS)
                    if res["sw"] > res["vw"] + 1 or res["out"] or fit:
                        problems.append(f"{tag} {what}: scrollWidth {res['sw']} > {res['vw']}: " + "; ".join(res["out"] + fit))
                    if SHOTS:
                        await pg.screenshot(path=f"{SHOTS}/{tag}-x-{what.replace(' ', '_')}.png")
                    await pg.keyboard.press("Escape"); await pg.wait_for_timeout(400)
                    if shown and await pg.locator(shown).count():
                        problems.append(f"{tag} {what}: Esc leaves it open")
                await pg.goto(U + "/#/chat/" + ids["chat"]); await pg.wait_for_selector(".chat-answer .chat-text"); await pg.wait_for_timeout(800)
                t = pg.locator(".chat-answer[data-mid] .chat-text").last
                await t.click(button="right", position={"x": 20, "y": 10})
                await check("answer menu", "#chat-ctx:not(.hidden)")
                await pg.click("#chat-more"); await check("chat menu", None)
                await pg.click("#chat-plus"); await check("plus menu", "#chat-plus-menu:not(.hidden)")
                await pg.click("#new-btn-top"); await check("new menu", None)
                await pg.goto(U + "/#/nodes"); await pg.wait_for_timeout(900)
                await pg.click("#btn-add"); await check("add node", ".overlay:not(.hidden)")
                await pg.locator("section[data-page=nodes] b:visible").filter(has_text=ids["node"]).first.click()
                await check("node details", "#node-drawer:not(.hidden)")
                await pg.goto(U + "/#/projects"); await pg.wait_for_timeout(900)
                await pg.click("[data-act=proj-new]"); await check("new project", ".overlay:not(.hidden)")
                await pg.goto(U + "/#/projects/" + ids["proj"]); await pg.wait_for_timeout(900)
                await pg.click("#pj-threads-btn"); await check("project threads", None)
                await pg.goto(U + "/#/projects/" + ids["proj"]); await pg.wait_for_timeout(900)
                await pg.click("#pj-name-btn"); await check("project menu", None)
                # Back (a phone's back button or swipe) closes the drawer instead of leaving the page; a page picked in
                # the drawer goes back to the page before in one press; closing the drawer by hand leaves no extra entry.
                async def at(want, what):
                    await pg.wait_for_timeout(500)
                    h = await pg.evaluate("location.hash")
                    if h != want or await pg.locator("#side.open").count():
                        problems.append(f"{tag} {what}: at {h}, drawer {'open' if await pg.locator('#side.open').count() else 'closed'}, wanted {want}")
                await pg.goto(U + "/#/models"); await pg.wait_for_timeout(600)
                await pg.goto(U + "/#/nodes"); await pg.wait_for_timeout(800)
                await pg.click("#side-open"); await pg.wait_for_timeout(300); await pg.go_back()
                await at("#/nodes", "Back with the drawer open")
                await pg.click("#side-open"); await pg.wait_for_timeout(300)
                await pg.locator("#side-tasks .side-chat a").first.click(); await pg.wait_for_timeout(800)
                await pg.go_back(); await at("#/nodes", "Back after picking a chat in the drawer")
                await pg.click("#side-open"); await pg.wait_for_timeout(300)
                await pg.click("#scrim", position={"x": width - 10, "y": 400}); await pg.wait_for_timeout(400)
                await pg.go_back(); await at("#/models", "Back after closing the drawer by hand")
                await pg.go_forward(); await pg.wait_for_timeout(500)
                await pg.click("#side-open"); await pg.wait_for_timeout(300)
                await pg.click("#new-btn"); await pg.wait_for_timeout(300); await pg.click("[data-new=chat]")
                await at("#/chat", "New chat from the drawer")
                await pg.go_back(); await at("#/nodes", "Back after New chat from the drawer")
                if errs:
                    problems.append(f"{tag} page errors: {errs[:3]}")
                await ctx.close()
        ctx = await b.new_context(ignore_https_errors=True); pg = await ctx.new_page(); await login(pg)
        await pg.evaluate("([p]) => fetch(p, {method: 'DELETE', credentials: 'same-origin'})", [f"/api/projects/{ids['proj']}"])
        await b.close()
    print("\n".join(problems) or "phonesweep: ok")
    sys.exit(1 if problems else 0)
asyncio.run(main())
