# Task page, saved and scheduled tasks, and the dialogs: what a second fresh read of web/ found (December 2026).
# Each function is one fault as a person met it. It makes its own tasks and saved tasks and deletes them.
import asyncio, base64, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
PNG = base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")
T = {}  # the tasks made for this run, by what they wait for

async def until(pg, expr, ms=8000):
    for _ in range(ms // 100):
        if await pg.evaluate(expr):
            return
        await pg.wait_for_timeout(100)
    raise AssertionError("timed out: " + expr)

async def go(pg, h):
    await pg.evaluate("(h) => { location.hash = h; }", h); await pg.wait_for_timeout(500)

async def reach(pg, id, want):
    for _ in range(300):
        s = await pg.evaluate("(id) => api('/api/tasks/' + id).then((t) => [t.status, ((t.messages || []).find((m) => m.pending) || {}).id])", id)
        if s[0] == want:
            return
        if s[1]:  # the stand-in fixer asks one thing and waits for it
            await pg.evaluate("([id, m]) => post(`/api/tasks/${id}/agent-answer`, { id: m, answer: 'Yes' }).catch(() => {})", [id, s[1]])
        await pg.wait_for_timeout(300)
    raise AssertionError(f"{id} stays {s[0]}")

async def make(pg, name, prompt, want):
    T[name] = await pg.evaluate("(p) => post('/api/tasks', { prompt: p, planner: 'claude', cap_usd: 2, review: false }).then((r) => r.id)", prompt)
    await reach(pg, T[name], want)

async def drop(pg, id):
    await pg.evaluate("(i) => post(`/api/tasks/${i}/cancel`).catch(() => {}).then(() => api('/api/tasks/' + i, { method: 'DELETE' }))", id)

async def show(pg, name):
    await go(pg, f"#/tasks/{T[name]}/full"); await until(pg, f"taskDetail && taskDetail.id === '{T[name]}' && $('thread').children.length > 0")
    await pg.wait_for_timeout(300)

async def answer(pg, glob, status=409, body='{"error":"no"}', wait=0):
    # Answers a request itself, late if asked to; the bodies that were sent come in the list.
    sent = []
    async def handle(r):
        sent.append(r.request.post_data)
        await asyncio.sleep(wait)
        await r.fulfill(status=status, content_type="application/json", body=body)
    await pg.route(glob, handle)
    return sent

# ---------- the task page ----------
async def stale_file(pg):
    # Files showed the file as it was when it was last looked at. Edit started from that old text, and Save undid what a request had done since.
    await show(pg, "done"); await pg.evaluate("() => openTaskFiles(taskDetail)"); await until(pg, "!!fbText")
    await pg.click("#modal-files [data-close]")
    await pg.evaluate("() => post(`/api/tasks/${curTask()}/file`, { path: fbPath, content: 'NEWER\\n' })"); await pg.wait_for_timeout(600)
    await pg.evaluate("() => openTaskFiles(taskDetail)"); await pg.wait_for_timeout(800)
    got = await pg.inner_text("#fb-body"); await pg.click("#modal-files [data-close]")
    assert "NEWER" in got, "the old text of the file: " + got[:60]

async def file_ticks(pg):
    # Files ticked for the zip lost their ticks each time the working task wrote another file.
    await show(pg, "done"); await pg.evaluate("() => openTaskFiles(taskDetail)"); await pg.locator(".fb-tick").first.check()
    n = await pg.evaluate("() => { renderTask({ ...taskDetail, files: [...taskDetail.files, { path: 'zz.txt', bytes: 3 }] }); return document.querySelectorAll('.fb-tick:checked').length; }")
    await pg.click("#modal-files [data-close]")
    assert n == 1, f"{n} files are still ticked"

async def answers_kept(pg):
    # Options picked on the planner's questions were the suggested ones again after a look at another page, or a reload.
    await show(pg, "ask"); await pg.check("#thread input[value=Go]"); await pg.uncheck("#thread input[value=None]"); 
    try: await pg.check("#thread input[value='Top-N limit']", timeout=4000)
    except Exception:
        print("DIAG", await pg.evaluate("""() => { const i = document.querySelector("#thread input[value='Top-N limit']"), r = i.getBoundingClientRect(), e = document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2), b = (x) => { const q = x.getBoundingClientRect(); return [Math.round(q.x), Math.round(q.y), Math.round(q.width), Math.round(q.height)]; };
          return JSON.stringify({ input: b(i), at: e && e.outerHTML.slice(0, 200), atBox: e && b(e), labels: [...i.closest('fieldset').parentElement.querySelectorAll('label.opt')].map((l) => [l.textContent.trim().slice(0, 30), b(l)]), win: [innerWidth, innerHeight] }); }"""))
        raise
    want = {"q1": ["Go"], "q2": ["Case-insensitive"], "q3": ["Top-N limit"]}
    await go(pg, "#/nodes"); await show(pg, "ask"); got = await pg.evaluate("collectAnswers()"); assert got == want, f"after another page: {got}"
    await pg.reload(); await until(pg, "!!state && !!document.querySelector('#thread fieldset.q')"); got = await pg.evaluate("collectAnswers()"); assert got == want, f"after a reload: {got}"

async def local_planner(pg):
    # Paused at the cap: the local planner picked in the list jumped back to the first node when any node changed its model.
    await show(pg, "done")
    got = await pg.evaluate("""() => { const s = state, n = (id, m) => ({ id, name: id, online: true, heartbeat: { loaded_model: m } }), t = { ...taskDetail, status: 'paused_cap', cap_kind: '' };
      try {
        state = { ...s, nodes: [n('a', 'x'), n('b', 'y')] }; renderTask(t);
        $('ta-local').value = 'node:b'; $('ta-local').dispatchEvent(new Event('input', { bubbles: true }));
        state = { ...s, nodes: [n('a', 'x2'), n('b', 'y')] }; renderTask(t); return $('ta-local').value;
      } finally { state = s; } }""")
    assert got == "node:b", f"the list says {got}"

async def cap_typing(pg):
    # News about the plan drew its card again while a cap was typed: the rest of the number went nowhere, and Chromium threw an error.
    await show(pg, "plan"); await pg.click("[data-act=task-adjust]"); await pg.fill("#ta-cap", ""); await pg.keyboard.type("5")
    await pg.evaluate("() => renderTask({ ...taskDetail, workers_online: 0 })"); await pg.keyboard.type("0")
    cap = await pg.input_value("#ta-cap"); await pg.fill("#ta-cap", "2")
    await pg.check("[data-pm=on]"); await pg.wait_for_selector("[data-pm=cap]")
    await pg.fill("[data-pm=cap]", ""); await pg.keyboard.type("5"); await pg.evaluate("() => renderTask({ ...taskDetail, workers_online: 0, exec_nodes: 0 })"); await pg.keyboard.type("0")
    assert (cap, await pg.input_value("[data-pm=cap]")) == ("50", "50"), f"spending cap {cap}, download cap {await pg.input_value('[data-pm=cap]')}"
    # "Pick models for each node" was ticked, the adjustments folded away again, and Approve left it out without a word.
    await pg.click("[data-act=task-adjust]"); sent = await answer(pg, "**/approve")
    await pg.click("[data-act=task-approve]"); await until(pg, "$('toast').textContent === 'no'"); await pg.unroute("**/approve")
    assert '"auto_models":true' in sent[0] and '"model_cap_gb":50' in sent[0], sent[0]

async def edits_come_back(pg):
    # A message or a plan was being edited when the task was started from another tab: the editor came back later with the old text.
    await show(pg, "done"); away = "() => { const t = taskDetail; renderTask({ ...t, status: 'running' }); renderTask(t); }"
    await pg.evaluate("() => document.querySelector('[data-act=task-msg-edit]').click()"); await pg.fill("#msg-edit-text", "my long text"); await pg.evaluate(away)
    msg = await pg.input_value("#msg-edit-text"); await pg.click("[data-act=task-msg-cancel]")
    await pg.evaluate("() => document.querySelector('[data-act=task-pe-open]').click()"); await pg.fill(".pe-title", "my title"); await pg.evaluate(away)
    title = await pg.input_value(".pe-title"); await pg.click("[data-act=task-pe-cancel]")
    assert (msg, title) == ("my long text", "my title"), (msg, title)

async def message_over_edit(pg):
    # A message sent below while the plan was open in its editor: a new plan came and the edits were gone, unasked.
    await show(pg, "plan2"); await pg.click("[data-act=task-pe-open]"); await pg.fill(".pe-title", "my title"); await pg.fill("#tm-text", "add tests")
    sent = await answer(pg, "**/messages"); await pg.click("#tm-send"); await pg.wait_for_timeout(500)
    assert not sent, "sent without a question"
    await pg.click("#ask-no"); assert await pg.input_value(".pe-title") == "my title" and await pg.input_value("#tm-text") == "add tests"
    await pg.click("#tm-send"); await pg.click("#ask-yes"); await pg.wait_for_timeout(300); assert len(sent) == 1
    await pg.unroute("**/messages"); await pg.fill("#tm-text", ""); await pg.click("[data-act=task-pe-cancel]")

async def late_save(pg):
    # The late answer to a saved edit closed the editor that was open in another task by then.
    await show(pg, "done"); await pg.evaluate("() => document.querySelector('[data-act=task-msg-edit]').click()"); await pg.fill("#msg-edit-text", "one")
    await answer(pg, "**/edit", 200, "{}", 2.5); await pg.click("[data-act=task-msg-save]"); await pg.click("[data-act=task-msg-cancel]")
    await show(pg, "plan2"); await pg.evaluate("() => document.querySelector('[data-act=task-msg-edit]').click()"); await pg.fill("#msg-edit-text", "two"); await pg.wait_for_timeout(3000)
    got = await pg.evaluate("$('msg-edit-text') && $('msg-edit-text').value"); await pg.unroute("**/edit")
    assert got == "two", f"the editor of the other task holds {got}"
    await pg.click("[data-act=task-msg-cancel]")

async def small_answers(pg):
    # An emptied cap box said "Continuing", and the task stopped again at once.
    await show(pg, "done"); sent = await answer(pg, "**/resume", 200, "{}")
    await pg.evaluate("() => { clearTimeout(taskTimer); renderTask({ ...taskDetail, status: 'paused_cap', cap_kind: '' }); }")
    await pg.fill("#ta-newcap", ""); await pg.click("[data-act=task-raise]"); await pg.wait_for_timeout(300); await pg.unroute("**/resume")
    assert not sent, f"sent {sent}"
    # While a task builds, the box asked for a follow-up; what is written there steers the work.
    got = await pg.evaluate("() => { renderTask({ ...taskDetail, status: 'building' }); return $('tm-text').placeholder; }"); assert got.startswith("Steer the work"), got
    # Send with only an image did nothing and said nothing.
    await show(pg, "plan2"); await pg.evaluate("() => { $('toast').textContent = ''; }")
    await pg.set_input_files("#tm-file", {"name": "a.png", "mimeType": "image/png", "buffer": PNG}); await until(pg, "tmImg.payload().length === 1")
    await pg.click("#tm-send"); await pg.wait_for_timeout(300); said = await pg.evaluate("$('toast').textContent"); await pg.evaluate("() => tmImg.clear()")
    assert "image" in said, f"it says {said!r}"
    # The comparison of versions opened over whatever page the person had gone to.
    await show(pg, "done"); await answer(pg, "**/bestof", 200, '{"title":"T","files":["a"],"cands":[],"winner":"A"}', 1)
    await pg.evaluate("() => { openBestOf(taskDetail, 's1'); }"); await go(pg, "#/nodes"); await pg.wait_for_timeout(1000); await pg.unroute("**/bestof")
    assert await pg.evaluate("$('modal-bestof').classList.contains('hidden')"), "the comparison is over the Nodes page"

# ---------- saved tasks and the task form ----------
async def late_dialogs(pg):
    # Save, Esc, and the next saved task opened: the answer to the first closed the second one, with what was typed in it.
    await go(pg, "#/scheduled"); await until(pg, "state.templates.length > 1"); a, b = await pg.evaluate("state.templates.map((t) => t.id).slice(0, 2)")
    shut = []
    for opened, button, box in (("openTplEdit", "#tpl-edit-go", "modal-tpl-edit"), ("openSched", "#sched-go", "modal-sched")):
        await answer(pg, "**/api/templates/*", 200, "{}", 1)
        await pg.evaluate(f"(a) => {opened}(a)", a)
        if box == "modal-tpl-edit":
            await pg.fill("#tpl-edit-name", "A2")
        await pg.click(button); await pg.keyboard.press("Escape"); await pg.evaluate(f"(b) => {opened}(b)", b); await pg.wait_for_timeout(1500)
        shut.append(await pg.evaluate("(m) => $(m).classList.contains('hidden')", box)); await pg.evaluate("(m) => closeModal(m)", box)
        await pg.unroute("**/api/templates/*")
        # And a refusal that came after Esc was written in the closed dialog.
        await answer(pg, "**/api/templates/*", 409, '{"error":"refused late"}', .5); await pg.evaluate(f"(a) => {opened}(a)", a)
        if box == "modal-tpl-edit":
            await pg.fill("#tpl-edit-name", "A2")
        await pg.click(button); await pg.keyboard.press("Escape"); await pg.wait_for_timeout(1000); await pg.unroute("**/api/templates/*")
        shut.append("refused late" not in await pg.inner_text("#toast"))
    assert not any(shut), f"edit closed, edit silent, schedule closed, schedule silent: {shut}"

async def started_twice(pg):
    # A double click on Run now started the saved task twice; a second Enter ran a command twice on the node.
    await go(pg, "#/scheduled"); await pg.wait_for_selector("[data-act=tpl-run]"); ids = "api('/api/tasks').then((t) => t.map((x) => x.id))"
    was = await pg.evaluate(ids); await pg.locator("[data-act=tpl-run]").first.dblclick(); await pg.wait_for_timeout(1500)
    new = [i for i in await pg.evaluate(ids) if i not in was]
    await go(pg, "#/nodes")
    for i in new:
        await drop(pg, i)
    sent = await answer(pg, "**/jobs", wait=.5); await pg.evaluate("() => openRun(state.nodes[0].id)"); await pg.fill("#run-cmd", "true")
    await pg.keyboard.press("Enter"); await pg.keyboard.press("Enter"); await pg.wait_for_timeout(1300); await pg.unroute("**/jobs")
    said = await pg.evaluate("[$('run-err').textContent, $('run-go').disabled]"); await pg.fill("#run-cmd", ""); await pg.evaluate("() => closeModal('modal-run')")
    assert (len(new), len(sent)) == (1, 1), f"{len(new)} tasks, {len(sent)} commands"
    assert said == ["no", False], said

async def typed_text(pg):
    # New task from the palette emptied the chat box, and "Edit in a chat first" wrote over it.
    await go(pg, "#/nodes"); await go(pg, "#/chat"); await pg.fill("#chat-text", "a long message")
    await pg.keyboard.press("Control+k"); await pg.keyboard.type("New task"); await pg.keyboard.press("Enter"); await until(pg, "pjMode === 'task'"); await pg.wait_for_timeout(300)
    assert await pg.input_value("#chat-text") == "a long message", "New task emptied the box"
    await go(pg, "#/scheduled"); use = "() => scheduledAction('sc-use', { dataset: { id: state.templates[0].id } })"
    await pg.evaluate(use); await pg.wait_for_timeout(700); assert await pg.input_value("#chat-text") == "a long message", "Edit in a chat first wrote over the box"
    await pg.click("#ask-yes"); await until(pg, "$('chat-text').value === 'x A' && pjMode === 'task'"); await pg.fill("#chat-text", "")

async def after_the_question(pg):
    # Duplicate with unsaved plan edits: after Discard an empty chat opened; after Stay it said "Copied" and had changed the chat box unseen.
    async def ask():
        await show(pg, "plan2"); await pg.click("[data-act=task-pe-open]"); await pg.fill(".pe-title", "my title"); await pg.evaluate("() => { $('toast').textContent = ''; }")
        await pg.click("#tv-more"); await pg.click("#task-ctx [data-ctx=duplicate]"); await pg.wait_for_selector("#leave-stay"); await pg.wait_for_timeout(500)
    await ask(); await pg.click("#leave-stay"); await pg.wait_for_timeout(300)
    got = await pg.evaluate("[planFromEditor().title, $('toast').textContent, $('chat-text').value]"); assert got == ["my title", "", ""], f"after Stay: {got}"
    await pg.wait_for_timeout(1600); await pg.click("[data-act=task-pe-cancel]")
    await ask(); await pg.click("#leave-discard"); await pg.wait_for_timeout(1000)
    got = await pg.evaluate("[$('chat-text').value, pjMode]"); await pg.fill("#chat-text", ""); assert got == ["Build a word counter CLI.", "task"], f"after Discard: {got}"

async def small_words(pg):
    # A saved task is named after its request, so often a question: the title of "Delete…?" broke off inside the name.
    await pg.evaluate("() => { askConfirm('Delete the saved task \"What now?\" and its schedule?'); }"); got = await pg.inner_text("#ask-title"); await pg.click("#ask-no")
    assert got == 'Delete the saved task "What now?" and its schedule?', got
    # Another event for a trigger threw its project away, so it started for every project.
    await go(pg, "#/scheduled"); await pg.evaluate("() => { projects = [{ id: 'p1', name: 'P' }]; openTplEdit(state.templates[0].id); drawTrigRows([{ event: 'task_done', project: 'p1' }]); }")
    await pg.select_option(".trig-event", "task_failed"); got = await pg.evaluate("readTrigRows()"); assert got == [{"event": "task_failed", "project": "p1"}], got
    await pg.select_option(".trig-event", "node_online"); got = await pg.evaluate("readTrigRows()"); await pg.evaluate("() => closeModal('modal-tpl-edit')"); assert got == [{"event": "node_online"}], got

STEPS = (stale_file, file_ticks, answers_kept, local_planner, cap_typing, edits_come_back, message_over_edit, late_save, small_answers,
         late_dialogs, started_twice, typed_text, after_the_question, small_words)

async def start(p):
    b = await launch(p, executable_path=os.environ.get("PW_CHROMIUM") or None, args=["--no-sandbox"])
    pg = await (await b.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 860})).new_page(); pg.set_default_timeout(8000)
    errs = []; pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
    await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
    await pg.wait_for_selector("#chat-text"); await until(pg, "!!state")
    await make(pg, "plan", "Build a word counter CLI.", "awaiting_approval"); await make(pg, "plan2", "Build a word counter CLI.", "awaiting_approval")
    await make(pg, "ask", "Build a word counter CLI, ask me first", "awaiting_answers"); await make(pg, "done", "Build a word counter CLI.", "awaiting_approval")
    await pg.evaluate("(id) => post(`/api/tasks/${id}/approve`, {})", T["done"]); await reach(pg, T["done"], "done")
    saved = [await pg.evaluate("(n) => post('/api/templates', { name: n, request: { prompt: 'x ' + n, planner: 'claude' } }).then((t) => t.id)", n) for n in "AB"]
    await pg.evaluate("() => refresh()")
    return b, pg, errs, saved

async def clean(pg, saved):
    await pg.unroute_all(); await pg.evaluate("() => { planEdit = editing = null; }"); await go(pg, "#/nodes")
    for i in T.values():
        await drop(pg, i)
    for i in saved:
        await pg.evaluate("(i) => api('/api/templates/' + i, { method: 'DELETE' })", i)

async def main():
    async with async_playwright() as p:
        b, pg, errs, saved = await start(p)
        try:
            for step in STEPS:
                await step(pg)
        finally:
            await clean(pg, saved)
        assert not errs, errs
        print("again_tasks ok"); await b.close()
if __name__ == "__main__":
    asyncio.run(main())
