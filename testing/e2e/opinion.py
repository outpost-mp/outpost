# Second opinions: pick the advisor in Settings, ask it about an answer, answer again with what it said (chat_opinion.go).
import asyncio, os
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/opinion/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

async def login(pg):
    await pg.goto(U + "/")
    await pg.fill("#pw", pw); await pg.click("button[type=submit]")
    await pg.wait_for_selector("#tile-nodes, #side-tasks"); await pg.wait_for_timeout(1000)

async def advisor(pg, start):
    """Picks the first advisor whose value starts with start ("" is Off), in Settings."""
    await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(300); await pg.click("#set-nav a[data-sec=model]")
    await pg.wait_for_function("() => document.querySelectorAll('#set-advisor option').length > 2", timeout=15000)
    vals = await pg.eval_on_selector_all("#set-advisor option", "os => os.map(o => o.value)")
    want = next(v for v in vals if (v.startswith(start) if start else v == ""))
    if await pg.input_value("#set-advisor") == want: return
    async with pg.expect_response(lambda r: r.url.endswith("/api/settings") and r.request.method == "POST", timeout=8000):
        await pg.focus("#set-advisor"); await pg.select_option("#set-advisor", want)
    await pg.wait_for_timeout(800)  # the page still guards against leaving until the save is through

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860}, color_scheme="light", device_scale_factor=2)
        pg = await ctx.new_page(); pg.set_default_timeout(10000)
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        pg.on("console", lambda m: errs.append(m.text) if m.type == "error" and not console_noise(m.text) and "401" not in m.text else None)
        await login(pg)
        # Off, the default: a chat has no button.
        await advisor(pg, "")
        await pg.goto(U + "/#/chat"); await pg.wait_for_selector(".mcard")
        await pg.fill("#chat-text", "How many days are there from 28 February to 1 March 2028?")
        await pg.click("#chat-send")
        await pg.wait_for_selector(".chat-answer [data-regen]:enabled", state="attached", timeout=60000)
        chat = pg.url
        assert await pg.locator("[data-opinion]").count() == 0, "no advisor, no button"
        # The model that wrote the answer has no second opinion to give.
        await advisor(pg, "model:")
        assert await pg.inner_text("#set-advisor-cost") == "", "a model on a node costs nothing"
        await pg.screenshot(path=S + "settings-light.png")
        await pg.goto(chat); await pg.wait_for_selector(".chat-answer [data-regen]:enabled", state="attached")
        await pg.wait_for_timeout(2500)
        assert await pg.locator("[data-opinion]").count() == 0, "the same model gives no second opinion"
        # Another model does.
        await advisor(pg, "claude:")
        # Settings shows the same kind of cost as the model picker, and the price per million tokens under the list.
        name = await pg.eval_on_selector("#set-advisor", "s => s.selectedOptions[0].textContent"); line = await pg.inner_text("#set-advisor-cost")
        assert "$0." in name and "per M" not in name, name
        assert "A second opinion costs" in line and "Price per million tokens: $" in line, line
        await pg.screenshot(path=S + "settings-paid.png")
        # A paid advisor has no button in Local-only mode, nor under a line Outpost wrote itself.
        await pg.goto(chat); await pg.wait_for_selector("[data-opinion]", state="attached", timeout=15000)
        assert await pg.evaluate("() => opinionBtn({ id: 'x', text: 'Started a thread for this:' })") == "", "Outpost's own lines need no second opinion"
        local = "(on) => post('/api/settings', { local_only: on }).then(() => 1)"
        await pg.evaluate(local, True)
        try: await pg.goto("about:blank"); await pg.goto(chat); await pg.wait_for_selector(".chat-answer [data-regen]:enabled", state="attached"); await pg.wait_for_function("() => state && state.local_only"); assert await pg.locator("[data-opinion]").count() == 0, "Local-only mode asks no paid model"
        finally: await pg.evaluate(local, False)
        await pg.goto("about:blank"); await pg.goto(chat); await pg.wait_for_selector("[data-opinion]", state="attached", timeout=15000)
        await pg.hover(".chat-answer"); await pg.click("[data-opinion]")
        await pg.wait_for_selector("[data-opinion-use]", timeout=30000)
        card = await pg.inner_text(".opinion")
        assert "Second opinion from" in card and "2028 is a leap year" in card, card
        await pg.screenshot(path=S + "opinion-light.png")
        await pg.evaluate("document.documentElement.dataset.theme='dark'"); await pg.screenshot(path=S + "opinion-dark.png")
        await pg.evaluate("document.documentElement.dataset.theme='light'")
        ph = await ctx.new_page(); await ph.set_viewport_size({"width": 390, "height": 844})
        await ph.goto(chat); await ph.wait_for_selector(".opinion"); await ph.wait_for_timeout(500)
        assert await ph.evaluate("document.documentElement.scrollWidth <= innerWidth"), "no sideways scrolling on a phone"
        await ph.locator(".opinion").scroll_into_view_if_needed(); await ph.screenshot(path=S + "opinion-phone.png"); await ph.close()
        # The chat's own model answers again with it, and the answer says so.
        await pg.click("[data-opinion-use]")
        await pg.wait_for_selector(".ans-adv", timeout=60000)
        assert "Answered with a second opinion from" in await pg.inner_text(".ans-adv")
        assert await pg.locator(".chat-answer .ver").count() == 1, "the first answer stays as a version"
        await pg.screenshot(path=S + "again-light.png")
        await pg.click(".chat-answer [aria-label='Previous version']")
        await pg.wait_for_selector(".opinion [data-opinion-use]", timeout=10000)  # the first answer keeps its opinion
        await advisor(pg, "")  # as it was, for the scripts after this one
        assert not errs, errs
        await b.close()
        print("opinion OK")

asyncio.run(main())
