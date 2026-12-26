# Live preview: an HTML answer and a Mermaid answer show as cards; Open shows them in the
# sandboxed panel (scripts run, network and cookies blocked), Code, versions, Save to project.
import asyncio, base64, os, socket
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/preview/"
os.makedirs(S, exist_ok=True)
from playwright.async_api import async_playwright
from pwlaunch import launch, console_noise, BROWSER
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

PAGE = """Here you go:
```html
<!doctype html>
<html><head><title>Pomodoro timer</title>
<style>body{font:20px system-ui;display:grid;place-items:center;height:90vh;margin:0} b{font-size:64px}</style></head>
<body><div><b id=t>25:00</b><p id=net>checking…</p><p id=ck></p></div>
<script>
document.getElementById('t').textContent = '24:59';
fetch('/api/state').then(() => net.textContent = 'NETWORK OPEN', () => net.textContent = 'network blocked');
try { document.cookie; ck.textContent = 'COOKIES READABLE'; } catch (e) { ck.textContent = 'cookies blocked'; }
let n = 0; const tell = setInterval(() => { parent.postMessage({pvTest: [t.textContent, net.textContent, ck.textContent]}, '*'); if (++n > 40) clearInterval(tell); }, 250);
</script></body></html>
```"""
# A page that tries to reach a server by ways the frame's policy does not cover: a peer connection of its own,
# and one made inside a frame it puts in (plain, in a shadow tree, in a cloned one, in one written as markup).
def reach_page(port):
    go = ("async function go(){ try { const pc = new RTCPeerConnection({iceServers:[{urls:'stun:127.0.0.1:%d'}]}); pc.createDataChannel('x');"
          " await pc.setLocalDescription(await pc.createOffer()); return 'connected' } catch (e) { return 'no' } }" % port)
    inner = "<iframe srcdoc=\"<script>%s; go()</script>\"></iframe>" % go.replace('"', "&quot;")
    return """Here:
```html
<!doctype html>
<html><head><title>Reach test</title></head>
<body><div id=h></div><div><template shadowrootmode="closed">%s</template></div>%s
<script>
%s
const inner = %s;
h.attachShadow({mode: 'closed'}).innerHTML = inner;
const c = document.createElement('div'); document.body.append(c);
c.attachShadow({mode: 'open', clonable: true}).innerHTML = inner; document.body.append(c.cloneNode(true));
Object.prototype.attributeFilter = 1; const d = document.createElement('div'); document.body.append(d);
try { d.attachShadow({mode: 'open'}); } catch (e) {} delete Object.prototype.attributeFilter;
setTimeout(() => { if (d.shadowRoot) d.shadowRoot.innerHTML = inner; }, 300);
go().then((r) => { let n = 0; const tell = setInterval(() => { parent.postMessage({pvReach: r}, '*'); if (++n > 40) clearInterval(tell); }, 250); });
</script></body></html>
```""" % (inner, inner, go, __import__("json").dumps(inner).replace("</", "<\\/"))

DIAGRAM = """```mermaid
graph LR
  A[Owner] --> B(Controller)
  B --> C[Node 1]
  B --> D[Node 2]
```"""

async def pvframe(pg):
    # the preview iframe's own document once it loaded
    for _ in range(150):
        h = await pg.query_selector("#pv-frame")
        f = h and await h.content_frame()
        if f and "/preview/frame" in f.url: return f
        await pg.wait_for_timeout(100)
    raise AssertionError("the preview frame never loaded")

DRAWN = """(b64) => new Promise((done) => { const im = new Image(); im.onload = () => {
  const c = document.createElement('canvas'); c.width = im.width; c.height = im.height; const x = c.getContext('2d'); x.drawImage(im, 0, 0);
  const m = 40, d = x.getImageData(m, m, im.width - 2 * m, im.height - 2 * m).data; let n = 0;
  for (let i = 0; i < d.length; i += 4) if (Math.abs(d[i] - d[d.length - 4]) > 25) n++;
  done(n); }; im.src = 'data:image/png;base64,' + b64; })"""

async def diagram(pg):
    if BROWSER != "firefox":
        await (await pvframe(pg)).locator("svg").first.wait_for(timeout=20000); return
    # Playwright's Firefox loses this frame once a preview has written its own document, so count what is drawn instead.
    n = 0
    for _ in range(40):
        n = await pg.evaluate(DRAWN, base64.b64encode(await pg.locator("#pv-frame").screenshot()).decode())
        if n > 1000: return
        await pg.wait_for_timeout(500)
    raise AssertionError(f"no diagram drawn ({n} pixels)")

async def idle(pg):
    await pg.wait_for_timeout(700)
    await pg.wait_for_function("() => !document.querySelector('#chat-stop') || document.querySelector('#chat-stop').classList.contains('hidden')", timeout=60000)
    await pg.wait_for_timeout(500)

async def main():
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
        errs = []
        ctx = await b.new_context(ignore_https_errors=True, viewport={"width": 1440, "height": 900}, color_scheme="light", device_scale_factor=2)
        pg = await ctx.new_page()
        pg.on("pageerror", lambda e: None if console_noise(str(e)) else errs.append(str(e)))
        await pg.goto(U + "/")
        await pg.fill("#pw", pw); await pg.click("button[type=submit]")
        await pg.wait_for_selector("#side-tasks"); await pg.wait_for_timeout(1000)
        await pg.evaluate("() => post('/api/projects', {name: 'Timer site'})")
        await pg.goto(U + "/#/chat"); await pg.wait_for_selector(".mcard")
        await pg.fill("#chat-text", PAGE); await pg.click("#chat-send")
        await pg.wait_for_selector(".pv-card", timeout=60000); await idle(pg)
        await pg.fill("#chat-text", PAGE.replace("25:00", "50:00")); await pg.click("#chat-send"); await idle(pg)
        cards = await pg.locator(".pv-card").all_inner_texts()
        assert len(cards) == 2 and "pomodoro-timer.html" in cards[0] and "version 2" in cards[1], cards
        await pg.evaluate("() => { window.addEventListener('message', (e) => { if (e.data && e.data.pvTest) window.pvSaid = e.data.pvTest; }); }")
        await pg.click(".pv-card >> nth=1 >> button")
        # The page itself says what it shows: Playwright's Firefox loses the frame once the preview writes its document.
        said = []
        for _ in range(100):
            said = await pg.evaluate("() => window.pvSaid || []")
            if len(said) == 3 and "checking" not in said[1]: break
            await pg.wait_for_timeout(100)
        assert said == ["24:59", "network blocked", "cookies blocked"], said
        assert await pg.eval_on_selector("#pv-ver", "s => s.selectedOptions[0].text") == "Version 2 of 2"
        await pg.screenshot(path=S + "html-light.png")
        await pg.click("#pv-tab-code"); await pg.wait_for_selector("#pv-code:not(.hidden)")
        assert "50:00" in await pg.inner_text("#pv-code")
        await pg.select_option("#pv-ver", "0")
        assert "25:00" in await pg.inner_text("#pv-code")
        await pg.click("#pv-save"); await pg.fill("#pv-save-path", "index.html"); await pg.click("#pv-save-go")
        await pg.wait_for_selector("#toast:has-text('index.html in')")
        await pg.click("#pv-x")
        # Nothing leaves the frame by a peer connection, from the page or from a frame inside it.
        udp = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); udp.bind(("127.0.0.1", 0)); udp.setblocking(False)
        await pg.evaluate("() => { window.addEventListener('message', (e) => { if (e.data && e.data.pvReach) window.pvReach = e.data.pvReach; }); }")
        await pg.fill("#chat-text", reach_page(udp.getsockname()[1])); await pg.click("#chat-send"); await idle(pg)
        await pg.click(".pv-card:has-text('reach-test.html') >> button")
        reach = ""
        for _ in range(100):
            reach = await pg.evaluate("() => window.pvReach || ''")
            if reach: break
            await pg.wait_for_timeout(100)
        await pg.wait_for_timeout(2500)  # time for a frame to load and ask, if one could
        packets = 0
        try:
            while udp.recv(2048): packets += 1
        except BlockingIOError:
            pass
        udp.close()
        assert reach == "no" and packets == 0, (reach, packets)
        await pg.click("#pv-x")
        # Mermaid, dark.
        await pg.emulate_media(color_scheme="dark")
        await pg.fill("#chat-text", DIAGRAM); await pg.click("#chat-send"); await idle(pg)
        await pg.click(".pv-card:has-text('diagram.mmd') >> button")
        await diagram(pg)
        await pg.wait_for_timeout(500)
        await pg.screenshot(path=S + "mermaid-dark.png")
        await pg.click("#pv-x")
        # Phone width.
        await pg.set_viewport_size({"width": 390, "height": 800})
        await pg.click(".pv-card >> nth=0 >> button"); await pg.wait_for_timeout(1500)
        await pg.screenshot(path=S + "phone-dark.png")
        await b.close()
        assert not errs, errs
        print("ok", S)

asyncio.run(main())
