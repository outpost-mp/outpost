# The status list Outpost posts in a project chat when the threads and tasks it started have settled
# (project_status_post.go, pjStatusPost in web/project.js): summary line, Needs you / Done / Still working
# groups, links to each thread or task, PR chips. The message is put into the open conversation in the
# page (the rig's stub planner does not brief threads), so this checks how the list draws, not the batching
# (cmd/outpost/project_status_post_test.go covers that). Light, dark and phone.
import asyncio, json, os, ssl, urllib.request, http.cookiejar
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/statuspost/"
os.makedirs(S, exist_ok=True)
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
ctxs = ssl.create_default_context(); ctxs.check_hostname = False; ctxs.verify_mode = ssl.CERT_NONE
jar = http.cookiejar.CookieJar()
op = urllib.request.build_opener(urllib.request.HTTPSHandler(context=ctxs), urllib.request.HTTPCookieProcessor(jar))

def api(path, body=None):
    data = json.dumps(body).encode() if body is not None else None
    r = urllib.request.Request(U + path, data=data, method="POST" if data else "GET", headers={"content-type": "application/json"})
    return json.loads(op.open(r).read() or b"null")

PR = "https://github.com/example/repo/pull/"
STATUS = {"summary": "One thing needs you.", "items": [
    {"kind": "thread", "id": "chat_x1", "title": "Check the parser on Windows", "state": "needs", "line": "Should I also change the CRLF handling in the tokenizer?"},
    {"kind": "task", "id": "t_x2", "title": "Show $ on electricity costs", "state": "done", "line": "Done, and the tests pass.", "prs": [PR + "670"]},
    {"kind": "thread", "id": "chat_x3", "title": "Plan lab runs for real feature tests", "state": "done", "line": "The short live run covers 14 of the 59 checks; its real time is measured after run 16.", "prs": [PR + "669"]},
    {"kind": "thread", "id": "chat_x4", "title": "Find and cut waste in the code", "state": "done", "line": "Three unused helpers removed and the model list cached.", "prs": [PR + "658"]},
    {"kind": "task", "id": "t_x5", "title": "Build the project status dashboard", "state": "working", "line": "Working, 3 of 5 subtasks done."},
]}
ANSWER = "Three are done and their pull requests are open. The parser thread is asking whether to touch the tokenizer too; I would say yes, since the CRLF bug starts there."

async def asked(pg, pid, cid, scheme):
    # The same list when the owner asks for it: Outpost answers, no model (project_status_ask.go).
    api("/api/chats/%s/messages" % cid, {"text": "Please review the parser module"})  # starts its thread at once
    await pg.reload()
    await pg.wait_for_function("() => chatCur && !chatCur.busy && chatCur.messages.some((m) => (m.threads || []).length)", timeout=60000)
    th = await pg.evaluate("() => chatCur.messages.find((m) => (m.threads || []).length).threads[0]")
    await pg.wait_for_function("() => chatCur && !chatCur.busy", timeout=60000)
    api("/api/chats/%s/messages" % cid, {"text": "What are the threads doing?"})
    await pg.wait_for_selector(".chat-answer a[href$='/%s']" % th, timeout=60000)
    got = await pg.evaluate("() => { const m = chatCur.messages.find((m) => m.role === 'assistant' && m.status); return [m.model || '', m.text]; }")
    assert got[0] == "" and "Review the parser module (thread, " in got[1], got
    await pg.locator(".chat-answer .pj-lab.up, .chat-answer .pj-status").last.scroll_into_view_if_needed()
    await pg.wait_for_timeout(300)
    await pg.screenshot(path=S + "asked-%s.png" % scheme)

async def main():
    api("/api/login", {"password": pw})
    node = [n for n in api("/api/state")["nodes"] if n.get("online")][0]["id"]
    async with async_playwright() as pwr:
        b = await launch(pwr, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None)
        errs = []
        for scheme, vp in [("light", {"width": 1400, "height": 900}), ("dark", {"width": 1400, "height": 900}), ("phone", {"width": 390, "height": 844})]:
            print("pass", scheme, flush=True)
            pid = api("/api/projects", {"name": "Status list " + scheme + str(os.getpid())})["id"]
            api("/api/projects/" + pid, {"planner": "node:" + node})
            cid = api("/api/chats", {"text": "Fix the four things from this morning", "node": "planner", "project_id": pid})["id"]
            kw = dict(is_mobile=True, has_touch=True) if scheme == "phone" else {}
            ctx = await b.new_context(ignore_https_errors=True, viewport=vp, color_scheme="light" if scheme == "light" else "dark", device_scale_factor=2, **kw)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
            await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(500)
            await pg.goto(U + "/#/projects/%s/chats/%s" % (pid, cid))
            await pg.wait_for_function("() => chatCur && !chatCur.busy && chatCur.messages.length >= 2", timeout=60000)
            await pg.goto(U + "/#/projects/%s/chats/%s" % (pid, cid))
            await pg.wait_for_function("() => chatCur && !chatCur.busy && chatCur.messages.length >= 2", timeout=60000)
            # Each redraw of this conversation (polls and pushes replace chatCur) gets the two messages back.
            await pg.evaluate("""([cid, st, ans]) => {
              const orig = chatRender;
              chatRender = function () {
                if (chatCur && chatCur.id === cid && !chatCur.messages.some((m) => m.id === 'm_st')) {
                  const at = chatCur.messages[chatCur.messages.length - 1].at;
                  chatCur.messages.push({id: 'm_st', role: 'user', auto: '3 threads, 2 tasks', text: '[From Outpost, not the owner] ...', status: st, at},
                                        {id: 'm_ans', role: 'assistant', text: ans, at});
                }
                return orig.apply(this, arguments);
              };
              chatRender();
            }""", [cid, STATUS, ANSWER])
            await pg.wait_for_selector(".pj-status")
            heads = await pg.locator(".pj-status .pj-st-h").all_inner_texts()
            assert heads == ["Needs you", "Done", "Still working"], heads
            assert await pg.locator(".pj-status .pj-pr").count() == 3
            assert (await pg.locator(".pj-status .pj-pr").first.inner_text()).strip() == "PR 670"
            href = await pg.locator(".pj-status a.pj-st-t").first.get_attribute("href")
            assert href.endswith("/chat_x1"), href
            assert await pg.locator(".pj-status a.pj-st-t[href='#/tasks/t_x2']").count() == 1
            assert await pg.locator(".pj-auto:has-text('3 threads, 2 tasks')").count() == 0, "the list replaces the plain label"
            await pg.locator(".pj-status").scroll_into_view_if_needed()
            await pg.wait_for_timeout(300)
            await pg.screenshot(path=S + "status-%s.png" % scheme)
            await asked(pg, pid, cid, scheme)
            await ctx.close()
        await b.close()
        assert not errs, errs
    print("statuspost OK")

asyncio.run(main())
