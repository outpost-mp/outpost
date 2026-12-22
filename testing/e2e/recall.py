# Recall (recall.go): the "Let chats look up my past chats and memory" setting is off at first; turned on, a chat
# searches an earlier chat, opens it and reads memory, and the lookups show as chips under the answer (the past
# chat's chip opens it). Light and dark desktop, phone. Run after `sh testing/e2e/run.sh up`.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise, answer_details
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/recall/"
os.makedirs(S, exist_ok=True)
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

async def idle(pg):
    await pg.wait_for_timeout(700)
    await pg.wait_for_function("() => !document.querySelector('#chat-stop') || document.querySelector('#chat-stop').classList.contains('hidden')", timeout=90000)
    await pg.wait_for_timeout(500)

async def prefs(pg, on):
    await pg.evaluate("""async (on) => { await fetch('/api/me/prefs', {method: 'POST', credentials: 'same-origin',
      headers: {'Content-Type': 'application/json'}, body: JSON.stringify({chat_recall: on})}); }""", on)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        for scheme in ["light", "dark"]:
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900}, color_scheme=scheme)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(800)
            if scheme == "light":
                await prefs(pg, False)
                await pg.evaluate("""async () => { const r = await (await fetch('/api/memory', {credentials: 'same-origin'})).json();
                  for (const m of (r.memories || [])) await fetch('/api/memory/' + m.id, {method: 'DELETE', credentials: 'same-origin'});
                  await fetch('/api/memory', {method: 'POST', credentials: 'same-origin', headers: {'Content-Type': 'application/json'},
                    body: JSON.stringify({text: 'The home lab runs Gitea with one Actions runner.'})}); }""")
                # an earlier chat to find
                await pg.goto(U + "/#/chat"); await pg.wait_for_selector(".mcard")
                await pg.fill("#chat-text", "Set up the lab runner: how do I register the gitea runner with the host label only?")
                await pg.click("#chat-send"); await idle(pg)
            # Settings → Memory: the switch, off by default
            await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(800)
            await pg.click("#set-nav a[href='#set-mem']"); await pg.wait_for_timeout(700)
            if scheme == "light":
                assert not await pg.is_checked("#pref-recall"), "recall starts off"
                await pg.click("#pref-recall"); await pg.wait_for_timeout(600)
                await pg.reload(); await pg.wait_for_timeout(900)
                await pg.click("#set-nav a[href='#set-mem']"); await pg.wait_for_timeout(700)
                assert await pg.is_checked("#pref-recall"), "the switch is saved"
            await pg.locator("#set-mem").scroll_into_view_if_needed()
            await pg.locator("#set-mem").screenshot(path=S + f"setting-{scheme}.png")
            # a chat that refers to the earlier one
            await pg.goto(U + "/#/chat"); await pg.wait_for_selector(".mcard")
            await pg.fill("#chat-text", "Make a skill from how we set up the lab runner last week")
            await pg.click("#chat-send"); await idle(pg)
            await pg.wait_for_selector(".chat-answer[data-mid] .chat-text", timeout=30000); await answer_details(pg)
            await pg.wait_for_selector(".pj-read", timeout=30000)
            reads = await pg.locator(".pj-read").all_inner_texts()
            assert any("Searched your chats" in r for r in reads), reads
            assert any(r.startswith("Opened past chat") and "[chat:" not in r for r in reads), reads
            ans = await pg.locator(".chat-answer").last.inner_text()
            assert "Set up the lab runner" in ans, ans
            await pg.screenshot(path=S + f"chat-{scheme}.png")
            if scheme == "light":
                # a setting a click cannot choose: the card only links to it (admin chat, no connector set up)
                await pg.goto(U + "/#/chat"); await pg.wait_for_selector(".mcard")
                await pg.fill("#chat-text", "connect to my notes app and read today's list")
                await pg.click("#chat-send"); await idle(pg)
                card = pg.locator(".offer-card[data-offer-key=connectors]")
                await card.wait_for(timeout=30000)
                assert await card.locator("[data-offer-apply]").count() == 0, "a link-only card has no Turn on button"
                await pg.screenshot(path=S + "offer-link-light.png")
                await card.locator("button[data-offer-link]").click(); await pg.wait_for_timeout(900)
                assert "#/settings" in pg.url and await pg.is_visible("#cn-card"), pg.url
                await pg.go_back(); await pg.wait_for_timeout(600)
            if scheme == "dark":
                link = pg.locator("a.pj-read", has_text="Opened past chat").last
                href = await link.get_attribute("href")
                assert href and href.startswith("#/chat/chat_"), href
            await ctx.close()
        # phone
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 390, "height": 844}, color_scheme="dark", device_scale_factor=2)
        pg = await ctx.new_page()
        await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(800)
        await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#chat-text")
        await pg.fill("#chat-text", "Remind me how we set up the lab runner")
        await pg.click("#chat-send"); await idle(pg)
        await pg.wait_for_selector(".chat-answer[data-mid] .chat-text", timeout=30000); await answer_details(pg)
        await pg.wait_for_selector(".pj-read", timeout=30000)
        await pg.screenshot(path=S + "chat-phone.png")
        # off: a model that says it cannot see past chats gets the card, and the card turns lookups on for this person
        await prefs(pg, False)
        await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#chat-text"); await pg.wait_for_timeout(400)
        await pg.fill("#chat-text", "are you able to look at my previous chats with you?")
        await pg.click("#chat-send"); await idle(pg)
        card = pg.locator(".offer-card[data-offer-key=past_chats]")
        await card.wait_for(timeout=30000)
        assert "your own setting" in await card.inner_text(), await card.inner_text()
        await pg.screenshot(path=S + "offer-phone.png")
        await card.locator("[data-offer-apply]").click(); await pg.wait_for_timeout(800)
        on = await pg.evaluate("async () => (await (await fetch('/api/me', {credentials: 'same-origin'})).json()).prefs.chat_recall")
        assert on is True, on
        await idle(pg)
        # off again: no lookups
        await prefs(pg, False)
        await pg.goto(U + "/#/chat"); await pg.wait_for_selector("#chat-text"); await pg.wait_for_timeout(400)
        await pg.fill("#chat-text", "How did we set up the lab runner?")
        await pg.click("#chat-send"); await idle(pg)
        ch = await pg.evaluate("(id) => fetch('/api/chats/' + id).then(r => r.json())", pg.url.rsplit("/", 1)[1])  # the chips show only once Details is open
        last = ch["messages"][-1]
        assert last["role"] == "assistant" and not any("Searched your chats" in str(r) for r in last.get("reads") or []), f"no lookups when off: {last.get('reads')}"
        await ctx.close(); await b.close()
        assert not errs, errs
        print("recall ok")

asyncio.run(main())
