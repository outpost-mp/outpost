# People's text in every language (docs/roadmap/every-language.md), on a desktop and on a phone: a name of 30 Arabic letters
# is accepted, Arabic and Hebrew titles show their beginning in the sidebar and headers, sentences and lists run from the
# right with their full stop at the end, a very long project name stays inside its card, searches find words in Chinese,
# Thai and French typed on a Mac, a Russian file in an old encoding is read, and downloads keep their names.
# Run after `sh testing/e2e/run.sh up`. Removes what it made.
import asyncio, os, sys, unicodedata
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
TITLES = {
    "ar": "مشروع تطوير الموقع الإلكتروني الجديد للشركة في الرياض",
    "he": "פרויקט בניית האתר החדש של החברה בתל אביב והסביבה",
    "zh": "公司新网站开发项目计划书以及明年的预算安排和人员",
    "th": "โครงการพัฒนาเว็บไซต์ใหม่ของบริษัทสำหรับปีหน้า",
    "fr": "Où étaient les élèves de Zürich à Noël",
}
FIND = {"ar": "الموقع", "he": "האתר", "zh": "预算", "th": "เว็บไซต์", "fr": unicodedata.normalize("NFD", "ÉLÈVES")}
LONG = "超長い名前" * 20
MD = "- مرحبا بالعالم.\n- البند الثاني.\n\nשלום עולם.\n\n| اسم | عدد |\n|---|---|\n| دانا | 3 |\n\nСмотри отчёт_за_май и план_на_июнь."
# what: where the first letters of an element are drawn, and whether they are inside it
FIRST = """(el) => { const w = document.createTreeWalker(el, NodeFilter.SHOW_TEXT); let n; while ((n = w.nextNode()) && !n.data.trim()); if (!n) return null;
  const at = n.data.search(/\\S/), r = new Range(); r.setStart(n, at); r.setEnd(n, at + 1); const a = r.getBoundingClientRect(), b = el.getBoundingClientRect();
  return { seen: a.left >= b.left - 2 && a.right <= b.right + 2, right: b.right - a.right, left: a.left - b.left, width: b.width }; }"""
CALL = """async ([method, path, body, type]) => { const r = await fetch(path, { method, body: body === null ? undefined : typeof body === 'string' ? body : type ? new Uint8Array(body) : JSON.stringify(body),
  headers: { 'Content-Type': type || 'application/json' } }); const t = await r.text(); let j = null; try { j = JSON.parse(t); } catch (e) {} return { status: r.status, json: j, text: t.slice(0, 300), disp: r.headers.get('Content-Disposition') || '' }; }"""


async def main():
    problems, undo = [], []
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)

        async def opened(width, height):
            ctx = await b.new_context(ignore_https_errors=True, viewport={"width": width, "height": height}, has_touch=width < 700)
            pg = await ctx.new_page()
            pg.on("pageerror", lambda e: None if console_noise(str(e)) else problems.append(f"{width} px: page error {e}"))
            await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]"); await pg.wait_for_selector("#side-tasks", state="attached"); await pg.wait_for_timeout(800)
            return pg

        pg = await opened(1280, 850)

        async def call(method, path, body=None, ctype=None, want=200):
            r = await pg.evaluate(CALL, [method, path, body, ctype])
            if want and r["status"] != want: problems.append(f"{method} {path}: {r['status']} {r['text']}")
            return r

        chats, projs = {}, {}
        try:
            r = await call("POST", "/api/users", {"name": TITLES["ar"][:30], "role": "none"}, want=400)  # an account cannot be removed again, so none is made
            if "role must be" not in r["text"]: problems.append(f"a user name of 30 Arabic letters: {r['text']}")
            for k, t in TITLES.items():
                r = await call("POST", "/api/chats", {"text": t + "\n" + t + "."})
                chats[k] = (r["json"] or {}).get("id") or ((r["json"] or {}).get("chat") or {}).get("id")
                undo.append(("DELETE", f"/api/chats/{chats[k]}"))
            for k, t in (("ar", TITLES["ar"]), ("long", LONG)):
                r = await call("POST", "/api/projects", {"name": t}); projs[k] = r["json"]["id"]; undo.append(("DELETE", f"/api/projects/{projs[k]}"))
            await pg.wait_for_timeout(4000)  # the stand-in model answers
            for k, i in chats.items():
                await call("POST", f"/api/chats/{i}/meta", {"title": TITLES[k]})
            for k, q in FIND.items():
                r = await pg.evaluate("async (q) => (await fetch('/api/search?q=' + encodeURIComponent(q))).text()", q)
                if chats[k] not in r: problems.append(f"search: {q!r} does not find the {k} chat")

            r = await call("POST", "/api/stash", {"name": "Документы"}); sid = r["json"]["id"]; undo.append(("DELETE", f"/api/stash/{sid}"))
            name = "договор аренды.txt"
            r = await pg.evaluate(CALL, ["POST", f"/api/stash/{sid}/resources?name=" + "%20".join(["договор", "аренды.txt"]), list("Договор аренды заканчивается в марте следующего года.".encode("cp1251")), "text/plain"])
            if r["status"] != 200: problems.append(f"a file in windows-1251 is refused: {r['text']}")
            else:
                r = await call("GET", f"/api/stash/{sid}/resources/{r['json']['id']}/file")  # the file as it was added
                if "filename*=UTF-8''%D0%B4%D0%BE%D0%B3" not in r["disp"]: problems.append(f"the download of {name} is named {r['disp']}")
                for _ in range(20):
                    r = await pg.evaluate("async ([id, q]) => { const r = await fetch('/api/stash/' + id + '/search', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ q }) }); return r.status + (await r.text()); }", [sid, "аренды"])
                    if "Договор аренды" in r: break
                    await pg.wait_for_timeout(500)
                else: problems.append(f"the words of the file in windows-1251 are not found: {r[:200]}")
            r = await call("GET", f"/api/projects/{projs['ar']}/download")
            if "filename*=UTF-8''%D9%85" not in r["disp"]: problems.append(f"the Arabic project's download is named {r['disp']}")

            for width, height in ((1280, 850), (390, 844)):
                if width != 1280: pg = await opened(width, height)
                bad = lambda what: problems.append(f"{width} px: {what}")
                async def go(h):
                    await pg.evaluate("(h) => { location.hash = h; }", h); await pg.wait_for_timeout(700)
                    if await pg.evaluate("() => document.documentElement.scrollWidth > innerWidth"): bad(f"{h} is wider than the screen")
                for k in ("ar", "he"):
                    await go("#/chat/" + chats[k])
                    spots = {"header": "#chat-title"} | ({"sidebar": f'[data-chat="{chats[k]}"] .side-task-title'} if width > 700 else {})
                    for what, sel in spots.items():
                        el = pg.locator(sel).first
                        if TITLES[k][:5] not in (await el.text_content() or ""): bad(f"the {k} chat's title in the {what} is {await el.text_content()!r}"); continue
                        f = await el.evaluate(FIRST)
                        if not f["seen"]: bad(f"the {k} title in the {what} shows without its beginning")
                    f = await pg.locator(".bubble").first.evaluate(FIRST)
                    if f["right"] > 30: bad(f"the {k} message does not begin at the right")
                await go("#/projects")
                c = await pg.locator(f'[data-proj="{projs["long"]}"] .pj-card-name').first.bounding_box()
                if not c or c["height"] > 60: bad(f"a long project name takes {c and c['height']} px in its card")
                await go("#/projects/" + projs["long"])
                r = await pg.evaluate("""([md0, first]) => { const d = document.createElement('div'); d.className = 'chat-text md'; d.style.width = '300px'; d.innerHTML = md(md0); document.body.append(d);
                  const f = eval(first), at = (s) => f(d.querySelector(s)), out = { li: at('li'), p: at('p'), dir: getComputedStyle(d.querySelector('ul')).direction, table: getComputedStyle(d.querySelector('table')).direction, em: d.querySelectorAll('em').length };
                  d.remove(); out.marks = markWords('Où est Zürich?', ['zurich']); out.cut = cut('ab👩‍👩‍👧‍👦cd', 4); return out; }""", [MD, FIRST])
                if r["dir"] != "rtl" or r["table"] != "rtl": bad(f"an Arabic list runs {r['dir']}, a table {r['table']}")
                if r["li"]["right"] > 4 or r["p"]["right"] > 4: bad(f"Arabic and Hebrew paragraphs do not begin at the right: {r['li']} {r['p']}")
                if r["em"]: bad("underscores inside Russian file names turn to italics")
                if r["marks"] != "Où est <mark>Zürich</mark>?": bad(f"a found word is marked as {r['marks']}")
                if r["cut"] != "ab…": bad(f"an emoji is cut in half: {r['cut']!r}")
        finally:
            for m, path in reversed(undo): await pg.evaluate(CALL, [m, path, None, None])
        await b.close()
    for x in problems: print("PROBLEM", x)
    print("languages:", "FAILED" if problems else "ok")
    return 1 if problems else 0

sys.exit(asyncio.run(main()))
