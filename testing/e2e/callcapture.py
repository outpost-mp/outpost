# Settings → Chat → Keep exact prompts (callcapture.go): off by default; turning it on asks first; a chat answer then
# shows "Exact prompt kept" with View, which opens the exact messages and the reply; Off removes what was kept.
# Shots (light, dark, phone) in $OUTPOST_E2E_DIR/shots/callcapture/.
import asyncio, json, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/callcapture/"
os.makedirs(S, exist_ok=True)
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(r => r.json())"
GET = "(u) => fetch(u).then(r => r.json())"

def check(c, msg):
    if not c: raise SystemExit("FAIL: " + msg)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None)
        first = True
        for scheme, vp in [("light", {"width": 1280, "height": 800}), ("dark", {"width": 1280, "height": 800}), ("phone", {"width": 390, "height": 800})]:
            ctx = await b.new_context(viewport=vp, ignore_https_errors=True, device_scale_factor=2)
            await ctx.add_init_script("try { localStorage.setItem('outpost.theme','%s') } catch (e) {}" % ("light" if scheme == "phone" else scheme))
            await ctx.request.post(U + "/api/login", data=json.dumps({"password": pw}), headers={"content-type": "application/json"})
            pg = await ctx.new_page()
            errors = []
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
            await pg.goto(U + "/#/settings"); await pg.wait_for_selector("#set-nav"); await pg.wait_for_timeout(1000)
            if first:
                await pg.evaluate(POST, ["/api/settings", {"keep_calls": 0}])
                await pg.reload(); await pg.wait_for_timeout(1000)
                check((await pg.evaluate(GET, "/api/settings"))["keep_calls"] == 0, "off by default")
            await pg.evaluate("document.querySelector('#set-nav a[data-sec=chat]').click()")
            await pg.focus("#set-calls"); await pg.select_option("#set-calls", "10")
            await pg.click(".sb-bar [data-sb=save]")
            await pg.wait_for_selector("#ask-yes", state="visible", timeout=5000)  # turning it on asks first
            await pg.click("#ask-yes")
            await pg.wait_for_function("() => settings && settings.keep_calls === 10", timeout=10000)
            # One chat answer.
            await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#chat-text")
            await pg.fill("#chat-text", "say hello in one line"); await pg.click("#chat-send")
            await pg.wait_for_selector("#chat-msgs > .chat-answer .calls-kept", timeout=60000); await pg.wait_for_timeout(500)
            await pg.screenshot(path=S + "answer-" + scheme + ".png")
            await pg.click("#chat-msgs > .chat-answer .calls-kept [data-calls] >> nth=-1")
            await pg.wait_for_selector("#modal-call:not(.hidden) pre.out")
            body = await pg.inner_text("#call-body")
            check("say hello in one line" in body and "Reply" in body, "viewer shows the prompt and reply: " + body[:300])
            await pg.wait_for_timeout(300)
            await pg.screenshot(path=S + "viewer-" + scheme + ".png")
            await pg.keyboard.press("Escape")
            # The list under the setting.
            await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(1200)
            await pg.evaluate("document.querySelector('#set-nav a[data-sec=chat]').click()")
            await pg.wait_for_selector("#set-calls-list table")
            await pg.locator("#set-calls-list").scroll_into_view_if_needed()
            await pg.screenshot(path=S + "settings-" + scheme + ".png")
            # Off removes everything kept.
            await pg.evaluate(POST, ["/api/settings", {"keep_calls": 0}])
            check(len((await pg.evaluate(GET, "/api/calls"))["calls"]) == 0, "off removed the kept calls")
            check(not errors, "page errors: %s" % errors)
            first = False
            await ctx.close()
        await b.close()
        print("PASS callcapture")

asyncio.run(main())
