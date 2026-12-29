# Typed messages and plan wording (mdTyped in web/markdown.js): `code`, **bold**, lists and fenced code are formatted;
# everything else is shown as typed. Calls the function in the page and draws a message bubble; changes nothing.
import asyncio, os
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
SHOTS = E + "shots/typedtext/"

# Shown exactly as typed, with no markup at all.
PLAIN = [
    "# install\nrm -rf build/*.o  # __init__ a*b*c <b>x</b> & [a](http://example.local)",
    "x = 2 ** 3 ** 4\ndef f(*args, **kwargs): pass", "one `open tick\nand another` one", "it`s here, isn`t it",
    "- kept\n+ added\n- removed", "```\nnever closed\n- item", "1. one\n1. again\n3. three", "    indented `code` stays",
    "```sh run this\nls\n```", "```js title\nA\n```\nprose", "01. a\n02. b", "1. a\n  x\n1. b\n  y",
    "- Run:\n  ```py\n  if x:\n      y()\n  ```", "@@ -1,3 +1,2 @@\n a\n- b\n c",
]
# (typed, HTML it must hold)
FORMATTED = [
    ("Use `__init__` and `<fn>`.", ['<code class="um-c">__init__</code>', '<code class="um-c">&lt;fn&gt;</code>']),
    ("The language:\n- one `a`\n  more of one\n- two\n  - nested\n\nDone.", ['<div class="um-t">The language:</div><ul', 'more of one', '<li>two<ul', '<div class="um-t">\nDone.</div>']),
    ("2. two\n3. three", ['<ol class="um-list" dir="auto" start="2">']),
    ("```py\n# x\n\ta = `b` **c**\n```", ["<pre><code># x\n\ta = `b` **c**</code></pre>"]),
    ("a **bold** word", ["<strong>bold</strong>"]),
]

async def main():
    os.makedirs(SHOTS, exist_ok=True)
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None, args=["--no-sandbox"])
        errors = []
        pg = await b.new_page(ignore_https_errors=True, viewport={"width": 900, "height": 800})
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errors.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", open(E + "pw.txt").read().strip()); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#chat-text")
        for t in PLAIN:
            got = await pg.evaluate("(t) => { const d = document.createElement('div'); d.innerHTML = mdTyped(t); return [d.children.length, d.textContent]; }", t)
            assert got == [0, t], f"{t!r} came out as {got!r}"
        for t, want in FORMATTED:
            html = await pg.evaluate("(t) => { const d = document.createElement('div'); d.innerHTML = mdTyped(t); return d.innerHTML; }", t)
            assert all(w in html for w in want), f"{t!r}: {html}"
        # Big hostile texts are drawn at once: an open fence before many lines, and a refused list with continuation lines.
        ms = await pg.evaluate("""() => { const t0 = performance.now(); mdTyped('```\\n' + '\\n'.repeat(300000)); mdTyped('1. a\\n b\\n'.repeat(40000)); return performance.now() - t0; }""")
        assert ms < 3000, f"big texts took {ms:.0f} ms"
        html = await pg.evaluate("() => mdTyped('- a\\n      y()\\nx\\n\\nIntro')")
        assert "<li>a\n    y()</li>" in html, html
        all_typed = "\n\n".join(t for t, _ in FORMATTED)
        await pg.evaluate("""(t) => { const host = document.querySelector('main'); host.querySelectorAll(':scope > *').forEach((e) => { e.style.display = 'none'; });
          host.insertAdjacentHTML('afterbegin', `<div id="typed"><div class="bubble-row"><div class="bubble">${mdTyped(t)}</div></div><div class="card-msg plan"><div class="st-ins">${mdTyped(t)}</div></div></div>`); }""", all_typed)
        await pg.locator("#typed").screenshot(path=SHOTS + "typed.png")
        await b.close()
        assert not errors, errors
    print("typedtext ok")

asyncio.run(main())
