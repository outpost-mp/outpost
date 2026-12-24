# Accessibility check of every page, settings section and dialog, in the engine OUTPOST_E2E_BROWSER names.
# On each page, in light and dark: every control has a name, every clickable thing can be reached with the keyboard, there is
# one main area and a top heading, no broken aria reference, and text reaches 4.5:1 contrast (3:1 when large).
# Then the keyboard itself: skip link, rows that open something, focus kept when a list redraws, dialogs and menus that
# take the focus, close on Esc and give it back, tabs with arrow keys, the phone drawer out of the Tab order while it is
# closed, and what a screen reader is told (toasts, page changes, a finished answer).
# Run after `sh testing/e2e/run.sh up`.
import asyncio, os, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise, BROWSER
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
TAB = "Alt+Tab" if BROWSER == "webkit" else "Tab"  # Safari's Tab stops only at fields; Option+Tab stops at everything
POST = """async ([p, b]) => { const r = await fetch(p, {method: 'POST', credentials: 'same-origin', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(b)}); return r.json(); }"""

AUDIT = r"""() => {
  const out = new Set(), short = (e) => e.tagName.toLowerCase() + (e.id ? '#' + e.id : '') + (typeof e.className === 'string' && e.className ? '.' + e.className.trim().split(/\s+/).slice(0, 2).join('.') : '')
    + Object.entries(e.dataset).filter(([k]) => k === 'act').map(([k, v]) => `[${k}=${v}]`).join('');
  const shown = (e) => { const r = e.getBoundingClientRect(); return r.width > 0 && r.height > 0 && getComputedStyle(e).visibility !== 'hidden'; };
  const top = [...document.querySelectorAll('.overlay:not(.hidden)')].pop() || document.body;
  // names
  const ref = (e, a) => (e.getAttribute(a) || '').split(/\s+/).filter(Boolean);
  const text = (e) => { let s = ''; for (const n of e.childNodes) { if (n.nodeType === 3) s += n.data; else if (n.nodeType === 1 && n.getAttribute('aria-hidden') !== 'true' && getComputedStyle(n).display !== 'none') s += ' ' + (n.getAttribute('aria-label') || n.getAttribute('alt') || text(n)); } return s; };
  const named = (e) => (e.getAttribute('aria-label') || '').trim() || ref(e, 'aria-labelledby').some((id) => (document.getElementById(id) || {}).textContent?.trim())
    || (e.labels && [...e.labels].some((l) => l.textContent.trim())) || (e.matches('input[type=submit], input[type=button]') && e.value)
    || (!e.matches('input, select, textarea') && text(e).trim()) || (e.title || '').trim();
  for (const e of top.querySelectorAll('button, a[href], input:not([type=hidden]), select, textarea, [role=button], [role=tab], [role=menuitem], [role=option], [role=checkbox], summary'))
    if (shown(e) && !e.closest('[aria-hidden=true]') && !named(e)) out.add('no name: ' + short(e));
  // a box or round button drawn with no size (Safari squeezed one to nothing); hidden ones behind a drawn switch are fine
  for (const e of top.querySelectorAll('input[type=checkbox], input[type=radio]')) {
    const r = e.getBoundingClientRect(), s = getComputedStyle(e);
    if (e.offsetParent && s.visibility !== 'hidden' && +s.opacity > .05 && s.position !== 'absolute' && (r.width < 8 || r.height < 8)) out.add(`squeezed to ${Math.round(r.width)}x${Math.round(r.height)}: ` + short(e));
  }
  for (const e of top.querySelectorAll('img')) if (shown(e) && !e.hasAttribute('alt')) out.add('no alt: ' + short(e));
  for (const e of top.querySelectorAll('[aria-labelledby], [aria-describedby]')) if (shown(e)) for (const id of [...ref(e, 'aria-labelledby'), ...ref(e, 'aria-describedby')]) if (!document.getElementById(id)) out.add(`aria points at a missing #${id}: ` + short(e));
  // a mouse-only control: it has the hand cursor, and neither it nor anything in it can take the focus
  const F = 'a[href], button, input, select, textarea, summary, label, [tabindex]';
  for (const e of top.querySelectorAll('*')) {
    if (getComputedStyle(e).cursor !== 'pointer' || !shown(e) || e.closest(F) || (e.parentElement && getComputedStyle(e.parentElement).cursor === 'pointer')) continue;
    const row = e.closest('tr') || e; // a cell may be a shortcut to what a button in its row opens
    if (!row.querySelector('a[href], button')) out.add('mouse only: ' + short(e));
  }
  // contrast
  const cv = Object.assign(document.createElement('canvas'), {width: 1, height: 1}).getContext('2d', {willReadFrequently: true}), seen = {};
  const rgba = (c) => { if (!seen[c]) { cv.clearRect(0, 0, 1, 1); cv.fillStyle = '#000'; cv.fillStyle = c; cv.fillRect(0, 0, 1, 1); const d = cv.getImageData(0, 0, 1, 1).data; seen[c] = [d[0], d[1], d[2], d[3] / 255]; } return seen[c]; };
  const over = (a, b) => [0, 1, 2].map((i) => a[i] * a[3] + b[i] * (1 - a[3])).concat(1);
  const lum = (c) => { const f = (v) => { v /= 255; return v <= .04045 ? v / 12.92 : ((v + .055) / 1.055) ** 2.4; }; return .2126 * f(c[0]) + .7152 * f(c[1]) + .0722 * f(c[2]); };
  const back = (e) => { const stack = []; for (let p = e; p; p = p.parentElement) { const s = getComputedStyle(p); if (s.backgroundImage !== 'none') return null; const c = rgba(s.backgroundColor); if (c[3]) stack.push(c); if (c[3] === 1) break; } return stack.reduceRight((b, c) => over(c, b), [255, 255, 255, 1]); };
  const walk = document.createTreeWalker(top, NodeFilter.SHOW_TEXT);
  const done = new Set();
  while (walk.nextNode()) {
    const e = walk.currentNode.parentElement;
    if (!walk.currentNode.data.trim() || done.has(e) || !shown(e) || e.closest('svg, option, script, style, [aria-hidden=true], .sr-only, .skip-link, :disabled, [aria-disabled=true]')) continue;
    done.add(e);
    let o = 1; for (let p = e; p; p = p.parentElement) o *= +getComputedStyle(p).opacity;
    if (o < .05) continue; // shown on hover or focus only
    const bg = back(e); if (!bg) continue;
    const s = getComputedStyle(e), fg = rgba(s.color), c = over([fg[0], fg[1], fg[2], fg[3] * o], bg), [x, y] = [lum(c), lum(bg)].sort((a, b) => b - a), r = (x + .05) / (y + .05);
    const px = parseFloat(s.fontSize), large = px >= 24 || (px >= 18.66 && +s.fontWeight >= 700);
    if (r < (large ? 3 : 4.5) - .02) out.add(`contrast ${r.toFixed(2)}: ${short(e)} "${walk.currentNode.data.trim().slice(0, 30)}"`);
  }
  if (top === document.body) {
    const mains = [...document.querySelectorAll('main, [role=main]')].filter(shown).length;
    if (mains !== 1) out.add(`${mains} main areas`);
    if (![...document.querySelectorAll('h1, [aria-level="1"]')].some((h) => h.getBoundingClientRect().width)) out.add('no top heading');
  }
  return [...out];
}"""
FOCUS = """() => { const e = document.activeElement; return !e || e === document.body ? '' : e.tagName.toLowerCase() + (e.id ? '#' + e.id : '') + '|' + (e.dataset.act || '') + '|' + e.className + '|' + e.textContent.trim().slice(0, 40); }"""


async def main():
    problems = []

    def bad(where, what):
        problems.append(f"{where}: {what}")

    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)

        async def login(scheme="light", width=1360, height=900):
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": width, "height": height}, color_scheme=scheme, reduced_motion="reduce")
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else bad(scheme, "page error: " + str(e)))
            await pg.goto(U + "/"); await pg.wait_for_selector("#pw")
            for x in await pg.evaluate(AUDIT):
                bad(f"{scheme} sign-in", x)
            await pg.fill("#pw", pw); await pg.click("button[type=submit]"); await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(800)
            return pg

        # something to look at: a project, a chat with an answer, and a task waiting for its plan to be approved
        pg = await login()
        proj = (await pg.evaluate(POST, ["/api/projects", {"name": "Accessibility check"}]))["id"]
        said = []
        await pg.expose_function("a11ySaid", lambda s: said.append(s))
        await pg.evaluate("() => { new MutationObserver(() => { const t = document.getElementById('sr-status').textContent; if (t) a11ySaid(t); }).observe(document.getElementById('sr-status'), {childList: true, characterData: true, subtree: true}); }")
        await pg.evaluate("location.hash = '#/chat'"); await pg.wait_for_selector("#chat-text")
        await pg.fill("#chat-text", "Write a short Python function that adds two numbers."); await pg.keyboard.press("Control+Enter")
        await pg.wait_for_selector(".chat-answer[data-mid] .chat-text", timeout=60000); await pg.wait_for_timeout(600)
        chat = pg.url.split("#/chat/")[-1].split("?")[0]
        if not any(s.startswith("Answer: ") for s in said):
            bad("screen reader", f"the finished answer is not announced: {said}")
        if len(said) > 6:
            bad("screen reader", f"{len(said)} announcements for one answer: {said[:8]}")
        await pg.evaluate("toast('A short message')"); await pg.wait_for_timeout(200)
        if "A short message" not in said:
            bad("screen reader", "a toast is not announced")
        await pg.evaluate("location.hash = '#/chat'"); await pg.wait_for_selector(".chat-hello"); await pg.click('#pj-mode [data-mode="task"]')
        await pg.fill("#chat-text", "Write hello.py that prints hello world."); await pg.click("#chat-send")
        await pg.wait_for_selector(".pj-tline", timeout=30000)
        task = await pg.evaluate("fetch('/api/tasks').then((r) => r.json()).then((l) => (l.tasks || l)[0].id)")

        # a pinned project with a task that waits for you: amber words in the sidebar, on the project's card and on its page
        await pg.evaluate(POST, ["/api/projects/" + proj, {"pinned": True}])
        wait = (await pg.evaluate(POST, ["/api/tasks", {"prompt": "Write a dice roller CLI in Python", "project": proj}]))["id"]
        await pg.wait_for_function("(id) => fetch('/api/tasks/' + id).then((r) => r.json()).then((t) => ['awaiting_approval', 'awaiting_answers'].includes(t.status))", arg=wait, timeout=60000)
        await pg.wait_for_selector("#side-pins .side-pin-n", timeout=15000)

        PAGES = ["#/chat", f"#/chat/{chat}", "#/projects", f"#/projects/{proj}", f"#/tasks/{task}/full", "#/nodes", "#/models",
                 "#/skills", "#/scheduled", "#/spending", "#/users", "#/artifacts", "#/cad", "#/image"]

        async def look(scheme):
            pg = await login(scheme)
            async def audit(where):
                found = await pg.evaluate(AUDIT)
                if "no top heading" in found:  # a task or chat still loading has no title yet
                    await pg.wait_for_timeout(2000); found = await pg.evaluate(AUDIT)
                for x in found:
                    bad(f"{scheme} {where}", x)
            for r in PAGES:
                await pg.evaluate("(h) => { location.hash = h; }", r); await pg.wait_for_timeout(700); await audit(r.split("_")[0])
            await pg.evaluate("location.hash = '#/settings'"); await pg.wait_for_timeout(700)
            for s in await pg.evaluate("[...document.querySelectorAll('#set-nav a[data-sec]')].map((a) => a.dataset.sec)"):
                await pg.evaluate("(s) => { document.querySelector(`#set-nav a[data-sec=${s}]`).click(); document.querySelectorAll('section[data-page=settings] details').forEach((d) => { d.open = true; }); }", s)
                await pg.wait_for_timeout(120); await audit("settings/" + s)
            await pg.evaluate("location.hash = '#/nodes'"); await pg.wait_for_selector(".nv-row")
            await pg.click('[data-node-view="settings"]'); await pg.wait_for_timeout(400); await audit("nodes settings"); await pg.click('[data-node-view="list"]')
            await pg.click('#nodes [data-act="node-detail"]:is(button)'); await pg.wait_for_timeout(300); await audit("node details")
            # modal-job and modal-pj-file get their title, and modal-nset its contents, from what opens them
            for m in await pg.evaluate("[...document.querySelectorAll('.overlay[id]')].map((o) => o.id).filter((id) => !['modal-nset', 'modal-job', 'modal-pj-file'].includes(id))"):
                await pg.evaluate("(m) => openModal(m)", m); await audit(m)
                await pg.evaluate("(m) => document.getElementById(m).classList.add('hidden')", m)
            await pg.context.close()

        async def keys():
            pg = await login()
            focus = lambda: pg.evaluate(FOCUS)
            press = pg.keyboard.press

            async def want(what, *parts):
                f = await focus()
                if not all(x in f for x in parts):
                    bad("keyboard", f"{what}: the focus is on '{f}', wanted {parts}")

            async def tab_to(js, limit=80):
                """Tab until the focused element matches the selector; False when it never does."""
                for _ in range(limit):
                    await press(TAB)
                    if await pg.evaluate("(s) => !!document.activeElement && document.activeElement.matches(s)", js):
                        return True
                return False
            # the skip link is the first stop and moves past the sidebar
            await pg.goto(U + "/#/models"); await pg.reload(); await pg.wait_for_selector("#model-add-btn"); await pg.wait_for_timeout(800)
            await press(TAB); await want("first Tab", "#skip-link"); await press("Enter"); await want("skip link", "main#content")
            await press(TAB)
            if not await pg.evaluate("document.getElementById('content').contains(document.activeElement)"):
                bad("keyboard", "Tab after the skip link leaves the content: " + await focus())
            # tabs take arrow keys
            await pg.focus("#madd-t-cat"); await press("ArrowRight"); await want("arrow in tabs", "#madd-t-hf")
            if await pg.locator("#madd-hf.hidden").count():
                bad("keyboard", "an arrow key did not open the next tab")
            # the current page is marked
            if await pg.locator('.side-row[aria-current="page"][data-tab="models"]').count() != 1:
                bad("screen reader", "the sidebar does not mark the current page")
            # the node list redraws every few seconds: the focus stays, and Details opens, takes the focus, closes and gives it back
            await pg.evaluate("location.hash = '#/nodes'"); await pg.wait_for_selector(".nv-row")
            if not await tab_to('#nodes [data-act="node-detail"]'):
                bad("keyboard", "Tab never reaches a node's Details")
            for i in range(3):
                await pg.evaluate("(i) => { state.nodes[0].heartbeat.cpu_pct = 11 + i * 7; renderNodes(); }", i)
            await want("the node list redrew", "node-detail")
            await press("Enter"); await want("node details open", "nd-x"); await press("Escape"); await want("node details closed", "node-detail")
            # with a problem to fix, the dense list shows Fix in place of Details: the name still opens them
            dense = await pg.evaluate("""() => { const n = structuredClone(state.nodes[0]); n.online = false; n.can_wake = true; const d = document.createElement('div'); d.innerHTML = nodeRow(n, true);
              return [...d.querySelectorAll('button')].map((x) => x.dataset.act); }""")
            if "node-detail" not in dense or "wake" not in dense:
                bad("keyboard", f"a sleeping node's row has no way to its details: {dense}")
            # a job row opens its job
            if await pg.locator("#jobs tr[data-act=open-job]").count():
                await pg.focus("#jobs tr[data-act=open-job] button"); await press("Enter"); await pg.wait_for_selector("#modal-job:not(.hidden)")
                await press("Escape"); await want("job closed", "row-btn")
            # a dialog takes the focus, keeps Tab inside and gives the focus back
            await pg.focus("#btn-add"); await press("Enter"); await pg.wait_for_selector("#modal-add:not(.hidden)")
            for _ in range(30):
                await press(TAB)
                if not await pg.evaluate("document.getElementById('modal-add').contains(document.activeElement)"):
                    bad("keyboard", "Tab leaves the Add node dialog: " + await focus()); break
            await press("Escape"); await want("Add node closed", "#btn-add")
            # menus: Enter opens, the first item has the focus, arrows move, Esc closes and gives the focus back
            for btn, menu in (("#new-btn", "#new-menu"), ("#acct-btn", "#acct-menu")):
                await pg.focus(btn); await press("Enter"); await pg.wait_for_selector(menu + ":not(.hidden)"); await pg.wait_for_timeout(100)
                if not await pg.evaluate("(m) => document.querySelector(m).contains(document.activeElement)", menu):
                    bad("keyboard", f"{menu} opens without taking the focus: " + await focus())
                first = await focus(); await press("ArrowDown")
                if await focus() == first:
                    bad("keyboard", f"{menu}: the down arrow does not move")
                await press("Escape"); await want(menu + " closed", btn)
                if await pg.locator(menu + ":not(.hidden)").count():
                    bad("keyboard", f"Esc leaves {menu} open")
            await pg.evaluate("(c) => { location.hash = '#/chat/' + c; }", chat); await pg.wait_for_selector(".chat-answer[data-mid] .chat-acts")
            for btn, menu in (("#chat-plus", "#chat-plus-menu"), ("#chat-more", ".ctx-menu:not(.hidden)")):
                await pg.focus(btn); await press("Enter"); await pg.wait_for_timeout(200)
                if not await pg.evaluate("(m) => { const e = document.querySelector(m); return !!e && e.contains(document.activeElement); }", menu):
                    bad("keyboard", f"{btn} opens its menu without giving it the focus: " + await focus())
                await press("Escape"); await want(btn + " menu closed", btn)
            # Esc closes one layer: the dialog opened last, then the one under it
            await pg.evaluate("() => { openModal('modal-add'); openModal('modal-best'); }"); await press("Escape")
            if not await pg.evaluate("() => $('modal-best').classList.contains('hidden') && !$('modal-add').classList.contains('hidden')"):
                bad("keyboard", "Esc does not close just the dialog on top")
            await press("Escape"); await pg.wait_for_timeout(100)
            if await pg.locator(".overlay:not(.hidden)").count():
                bad("keyboard", "a second Esc leaves the lower dialog open")
            # the Enter that picks a word in a Japanese or Chinese keyboard does not send (Safari marks it only with key code 229)
            await pg.fill("#chat-text", "nihongo")
            await pg.evaluate("() => { const e = new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }); Object.defineProperty(e, 'keyCode', { value: 229 }); $('chat-text').dispatchEvent(e); }")
            await pg.wait_for_timeout(200)
            if await pg.input_value("#chat-text") != "nihongo":
                bad("keyboard", "Enter while choosing a word sends the message")
            await pg.fill("#chat-text", "")
            # the order of the Auto planner: a moved row keeps the focus
            await pg.evaluate("location.hash = '#/settings'"); await pg.wait_for_timeout(500)
            await pg.evaluate("document.querySelector('#set-nav a[data-sec=tasks]').click()")
            if await pg.locator("#set-autoorder [data-ao-move]:visible").count():
                row = await pg.evaluate("document.querySelector('#set-autoorder [data-ao-row]').dataset.aoRow")
                await pg.locator('#set-autoorder [data-ao-move="1"]').first.focus(); await press("Enter")
                at = await pg.evaluate("(document.activeElement.closest('[data-ao-row]') || {dataset: {}}).dataset.aoRow")
                if at != row:
                    bad("keyboard", f"moving a planner down leaves the focus on {at}, wanted {row}")
            await pg.context.close()

        async def clicks():
            pg = await login()
            # a click on something that redraws between press and release still counts
            await pg.evaluate("location.hash = '#/nodes'"); await pg.wait_for_selector(".nv-row"); await pg.wait_for_timeout(300)
            await pg.evaluate("() => { applyPushed = () => {}; }")
            box = await pg.locator('#nodes [data-act="node-detail"]:is(button)').first.bounding_box()
            await pg.mouse.move(box["x"] + box["width"] / 2, box["y"] + box["height"] / 2); await pg.mouse.down()
            await pg.evaluate("() => { state.nodes[0].heartbeat.cpu_pct = 71; renderNodes(); }"); await pg.mouse.up(); await pg.wait_for_timeout(300)
            if await pg.locator("#node-drawer.hidden").count():
                bad("mouse", "a click is lost when the list redraws while the button is pressed")
            if not await pg.locator("#nodes .w71").count():
                bad("mouse", "the redraw that waited for the click never came")
            # a list that was opened is not redrawn under the pointer; the rest of the page goes on, and the panel follows once it is left
            pick = pg.locator("#node-drawer select").first
            if await pick.count():
                await pick.evaluate("(s) => { window.__pick = s; s.focus(); s.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true, button: 0 })); }")
                await pg.evaluate("() => { state.nodes[0].heartbeat.cpu_pct = 33; renderNodes(); }")
                if not await pg.evaluate("() => window.__pick.isConnected"):
                    bad("mouse", "an open list in the node details is redrawn, which closes it")
                if not await pg.locator("#nodes .w33").count():
                    bad("mouse", "the node list stops redrawing while a list in the details is open")
                await pg.keyboard.press(TAB); await pg.wait_for_timeout(200)
                if await pg.evaluate("() => window.__pick.isConnected"):
                    bad("mouse", "the node details do not catch up after the list was left")
            else:
                bad("mouse", "no list in the node details to try")
            await pg.reload(); await pg.wait_for_selector("#side", state="attached")  # state pushes, held above so that none hides the redraw, are back
            # a setting changed while the page reloads the saved values keeps the change
            await pg.evaluate("location.hash = '#/settings'"); await pg.wait_for_selector("#set-nav a[data-sec=upd]"); await pg.wait_for_timeout(600)
            await pg.click("#set-nav a[data-sec=upd]")
            async def slow(route):
                if route.request.method == "GET":
                    await asyncio.sleep(1)
                await route.continue_()
            await pg.route("**/api/settings", slow)
            was = await pg.is_checked("#set-ghauto")
            await pg.evaluate("() => { loadSettings(); }"); await pg.click("#set-ghauto"); await pg.wait_for_timeout(2000)
            if await pg.is_checked("#set-ghauto") == was or await pg.locator(".sb-bar.hidden").count():
                bad("settings", "a change made while the saved values load is undone")
            await pg.context.close()

        async def phone():
            pg = await login(width=390, height=844)
            await pg.evaluate("location.hash = '#/nodes'"); await pg.wait_for_selector(".nv-row"); await pg.wait_for_timeout(400)
            inside = "document.getElementById('side').contains(document.activeElement)"
            await pg.evaluate("document.activeElement.blur()")
            for _ in range(12):
                await pg.keyboard.press(TAB)
                if await pg.evaluate(inside):
                    bad("phone", "Tab walks through the closed drawer"); break
            await pg.focus("#side-open"); await pg.keyboard.press("Enter"); await pg.wait_for_timeout(300)
            if await pg.get_attribute("#side-open", "aria-expanded") != "true":
                bad("phone", "the menu button does not say the drawer is open")
            for _ in range(3):
                await pg.keyboard.press(TAB)
            if not await pg.evaluate(inside):
                bad("phone", "Tab does not reach the open drawer")
            for x in await pg.evaluate(AUDIT):
                bad("phone drawer", x)
            await pg.keyboard.press("Escape"); await pg.wait_for_timeout(300)
            if await pg.evaluate(FOCUS) and "side-open" not in await pg.evaluate(FOCUS):
                bad("phone", "closing the drawer does not give the focus back")
            await pg.context.close()

        await asyncio.gather(look("light"), look("dark"), keys(), clicks(), phone())
        await pg.evaluate("([p, t, c]) => Promise.all(['/api/projects/' + p, '/api/tasks/' + t, '/api/chats/' + c].map((u) => fetch(u, {method: 'DELETE', credentials: 'same-origin'})))", [proj, task, chat])
        await b.close()
    # the same thing on several pages is one problem: list it once with where it was seen
    by = {}
    for x in problems:
        w, _, what = x.partition(": "); by.setdefault(what, []).append(w)
    print("\n".join(f"{what}  @ {', '.join(dict.fromkeys(w))[:160]}" for what, w in by.items()) or f"a11y ({BROWSER}): ok")
    sys.exit(1 if problems else 0)
asyncio.run(main())
