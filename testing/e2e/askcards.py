# The project chat as coordinator, on a wide window and on a phone: one message becomes two threads; when both answer,
# one post lists them by state, and the question one of them ends with is a card whose choice answers that thread; a
# task's questions and its plan come as cards too, a plan only starts with its own button; an answered card folds and
# opens again and offers the decision for the project's memory; a question the owner answered before is answered by the
# project chat, with the sentence it used and a way to change it; Resolve; and on a phone a thread is one page with a way back and a line that says what is working.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
OUT = E + "shots/askcards/"
os.makedirs(OUT, exist_ok=True)
POST = "(a) => fetch(a[0], {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(a[1] || {})}).then(r => r.json())"

async def main():
    async with async_playwright() as p:
        b = await launch(p, args=["--no-sandbox"])
        errors = []
        async def page(phone):
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 390, "height": 844} if phone else {"width": 1440, "height": 900}, color_scheme="dark")
            pg = await ctx.new_page()
            pg.set_default_timeout(30000)
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
            await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#chat-text")
            return pg
        pg, ph = await page(False), await page(True)
        pid = (await pg.evaluate(POST, ["/api/projects", {"name": "Coordinator"}]))["id"]
        async def say(text):
            await pg.fill("#chat-text", text); await pg.click("#chat-send")
        await pg.goto(U + "/#/projects/" + pid); await pg.wait_for_selector(".pj-starter")
        await say("Compare the stores and review the README")
        await pg.wait_for_function("() => document.querySelectorAll('#chat-msgs .pj-thline').length === 2")
        assert not await pg.locator("#pj-frame").is_visible(), "a new thread does not take the pane by itself"
        # both answered: one post, grouped, with the question as a card
        card = pg.locator("#chat-msgs .ask-card").first
        await card.wait_for()
        text = await pg.inner_text("#chat-msgs .chat-answer .pj-status")
        assert "Needs you" in text and "Done" in text and "missing an install section" in text and "Which store should the notes use?" in text, text
        assert await card.locator(".ask-opt").count() == 2 and "Recommended" in await card.locator(".ask-opt").first.inner_text()
        await pg.screenshot(path=OUT + "question.png")
        await ph.goto(U + "/#/projects/" + pid)
        await ph.wait_for_selector("#pj-work:not(.hidden) >> text=Needs you")
        await ph.screenshot(path=OUT + "phone-chat.png")
        await card.locator(".ask-opt").first.click()
        done = pg.locator("#chat-msgs .ask-card.done")
        await done.wait_for()
        assert "SQLite" in await done.inner_text() and "Postgres" not in await done.inner_text()
        await done.locator(".ask-head").click()
        assert "Postgres" in await done.inner_text(), "it opens again"
        await done.locator(".ask-head").click()
        # the decision is offered for the project's memory, and only saved with a click
        mems = "(p) => fetch('/api/memory').then((r) => r.json()).then((x) => x.memories.filter((m) => m.project === p).map((m) => m.text))"
        assert await pg.evaluate(mems, pid) == []
        await done.locator("[data-ask-act=keep]").click()
        assert await done.locator(".ask-keep input").input_value() == "Decision: Which store should the notes use? SQLite."
        await pg.screenshot(path=OUT + "remember.png")
        await done.locator("[data-ask-act=keep-save]").click()
        await done.locator("text=In this project's memory").wait_for()
        assert await pg.evaluate(mems, pid) == ["Decision: Which store should the notes use? SQLite."]
        # the choice went to the thread as the owner's message
        chats = await pg.evaluate("(p) => fetch('/api/chats?project=' + p).then((r) => r.json())", pid)
        th = next(c["id"] for c in chats if c["title"] == "Pick a store")
        msgs = (await pg.evaluate("(id) => fetch('/api/chats/' + id).then((r) => r.json())", th))["messages"]
        assert [m["text"] for m in msgs if m["role"] == "user"][-1] == "SQLite", msgs
        assert msgs[0]["fwd"][0]["text"] == "Compare the stores and review the README", "the owner's words went along"
        # a task: its questions, then its plan, which waits because the owner asked for a plan
        await say("Plan a word counter, ask me first")
        await pg.wait_for_selector("#chat-msgs [data-ask-act=send]")
        last = pg.locator("#chat-msgs .ask-card").last
        assert await last.locator(".ask-opt.on").count() == 3, "what the planner recommends is picked"
        await last.locator(".ask-opt").nth(1).click()
        assert await last.locator(".ask-opt.on").count() == 3 and "Go" in await last.locator(".ask-opt.on").first.inner_text()
        await pg.click("#chat-msgs [data-ask-act=send]")
        await pg.wait_for_selector("#chat-msgs [data-ask-act=approve]")
        assert await pg.locator("#chat-msgs .ask-card").last.locator(".ask-opt").count() == 0, "a plan has a button of its own"
        assert "You asked for a plan" in await pg.locator("#chat-msgs .ask-card").last.inner_text()
        await pg.screenshot(path=OUT + "plan.png")
        await pg.click("#chat-msgs [data-ask-act=approve]")
        await pg.wait_for_function("() => [...document.querySelectorAll('#chat-msgs .ask-card.done')].some((c) => c.innerText.includes('Approved'))")
        # the phone: list, thread, back
        await ph.click("#pj-threads-btn")
        await ph.click("#pj-threads .pj-conv-row:has-text('Plan a word counter') .pj-row-main")
        await ph.wait_for_selector("#pj-up:not(.hidden)")
        assert await ph.locator("#chat-title").is_visible() and await ph.get_attribute("#chat-text", "placeholder") == "Reply in this thread…"
        await ph.screenshot(path=OUT + "phone-thread.png")
        await ph.click("#pj-up"); await ph.wait_for_selector("#pj-threads .pj-conv-row")
        home = "() => chatCur && !chatCur.parent_id && !document.querySelector('.pj-bar.in-thread')"
        await ph.click("#pj-panel-close"); await ph.wait_for_function(home)
        await ph.click("#chat-msgs .pj-thline a >> nth=0"); await ph.wait_for_selector("#pj-up:not(.hidden)")
        await ph.click("#pj-threads-btn"); await ph.wait_for_function(home)  # it says Chat there
        # Resolve
        row = pg.locator(f"#pj-threads .pj-conv-row[data-chat='{th}']")
        await row.hover(); await row.locator("[data-act=proj-th-resolve]").click()
        await pg.wait_for_function("(id) => pjConvs.find((c) => c.id === id).resolved", arg=th)
        assert not await pg.locator(f"#pj-threads .g-idle .pj-conv-row[data-chat='{th}']").count()
        # the project's card counts its threads; a link to a deleted thread lands in the project chat
        await pg.goto(U + "/#/projects")
        mine = pg.locator(".pj-card-link", has_text="Coordinator")
        await mine.locator(".pj-card-pills >> text=/idle|resolved|needs you/").first.wait_for()
        assert "resolved" in await mine.inner_text(), await mine.inner_text()
        await ph.goto(U + "/#/projects/" + pid + "/chats/chat_gone")
        await ph.wait_for_selector("text=That conversation was deleted.")
        await ph.wait_for_function("(p) => location.hash === '#/projects/' + p", arg=pid)
        await pg.goto(U + "/#/projects/" + pid); await pg.wait_for_selector("#chat-msgs .chat-answer")
        await pg.evaluate("(p) => { location.hash = '#/projects/' + p + '/pane/chat_gone'; }", pid)
        await pg.wait_for_selector("text=That conversation was deleted.")
        await pg.wait_for_function("(p) => location.hash === '#/projects/' + p", arg=pid)
        # another project, where the owner said it before the thread asked: the project chat answers and says so
        pid2 = (await pg.evaluate(POST, ["/api/projects", {"name": "Said before"}]))["id"]
        await pg.goto(U + "/#/projects/" + pid2); await pg.wait_for_selector(".pj-starter")
        await say("Use SQLite wherever a store is needed.")
        await pg.wait_for_function("() => chatCur && !chatCur.busy && chatCur.messages.length === 2")
        await say("Compare the stores and review the README")
        known = pg.locator("#chat-msgs .ask-card.done", has_text="The project chat answered.")
        await known.wait_for()
        text = await known.inner_text()
        assert "SQLite" in text and "Use SQLite wherever a store is needed." in text and "in the project chat" in text, text
        assert not await known.locator("[data-ask-act=keep]").count()
        await pg.screenshot(path=OUT + "known.png")
        await known.locator("[data-ask-act=change]").click()
        await pg.locator("#chat-msgs [data-ask-act=back]").click()
        await known.locator("[data-ask-act=change]").click()
        await pg.screenshot(path=OUT + "change.png")
        await pg.locator("#chat-msgs .ask-card:not(.done) .ask-opt").nth(1).click()
        await pg.wait_for_function("() => [...document.querySelectorAll('#chat-msgs .ask-card.done')].some((c) => c.innerText.includes('Postgres'))")
        chats = await pg.evaluate("(p) => fetch('/api/chats?project=' + p).then((r) => r.json())", pid2)
        th = next(c["id"] for c in chats if c["title"] == "Pick a store")
        await pg.wait_for_function("(id) => fetch('/api/chats/' + id).then((r) => r.json()).then((c) => !c.busy && c.messages[c.messages.length - 1].text.startsWith('Postgres it is'))", arg=th)
        await b.close()
        assert not errors, errors
    print("askcards ok")
asyncio.run(main())
