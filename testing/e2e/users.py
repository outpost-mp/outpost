# Users: the admin adds a user and gets a one-time link; the new user opens it, chooses a password and lands in the
# app as a plain user (no Users link, name shown); the sign-in page then asks for a name; the link works once; the
# admin disables the user, who is signed out. Screenshots go to $OUTPOST_E2E_DIR/shots/users/ (light, dark, phone).
import asyncio, os, time
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
S = E + "shots/users/"
os.makedirs(S, exist_ok=True)
NAME = "Robin" + str(int(time.time()) % 100000)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        errors = []
        for scheme, vw, vh in [("light", 1440, 900), ("dark", 1440, 900), ("light", 390, 844)]:
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": vw, "height": vh}, color_scheme=scheme)
            pg = await ctx.new_page(); pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
            await pg.goto(U + "/")
            await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("#login-form button[type=submit]")
            await pg.wait_for_selector("#side-tasks")
            await pg.wait_for_selector("#nav-users:not(.hidden)", state="attached")
            await pg.goto(U + "/#/users"); await pg.wait_for_selector("#us-form")
            name = NAME + scheme[0] + str(vw)
            await pg.fill("#us-name", name); await pg.click("#us-form button[type=submit]")
            await pg.wait_for_selector("#us-url")
            link = await pg.input_value("#us-url")
            assert "/#/invite/" in link, link
            await pg.wait_for_selector(f"#us-list >> text={name}")
            await pg.screenshot(path=S + f"users-{scheme}-{vw}.png")
            # the new user opens the link in a fresh browser context
            c2 = await b.new_context(ignore_https_errors=True, viewport={"width": vw, "height": vh}, color_scheme=scheme)
            p2 = await c2.new_page(); p2.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
            await p2.goto(link); await p2.wait_for_selector("#invite:not(.hidden)")
            assert name in await p2.inner_text("#invite-hello")
            await p2.screenshot(path=S + f"invite-{scheme}-{vw}.png")
            await p2.fill("#iv-new", "robins password"); await p2.fill("#iv-new2", "robins password")
            await p2.click("#invite-form button[type=submit]")
            await p2.wait_for_selector("#side-tasks")
            await p2.wait_for_function("() => document.getElementById('acct-name').textContent.length > 0")
            assert name in await p2.inner_text("#acct-name")
            assert await p2.locator("#nav-users:not(.hidden)").count() == 0, "a plain user sees the Users link"
            me = await p2.evaluate("() => fetch('/api/me').then(r => r.json())")
            assert me["role"] == "user", me
            assert (await p2.evaluate("() => fetch('/api/users').then(r => r.status)")) == 403
            await p2.goto(U + "/#/users"); await p2.wait_for_timeout(500)
            assert await p2.evaluate("() => location.hash") == "#/", "a plain user stayed on the Users page"
            # the link is single use
            p3 = await (await b.new_context(ignore_https_errors=True)).new_page()
            await p3.goto(link); await p3.wait_for_selector("#invite:not(.hidden)")
            await p3.wait_for_selector("text=expired or was already used")
            # sign in by name from a clean browser: the name field is there
            await p3.goto(U + "/#/"); await p3.reload(); await p3.wait_for_selector("#login:not(.hidden)")
            await p3.wait_for_selector("#login-name-row:not(.hidden)")
            await p3.fill("#login-name", name.lower()); await p3.fill("#pw", "robins password"); await p3.click("#login-form button[type=submit]")
            await p3.wait_for_selector("#side-tasks")
            # the admin disables the user: the signed-in browser is sent back to sign-in
            await pg.reload(); await pg.wait_for_selector("#us-list tbody tr")  # not the header row: it is hidden at phone width
            await pg.click(f"#us-list tr:has-text('{name}') [data-us=disable]")
            await pg.click("#confirm-ok, .modal button.danger, button:has-text('Disable'):visible >> nth=-1")
            await pg.wait_for_selector(f"#us-list tr:has-text('{name}') >> text=Disabled")
            st = await p2.evaluate("() => fetch('/api/me').then(r => r.status)")
            assert st == 401, st
            await pg.click("#us-audit-d summary"); await pg.wait_for_selector("#us-audit >> text=user.create")
            await ctx.close(); await c2.close()
        assert not errors, errors
        await b.close()
    print("users ok")
asyncio.run(main())
