"""A certificate other apps trust: an administrator makes the controller's own certificate authority in Settings,
the node stays connected through the swap, and a program that checks certificates the usual way (Python, as Home
Assistant does) connects with nothing but the downloaded outpost-ca.crt. A second press issues again from the same
authority, and the first download is still right. Leaves the rig on the issued certificate, which the other scripts
accept. Screenshots: $OUTPOST_E2E_DIR/shots/trustcert/ (light, dark, phone, and the setup step).
Run after `sh testing/e2e/run.sh up`."""
import asyncio, json, os, socket, ssl, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
S = E + "shots/trustcert/"
os.makedirs(S, exist_ok=True)
bad = []


def check(ok, what):
    if not ok: bad.append(what); print("FAIL:", what)


def connects(cafile, name):
    """Whether a program that trusts only cafile (None: the usual public authorities) accepts the controller as name."""
    ctx = ssl.create_default_context(cafile=cafile)
    try:
        with socket.create_connection(("127.0.0.1", 18460), timeout=5) as raw, ctx.wrap_socket(raw, server_hostname=name):
            return True
    except (ssl.SSLError, ssl.CertificateError):
        return False


async def until(pg, js, what, ms=8000):
    for _ in range(ms // 100):
        if await pg.evaluate(js): return True
        await pg.wait_for_timeout(100)
    check(False, what); return False


async def card(ctx, shot=None):
    pg = await ctx.new_page()
    pg.on("pageerror", lambda e: None if console_noise(str(e)) else check(False, "page error: " + str(e)))
    await pg.goto(U + "/#/settings")
    await until(pg, "!!(typeof settings !== 'undefined' && settings && state && me.name)", "Settings did not load")
    await pg.evaluate("document.querySelector('#set-nav a[data-sec=sec]').click()")
    await pg.evaluate("document.querySelectorAll('details.set-adv').forEach((d) => { if (d.querySelector('#tls-ca')) d.open = true; })")
    await until(pg, "!!document.querySelector('#tls-ca-issue')", "the certificate card did not draw")
    await pg.locator("#tls-ca").scroll_into_view_if_needed()
    if shot: await pg.screenshot(path=S + shot)
    return pg


async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox"])
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 900})
        ctx.set_default_timeout(8000)
        pw = open(E + "pw.txt").read().strip()
        r = await ctx.request.post(U + "/api/login", data=json.dumps({"password": pw}), headers={"content-type": "application/json"})
        assert r.ok, "sign-in: %d" % r.status

        async def get(path): return await (await ctx.request.get(U + path)).json()
        async def online(): return sorted(n["id"] for n in (await get("/api/state"))["nodes"] if n.get("online"))

        before = await get("/api/tls")
        nodes = await online()
        check(len(nodes) >= 1, "the rig's node is not online at the start")
        fresh = not (before.get("authority") or {}).get("in_use")
        if fresh:
            check(not connects(None, "127.0.0.1"), "the certificate Outpost made for itself was accepted without any file")

        pg = await card(ctx, "1-before-light.png" if fresh else None)
        check("127.0.0.1" in await pg.input_value("#tls-names"), "the address in the browser is not suggested: " + await pg.input_value("#tls-names"))
        await pg.fill("#tls-names", "127.0.0.1, localhost outpost.example.local")
        await pg.click("#tls-ca-issue")
        await pg.click("#ask-yes")
        for _ in range(80):  # the page loads again by itself after the swap
            if (await get("/api/tls"))["fingerprint"] != before["fingerprint"]: break
            await asyncio.sleep(0.1)
        await pg.close()
        pg = await card(ctx)
        check("Issue again" in await pg.inner_text("#tls-ca-issue"), "the card did not change to the issued state")
        after = await get("/api/tls")
        check(after["fingerprint"] != before["fingerprint"] and after["authority"].get("in_use") is True, "no certificate was issued")
        check(sorted(after["names"]) == ["127.0.0.1", "localhost", "outpost.example.local"], "names in the certificate: %s" % after["names"])

        # The download, as the link in the card gives it, and a program that holds nothing else.
        async with pg.expect_download() as d:
            await pg.click("#tls-ca a[download]")
        ca = S + "outpost-ca.crt"
        await (await d.value).save_as(ca)
        pem = open(ca).read()
        check(pem.startswith("-----BEGIN CERTIFICATE-----") and "PRIVATE" not in pem, "the download is not one certificate")
        for name in ("127.0.0.1", "localhost", "outpost.example.local"):
            check(connects(ca, name), "Python with only outpost-ca.crt refuses the controller as " + name)
        check(not connects(ca, "other.example.local"), "a name the certificate does not hold was accepted")
        check(not connects(None, "127.0.0.1"), "accepted without the file")

        # The node was handed over: still connected, and nobody is waiting.
        await pg.wait_for_timeout(3000)
        check(await online() == nodes, "a node dropped out at the swap: %s, was %s" % (await online(), nodes))
        check(not (await get("/api/tls")).get("needs_repin"), "a node is still waiting for the new certificate")

        # A name outside what the authority may vouch for is refused, and says what to do.
        r = await ctx.request.post(U + "/api/tls/authority", data=json.dumps({"names": ["127.0.0.1", "outpost.example.com"]}), headers={"content-type": "application/json"})
        check(r.status == 400 and "make a new authority" in (await r.text()), "a name outside the limits: %d %s" % (r.status, await r.text()))

        # Issued again: the first download is still right.
        await pg.close()
        pg = await card(ctx, "2-issued-light.png")  # also the picture for the docs: before the damage below
        await pg.click("#tls-ca-issue"); await pg.click("#ask-yes")
        for _ in range(80):
            if (await get("/api/tls"))["fingerprint"] != after["fingerprint"]: break
            await pg.wait_for_timeout(100)
        check((await get("/api/tls"))["fingerprint"] != after["fingerprint"], "issuing again made no new certificate")
        check(connects(ca, "127.0.0.1"), "after issuing again the first outpost-ca.crt is refused")
        await pg.wait_for_timeout(3000)
        check(await online() == nodes, "a node dropped out at the second swap")
        await pg.close()

        # The authority's files damaged beyond their copies: the controller serves as before, and the card's one
        # button makes a new authority (it used to ask for one and offer no way to it).
        if os.path.exists(E + "ctl/ca.key"):
            now = (await get("/api/tls"))["fingerprint"]
            for f in ("ca.crt", "ca.key", "ca.crt.bak", "ca.key.bak"):
                open(E + "ctl/" + f, "w").write("junk")
            pg = await card(ctx)
            check("damaged" in await pg.inner_text("#tls-ca"), "damaged files are not mentioned")
            check((await pg.inner_text("#tls-ca-issue")).strip() == "Make a new authority", "damaged files: the button says " + await pg.inner_text("#tls-ca-issue"))
            await pg.click("#tls-ca-issue"); await pg.click("#ask-yes")
            for _ in range(80):
                if (await get("/api/tls"))["fingerprint"] != now: break
                await asyncio.sleep(0.1)
            t = await get("/api/tls")
            check(t["fingerprint"] != now and t["authority"].get("in_use") is True and not t["authority"].get("damaged"), "no new authority after damage: %s" % t["authority"])
            await pg.close()
            await asyncio.sleep(3)
            check(await online() == nodes, "a node dropped out at the new authority")
            check(not connects(ca, "127.0.0.1"), "the old outpost-ca.crt is still accepted after a new authority")

        # The same card dark, at phone width, and the setup step.
        dark = await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 900}, color_scheme="dark", storage_state=await ctx.storage_state())
        await (await card(dark, "3-issued-dark.png")).close()
        phone = await b.new_context(ignore_https_errors=True, viewport={"width": 390, "height": 844}, storage_state=await ctx.storage_state())
        await (await card(phone, "4-issued-phone.png")).close()
        # The setup step that offers the same thing, as a controller without an authority shows it.
        wz = await ctx.new_page()
        await wz.route("**/api/tls", lambda r: r.fulfill(json={**before, "authority": {"present": False}}) if r.request.method == "GET" else r.fallback())
        await wz.goto(U + "/#/settings")
        await until(wz, "!!(typeof settings !== 'undefined' && settings && state && me.name)", "Settings did not load")
        await wz.evaluate("wizOpen(null, true)")
        await until(wz, "!!(typeof wiz !== 'undefined' && wiz && wiz.tls)", "the setup steps did not open")
        await wz.evaluate("wiz.step = 5; wiz.caOpen = true; wizRender()")
        if await until(wz, "!!document.querySelector('#wz-ca-names')", "the setup step does not offer the certificate"):
            await wz.locator("#wz-ca").scroll_into_view_if_needed()
            await wz.screenshot(path=S + "5-setup-step.png")
        await b.close()
    print("FAILED: %d" % len(bad) if bad else "trustcert: ok")
    sys.exit(1 if bad else 0)

asyncio.run(main())
