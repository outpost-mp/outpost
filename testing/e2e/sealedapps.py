# Hermes and OpenClaw in the web UI: Settings, Integrations, and their buttons in the sidebar. The rig's controller is not
# a system service, so it says that they are not available here; after that the script answers /api/apps/... itself and
# walks each card through installing, running, updating, a failure and removal, for an admin and for an ordinary account.
# What the server side does is tested by sealed_test.go, and by hand on a machine with systemd.
import asyncio, json, os, re
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
V = {"id": "a1", "name": "1.1.1", "built": "2026-12-24T19:42:46Z"}
APPS = {"hermes": ("Hermes", 8446), "openclaw": ("OpenClaw", 8447)}


def acct(i, name, state="", opened="", size=0, error=""):
    a = {"id": i, "name": name, "state": state, "bytes": size}
    if opened: a["opened"] = opened
    if error: a["error"] = error
    return a


base = {"on": False, "auto": True, "missing": "", "web_error": "", "free": 212 << 30, "version": None, "prev": None, "newer": False,
        "checked": "0001-01-01T00:00:00Z", "check_error": "", "working": False, "job": None, "local_only": False, "accounts": [acct("admin", "admin"), acct("u1", "sam")]}


async def walk(cx, pg, id):
    name, port = APPS[id]
    now = {**base, "port": port}
    side = {"v": None}
    calls = []
    refuse = {"on": False}
    assert not await pg.is_visible(f"#side-{id}")

    # 1. the real answer of this controller
    await pg.goto(U + "/#/settings"); await pg.click("#set-nav [data-sec=integrations]")
    card = pg.locator(f"#ig-{id}")
    await card.get_by_text("Not available").wait_for()  # said on the closed card, which opens like the others
    if not await card.evaluate("e => e.open"):
        await card.locator("summary").click()
    await card.get_by_text("installed as a service").wait_for()
    assert await card.get_by_role("button", name=f"Install {name}").is_disabled()

    async def answer(route):
        r = route.request
        if refuse["on"] and r.method != "GET":
            return await route.fulfill(status=502, json={"error": "could not look for a new version: no route"})
        if r.method != "GET":
            body = json.loads(r.post_data or "{}")
            calls.append((r.method, r.url.split(f"/api/apps/{id}")[1], body))
            now.update(body)
            if r.url.endswith("/install"): now.update(working=True, job={"step": "Downloading", "done": 500 << 20, "total": 1448 << 20})
        await route.fulfill(json=now)

    async def state(route):
        r = await route.fetch()
        if r.status != 200: return await route.fulfill(response=r)
        v = await r.json()
        if "nodes" in v: v["apps"] = [side["v"]] if side["v"] else []
        await route.fulfill(response=r, json=v)
    await pg.route(f"**/api/apps/{id}**", answer)
    await pg.route("**/api/state*", state)
    shot = lambda n: pg.locator("#set-integrations").screenshot(path=E + f"chat/{id}-{n}.png")

    async def again(**kw):
        now.update(kw)
        await pg.evaluate("appsLoad()")

    # 2. install, with progress that moves by itself
    await again(missing="")
    await card.get_by_text("Not installed", exact=True).wait_for()
    await shot("install")
    await card.get_by_role("button", name=f"Install {name}").click()
    await card.get_by_text("Downloading…").wait_for()
    assert calls.pop()[:2] == ("POST", "/install")
    w = await card.locator(".hz-bar > i").evaluate("e => e.getBoundingClientRect().width / e.parentNode.getBoundingClientRect().width")
    assert 0.3 < w < 0.4, w
    await shot("downloading")
    now.update(working=False, job=None, on=True, version=V, checked="2026-12-27T07:14:00Z",
               accounts=[acct("admin", "admin", "running", "2026-12-27T09:00:00Z", 310 << 20), acct("u1", "sam", "failed", "2026-12-26T09:00:00Z", 120 << 20, f"{name} stopped by itself."), acct("u2", "kim")])
    side["v"] = {"id": id, "name": name, "port": port, "needs_ctx": 64000, "most_ctx": 131072}
    await card.get_by_text("Version 1.1.1").wait_for()  # the card asked again without a click
    await card.get_by_text("Up to date").wait_for()
    await card.get_by_text("Did not start").wait_for()
    await shot("on")
    assert await card.locator("tr", has_text="kim").count() == 0, "somebody without a copy is listed as if they had one"
    assert await card.locator("[data-app-not]").inner_text() == "Not opened yet: kim."

    # 3. each switch and button sends what it says
    await card.get_by_label(f"Update {name} at night").uncheck()
    await pg.get_by_text(f"{name} updates only when you say so").wait_for()
    assert calls.pop() == ("POST", "/settings", {"auto": False})
    await card.locator("tr", has_text="sam").get_by_role("button", name="Restart").click()
    await pg.get_by_text(f"{name} restarts").wait_for()
    assert calls.pop()[1] == "/accounts/u1/restart"
    await card.locator("tr", has_text="sam").get_by_role("button", name="Delete data…").click()
    await pg.get_by_text(f"Delete everything sam's {name} keeps?").wait_for()
    await pg.keyboard.press("Escape")
    await pg.get_by_text(f"Delete everything sam's {name} keeps?").wait_for(state="hidden")
    assert not calls, calls
    assert await card.locator("tr", has_text="kim").get_by_role("button").count() == 0
    says = pg.get_by_text(f"{name} is up to date")
    refuse["on"] = True
    await card.get_by_role("button", name="Check now").click()
    await pg.get_by_text("could not look for a new version").first.wait_for()
    await pg.wait_for_timeout(300)
    assert not await says.count(), "up to date after a check that failed"
    refuse["on"] = False
    await card.get_by_role("button", name="Check now").click()
    await says.wait_for()
    assert [c[1] for c in calls] == ["/check"], calls
    calls.clear()
    await again(newer=True)
    await card.get_by_role("button", name="Update now").wait_for()
    await again(newer=False, job={"error": f"{name} 1.2 did not start for everyone, so Outpost went back to 1.1.1."})
    await card.get_by_text("went back to 1.1.1").wait_for()
    await shot("went-back")
    await card.get_by_role("button", name=f"Remove {name}…").click()
    await pg.get_by_role("button", name=f"Remove {name}", exact=True).click()
    await pg.get_by_text(f"{name} is removed").wait_for()
    assert calls.pop()[:2] == ("DELETE", "")

    # 4. the sidebar button opens the other port in a tab of its own, and says so first when no model is big enough
    link = pg.locator(f"#side-{id}")
    await link.wait_for(state="visible")
    zone = next(c["value"] for c in await cx.cookies() if c["name"] == "__Host-outpost_zone")
    assert zone == await pg.evaluate("Intl.DateTimeFormat().resolvedOptions().timeZone"), zone
    assert await link.get_attribute("href") == f"https://127.0.0.1:{port}/" and await link.get_attribute("target") == "_blank"
    side["v"] = {"id": id, "name": name, "port": port, "needs_ctx": 64000, "most_ctx": 32768}
    while await pg.evaluate("(state.apps[0] || {}).most_ctx") != 32768: await asyncio.sleep(0.2)
    n = len(cx.pages)
    await link.click()
    await pg.get_by_text(f"{name} needs a model with more context").wait_for()
    await pg.screenshot(path=E + f"chat/{id}-context.png")
    assert len(cx.pages) == n
    await pg.keyboard.press("Escape")
    side["v"] = None
    await link.wait_for(state="hidden")

    # 5. found by the search in Settings
    await pg.fill("#set-q", id)
    await pg.wait_for_timeout(300)
    assert await card.is_visible()
    await pg.fill("#set-q", "")

    # 6. an ordinary account: its own {name}, no switches
    await pg.evaluate("me.role = 'user'")
    await again(job=None, on=True, accounts=[acct("u1", "sam", "running", "2026-12-27T09:00:00Z")])
    await card.get_by_role("link", name="Open").wait_for()
    assert await card.locator("input, [data-app-act=remove], [data-app-act=install]").count() == 0
    await shot("account")
    await pg.evaluate("me.role = 'admin'")

    # 7. on a phone nothing sticks out
    await pg.set_viewport_size({"width": 390, "height": 844})
    await again(accounts=[acct("admin", "admin", "running", "2026-12-27T09:00:00Z", 310 << 20), acct("u1", "a-rather-long-account-name", "failed", "2026-12-26T09:00:00Z", 120 << 20, f"{name} stopped by itself. Its last lines: something/very/long/without/any/space/in/it/at/all.py"), acct("u2", "kim")])
    await pg.wait_for_timeout(200)
    wide = await pg.evaluate(f"[...document.querySelectorAll('#ig-{id} *')].filter(e => e.getBoundingClientRect().right > innerWidth + 1).map(e => e.outerHTML.slice(0, 80))")
    await shot("phone")
    assert not wide, wide
    await pg.unroute("**/api/state*")
    await pg.unroute(f"**/api/apps/{id}**")
    await pg.set_viewport_size({"width": 1360, "height": 1000})


async def main():
    os.makedirs(E + "chat", exist_ok=True)
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        cx = await b.new_context(ignore_https_errors=True, viewport={"width": 1360, "height": 1000}, color_scheme=os.environ.get("SCHEME", "light"))
        pg = await cx.new_page()
        await pg.add_init_script("delete window.EventSource")  # then the page asks for its state, and the answer can be changed below
        errors = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")
        await pg.goto(U + "/#/settings"); await pg.click("#set-nav [data-sec=integrations]")
        assert not await pg.evaluate("[...document.querySelectorAll('#set-integrations details')].filter(d => d.open).length"), "a card starts open"
        for id in APPS: await walk(cx, pg, id)

        # Home Assistant's steps are beside it, folded
        ha = pg.locator("#ig-ha"); await ha.locator("summary").click()
        await ha.get_by_role("link", name="Open the guide").wait_for()
        await ha.screenshot(path=E + "chat/apps-ha.png")
        # an ordinary account is not told to do an admin's steps
        step = ha.get_by_text("Ask an admin to load a model")
        assert not await step.is_visible()
        await pg.evaluate("document.body.classList.add('is-user')")
        assert await step.is_visible() and not await ha.get_by_text("HTTPS certificate").is_visible()
        assert not await ha.get_by_role("link", name="Connections").count()
        await pg.evaluate("document.body.classList.remove('is-user')")

        assert not errors, errors
        await b.close()
    print("sealedapps: ok")


asyncio.run(main())
