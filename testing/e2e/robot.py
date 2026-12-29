"""A robot that uses the web UI at random: it clicks, types, drags, resizes, scrolls, goes back and forward, reloads and
changes pages, as an admin and as a plain user, on a computer's screen and on a phone's, while other things on the
cluster change too. After every step it looks for what must never happen: script errors, answers of 500 and up, a plain
user offered something that is refused, blank or frozen pages, dialogs that do not close, typing that is lost, controls
that stay greyed out, "undefined" on the page, typed HTML that runs, and memory that keeps growing.

    OUTPOST_E2E_DIR=$PWD/testing/e2e/run python3 testing/e2e/robot.py                     the short nightly run
    ... robot.py --minutes 60 --rounds 4 --seed 7                                         hours of it, a new seed each round
    ... robot.py --seed 7 --only admin-phone                                              one of the four walkers again
    ... robot.py --replay <folder>/steps-admin-phone.jsonl --only admin-phone             the same steps once more

It uses the rig's program and nothing else of the rig: its own controller, node, stub, ports (19500 and up) and folder,
filled with about three months of chats, tasks, projects and artifacts. A seed gives the same choices; what the page
shows also depends on timing, so every step is written down too, and --replay does those steps again by element.
Steps, screenshots and logs of a run are in $OUTPOST_E2E_DIR/robot/. A finding is printed once, with its seed, the
walker and the steps before it."""
import argparse, asyncio, collections, http.cookiejar, json, os, random, re, shutil, signal, ssl, subprocess, sys, tempfile, time, traceback, urllib.error, urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
from playwright.async_api import async_playwright, Error as PWError
from pwlaunch import launch, console_noise, BROWSER

ap = argparse.ArgumentParser()
ap.add_argument("--minutes", type=float, default=4); ap.add_argument("--rounds", type=int, default=1)
ap.add_argument("--seed", type=int, default=0, help="0: today's date, so every night is another one")
ap.add_argument("--only", default="", help="walkers to run, e.g. admin-desk,user-phone")
ap.add_argument("--replay", default=""); ap.add_argument("--port", type=int, default=19500)
ap.add_argument("--no-reload", action="store_true", help="no reloads, to watch the memory of a page left open")
ap.add_argument("--no-churn", action="store_true", help="nothing else changes on the cluster")
ap.add_argument("--base", default="", help="folder that keeps the filled data between runs")
A = ap.parse_args()
SEED = A.seed or int(time.strftime("%Y%m%d"))
E = os.path.abspath(os.environ.get("OUTPOST_E2E_DIR", ".")) + "/"
OUT = E + ("robot/" if A.port == 19500 else f"robot-{A.port}/")
U = f"https://127.0.0.1:{A.port}"
STUB = A.port + 90
PW, USER, USERPW = "robot-test-password", "Robin", "robins password"
WALKERS = {"admin-desk": ("admin", 1440, 900), "user-phone": ("user", 390, 844), "admin-phone": ("admin", 390, 844), "user-desk": ("user", 1280, 800)}
CTX = ssl._create_unverified_context()

# Requests the robot's clicks may not really make: they would lock it out, or end or replace the programs under test.
# The page gets a refusal with words, as it could from the controller.
BLOCKED = re.compile(r"^(POST /api/(password|tls|tls/authority|setup|sessions/logout-all|users/[^/]+|users/[^/]+/invite|controller/(update|rollback)|update-everything|nodes/update|nodes/[^/]+/(update|rollback|restart))"
                     r"|DELETE /api/(sessions|users|nodes)/[^/]+)$")
# Findings that are right as they are: (kind, words in it).
FINE = []  # (kind, words in it): findings that are known and not worth a failed run


# ---------- the rig ----------
def client():
    return urllib.request.build_opener(urllib.request.HTTPSHandler(context=CTX), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))


def call(op, path, body=None, method=None):
    r = urllib.request.Request(U + path, json.dumps(body).encode() if body is not None else None, {"Content-Type": "application/json"}, method=method)
    with op.open(r, timeout=30) as f:
        raw = f.read()
    try: return json.loads(raw or b"null")
    except ValueError: return raw


def until(what, fn, secs=60):
    end = time.time() + secs
    while time.time() < end:
        try:
            v = fn()
            if v: return v
        except (OSError, KeyError, ValueError): pass
        time.sleep(0.3)
    raise SystemExit(f"robot: {what} did not happen in {secs} s; logs are in {OUT}")


class Rig:
    """A controller and a node of the robot's own, on the folder d (d/ctl, d/node)."""
    def __init__(self, d):
        self.d, self.procs = d, []

    def run(self, *cmd, log):
        env = {**os.environ, "OUTPOST_ANTHROPIC_URL": f"http://127.0.0.1:{STUB}", "OUTPOST_TEST_DDG": f"http://127.0.0.1:{STUB}/ddg", "OUTPOST_GITHUB_API": "http://127.0.0.1:1",
               "OUTPOST_NO_PYLIBS": "1", "OUTPOST_TEST_HF": "http://127.0.0.1:1", "OUTPOST_PYPI_URL": "http://127.0.0.1:1", "OUTPOST_PEER_PORT": str(A.port + 40), "HOME": self.d}
        p = subprocess.Popen(cmd, stdout=open(OUT + log, "ab"), stderr=subprocess.STDOUT, cwd=self.d, env=env, start_new_session=True)
        self.procs.append(p)
        return p

    def controller(self):
        self.ctl = self.run(E + "outpost", "controller", "--listen", f"127.0.0.1:{A.port}", "--advertise", U, "--data", self.d + "/ctl", log="ctl.log")
        until("the controller's start", lambda: call(client(), "/healthz") is not None)

    def node(self, *join):
        self.run(E + "outpost", "node", *join, "--data", self.d + "/node", log="node.log")

    def stub(self):
        self.run(sys.executable, HERE + "/mock_claude.py", str(STUB), log="claude.log")

    def stop(self):
        for p in reversed(self.procs):
            if p.poll() is None: p.send_signal(signal.SIGTERM)
        for p in self.procs:
            try: p.wait(15)
            except subprocess.TimeoutExpired: p.kill(); p.wait()
            try: os.killpg(p.pid, signal.SIGKILL)  # a node leaves its model servers to the service manager
            except ProcessLookupError: pass
        self.procs = []


def fill(base):
    """The data every round starts with: three months of made-up work, half of it the plain user's."""
    os.makedirs(base)
    root = os.path.dirname(os.path.dirname(HERE))
    env = {**os.environ, "OUTPOST_YEARS_DIR": base + "/ctl", "OUTPOST_YEARS_PART": "20"}
    subprocess.run(["go", "test", "-tags", "perf", "-count=1", "-run", "TestWriteYearsFolder", "./cmd/outpost"], cwd=root, env=env, check=True)
    shutil.copytree(HERE + "/fixtures/ctl-seed", base + "/ctl", dirs_exist_ok=True)
    shutil.copytree(E + "ctl/runtime", base + "/ctl/runtime", dirs_exist_ok=True)  # the stub llama.cpp as run.sh packed it
    rig = Rig(base)
    try:
        rig.stub(); rig.controller()
        adm = client()
        call(adm, "/api/setup", {"password": PW})
        call(adm, "/api/settings", {"anthropic_key": "sk-test-key", "default_planner": "claude", "default_cap_usd": 2, "setup_wizard_done": True})
        rig.node("--join", call(adm, "/api/tokens", {})["token"])
        nid = until("the node", lambda: [n["id"] for n in call(adm, "/api/state")["nodes"] if n["online"]])[0]
        call(adm, f"/api/nodes/{nid}/settings", {"exec_enabled": True})
        call(adm, f"/api/nodes/{nid}/load", {"name": "tiny-test", "ctx": 4096})
        until("the model", lambda: [n for n in call(adm, "/api/state")["nodes"] if (n.get("heartbeat") or {}).get("inference_ready")])
        usr = client()
        call(usr, "/api/invite/" + call(adm, "/api/users", {"name": USER})["invite"].split("/")[-1], {"password": USERPW})
        uid = call(usr, "/api/me")["id"]
        for who, op in (("admin", adm), (USER, usr)):
            for i in range(3):
                call(op, "/api/groups", {"name": f"Group {i} of {who}"})
                call(op, "/api/memory", {"text": f"{who} likes answer style {i}"})
                call(op, "/api/projects", {"name": f"Project {i} of {who}"})
        call(adm, "/api/ssh-servers", {"name": "shed", "host": "127.0.0.1", "port": 1, "user": "admin", "auth": "password", "password": "example"})
    finally:
        rig.stop()
    for kind in ("chats", "tasks", "stash"):  # what the made-up Ann, Ben and Cat own becomes the plain user's
        for folder, _, files in os.walk(f"{base}/ctl/{kind}"):
            for f in files:
                if not f.endswith((".json", ".bak")): continue
                p = folder + "/" + f
                with open(p, encoding="utf-8") as h: s = h.read()
                t = re.sub(r'("owner":\s*)"u_(ann|ben|cat)"', lambda m: m[1] + json.dumps(uid), s)
                if t != s:
                    with open(p, "w", encoding="utf-8") as h: h.write(t)
    with open(base + "/ready", "w") as h: h.write(uid)


# ---------- the page's half ----------
HELPER = r"""(() => {
  if (window.__rb || window.top !== window) return;
  const rb = window.__rb = { slow: [], last: null, typed: null, flying: 0, quiet: Date.now() };
  try { new PerformanceObserver((l) => l.getEntries().forEach((e) => { if (e.duration > 1000) rb.slow.push(Math.round(e.duration)); })).observe({ type: 'longtask', buffered: true }); } catch (e) {}
  window.print = () => setTimeout(() => dispatchEvent(new Event('afterprint')), 50); // the print dialog of a browser stops its page
  const f0 = window.fetch;
  window.fetch = (...a) => { rb.flying++; return f0(...a).finally(() => { rb.flying--; rb.quiet = Date.now(); }); };
  const seen = (e) => { const r = e.getBoundingClientRect(); return r.width > 2 && r.height > 2 && e.checkVisibility({ visibilityProperty: true, opacityProperty: true }) ? r : null; };
  rb.overlays = () => [...document.querySelectorAll('.overlay:not(.hidden), #fileview:not(.hidden), .ctx-menu:not(.hidden), details.menu[open]')].filter(seen);
  rb.dialogs = () => rb.overlays().filter((e) => e.matches('.overlay'));
  const name = (e) => (e.getAttribute('aria-label') || e.title || e.innerText || e.placeholder || '').trim().replace(/\s+/g, ' ').slice(0, 40);
  // kind: the same for all rows of a list, so that a list of 100 rows is no more likely than one button
  rb.kind = (e) => {
    if (e.id && !/\d{3}/.test(e.id)) return '#' + e.id;
    const d = Object.keys(e.dataset).filter((k) => k !== 'cl').map((k) => k + (/^(act|ctx|new|sec|nf|go)$/.test(k) ? '=' + e.dataset[k] : '')).join(',');
    const up = e.closest('[id]'); const t = !d && e.matches('button') && !/\d/.test(name(e)) ? name(e).slice(0, 18) : '';
    return (up ? '#' + up.id.replace(/\d+/g, 'N') + ' ' : '') + e.tagName.toLowerCase() + '.' + [...e.classList].slice(0, 2).join('.') + '[' + d + ']' + t;
  };
  rb.path = (e) => {
    const out = [];
    for (let x = e; x && x !== document.body; x = x.parentElement) {
      if (x.id) { out.unshift('#' + CSS.escape(x.id)); return out.join(' > '); }
      out.unshift(x.tagName.toLowerCase() + ':nth-child(' + ([...x.parentElement.children].indexOf(x) + 1) + ')');
    }
    return 'body > ' + out.join(' > ');
  };
  const CLICK = 'button, a[href], summary, select, input, textarea, label, [data-act], [role=button], [role=tab], [role=menuitem], [role=option], [draggable=true], [tabindex="0"], [contenteditable=true], iframe, .col-grip, canvas';
  rb.list = (what) => {
    const tops = rb.dialogs(), root = tops.length ? tops[tops.length - 1] : document;
    const sel = what === 'text' ? 'textarea, input:not([type]), input[type=text], input[type=search], input[type=number], input[type=url], input[type=password], [contenteditable=true]'
      : what === 'drag' ? '[draggable=true], .col-grip, [role=separator], input[type=range], canvas' : CLICK;
    const out = new Map();
    root.querySelectorAll(sel).forEach((e) => {
      if (e.disabled || e.readOnly && what === 'text' || e.closest('[inert]') || !seen(e)) return;
      if (e.matches('a[href]') && !e.getAttribute('href').startsWith('#') && new URL(e.href).origin !== location.origin) return;
      const k = rb.kind(e); if (!out.has(k)) out.set(k, []); out.get(k).push(e);
    });
    rb.found = [...out.values()];
    return [...out].map(([k, v]) => [k, v.length]);
  };
  // place brings the element on the screen and says where to press; '' in hit means that something else lies over it
  rb.place = (e) => {
    if (!e || !e.isConnected) return null;
    let r = e.getBoundingClientRect();
    if (r.bottom < 4 || r.top > innerHeight - 4 || r.right < 4 || r.left > innerWidth - 4) { e.scrollIntoView({ block: 'center', inline: 'nearest' }); r = e.getBoundingClientRect(); }
    const x = Math.max(1, Math.min(innerWidth - 2, r.left + r.width / 2)), y = Math.max(1, Math.min(innerHeight - 2, r.top + r.height / 2));
    const h = document.elementFromPoint(x, y);
    rb.last = { e, t: Date.now(), was: !!e.disabled };
    return { x, y, w: r.width, h: r.height, hit: !!h && (e === h || e.contains(h) || h.contains(e)), name: name(e), path: rb.path(e), kind: rb.kind(e) };
  };
  const pressed = [];
  document.addEventListener('click', (ev) => { const b = ev.target.closest && ev.target.closest('button, input, select'); if (b && ev.isTrusted) { pressed.push({ b, t: Date.now(), k: rb.kind(b) }); if (pressed.length > 40) pressed.shift(); } }, true);
  const words = (e) => e.isContentEditable ? e.innerText : e.value;
  rb.typedNow = (e) => { rb.typed = { e, path: rb.path(e), v: words(e), at: location.hash }; return rb.typed.v; };
  rb.typedStill = () => {
    const t = rb.typed; if (!t) return null;
    const e = t.e.isConnected ? t.e : document.querySelector(t.path);
    // The cap box belongs to the plan card, which goes when the plan is approved (also by a press still on its way).
    const planGone = !e && t.path === '#ta-cap' && !document.querySelector('[data-act=task-approve]');
    return { was: t.v, now: e ? words(e) : null, same: t.e.isConnected, path: t.path, moved: location.hash !== t.at || planGone };
  };
  rb.look = (deep) => {
    const out = { slow: rb.slow.splice(0), url: location.hash, ran: window.__ran || 0, bad: [], login: false, blank: '', stuck: [], dialogs: rb.dialogs().length };
    const app = document.getElementById('app');
    if (!app) return { ...out, gone: true };
    if (app.classList.contains('hidden')) { out.login = true; return out; }
    const secs = [...document.querySelectorAll('section[data-page]:not(.hidden)')];
    if (!secs.length) out.blank = 'no page shows';
    else if (typeof state !== 'undefined' && state && secs[0].innerText.trim().length < 3 && !secs[0].querySelector('input, textarea, canvas, iframe, img')) out.blank = 'nothing on ' + secs[0].dataset.page;
    if (rb.flying === 0 && Date.now() - rb.quiet > 4000) for (const p of pressed) if (p.b.isConnected && p.b.disabled && Date.now() - p.t > 12000 && seen(p.b) && !(p.b.id === 'chat-send' && /answer ends/.test(p.b.title))) out.stuck.push(p.k);
    if (deep) {
      const w = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
      for (let n; (n = w.nextNode());) {
        const m = /\[object \w+\]|\bundefined\b|\bNaN\b|Invalid Date|is not a function|is not iterable|Cannot read prop|\bnull\b/.exec(n.data);
        if (m && n.data.length < 300 && !n.parentElement.closest('script, style, template, pre, code, textarea, .chat-text, svg') && seen(n.parentElement)) out.bad.push(m[0] + ' in ' + rb.kind(n.parentElement) + ': ' + n.data.trim().slice(0, 80));
      }
      const d = document.documentElement;
      if (d.scrollWidth > d.clientWidth + 2) {
        const held = (e) => { for (let x = e.parentElement; x && x !== document.body; x = x.parentElement) if (getComputedStyle(x).overflowX !== 'visible') return true; return false; };
        const w = [...document.querySelectorAll('body *')].filter((e) => e.getBoundingClientRect().right > d.clientWidth + 2 && getComputedStyle(e).position !== 'fixed' && !held(e) && seen(e));
        out.wide = w.length ? rb.kind(w[w.length - 1]) : 'something not seen';
      }
    }
    return out;
  };
})()"""

TEXTS = ["hello", "make a word counter", "tests", "x", "7", "0", "-1", "99999999999", "a b c", "schöne Grüße, señor", "日本語のテキスト", "שלום עולם", "👩‍👩‍👧 family", "/", "/help", "@", "#", "  ", "line one\nline two\nline three",
         "<img src=x onerror=\"window.__ran=1\">", "\"><b>bold</b>", "{\"a\": [1, 2}", "**bold** `code` [link](javascript:window.__ran=1)", "```js\nlet a = 1;\n```", "example.local", "https://example.local/a?b=c", "10%", "long " * 300]
KEYS = ["Escape", "Escape", "Tab", "Shift+Tab", "Enter", "Space", "ArrowDown", "ArrowUp", "ArrowLeft", "ArrowRight", "Home", "End", "PageDown", "PageUp", "Backspace", "Delete", "F2", "Shift+F10", "Control+k", "Control+/", "?", "Control+a", "Control+z", "Control+Enter"]
PAGES = ["chat", "chat", "projects", "stash", "skills", "nodes", "models", "spending", "scheduled", "settings", "image", "cad", "users"]
SIZES = [(1440, 900), (1920, 1080), (1024, 700), (800, 600), (390, 844), (844, 390), (640, 400)]
WEIGHTS = {"click": 55, "type": 12, "key": 9, "page": 5, "scroll": 5, "back": 3, "forward": 2, "drag": 3, "right": 3, "double": 2, "fast": 2, "resize": 1.5, "reload": 1, "draft": 1.5, "hover": 1, "offline": 0.4}

found = {}      # finding -> its first report
counts = collections.Counter()
kinds = collections.Counter()
answers = collections.Counter()


def shape(path):
    path = path.split("?")[0]
    return re.sub(r"/(?:n\d+|(?=[^/]*\d)[\w%.:-]{6,})(?=/|$)", "/{id}", path)


class Frozen(Exception): pass


class Walker:
    def __init__(self, name, seed, browser, end):
        self.name, self.seed, self.b, self.end = name, seed, browser, end
        self.role, self.w, self.h = WALKERS[name]
        self.r = random.Random(f"{seed}/{name}")
        self.steps, self.n, self.used, self.left_at = [], 0, collections.Counter(), 0
        self.log = open(f"{OUT}steps-{name}.jsonl", "w", encoding="utf-8")
        self.shots, self.mem, self.old_dialog, self.blank, self.logged_out, self.chooser = 0, [], 0, 0, False, None

    async def find(self, kind, what):
        """Notes one finding, once: the first time with a picture and the steps before it."""
        key = f"{kind}: {what}"
        counts[key] += 1
        if key in found: return
        fine = any(k == kind and w in what for k, w in FINE)
        found[key] = {"walker": self.name, "seed": self.seed, "step": self.n, "url": self.pg.url.split("#")[-1], "steps": self.steps[-8:], "fine": fine}
        if fine: return
        print(f"FOUND {key}\n      {self.name}, seed {self.seed}, step {self.n}, at #{found[key]['url']}", flush=True)
        for s in self.steps[-6:]: print("      " + json.dumps(s, ensure_ascii=False)[:230], flush=True)
        self.shots += 1
        if self.shots <= 40 and kind != "frozen":
            try: await self.pg.screenshot(path=f"{OUT}{self.seed}-{self.name}-{self.n}.png", timeout=5000)
            except PWError: pass

    def soon(self, kind, what): asyncio.ensure_future(self.find(kind, what))

    async def js(self, code, arg=None, secs=15):
        try: return await asyncio.wait_for(self.pg.evaluate(code, arg), secs)
        except asyncio.TimeoutError: raise Frozen(code[:60])

    async def open(self):
        phone = self.w < 700
        kw = {} if BROWSER == "firefox" else {"is_mobile": phone}
        self.ctx = await self.b.new_context(ignore_https_errors=True, viewport={"width": self.w, "height": self.h}, has_touch=phone, accept_downloads=True, color_scheme=self.r.choice(["dark", "light"]), **kw)
        self.ctx.set_default_timeout(15000)
        await self.ctx.add_init_script(HELPER)
        await self.ctx.route(lambda u: not u.startswith((U, "blob:", "data:")), lambda r: r.abort())
        await self.ctx.route(lambda u: u.startswith(U + "/api/"), self.gate)
        self.pg = await self.ctx.new_page()
        self.ctx.on("page", lambda p: asyncio.ensure_future(self.popup(p)))
        self.pg.on("pageerror", lambda e: None if console_noise(str(e)) else self.soon("script error", re.sub(r"[\w-]*\d{4,}\w*", "N", str(e).split("\n")[0])[:200] + " | " + self.where(e)))
        self.pg.on("console", self.console)
        self.pg.on("response", self.response)
        self.pg.on("crash", lambda _: self.soon("crash", "the page's process ended"))
        self.pg.on("dialog", lambda d: asyncio.ensure_future(self.dialog(d)))
        self.pg.on("filechooser", lambda c: setattr(self, "chooser", c))
        await self.pg.goto(U + "/")
        await self.sign_in()

    def where(self, e):
        m = re.findall(r"(\w+\.js):(\d+)", getattr(e, "stack", "") or "")
        return " < ".join(f"{a}:{b}" for a, b in m[:3])

    async def sign_in(self):
        await self.pg.wait_for_selector("#pw", state="visible")
        if await self.pg.locator("#login-name").is_visible(): await self.pg.fill("#login-name", "admin" if self.role == "admin" else USER)
        await self.pg.fill("#pw", PW if self.role == "admin" else USERPW)
        await self.pg.click("#login-form button[type=submit]")
        await self.pg.wait_for_selector("#app:not(.hidden)")
        await self.pg.wait_for_timeout(700)

    async def gate(self, route):
        q = route.request
        what = q.method + " " + q.url[len(U):].split("?")[0]
        if what == "POST /api/logout": self.logged_out = True
        try:
            if BLOCKED.match(what): await route.fulfill(status=409, json={"error": "the robot may not do this"})
            else: await route.continue_()
        except PWError: pass  # the page has gone on

    async def popup(self, p):
        if p == self.pg: return
        try:
            await asyncio.sleep(1); await p.close()
        except PWError: pass

    async def dialog(self, d):
        if d.type != "beforeunload": self.soon("browser dialog", d.type + " " + d.message[:80])
        try: await d.accept()
        except PWError: pass

    async def file(self, c):
        n = self.r.choice(["notes.txt", "data.csv", "a b ü.md", "empty.txt", "pic.png", "page.html"])
        body = b"" if n == "empty.txt" else b"\x89PNG\r\n\x1a\nbroken" if n == "pic.png" else b"one,two\n1,2\n" * 20
        self.chooser = None
        try: await c.set_files({"name": n, "mimeType": "application/octet-stream", "buffer": body})
        except PWError: pass

    def console(self, m):
        if m.type != "error" or console_noise(m.text) or "Failed to load resource" in m.text: return
        self.soon("console error", re.sub(r"[\w-]*\d{4,}\w*", "N", m.text)[:220])

    def response(self, r):
        if not r.url.startswith(U + "/") or r.status < 400: return
        what = f"{r.status} {r.request.method} {shape(r.url[len(U):])}"
        answers[f"{self.role} {what}"] += 1
        if re.search(r"/(null|undefined|NaN)(/|$)", what): self.soon("asks for nothing", what)
        # 502 to 504 are the controller's words for something outside that did not answer: the robot's rig has no internet
        if r.status in (500, 501) or (r.status == 403 and self.role == "user"): asyncio.ensure_future(self.refused(r, what))

    async def refused(self, r, what):
        try: body = (await r.text())[:120].strip()
        except PWError: body = ""
        await self.find("refused" if r.status == 403 else "server error", re.sub(r"[\w-]*\d{4,}\w*", "N", what + " " + body))

    def note(self, act, **kw):
        s = {"n": self.n, "act": act, "at": self.pg.url.split("#")[-1][:60], **kw}
        self.steps.append(s); del self.steps[:-30]
        self.log.write(json.dumps(s, ensure_ascii=False) + "\n"); self.log.flush()

    async def pick(self, what="click"):
        """An element at random: first a kind of control (the ones used least are likelier), then one of that kind."""
        kinds_here = await self.js("(w) => __rb.list(w)", what)
        if not kinds_here: return None
        weights = [1 / (1 + self.used[k]) ** 1.5 for k, _ in kinds_here]
        i = self.r.choices(range(len(kinds_here)), weights)[0]
        k, n = kinds_here[i]
        self.used[k] += 1; kinds[k] += 1
        return await self.js("([i, j]) => __rb.place(__rb.found[i][j])", [i, self.r.randrange(n)])

    async def again(self, path):  # for --replay
        return await self.js("(p) => __rb.place(document.querySelector(p))", path)

    async def step(self, act, old=None):
        r, pg, m = self.r, self.pg, self.pg.mouse
        get = (lambda what="click": self.again(old["path"])) if old else self.pick
        if act in ("click", "right", "double", "fast", "hover"):
            p = await get()
            if not p: return
            self.note(act, kind=p["kind"], name=p["name"], path=p["path"], **({} if p["hit"] else {"covered": True}))
            if act == "hover": await m.move(p["x"], p["y"])
            elif act == "fast":
                for _ in range(4): await m.click(p["x"], p["y"])
            else: await m.click(p["x"], p["y"], button="right" if act == "right" else "left", click_count=2 if act == "double" else 1)
        elif act == "type":
            p = await get("text")
            if not p: return
            text = old["text"] if old else r.choice(TEXTS)
            enter = old["enter"] if old else r.random() < 0.25
            self.note(act, kind=p["kind"], path=p["path"], text=text, enter=enter)
            await m.click(p["x"], p["y"])
            if len(text) < 30: await pg.keyboard.type(text.replace("\n", " "))
            else: await pg.keyboard.insert_text(text)
            await asyncio.sleep(0.05)
            if enter: await pg.keyboard.press("Enter"); return
            v = await self.js("() => { const a = document.activeElement; return a && a !== document.body && (a.isContentEditable || 'value' in a) ? __rb.typedNow(a) : null; }")
            if v:
                await asyncio.sleep(r.choice([0.3, 1.2, 2.6]))
                s = await self.js("() => __rb.typedStill()")
                if s and not s["moved"] and s["now"] != s["was"] and s["was"].strip() not in (s["now"] or ""):  # more text is late typing
                    await self.find("typing lost", f"{p['kind']} held {s['was'][:30]!r}, later {str(s['now'])[:30]!r}")
        elif act == "draft":  # what is written to a chat is still there after another page and after a reload
            box = pg.locator("#chat-text")
            if not await box.is_visible() or not await box.is_enabled() or await self.js("() => __rb.dialogs().length"): return
            text = f"a thought {self.n} not sent yet"
            here = await self.js("() => location.hash")
            typed_in = await self.js("() => chatWant")   # the conversation the box belongs to
            how = old["how"] if old else r.choice(["page", "reload", "back"])
            if A.no_reload and how == "reload": how = "page"
            self.note(act, how=how, text=text)
            await self.js("() => document.getElementById('chat-text').focus()"); await pg.keyboard.press("Control+a"); await pg.keyboard.insert_text(text)
            await asyncio.sleep(0.1)
            if how == "reload": await pg.reload()
            else:
                await self.js("() => { location.hash = '#/spending'; }"); await asyncio.sleep(0.5)
                if how == "back": await pg.go_back()
                else: await self.js("(h) => { location.hash = h; }", here or "#/chat")
            for _ in range(20):
                await asyncio.sleep(0.25)
                now = await self.js("() => (document.getElementById('chat-text') || {}).value")
                if now and text in now: break
            else:
                # A project's address can show another conversation the next time: the one used last in a visit, then its
                # main one. The text is not lost when it is still kept for the conversation it was typed in.
                kept = await self.js("""([w, t]) => chatWant !== w && Object.entries((JSON.parse(sessionStorage.getItem('outpost.chatBox') || '{}')).boxes || {})
                    .some(([k, b]) => k.endsWith('/' + w) && b.v.includes(t))""", [typed_in, text])
                if not kept: await self.find("typing lost", f"a message not sent yet is gone after {how}, at {re.sub(r'[0-9a-f]{10,}', 'N', here)}: {str(now)[:40]!r}")
        elif act == "key":
            k = old["key"] if old else r.choice(KEYS)
            self.note(act, key=k); await pg.keyboard.press(k)
        elif act == "page":
            h = old["to"] if old else await self.address()
            if await self.js("() => __rb.dialogs().length"): return  # no link can be reached under a dialog
            self.note(act, to=h); await self.js("(h) => { location.hash = h; }", h)
        elif act == "scroll":
            x, y, d = (old["x"], old["y"], old["d"]) if old else (r.randrange(self.w), r.randrange(self.h), r.choice([-3000, -600, 300, 900, 6000]))
            self.note(act, x=x, y=y, d=d); await m.move(x, y)
            if BROWSER == "webkit" and self.w < 700: await self.js("(d) => scrollBy(0, d)", d)
            else: await m.wheel(0, d)
        elif act in ("back", "forward"):
            self.note(act); await self.js("(n) => history.go(n)", -1 if act == "back" else 1)
        elif act == "drag":
            p = await get("drag")
            if not p: return
            q = (await self.again(old["to"]) if old else await self.pick()) or p
            self.note(act, kind=p["kind"], path=p["path"], to=q["path"])
            p = await self.again(p["path"]) or p
            await m.move(p["x"], p["y"]); await m.down(); await m.move(p["x"] + 8, p["y"] + 8)
            await m.move(q["x"], q["y"], steps=5); await asyncio.sleep(0.1); await m.up()
        elif act == "resize":
            w, h = (old["w"], old["h"]) if old else r.choice(SIZES) if self.w > 700 else r.choice([(390, 844), (844, 390), (360, 640), (430, 932)])
            self.note(act, w=w, h=h); self.w, self.h = w, h
            await pg.set_viewport_size({"width": w, "height": h})
        elif act == "reload":
            if A.no_reload: return
            self.note(act); await pg.reload()
        elif act == "offline":
            secs = old["secs"] if old else r.choice([1, 4])
            self.note(act, secs=secs); await self.ctx.set_offline(True); await asyncio.sleep(secs); await self.ctx.set_offline(False)

    async def address(self):
        d = await self.js("""() => ({ t: (typeof tasks === 'undefined' ? [] : tasks).slice(0, 60).map((x) => x.id), c: (typeof sideChats === 'undefined' ? [] : sideChats || []).slice(0, 60).map((x) => x.id),
            p: (typeof projects === 'undefined' ? [] : projects).map((x) => x.id), n: (typeof state === 'undefined' || !state ? [] : state.nodes).map((x) => x.id) })""")
        r, kind = self.r, self.r.random()
        if kind < 0.18 and d["c"]: return "#/chat/" + r.choice(d["c"])
        if kind < 0.33 and d["t"]: return "#/tasks/" + r.choice(d["t"])
        if kind < 0.45 and d["p"]: return "#/projects/" + r.choice(d["p"])
        if kind < 0.50 and d["n"]: return f"#/nodes/{r.choice(d['n'])}/settings"
        if kind < 0.53: return r.choice(["#/chat/chat_none", "#/tasks/task_none", "#/projects/proj_none", "#/nowhere", "#", "#/chat/%00", "#/nodes/none/settings"])
        return "#/" + r.choice(PAGES if self.role == "admin" else PAGES[:-1])

    async def close_dialogs(self):
        """Esc closes one layer at a time; a dialog that stays must close with its own button."""
        for i in range(8):
            before = await self.js("() => __rb.dialogs().map((e) => e.id)")
            if not before: self.old_dialog = 0; return
            if i == 7: break
            await self.pg.keyboard.press("Escape"); await asyncio.sleep(0.25)
        name = before[-1]
        await self.find("dialog", f"{name} does not close with Esc")
        await self.js("""() => { const o = __rb.dialogs().pop(); const b = o && [...o.querySelectorAll('button')].find((x) => !x.disabled && (x.matches('[data-close], .close') || /^(cancel|close|stay|done)$/i.test(x.innerText.trim()))); if (b) b.click(); }""")
        await asyncio.sleep(0.4)
        if name in await self.js("() => __rb.dialogs().map((e) => e.id)"):
            await self.find("dialog", f"{name} does not close at all")
            await self.pg.reload()
        self.old_dialog = 0

    async def look(self):
        deep = self.n % 6 == 0
        if not self.pg.url.startswith(U + "/") or re.match(r"/((api|m|t)/|licenses$)", self.pg.url[len(U):]):   # plain answers, not the app
            await self.pg.goto(U + "/#/chat"); return
        s = await self.js("(d) => window.__rb ? __rb.look(d) : null", deep)
        if not s: return
        for ms in s["slow"]: await self.find("slow", f"the page stood still for over {ms // 1000} s on {re.sub(r'[0-9a-f]{8,}.*', 'N', s['url'])}")
        if s["ran"]: await self.find("typed HTML ran", s["url"]); await self.js("() => { window.__ran = 0; }")
        if s["login"]:
            await asyncio.sleep(1.5)
            s = await self.js("() => window.__rb ? __rb.look(false) : null") or s
            if s["login"]:
                if not self.logged_out: await self.find("signed out", "the sign-in page came up by itself")
                self.logged_out = False
                await self.pg.goto(U + "/"); await self.pg.reload()
                if await self.js("() => document.getElementById('app').classList.contains('hidden')"): await self.sign_in()
                return
        if s.get("gone"):   # a page that is being loaded anew has no app in it yet: look once more when it has had time
            try: await self.pg.wait_for_load_state("load", timeout=10000)
            except PWError: pass
            await asyncio.sleep(1.5)
            if not self.pg.url.startswith(U + "/"):   # Back went past the first page, out of the app, while it was looked at
                await self.pg.goto(U + "/#/chat"); return
            again = await self.js("() => window.__rb ? __rb.look(false) : null")
            if again and again.get("gone"): await self.find("blank", "the page has no app in it")
            return
        self.blank = self.blank + 1 if s["blank"] else 0
        if self.blank:
            await asyncio.sleep(1)
            if self.blank >= 3: await self.find("blank", s["blank"])
        for b in s["bad"]: await self.find("odd words", re.sub(r"\d+", "N", b))
        if s.get("wide"):
            await asyncio.sleep(0.6)
            t = await self.js("() => window.__rb ? __rb.look(true) : {}")
            if t.get("wide"): await self.find("too wide", f"{re.sub(r'[0-9a-f]{8,}.*', 'N', t['url'])} at {self.w} px: {t['wide']}")
        for k in s["stuck"]: await self.find("stays greyed out", k)
        self.old_dialog = self.old_dialog + 1 if s["dialogs"] else 0
        if self.old_dialog > 14: await self.close_dialogs()

    async def memory(self):
        """What the page holds after a clean-up, always measured on the same quiet page."""
        if BROWSER != "chromium": return
        await self.close_dialogs()
        await self.js("() => { location.hash = '#/spending'; }"); await asyncio.sleep(1.5)
        cdp = await self.ctx.new_cdp_session(self.pg)
        for _ in range(2): await cdp.send("HeapProfiler.collectGarbage")
        dom, heap = await cdp.send("Memory.getDOMCounters"), await cdp.send("Runtime.getHeapUsage")
        await cdp.detach()
        self.mem.append({"step": self.n, "mb": round(heap["usedSize"] / 1e6, 1), "nodes": dom["nodes"], "listeners": dom["jsEventListeners"], "documents": dom["documents"]})

    async def walk(self, old=None):
        await self.open()
        last_mem = time.time()
        if A.no_reload: await self.memory()
        while old if old is not None else time.time() < self.end:
            self.n += 1
            o = old.pop(0) if old else None
            act = o["act"] if o else self.r.choices(list(WEIGHTS), list(WEIGHTS.values()))[0]
            try:
                await asyncio.wait_for(self.step(act, o), 60)
                await asyncio.sleep(self.r.choice([0.03, 0.03, 0.08, 0.15, 0.3, 0.6]))
                if self.chooser: await self.file(self.chooser)  # nothing else can be pressed while it is open
                await self.look()
                if A.no_reload and time.time() - last_mem > 60: await self.memory(); last_mem = time.time()
            except (Frozen, asyncio.TimeoutError) as e:
                await self.find("frozen", f"no answer from the page after {act} ({e})")
                try: await asyncio.wait_for(self.pg.close(), 20)
                except (PWError, asyncio.TimeoutError): pass
                self.pg = await self.ctx.new_page(); await self.pg.goto(U + "/")
            except PWError as e:
                t = str(e).split("\n")[0]
                if any(x in t for x in ("context was destroyed", "navigation", "Cannot find context", "__rb", "interrupted", "detached", "ERR_ABORTED")): await asyncio.sleep(0.3)
                elif "ERR_INTERNET_DISCONNECTED" in t: await self.ctx.set_offline(False); await self.pg.goto(U + "/")
                elif self.pg.is_closed(): await self.find("crash", t); return
                else: print(f"  ({self.name} step {self.n} {act}: {t[:160]})", flush=True)
        if A.no_reload:
            await self.memory()
            print(f"  {self.name} memory: " + " ".join(f"{m['step']}:{m['mb']}MB/{m['nodes']}n/{m['listeners']}l/{m['documents']}d" for m in self.mem))
        await self.ctx.close()


async def churn(end):
    """Other work on the cluster, for both people: names change, chats get answers, models come and go."""
    loop, r, ops = asyncio.get_running_loop(), random.Random(SEED), []
    for who, pw in (("admin", PW), (USER, USERPW)):
        op = client(); await loop.run_in_executor(None, call, op, "/api/login", {"name": who, "password": pw}); ops.append(op)
    n = 0
    while time.time() < end:
        n += 1; op = r.choice(ops)
        def one():
            k = n % 6
            if k == 0: call(op, "/api/tasks", {"prompt": f"another task {n}", "planner": "claude"} if op is ops[0] else {"prompt": f"another task {n}"})
            elif k in (1, 3):
                chats = [c for c in call(op, "/api/chats") if not c.get("busy")]
                if chats: call(op, f"/api/chats/{r.choice(chats[:25])['id']}/messages", {"text": f"something else {n}"})
            elif k == 2: call(op, "/api/memory", {"text": f"note {n}"})
            elif k == 4:
                chats = call(op, "/api/chats")
                if chats: call(op, f"/api/chats/{r.choice(chats[:25])['id']}/meta", {"title": f"Renamed {n}"})
            else: call(op, "/api/groups", {"name": f"Shelf {n}"})
        try: await loop.run_in_executor(None, one)
        except (urllib.error.HTTPError, OSError): pass
        await asyncio.sleep(r.choice([0.5, 1.5, 3]))


async def round_(seed, base):
    d = tempfile.mkdtemp(prefix="outpost-robot-")
    subprocess.run(["cp", "-a", base + "/ctl", base + "/node", d], check=True)
    for f in ("node.json", "node.json.bak"):  # the port the data was made with
        f = f"{d}/node/{f}"
        if os.path.exists(f):
            with open(f) as h: t = h.read()
            with open(f, "w") as h: h.write(re.sub(r"https://127\.0\.0\.1:\d+", U, t))
    rig = Rig(d)
    names = [n for n in WALKERS if not A.only or n in A.only.split(",")]
    try:
        rig.stub(); rig.controller(); rig.node()
        until("the node", lambda: [n for n in (lambda op: (call(op, "/api/login", {"password": PW, "name": "admin"}), call(op, "/api/state"))[1])(client())["nodes"] if n["online"]])
        end = time.time() + A.minutes * 60
        async with async_playwright() as p:
            b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or os.environ.get("PW_CHROMIUM") or None)
            ws = [Walker(n, seed, b, end) for n in names]
            old = [json.loads(l) for l in open(A.replay, encoding="utf-8")] if A.replay else None
            jobs = [w.walk(old) for w in ws]
            if not A.no_churn and not A.replay: jobs.append(churn(end))
            for w, res in zip(ws + [None], await asyncio.gather(*jobs, return_exceptions=True)):
                if isinstance(res, BaseException):
                    traceback.print_exception(res); found[f"robot: {type(res).__name__} {res}"[:200]] = {"walker": w and w.name, "seed": seed, "step": w and w.n, "fine": False}
            await b.close()
        if rig.ctl.poll() is not None: found["server: the controller ended"] = {"seed": seed, "fine": False}
        print(f"round {seed}: " + ", ".join(f"{w.name} {w.n} steps" for w in ws), flush=True)
    finally:
        rig.stop(); shutil.rmtree(d, ignore_errors=True)


def main():
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(143))  # so that its programs end with it
    signal.signal(signal.SIGINT, signal.default_int_handler)
    base = A.base or tempfile.mkdtemp(prefix="outpost-robot-base-") + "/base"
    if not A.replay: shutil.rmtree(OUT, ignore_errors=True)
    os.makedirs(OUT, exist_ok=True)
    try:
        if not os.path.exists(base + "/ready"): shutil.rmtree(base, ignore_errors=True); fill(base)
        for i in range(A.rounds): asyncio.run(round_(SEED + i, base))
    finally:
        if not A.base: shutil.rmtree(os.path.dirname(base), ignore_errors=True)
    for log in ("ctl.log", "node.log"):
        with open(OUT + log, errors="replace") as f:
            for l in f:
                if re.search(r"panic|DATA RACE|fatal error:", l): found[f"server: {l.strip()[:160]}"] = {"fine": False}
    with open(OUT + "report.json", "w", encoding="utf-8") as f:
        json.dump({"seed": SEED, "found": found, "counts": counts.most_common(), "answers": answers.most_common(), "kinds": kinds.most_common()}, f, indent=1, ensure_ascii=False)
    bad = [k for k, v in found.items() if not v["fine"]]
    print(f"robot: seed {SEED}, {len(kinds)} kinds of control used, " + (f"{len(bad)} findings (above and in {OUT}report.json)" if bad else "ok"))
    for k in bad: print("  " + k)
    sys.exit(1 if bad else 0)


if __name__ == "__main__":
    main()
