# A task's subtask list: a long note on the right never covers the subtask's name, at desktop and phone width.
# Draws the progress card from made-up subtasks; nothing on the rig changes. Shots in run/shots/subtaskrows/.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
SHOTS = E + "shots/subtaskrows/"

LONG = "Version A correctly implements the required interfaces, handles all node types and manages errors, whereas Version B " * 2
TASK = """(long) => {
  const sub = (id, title, deps) => ({ id, title, depends_on: deps || [] });
  const done = { status: 'done', node_name: 'desktop.example.local', reviewer: 'server.example.local', review_fixed: true };
  return { id: 'x', status: 'done', plan: { subtasks: [
      sub('t1', 'Evaluator'), sub('t2', 'Parser'), sub('t3', 'Lexer and parser tests for every construct the language has', ['t1', 't2']), sub('t4', 'README') ] },
    subtasks: [ { id: 't1', ...done, best_of_n: 2, best_of: 'desktop.example.local won: ' + long },
      { id: 't2', ...done, best_of: 'the only copy that passed the syntax check' }, { id: 't3', status: 'pending' },
      { id: 't4', status: 'failed', error: long + 'x'.repeat(200) } ] };
}"""

async def main():
    os.makedirs(SHOTS, exist_ok=True)
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        noise = []
        for width in (1280, 900, 390):
            pg = await b.new_page(ignore_https_errors=True, viewport={"width": width, "height": 800})
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else noise.append(str(e)))
            await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
            await pg.wait_for_selector("#chat-text")
            await pg.evaluate(f"(long) => {{ const host = document.querySelector('main'); host.querySelectorAll(':scope > *').forEach((e) => {{ e.style.display = 'none'; }}); host.insertAdjacentHTML('afterbegin', progressCard(({TASK})(long))); }}", LONG)
            bad = await pg.evaluate("""() => [...document.querySelectorAll('.p-list li')].flatMap((li) => {
              const t = li.querySelector('.p-title'), w = li.querySelector('.p-who'), a = t.getBoundingClientRect(), c = w.getBoundingClientRect();
              const over = a.left < c.right - 1 && c.left < a.right - 1 && a.top < c.bottom - 1 && c.top < a.bottom - 1;
              return over || a.width < 60 || t.scrollWidth > t.clientWidth + 1 || li.scrollWidth > li.clientWidth + 1
                ? [`${t.textContent}: name ${Math.round(a.width)} px wide, overlap ${over}`] : [];
            })""")
            assert not bad, f"at {width} px: {bad}"
            first = await pg.inner_text(".p-list li >> nth=0")
            assert "desktop.example.local won" in first and "Version A" not in first, first
            await pg.locator(".card-msg.progress").screenshot(path=SHOTS + f"{width}.png")
            await pg.close()
        await b.close()
        assert not noise, noise
    print("subtaskrows ok")

asyncio.run(main())
