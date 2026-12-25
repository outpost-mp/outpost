"""What the page says about lists the controller cuts off, a node's own jobs, times across a summer time change, a
research report without Regenerate and an answer that failed halfway (docs/roadmap/web-read-totals.md). The controller's
answers are stood in for here, so nothing on the rig changes. Run after `sh testing/e2e/run.sh up`."""
import asyncio, json, os, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
bad = []


def check(ok, what):
    print(("ok    " if ok else "FAIL  ") + what)
    if not ok: bad.append(what)


async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        ctx = await b.new_context(ignore_https_errors=True, locale="en-US", timezone_id="America/New_York")
        r = await ctx.request.post(U + "/api/login", data=json.dumps({"password": open(E + "pw.txt").read().strip()}), headers={"content-type": "application/json"})
        assert r.ok, "sign-in: %d" % r.status
        pg = await ctx.new_page(); errs = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.route("**/api/storage/chats", lambda r: r.fulfill(json={"chats": [{"id": "chat_x", "title": "Big", "total": 5000, "updated": "2026-12-01T10:00:00Z"}], "chats_total": 140}))
        await pg.route("**/api/search?*", lambda r: r.fulfill(json=[{"kind": "chat", "id": "chat_x", "where": "message", "updated": "2026-12-01T10:00:00Z", "more": 7}]))
        await pg.goto(U + "/#/nodes"); await pg.wait_for_function("() => state && state.nodes.length && me.name")
        ev = pg.evaluate

        t = await ev("() => { const was = state.controller_utc_offset; state.controller_utc_offset = -240; const r = [ctlTime('2026-11-02T02:00:00-05:00', true), ctlTime('2026-10-20T06:00:00Z', true), yourTime('2026-11-02T02:00:00-05:00', true)]; state.controller_utc_offset = was; return r; }")
        check("02:00" in t[0], "a time after the summer time change keeps its hour: " + t[0])
        check("02:00" in t[1], "a time in UTC is shown with the controller's offset: " + t[1])
        check(t[2] == "", "no second time when the browser's clock reads the same: " + t[2])

        t = await ev("() => { const n = state.nodes[0], s = state.jobs, o = state.node_jobs; state.jobs = []; state.node_jobs = [{ id: 'job_old', node_id: n.id, status: 'succeeded', command: 'an older job', created: '2026-12-01T10:00:00Z' }]; const h = nodeJobs(n); state.jobs = s; state.node_jobs = o; return h; }")
        check("an older job" in t, "a quiet node lists its own older jobs")

        await pg.fill("#sf-q", "word")
        try: await pg.wait_for_function("() => sfHits.size === 1", timeout=4000)
        except Exception: pass
        check("7 older not shown" in await ev("() => sfCountText(3)"), "a search says how many older matches were left out")
        await ev("() => { $('sf-q').value = ''; $('sf-q').dispatchEvent(new Event('input')); }"); await pg.wait_for_function("() => !sfQ")
        check(await ev("() => sfCountText(3)") == "3 matches", "the count is plain again after the search")

        t = await ev("() => { const d = pjData; pjData = { artifacts: [{ kind: 'result', name: 'a.zip', url: '/x', time: '2026-12-01T10:00:00Z' }], artifacts_total: 250 }; openPjArts(); const h = $('pj-arts-body').textContent; closeModal('modal-pj-arts'); pjData = d; return h; }")
        check("newest 1 of 250" in t, "all artifacts: says how many there are")

        await ev("() => loadStorageChats()")
        check("1 largest of 140" in await ev("() => $('st-chats').textContent"), "chats by size: says how many there are")

        t = await ev("""() => { const c = chatCur; chatCur = { id: 'chat_t', messages: [{ id: 'q', role: 'user', text: 'hi' }, { id: 'a', role: 'assistant', text: 'half an answer', error: 'the node went away' }, { id: 'r', role: 'assistant', text: 'the report' }] };
          const h = chatMsgsParts(); chatCur = c; return h; }"""); t = [next((x for x in t if m in x), "") for m in ("data-mid=\"q", "half an", "the report")]
        check("half an answer" in t[1] and "the node went away" in t[1], "a failed answer shows what it wrote and the error")
        check("data-regen" in t[1] and "data-regen" not in t[2], "Regenerate is offered on an answer to a message, not on a report")
        check(not errs, "no script errors: " + "; ".join(errs))
        await b.close()
    print("read_totals: " + ("%d failed" % len(bad) if bad else "ok")); sys.exit(1 if bad else 0)


asyncio.run(main())
