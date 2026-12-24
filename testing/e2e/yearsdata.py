# The web UI with years of data: 3,000 tasks and 400 chats in the sidebar and a chat of 3,000 messages, made up in the
# browser's answers (the controller's half is cmd/outpost/perf_years_test.go). Checks that the lists draw their first
# rows and add more on request, that what waits on the person is never among the rows left out, and that a redraw
# stays fast. Run after `sh testing/e2e/run.sh up`.
import asyncio, datetime, os, re, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
LIMIT_MS = 250  # a push that changes a task comes up to once a second
TASKS, CHATS, MSGS = 3000, 400, 3000
pw = open(E + "pw.txt").read().strip()
now = datetime.datetime.now(datetime.timezone.utc)
at = lambda days: (now - datetime.timedelta(days=days)).isoformat().replace("+00:00", "Z")

def task(i):
    today = i == TASKS - 2  # an old task that was followed up today
    old = i == TASKS - 1  # the oldest task waits for an answer
    bad = i % 6 == 2      # and every sixth failed: more than fit in the first rows
    return {"id": f"task_y{i}", "title": f"Old task {i}", "status": "awaiting_answers" if old else "failed" if bad else "done", "planner": "claude", "cost_usd": 0, "cap_usd": 1, "done": 3, "total": 3,
            "test_status": "passed", "created": at(i / 2), "updated": at(0.01 if today else i / 2), "result_bytes": 10, "needs_you": old, "round": 1, "resolved": not old and not bad}
def chat(i):
    return {"id": f"chat_y{i}", "title": f"Old chat {i}", "updated": at(i * 3 + 0.1), "busy": "", "messages": 4, "group_id": ""}
def msg(i):
    m = {"id": f"m{i}", "role": "assistant" if i % 2 else "user", "text": f"Message number {i}. " + "Some words of an answer. " * (8 if i % 2 else 1), "at": at((MSGS - i) / 50)}
    if i == MSGS - 2: m["reply_to"] = "m5"
    return m
TASK_LIST = [task(i) for i in range(TASKS)]
CHAT_LIST = [chat(i) for i in range(CHATS)]
LONG = {**CHAT_LIST[0], "node": "auto", "created": at(80), "messages": [msg(i) for i in range(MSGS)]}

REDRAW = """async () => {
  const out = [];
  for (let i = 0; i < 12; i++) {
    tasks[0] = { ...tasks[0], title: 'Changed ' + i }; // one task changed: the whole list is drawn again
    const t = performance.now();
    renderAll(); void document.body.offsetHeight;
    out.push(performance.now() - t);
    await new Promise((r) => setTimeout(r, 20));
  }
  return out.sort((a, b) => a - b)[10];
}"""
async def until(pg, js, arg=None):  # wait_for_function polls with eval, which the page's CSP refuses
    for _ in range(100):
        if await pg.evaluate(js, arg): return
        await pg.wait_for_timeout(100)
    raise AssertionError("never true: " + js)
async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900})
        await ctx.route("**/api/state/events*", lambda r: r.abort())
        await ctx.route("**/api/tasks", lambda r: r.fulfill(json=TASK_LIST))
        await ctx.route("**/api/chats", lambda r: r.fulfill(json=CHAT_LIST))
        await ctx.route(re.compile(r".*/api/chats/chat_y0$"), lambda r: r.fulfill(json=LONG))
        await ctx.route(re.compile(r".*/api/chats/chat_y0/events$"), lambda r: r.abort())
        pg = await ctx.new_page()
        errs = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
        rows, more = pg.locator("#side-tasks .side-task"), pg.locator("#side-tasks [data-side-more]")
        await more.first.wait_for()
        first = await rows.count()
        shown = await pg.evaluate("[...document.querySelectorAll('#side-tasks .side-task')].map((r) => r.dataset.task || r.dataset.chat)")
        assert shown[1:11] == [f"task_y{i}" for i in range(2, 60, 6)], f"then the failures of the last 30 days: {shown[:12]}"
        assert "task_y0" in shown and "chat_y0" in shown and f"task_y{TASKS - 2}" in shown, "old failures do not push today's work out"
        assert 100 <= first <= 200, f"{first} rows drawn at first"
        assert await rows.first.get_attribute("data-task") == f"task_y{TASKS - 1}", "the task that waits on the person comes first, however old it is"
        note = await pg.locator("#side-tasks .side-morerow").inner_text()
        assert f"{TASKS + CHATS - first:,} not shown" in note, note
        last = await rows.last.get_attribute("data-task") or await rows.last.get_attribute("data-chat")
        await more.first.focus(); await pg.keyboard.press("Enter")
        await until(pg, "(n) => document.querySelectorAll('#side-tasks .side-task').length > n", first)
        assert await rows.count() == first + 150, await rows.count()
        on = await pg.evaluate("(document.activeElement.closest('.side-task') || {dataset: {}}).dataset")
        nxt = await pg.evaluate("""(id) => { let e = document.querySelector(`[data-task="${id}"], [data-chat="${id}"]`).nextElementSibling; while (!e.matches('.side-task')) e = e.nextElementSibling; return e.dataset; }""", last)
        assert on == nxt, f"pressed with the keyboard, the focus goes to the first added row: {on} != {nxt}"
        await pg.fill("#sf-q", "Old task 2500")
        await until(pg, "document.querySelectorAll('#side-tasks .side-task').length === 1")  # a search finds rows that are not drawn
        await pg.fill("#sf-q", ""); await until(pg, "document.querySelectorAll('#side-tasks .side-task').length > 100")
        slow = {"the sidebar": await pg.evaluate(REDRAW)}

        await pg.goto(U + "/#/chat/chat_y0")
        await pg.wait_for_selector(f"[data-mid=m{MSGS - 1}]")
        assert await pg.locator("#chat-msgs [data-mid]").count() == 100
        assert await pg.locator(f"[data-mid=m{MSGS - 1}]").is_visible()
        where = "(id) => document.querySelector(`[data-mid=${id}]`).getBoundingClientRect().top"
        top = f"m{MSGS - 100}"
        await pg.locator("[data-earlier]").scroll_into_view_if_needed()
        before = await pg.evaluate(where, top)
        await pg.click("[data-earlier]")
        assert await pg.locator("#chat-msgs [data-mid]").count() == 300
        after = await pg.evaluate(where, top)
        assert abs(after - before) < 60, f"what is being read stays in place: {before} -> {after}"
        slow["a long chat"] = await pg.evaluate("""async () => { chatCur.messages[chatCur.messages.length - 1].text += ' changed'; const t = performance.now(); chatRender(); void document.body.offsetHeight; return performance.now() - t; }""")
        await pg.click("[data-quote-go=m5]")  # a quote of a message that is not drawn yet
        await until(pg, "(() => { const r = document.querySelector('[data-mid=m5]'); if (!r) return false; const t = r.getBoundingClientRect().top; return t > 0 && t < innerHeight; })()")
        await pg.goto(U + "/#/chat/chat_y399"); await pg.wait_for_selector("#side-tasks .side-chat.active[data-chat=chat_y399]")  # the open chat has its row, however old
        await pg.goto(U + "/#/chat/chat_y0"); await pg.wait_for_selector(f"[data-mid=m{MSGS - 1}]")
        assert await pg.locator("#chat-msgs [data-mid]").count() == 100, "opened again, it starts at the end"
        await b.close()
        print(", ".join(f"{k}: redraw {v:.0f} ms" for k, v in slow.items()))
        assert not errs, errs
        assert all(v < LIMIT_MS for v in slow.values()), f"slower than {LIMIT_MS} ms: {slow}"
        print("yearsdata: ok")
asyncio.run(main())
