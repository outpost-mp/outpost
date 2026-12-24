# What a page gets while nothing happens and while nobody looks at it (state_stream.go, app.js): the changes the stream
# sends add up to exactly what /api/state says; a tab in the background asks for the slower stream and draws nothing;
# back in front it shows at once what happened meanwhile.
import asyncio, os, time
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(r => r.json())"
# the parts of the state that differ between the page and the controller; [] when it has all of it as it is now
DIFFERS = """async () => {
  const flat = (v) => v && typeof v === 'object' ? (Array.isArray(v) ? v.map(flat) : Object.fromEntries(Object.keys(v).sort().map((k) => [k, flat(v[k])]))) : v;
  const s = await (await fetch('/api/state')).json(), b = stateBase || {};
  return [...new Set([...Object.keys(s), ...Object.keys(b)])].filter((k) => JSON.stringify(flat(s[k])) !== JSON.stringify(flat(b[k])));
}"""
HIDE = """(on) => {
  Object.defineProperty(document, 'hidden', {configurable: true, get: () => on});
  Object.defineProperty(document, 'visibilityState', {configurable: true, get: () => on ? 'hidden' : 'visible'});
  document.dispatchEvent(new Event('visibilitychange'));
}"""

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1600, "height": 900})
        pg = await ctx.new_page()
        errors, streams, run = [], [], int(time.time())
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        pg.on("request", lambda r: streams.append(r.url) if "/api/state/events" in r.url else None)

        async def until(what, fn, secs):
            t0, v = time.time(), None
            while time.time() - t0 < secs:
                v = await fn()
                if v is True:
                    return time.time() - t0
                await pg.wait_for_timeout(100)
            raise AssertionError(f"{what}: {v}")

        async def same():
            return await pg.evaluate(DIFFERS) or True

        async def listed(name):
            return await pg.evaluate("(n) => document.body.innerText.includes(n)", name)

        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")
        await pg.goto(U + "/#/projects")
        await until("the page's state is not the controller's", same, 15)

        # changes: a project (a list of its own), a node's labels (its record in the state, and the list of all labels)
        other = await ctx.new_page(); await other.goto(U + "/#/settings")
        await other.evaluate(POST, ["/api/projects", {"name": f"Seen in front {run}"}])
        node = (await other.evaluate("() => fetch('/api/state').then(r => r.json())"))["nodes"][0]
        await until("a new project is not listed", lambda: listed(f"Seen in front {run}"), 4)
        for labels in (["idle-tab"], node.get("labels") or []):
            await other.evaluate(POST, ["/api/nodes/" + node["id"] + "/settings", {"labels": labels}])
            await until("after a change the page's state is not the controller's", same, 15)
        assert len(streams) >= 1 and all("quiet" not in s for s in streams), streams

        # in the background: the slower stream, and nothing is drawn
        await pg.evaluate(HIDE, True)
        async def quiet(): return "quiet=1" in streams[-1]
        await until("no slower stream in the background", quiet, 9)
        await pg.evaluate("() => { window._drawn = []; new MutationObserver((l) => { l.filter((m) => m.type !== 'attributes' || m.oldValue !== m.target.getAttribute(m.attributeName)).forEach((m) => window._drawn.push(m.type + ' ' + (m.target.id || m.target.className || m.target.nodeName) + ' ' + (m.attributeName || ''))); }).observe(document.body, {subtree: true, childList: true, attributes: true, attributeOldValue: true, characterData: true}); }")
        await other.evaluate(POST, ["/api/projects", {"name": f"Made meanwhile {run}"}])
        await pg.wait_for_timeout(12000)
        drawn = await pg.evaluate("() => window._drawn")
        assert not drawn, f"a page in the background was drawn: {drawn}"
        assert not await listed(f"Made meanwhile {run}")

        # back in front
        await pg.evaluate(HIDE, False)
        took = await until("back in front the page is still old", lambda: listed(f"Made meanwhile {run}"), 3)
        assert "quiet" not in streams[-1], streams[-1]
        await until("back in front the page's state is not the controller's", same, 15)

        # a short look at another tab changes nothing
        n = len(streams)
        await pg.evaluate(HIDE, True); await pg.wait_for_timeout(1500); await pg.evaluate(HIDE, False); await pg.wait_for_timeout(5000)
        assert len(streams) == n, "a short look elsewhere opened a new stream"
        assert not errors, errors
        print(f"ok (up to date {took:.1f} s after coming back)")
        await b.close()
asyncio.run(main())
