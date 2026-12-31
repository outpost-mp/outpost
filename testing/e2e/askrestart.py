# A question an agent asked outlives a restart of the controller (docs/roadmap/questions-hold-no-update.md): the task page still
# shows it, the answer carries the task on from there, and nothing is asked twice.
import asyncio, os, signal
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
import chaos
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
os.makedirs(E + "chat", exist_ok=True)


def task(tid): return chaos.call("GET", f"/api/tasks/{tid}")
def asked(t): return [m for m in t.get("messages") or [] if m.get("kind") == "agent_question"]
def paid(t): return t.get("claude_calls") or 0


def waiting():
    """A task of the stand-in planner whose fixer asks one thing (whether to split on whitespace) and waits."""
    tid = chaos.call("POST", "/api/tasks", {"prompt": "Build a word counter CLI. (ask while fixing)", "planner": "claude"})["id"]

    def there():
        t = task(tid)
        if t["status"] == "awaiting_answers":
            chaos.call("POST", f"/api/tasks/{tid}/answers", {"answers": {}, "note": "you decide"})
        elif t["status"] == "awaiting_approval":
            chaos.call("POST", f"/api/tasks/{tid}/approve", {})
        assert t["status"] not in ("done", "failed", "interrupted"), f"the task is {t['status']} and never asked: {t.get('error')}"
        return any(m.get("pending") for m in asked(t))
    chaos.until("the agent to ask", there, 60)
    return tid


async def main():
    chaos.login()
    chaos.until("the node to be ready", chaos.ready, 60)
    tid = waiting()
    before = task(tid)
    ps = chaos.kill("controller", signal.SIGTERM)
    chaos.until("the controller to exit", lambda: chaos.gone(ps), 30)
    chaos.start("controller")
    chaos.until("the controller to answer", lambda: chaos.call("GET", "/healthz", timeout=5) is not None, 30)
    chaos.login()
    t = task(tid)
    assert t["status"] == "interrupted" and not t.get("auto_resume") and asked(t)[0].get("pending"), (t["status"], asked(t))
    chaos.until("the node to reconnect", chaos.ready, 40)
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        pg = await b.new_page(ignore_https_errors=True, viewport={"width": 1360, "height": 900})
        errors = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")
        await pg.goto(U + f"/#/tasks/{tid}")
        yes = pg.locator("[data-act=task-agent-answer][data-answer=Yes]")
        await yes.wait_for()
        text = await pg.inner_text("#thread")
        assert "Waiting for your answer" in text and await pg.locator("#thread [data-act=task-resume]").count() == 0, text[-600:]
        hint = await pg.inner_text("#tm-hint")
        assert "Answer the question first" in hint and "the rest keeps going" not in text, hint
        await pg.screenshot(path=E + "chat/ask-after-restart.png")
        assert paid(task(tid)) == paid(before), "a restart paid for something"
        await yes.click()
        await pg.wait_for_selector("#tv-status:has-text('Done')", timeout=90000)
        t = task(tid)
        assert t["test_status"] == "passed" and len(asked(t)) == len(asked(before)), (t["test_status"], len(asked(t)))
        assert not errors, errors
        await b.close()
    print("askrestart ok: paid calls", paid(before), "->", paid(t))

asyncio.run(main())
