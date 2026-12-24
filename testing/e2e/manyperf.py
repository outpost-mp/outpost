# How long the browser takes to draw the Nodes and Models pages with many nodes (job spec J-6, browser half). The rig
# has one real node; the browser copies it to simulate N (manynodes.py), so this measures the page code, not the
# controller (cmd/outpost/perf_nodes_test.go measures that). Each sample is one full redraw as a state push causes it
# (parse a fresh payload with new heartbeat numbers, renderAll) plus the layout it forces. Run after `sh testing/e2e/run.sh up`. SIZES=1,50,100,200 by default.
# Pass: at 100 nodes the p95 redraw of each page is under 250 ms (a push comes every second); 200 is reported only.
import asyncio, os, re, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from manynodes import many
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise
U = "https://127.0.0.1:18460"
SIZES = [int(x) for x in os.environ.get("SIZES", "1,50,100,200,1000").split(",")]
RUNS = int(os.environ.get("RUNS", "12"))
LIMIT_MS = 250
pw = open(E + "pw.txt").read().strip()

MEASURE = r"""async (runs) => {
  const out = [];
  for (let i = 0; i < runs; i++) {
    // a fresh copy with new heartbeat numbers, as each push brings: pages that skip an unchanged redraw cannot skip it
    const txt = JSON.stringify(state).replace(/"cpu_pct":(\d+(?:\.\d+)?)/g, (m, v) => '"cpu_pct":' + ((+v + 7 + i) % 100));
    const t = performance.now();
    state = JSON.parse(txt);
    renderAll();
    document.body.getBoundingClientRect(); void document.body.offsetHeight; // the layout the redraw forces
    out.push(performance.now() - t);
    await new Promise((r) => setTimeout(r, 30));
  }
  out.sort((a, b) => a - b);
  return { p50: out[Math.floor(out.length / 2)], p95: out[Math.floor((out.length - 1) * 0.95)], max: out[out.length - 1], dom: document.getElementsByTagName('*').length };
}"""

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900})
        count = {"n": 1}
        async def route(r):
            resp = await r.fetch(); st = await resp.json()
            st = many(st, count["n"])
            if count["n"] <= 1 and st.get("nodes"): st["nodes"] = st["nodes"][:1]  # a node an earlier script added must not count
            await r.fulfill(response=resp, json=st)
        await ctx.route("**/api/state/events*", lambda r: r.abort())
        await ctx.route("**/api/state", route)
        await ctx.route(re.compile(r".*/api/nodes/[^/]+x\d+/events$"), lambda r: r.fulfill(json={"events": []}))
        pg = await ctx.new_page()
        errs = []
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/"); await pg.fill("#pw", pw); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(1500)
        rows, failed = [], []
        for n in SIZES:
            count["n"] = n
            for name in ["nodes", "models"]:
                await pg.goto(U + "/#/" + name); await pg.wait_for_timeout(300)
                await pg.evaluate("refresh()"); await pg.wait_for_timeout(500)
                got = await pg.evaluate("state.nodes.length")
                assert got == n, f"{got} nodes drawn, want {n}"
                r = await pg.evaluate(MEASURE, RUNS)
                rows.append(f"{n:4d} nodes  {name:7s} redraw p50 {r['p50']:6.1f} ms  p95 {r['p95']:6.1f} ms  max {r['max']:6.1f} ms  ({r['dom']} elements)")
                print(rows[-1], flush=True)
                if n <= 100 and r["p95"] > LIMIT_MS:
                    failed.append(f"{name} with {n} nodes: p95 {r['p95']:.0f} ms, want under {LIMIT_MS}")
        # A long list draws its first 100 rows; the counts and "select all" go by all of them.
        count["n"] = 250
        await pg.goto(U + "/#/nodes"); await pg.evaluate("refresh()"); await pg.wait_for_timeout(500)
        rows = pg.locator('#nodes .nv-row[data-id]')
        online = await pg.evaluate("state.nodes.filter((n) => n.online).length")
        assert online > 200, online
        before = await rows.count()
        assert before < 250, f"{before} rows drawn of 250"
        assert await pg.locator('#nodes [data-act="node-more"]').count() >= 1, "no Show more"
        await pg.locator('#nodes [data-act="node-more"]').first.click(); await pg.wait_for_timeout(200)
        assert await rows.count() > before, "Show more added no rows"
        await pg.locator('#nodes .nk-box').first.check(); await pg.click('[data-nk="all"]')
        assert await pg.evaluate("nkPicked.size") == 250, "select all left out the rows that are not drawn"
        await pg.click('[data-nk="clear"]')
        await pg.click('[data-node-view="settings"]'); await pg.wait_for_timeout(300)
        drawn = await pg.locator('#nodes table.nst tbody tr').count()
        assert drawn == 100, f"{drawn} rows in the settings table, want 100"
        await b.close()
        assert not errs, errs
        assert not failed, failed
        print("manyperf: ok")
asyncio.run(main())
