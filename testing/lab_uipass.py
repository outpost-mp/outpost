"""Read-only click-through of a real controller's web UI: every page, button, menu and dialog.

Every request to the controller that is not GET or HEAD is answered 503 in the browser and never
reaches the controller, so clicking Delete, Restart, Update or Save changes nothing. Pages, menus and
dialogs still open, and the pass records what each click would have sent.

With UIPASS_OWN set it is no longer read-only, but only for throwaway items: JSON {"pages": [...], "ids": [...]} names
the pages to click through and the ids (chats, projects, skills, saved tasks) the caller made for this run. Writes to
those items, and to copies the pass itself makes of them, go through (OWN_WRITES lists which); every other write is
still blocked. The live lab check live.ui-buttons uses this. Copies are listed in <outdir>/made.jsonl as they are made.

Usage (Python Playwright with Chromium; the Gitea lab workflow runs it as stage "uipass"):
  OUTPOST_URL=https://controller.example.local:8443 OUTPOST_TOKEN=<API token, full access> \
    python3 testing/lab_uipass.py [outdir]

OUTPOST_LAB_URL, OUTPOST_LAB_TOKEN and OUTPOST_LAB_FINGERPRINT (the lab workflow's names) work too. The URL must
be https and OUTPOST_LAB_FINGERPRINT (the certificate's SHA-256, Settings shows it) is required unless
OUTPOST_LAB_INSECURE=1: the pass checks it first, then pins the certificate's public key in Chromium too, so
every browser connection is checked, not only the first.
The token rides as a Bearer header on requests to the controller's own origin only, so no password is needed.
Routes that take a browser session only (API tokens, sessions, TLS, connectors, users, chat streams) answer 401 to a
token; the page gets 404 instead (so it does not sign out) and they are listed apart, not as failures.
With OUTPOST_LAB_PASSWORD (and OUTPOST_LAB_USER; default the admin) the read-only pass signs in once instead, so those
pages are clicked through too, and signs out at the end. Writes stay blocked. Saved model calls (other people's
prompts) and the settings export (keys) are never opened (WITHHELD).

Writes <outdir>/report.json, report.txt and short.txt (the last two hold nothing of the cluster's: lab_scrub.py) plus a screenshot per page and mode (dark, light, phone).
Env: UIPASS_PAGES (comma list to limit pages), UIPASS_MAX_CLICKS (per page, default 300), UIPASS_DEPTH
(how many levels below the page's own controls to go: menu items, then the dialog one opens; default 2), UIPASS_WORKERS (pages clicked through at the same time, default 3).
"""
import hashlib, json, os, re, signal, socket, ssl, subprocess, sys, time
from concurrent.futures import ThreadPoolExecutor
from urllib.parse import urlparse
from playwright.sync_api import sync_playwright

sys.path.append(os.path.dirname(os.path.abspath(__file__)))  # -I leaves it out
import lab_scrub

URL = (os.environ.get("OUTPOST_URL") or os.environ["OUTPOST_LAB_URL"]).rstrip("/")
TOKEN = (os.environ.get("OUTPOST_TOKEN") or os.environ["OUTPOST_LAB_TOKEN"]).strip()
SESSION = "" if os.environ.get("UIPASS_OWN") else os.environ.get("UIPASS_SESSION", "")  # the signed-in session's cookie, name=value; main() sets it, workers inherit it
WITHHELD = re.compile(r"/api/(calls(/.*)?|config/export)")
FINGERPRINT = os.environ.get("OUTPOST_LAB_FINGERPRINT", "").replace(":", "").strip().lower()
OUT = (sys.argv[1] if len(sys.argv) > 1 else "uipass-out").rstrip("/") + "/"
os.makedirs(OUT, exist_ok=True)
ORIGIN = "{0.scheme}://{0.netloc}".format(urlparse(URL))
_O = urlparse(URL)
_OKEY = (_O.scheme, (_O.hostname or "").lower(), _O.port or (443 if _O.scheme == "https" else 80))


def same_origin(u):
    """Exact scheme, host and port match: a prefix test would also pass https://host.evil.example."""
    try:
        x = urlparse(u)
        return (x.scheme, (x.hostname or "").lower(), x.port or (443 if x.scheme == "https" else 80)) == _OKEY
    except ValueError:
        return False


def short(u):
    """A URL for the report: path only, share links cut, no query."""
    x = urlparse(u)
    return re.sub(r"/share/[^/]+", "/share/…", x.path)[:120]
MAX_CLICKS = int(os.environ.get("UIPASS_MAX_CLICKS", "300"))
WORKERS = int(os.environ.get("UIPASS_WORKERS", "3"))
PAGE_MINUTES = 60
SHORT = 30  # kinds of finding listed in the log
PARENT = os.getppid()  # a worker whose run was stopped stops too
OWN = json.loads(os.environ.get("UIPASS_OWN") or "null")
# What may be sent to an item of our own: (kind, last part of /api/<kind>/<id>/<last>, method) and the body fields it may
# set. Any other field must be empty, and a query is refused, so a click cannot move our chat into someone's project,
# change a default, let a chat pick another model, run code, or start a task. Nothing here answers a cluster action.
OWN_WRITES = {
    ("chats", "", "DELETE"): (),
    ("chats", "stop", "POST"): (),
    ("chats", "edit", "POST"): ("msg_id", "text", "node"),
    ("chats", "react", "POST"): ("msg_id", "react", "note"),
    ("chats", "regenerate", "POST"): ("msg_id", "node"),
    ("chats", "version", "POST"): ("msg_id", "ver"),
    ("chats", "branch", "POST"): ("msg_id",),
    ("chats", "instructions", "POST"): ("instructions",),
    ("chats", "meta", "POST"): ("title", "archived"),
    ("projects", "", "DELETE"): (),
    ("projects", "", "POST"): ("name", "instructions", "pinned", "planner", "review", "test_command", "format_command", "agent_commands",
                               "fix_rounds", "test_minutes", "node_label"),  # its own settings; no git field
    ("projects", "chat", "DELETE"): (),
    ("projects", "file", "POST"): ("path", "content"),
    ("projects", "duplicate", "POST"): ("detach",),
    ("skills", "", "DELETE"): (),
    ("skills", "", "POST"): ("files", "restore", "name"),
    ("skills", "enabled", "POST"): ("on",),
    ("skills", "duplicate", "POST"): (),
}
DEPTH = int(os.environ.get("UIPASS_DEPTH", "2"))
MODES = [("dark", "dark", 1440, 900), ("light", "light", 1440, 900), ("phone", "dark", 390, 844)]
SKIP_TEXT = re.compile(r"^(sign out|log out)$", re.I)
LAST_TEXT = re.compile(r"^(delete|remove|archive|clear|regenerate)\b", re.I)  # clicked after everything else on the page
SKIP_SEL = "#btn-logout"
NOISE = re.compile(r"ResizeObserver loop|net::ERR_ABORTED|net::ERR_FAILED|Failed to load resource|read-only pass", re.I)

# Candidates: everything a person can click. Hidden, disabled and iframe content are left out.
CANDIDATES_JS = r"""
(skipSel) => {
  const sel = 'button, a[href], summary, [role=button], [role=menuitem], [role=tab], [role=option], [data-act], [onclick], label.switch, .tb, .chip, .side-row, input[type=checkbox], input[type=radio]';
  const seen = new Map(); const out = [];
  for (const el of document.querySelectorAll(sel)) {
    if (el.closest(skipSel)) continue;
    if (el.matches('[disabled], [aria-disabled=true]')) continue;
    const r = el.getBoundingClientRect(); const cs = getComputedStyle(el);
    if (r.width < 2 || r.height < 2 || cs.visibility === 'hidden' || cs.display === 'none' || el.closest('.hidden,[hidden]')) continue;
    let anc = el.parentElement, hiddenAnc = false;
    while (anc) { const s = getComputedStyle(anc); if (s.display === 'none' || s.visibility === 'hidden' || +s.opacity === 0) { hiddenAnc = true; break; } anc = anc.parentElement; }
    if (hiddenAnc) continue;
    if (el.parentElement && el.parentElement.closest(sel) && !el.matches('button, a[href], input')) continue; // a span inside a button
    const txt = (el.innerText || (el.matches('input') ? (el.closest('label') || {}).innerText : el.value) || '').replace(/\s+/g, ' ').trim().slice(0, 50);
    const lab = el.getAttribute('aria-label') || el.title || '';
    const key = [el.tagName, el.id, el.dataset.act || '', el.dataset.tab || '', lab.slice(0, 40), txt, el.getAttribute('href') || ''].join('|').replace(/\d+/g, '0'); // live numbers change between reloads
    const n = (seen.get(key) || 0); seen.set(key, n + 1);
    out.push({ sig: key + '#' + n, tag: el.tagName.toLowerCase(), id: el.id, text: txt, label: lab, side: !!el.closest('#side'), view: !!el.closest('#set-nav, [data-node-view]'), href: el.getAttribute('href') || '', target: el.getAttribute('target') || '' });
  }
  return out;
}
"""
FIND_JS = CANDIDATES_JS.replace("out.push({ sig: key + '#' + n,", "if (key + '#' + n === want) return el; out.push({ sig: key + '#' + n,").replace("(skipSel) =>", "([skipSel, want]) =>").replace("return out;\n}", "return null;\n}")

WATCH_JS = r"""
() => { window.__bpMut = 0; if (window.__bpObs) window.__bpObs.disconnect();
  window.__bpObs = new MutationObserver(ms => { window.__bpMut += ms.length; });
  window.__bpObs.observe(document.body, { subtree: true, childList: true, attributes: true, characterData: true }); }
"""
OPEN_JS = r"""
() => [...document.querySelectorAll('.modal, dialog[open], [role=dialog], [role=menu], .menu, .popover, .drawer')]
  .filter(e => { const r = e.getBoundingClientRect(); return r.width > 2 && r.height > 2 && getComputedStyle(e).visibility !== 'hidden' && !e.closest('.hidden'); })
  .map(e => (e.id || e.className || e.tagName).toString().slice(0, 60))
"""


class Pass:
    def __init__(self, ctx, mode):
        self.ctx, self.mode = ctx, mode
        self.reqs, self.errs, self.blocked, self.bad, self.session_only = [], [], [], [], []
        self.withheld = []
        self.made, self.writes = [], []
        self.native_dialogs, self.popups, self.downloads = [], [], []
        ctx.route("**/*", self.route)
        if hasattr(ctx, "route_web_socket"):  # the UI opens none today; a future one must not slip past the block
            ctx.route_web_socket(re.compile(".*"), lambda ws: ws.close())
        self.pg = ctx.new_page()
        ctx.on("page", lambda p: (self.popups.append(short(p.url) if p.url else "(new tab)"), p.close()) if p != self.pg else None)
        pg = self.pg
        pg.on("pageerror", lambda e: self.errs.append("pageerror: " + str(e)[:300]))
        pg.on("console", lambda m: self.errs.append("console: " + m.text[:300]) if m.type == "error" and not NOISE.search(m.text) else None)
        pg.on("dialog", self.dialog)
        pg.on("download", lambda d: (self.downloads.append(d.suggested_filename), d.cancel()))
        pg.on("filechooser", lambda fc: None)
        pg.on("response", self.response)

    def dialog(self, d):
        if d.type == "beforeunload":  # the unsaved-changes guard: the pass reloads on purpose
            d.accept(); return
        self.native_dialogs.append(d.type + ": " + d.message[:120]); d.dismiss()

    def route(self, route):
        req = route.request
        u = req.url
        if not same_origin(u):
            if u.startswith("data:") or u.startswith("blob:"):
                return route.continue_()
            self.blocked.append("OFFSITE " + req.method + " " + (urlparse(u).hostname or "?"))
            return route.abort()
        self.reqs.append(req.method + " " + short(u))
        if req.method not in ("GET", "HEAD") and self.own_write(req):
            return self.send_own(route, req, u)
        if req.method not in ("GET", "HEAD"):
            self.blocked.append(req.method + " " + urlparse(u).path)
            return route.fulfill(status=503, content_type="application/json", body='{"error":"read-only pass: not sent"}')
        path = urlparse(u).path
        if WITHHELD.fullmatch(path):
            self.withheld.append(path)
            return route.fulfill(status=404, content_type="application/json", body='{"error":"not opened by the click-through"}')
        h = {k: v for k, v in req.headers.items() if k.lower() != "cookie"}
        h.update({"cookie": SESSION} if SESSION else {"authorization": "Bearer " + TOKEN})
        try:
            if path == "/api/state/events" and not SESSION:  # session-only stream: the page falls back to polling /api/state
                return route.abort()
            if not path.startswith("/api/") or path.endswith("/events"):
                return route.continue_(headers=h)
            status, rh, body = fetch_pinned(req.method, u, h)
            if status == 401:  # a route that takes a browser session only: 404 instead, so the page does not sign out
                (self.bad if SESSION else self.session_only).append("the session was refused: GET " + path if SESSION else path)
                return route.fulfill(status=404, content_type="application/json", body='{"error":"session-only route (read-only pass uses a token)"}')
            route.fulfill(status=status, headers=rh, body=body)
        except Exception:
            try:  # never leave a request hanging (a fetch timeout, a closed page)
                route.abort()
            except Exception:
                pass

    def own_write(self, req):
        """True for a write to an item this run made (UIPASS_OWN) that OWN_WRITES allows."""
        x = urlparse(req.url)
        m = re.fullmatch(r"/api/(\w+)/([\w-]+)(?:/([\w-]+))?", x.path)
        if not (OWN and m and m[2] in OWN["ids"] + [i for _, i in self.made]) or x.query or os.getppid() != PARENT:
            return False
        fields = OWN_WRITES.get((m[1], m[3] or "", req.method))
        if fields is None:
            return False
        try:
            body = json.loads(req.post_data_buffer or b"{}")
        except ValueError:
            return False
        return isinstance(body, dict) and all(k in fields or not v for k, v in body.items())

    def send_own(self, route, req, u):
        path = urlparse(u).path
        try:
            status, rh, body = fetch_pinned(req.method, u, {**req.headers, "authorization": "Bearer " + TOKEN}, req.post_data_buffer)
        except Exception as e:
            self.bad.append(f"{req.method} {path} got no answer: {str(e)[:100]}")
            return route.abort()
        self.writes.append(f"{status} {req.method} {path}")
        if status >= 400:
            self.bad.append(f"{status} {req.method} {path}: {body[:160].decode('utf-8', 'replace')}")
        elif path.endswith(("/duplicate", "/branch")):
            try:
                d = json.loads(body)
                self.made.append((path.split("/")[2], d.get("id") or (d.get("skill") or {})["id"]))
                with open(OUT + "made.jsonl", "a") as f:  # at once: whoever cleans up must know even if we are stopped now
                    f.write(json.dumps(self.made[-1]) + "\n")
            except (ValueError, KeyError):
                self.bad.append(f"{req.method} {path} did not say what it made")
        route.fulfill(status=status, headers=rh, body=body)

    def response(self, r):
        if not same_origin(r.url) or r.request.method not in ("GET", "HEAD"):
            return
        path = short(r.url)
        if r.status == 401:  # a session-only stream (EventSource) the route above let through
            path = urlparse(r.url).path
            (self.bad if SESSION else self.session_only).append("the session was refused: GET " + path if SESSION else path); return
        if r.status >= 400 and not (r.status == 404 and urlparse(r.url).path in self.session_only + self.withheld):
            self.bad.append(f"{r.status} GET {path}")

    def drain(self):
        out = {"errors": self.errs[:], "blocked": self.blocked[:], "bad": self.bad[:], "native": self.native_dialogs[:], "popups": self.popups[:], "downloads": self.downloads[:], "writes": self.writes[:], "reqs": len(self.reqs)}
        for l in (self.errs, self.blocked, self.bad, self.native_dialogs, self.popups, self.downloads, self.reqs, self.writes):
            l.clear()
        return out

    def goto(self, page):
        hashpath, _, stored = page.partition("@")  # "settings@outpost.settingsSec=mem": a view the page keeps in storage
        target = URL + "/#/" + hashpath
        if getattr(self, "ls", None) is not None and same_origin(self.pg.url):
            # put local and session storage back as they were at the start, so a view toggle or a
            # draft from an earlier click does not change what later clicks find
            self.pg.evaluate("(s) => { localStorage.clear(); sessionStorage.clear(); for (const [k, v] of Object.entries(s)) localStorage.setItem(k, v); }", {**self.ls, **(dict([stored.split("=", 1)]) if stored else {})})
        if self.pg.url.split("#")[0] == target.split("#")[0]:  # only the hash differs: goto would not reload
            self.pg.evaluate("(h) => { history.replaceState(null, '', h); }", "#/" + hashpath)
            self.pg.reload(wait_until="domcontentloaded")
        else:
            self.pg.goto(target, wait_until="domcontentloaded")
        try:
            self.pg.wait_for_selector("#app:not(.hidden)", timeout=20000)
        except Exception:
            pass
        n, same = -1, 0
        for _ in range(12):  # drawn when the number of controls stops changing
            self.pg.wait_for_timeout(200)
            k = self.pg.evaluate("document.querySelectorAll('button, a, input').length")
            same = same + 1 if k == n else 0
            n = k
            if same >= 2:
                break

    def candidates(self):
        return self.pg.evaluate(CANDIDATES_JS, SKIP_SEL)

    def click(self, sig):
        el = None
        for _ in range(4):  # the page may still be drawing after a reload
            el = self.pg.evaluate_handle(FIND_JS, [SKIP_SEL, sig]).as_element()
            if el:
                break
            self.pg.wait_for_timeout(700)
        if not el:  # its text may have changed meanwhile ("ready" to "working"): take the one that starts the same
            stem = lambda x: [*x.split("|")[:5], x.split("|")[5][:14], *x.split("|")[6:]]
            near = [c["sig"] for c in self.candidates() if c["sig"].count("|") == 6 and sig.count("|") == 6 and stem(c["sig"]) == stem(sig)]
            if len(near) == 1:
                el = self.pg.evaluate_handle(FIND_JS, [SKIP_SEL, near[0]]).as_element()
        if not el:
            return "gone"
        self.pg.evaluate(WATCH_JS)
        before = self.pg.url
        try:
            el.scroll_into_view_if_needed(timeout=2000)
            el.click(timeout=3000)
        except Exception as e:
            msg = str(e).split("\n")[0][:160]
            try:  # covered by something (a sticky bar): click it the way a keyboard user would
                el.evaluate("e => e.click()")
                return "js-click (" + msg + ")"
            except Exception:
                return "click failed: " + msg
        self.pg.wait_for_timeout(700)
        return "nav" if self.pg.url != before else "ok"


def effect(p):
    try:
        return p.pg.evaluate("window.__bpMut || 0")
    except Exception:
        return -1


def pages_to_visit(p):
    """The fixed pages plus a sample of real items: the newest chats, projects, tasks, nodes."""
    if OWN:
        return OWN["pages"], p.pg.evaluate("fetch('/api/state').then(r => r.json())")
    pages = ["chat", "projects", "stash", "skills", "scheduled", "nodes", "models", "spending", "settings", "users", "image", "cad"]
    try:
        st = p.pg.evaluate("fetch('/api/state').then(r => r.json())")
    except Exception:
        st = {}
    try:
        chats = p.pg.evaluate("fetch('/api/chats').then(r => r.json())")
        chats = chats if isinstance(chats, list) else chats.get("chats", [])
        pages += ["chat/" + c["id"] for c in chats[:3] if c.get("id")]
    except Exception:
        pass
    try:
        prj = p.pg.evaluate("fetch('/api/projects').then(r => r.json())")
        prj = prj if isinstance(prj, list) else prj.get("projects", [])
        pages += ["projects/" + x["id"] for x in [y for y in prj if y.get("id") not in (None, "", "inbox")][:2]]
    except Exception:
        pass
    tasks = st.get("tasks") or []
    pages += ["tasks/" + t["id"] + "/full" for t in tasks[:2] if isinstance(t, dict) and t.get("id")]
    # views a page remembers in the browser: each Settings section and the Nodes settings table
    p.goto("settings")
    secs = p.pg.evaluate("[...document.querySelectorAll('#set-nav a')].filter(a => a.offsetParent).map(a => a.dataset.sec)")
    if secs:
        pages.remove("settings")
    pages += ["settings@outpost.settingsSec=" + x for x in secs] + ["nodes@outpost.nodeView=settings"]
    only = os.environ.get("UIPASS_PAGES")
    if only:
        want = only.split(",")
        pages = [x for x in pages if re.split("[/@]", x)[0] in want]
    return pages, st


def crawl_page(p, page, report, save):
    """Click every control of one page, then whatever each click brought up (menu items, dialog buttons, panels, tabs),
    DEPTH levels down, reloading the page before each path. Controls that delete come last. save() runs after each one."""
    p.goto(page); p.drain()
    base = p.candidates()
    seen = {c["sig"] for c in base}
    if page != "chat":  # the sidebar is the same everywhere: clicked through once, on the Chat page
        base = [c for c in base if not c["side"] and not (OWN and c["href"].startswith("#/"))]
    t0 = time.time()
    info = report["pages"][page] = {"found": len(base), "clicks": 0, "dropped": 0, "seconds": 0}
    rows = report["rows"]
    queue, last = [[c] for c in base], []  # a "view" switch is clicked, not followed: each view is a page of its own
    fresh = True
    while queue or last:
        if info["clicks"] >= MAX_CLICKS:
            info["dropped"] = len(queue) + len(last)
            break
        if not queue:
            queue, last = last, []
        path = queue.pop(0)
        c = path[-1]
        if LAST_TEXT.match(c["text"]) and not path[0].get("late"):
            path[0] = {**path[0], "late": True}
            last.append(path)
            continue
        row = {"page": page, "parent": " > ".join(name(x) for x in path[:-1]), "parents": path[:-1], "el": c}
        rows.append(row)
        if SKIP_TEXT.match(c["text"]) or (c["href"].startswith("http") and not same_origin(c["href"])):
            row["result"] = "skipped (sign out or off-site link)"
            continue
        info["clicks"] += 1
        try:
            if not fresh:
                p.goto(page)
            fresh = False
            if any(p.click(x["sig"]) == "gone" for x in path[:-1]):
                row["result"] = "gone"
                continue
            p.drain()
            res = p.click(c["sig"])
            mut = effect(p)
            row.update(result=res, mutations=mut, opened=p.pg.evaluate(OPEN_JS), **p.drain())
            quiet = not (row["reqs"] or row["native"] or row["popups"] or row["downloads"])
            if res == "ok" and mut == 0 and quiet:
                row["flag"] = "no visible effect"
                fresh = len(path) == 1  # nothing changed: the next control needs no reload
            if len(path) <= DEPTH and not c["view"] and (res == "ok" or res.startswith("js-click")):
                new = [x for x in p.candidates() if x["sig"] not in seen and (page == "chat" or not x["side"])]
                seen.update(x["sig"] for x in new)
                queue += [path + [x] for x in new]
        except Exception as e:  # one odd control must not cost the rest of the page
            row["result"] = "click failed: " + str(e).split("\n")[0][:160]
        info["seconds"] = round(time.time() - t0)
        save()
    save()


def name(c):
    return c["text"] or c["label"] or c["id"] or c["tag"]


def _der(b, i):
    """One DER element at i: (tag, start of content, end of content)."""
    tag, n = b[i], b[i + 1]; i += 2
    if n & 0x80:
        k = n & 0x7F; n = int.from_bytes(b[i:i + k], "big"); i += k
    return tag, i, i + n


def spki_sha256_b64(cert):
    """Base64 SHA-256 of the certificate's SubjectPublicKeyInfo, as Chromium's SPKI list wants it."""
    import base64
    _, c0, _ = _der(cert, 0)            # Certificate
    _, t, tend = _der(cert, c0)         # tbsCertificate
    fields = []
    while t < tend:
        tag, a, e = _der(cert, t); fields.append((tag, t, e)); t = e
    if fields[0][0] == 0xA0:            # [0] version
        fields = fields[1:]
    _, start, end = fields[5]           # serial, signature, issuer, validity, subject, subjectPublicKeyInfo
    return base64.b64encode(hashlib.sha256(cert[start:end]).digest()).decode()


PIN = {"insecure": False}
_TLS = ssl.create_default_context(); _TLS.check_hostname = False; _TLS.verify_mode = ssl.CERT_NONE  # self-signed: pinned below


def fetch_pinned(method, url, headers, data=None):
    """One request to the controller from Python, checking its certificate on this very connection. Playwright's own
    route.fetch would neither honour Chromium's key pin nor accept the self-signed certificate."""
    import http.client
    x = urlparse(url)
    conn = http.client.HTTPSConnection(x.hostname, x.port or 443, context=_TLS, timeout=60)
    try:
        conn.connect()
        if not PIN["insecure"] and hashlib.sha256(conn.sock.getpeercert(binary_form=True)).hexdigest() != FINGERPRINT:
            raise RuntimeError("certificate changed; not sending the token")
        h = {k: v for k, v in headers.items() if k.lower() not in ("host", "accept-encoding", "connection", "content-length")}
        h["Accept-Encoding"] = "identity"
        conn.request(method, (x.path or "/") + ("?" + x.query if x.query else ""), body=data, headers=h)
        r = conn.getresponse()
        body = r.read()
        rh = {k: v for k, v in r.getheaders() if k.lower() not in ("transfer-encoding", "content-encoding", "content-length", "connection")}
        return r.status, rh, body
    finally:
        conn.close()


def pin():
    """Refuse to send the token to a controller whose certificate is not the expected one; return Chromium args
    that pin its public key, so every browser connection is checked too."""
    u = urlparse(URL)
    if u.scheme != "https":
        sys.exit("OUTPOST_URL must be https")
    ctx = ssl.create_default_context(); ctx.check_hostname = False; ctx.verify_mode = ssl.CERT_NONE
    with socket.create_connection((u.hostname, u.port or 443), timeout=15) as raw:
        with ctx.wrap_socket(raw, server_hostname=u.hostname) as tls:
            der = tls.getpeercert(binary_form=True)
    got = hashlib.sha256(der).hexdigest()
    if not FINGERPRINT:
        if os.environ.get("OUTPOST_LAB_INSECURE") == "1":
            PIN["insecure"] = True
            return [], True
        sys.exit(f"OUTPOST_LAB_FINGERPRINT is not set; set it to {got} if that is your controller's certificate, "
                 "or OUTPOST_LAB_INSECURE=1 for a throwaway rig")
    if got != FINGERPRINT:
        sys.exit("the controller's certificate does not match OUTPOST_LAB_FINGERPRINT; not sending the token")
    return ["--ignore-certificate-errors-spki-list=" + spki_sha256_b64(der)], False


def browser_env():
    """Libraries and fonts lab_uipass_setup.sh unpacked, for the browser only (Python keeps the machine's own)."""
    env = dict(os.environ)
    for k in ("OUTPOST_TOKEN", "OUTPOST_LAB_TOKEN", "OUTPOST_LAB_PASSWORD", "UIPASS_SESSION"):  # the browser never needs these
        env.pop(k, None)
    if env.get("OUTPOST_UIPASS_LIBS"):
        env["LD_LIBRARY_PATH"] = env["OUTPOST_UIPASS_LIBS"]
    if env.get("OUTPOST_UIPASS_FONTS"):
        env["FONTCONFIG_FILE"] = env["OUTPOST_UIPASS_FONTS"]
    return env


def start(pw, args, insecure, mode):
    """A browser and a signed-in Pass in one mode; the caller closes the browser."""
    name, scheme, w, h = mode
    b = pw.chromium.launch(args=args, env=browser_env())
    ctx = b.new_context(ignore_https_errors=insecure, viewport={"width": w, "height": h}, color_scheme=scheme, accept_downloads=True)  # the UI has no service worker, which would slip past the block below
    if SESSION:  # for the event streams, which the browser opens itself
        ctx.add_cookies([{"name": SESSION.split("=", 1)[0], "value": SESSION.split("=", 1)[1], "url": URL, "httpOnly": True, "secure": True, "sameSite": "Strict"}])
    p = Pass(ctx, name)
    p.goto("chat")
    p.ls = p.pg.evaluate("Object.fromEntries(Object.entries(localStorage))")
    return b, p


def sign_in():
    """Sign in with the lab password over the pinned connection; the session's cookie, name=value. Never retried: a wrong
    password counts towards the controller's lockout."""
    if PIN["insecure"]:
        sys.exit("OUTPOST_LAB_PASSWORD needs OUTPOST_LAB_FINGERPRINT: the password is not sent to an unchecked controller")
    body = json.dumps({"name": os.environ.get("OUTPOST_LAB_USER", ""), "password": os.environ["OUTPOST_LAB_PASSWORD"]}).encode()
    status, rh, _ = fetch_pinned("POST", URL + "/api/login", {"Content-Type": "application/json", "Origin": ORIGIN}, body)
    # under the name the controller gave it: the browser sends its own jar on the event streams, whatever a route says
    m = re.search(r"((?:__Host-)?outpost_session=[^;]+)", next((v for k, v in rh.items() if k.lower() == "set-cookie"), ""))
    if status != 200 or not m:
        sys.exit(f"signing in with OUTPOST_LAB_PASSWORD answered {status}; unset it to run with the token only")
    return m[1]


def sign_out():
    try:
        status, _, _ = fetch_pinned("POST", URL + "/api/logout", {"Content-Type": "application/json", "Origin": ORIGIN, "cookie": SESSION}, b"{}")
    except Exception as e:
        status = str(e)[:100]
    if status != 200:
        print(f"could not sign out ({status}): end the session under Settings, Security and tokens", file=sys.stderr)


def worker(page, path):
    """Click through one page in its own process and write the rows to path."""
    args, insecure = pin()
    part = {"pages": {}, "rows": [], "session_only": []}
    p = None

    def save():
        if os.getppid() != PARENT:  # the run was stopped: do not go on clicking on its own
            os._exit(1)
        with open(path + ".tmp", "w") as f:
            json.dump(part, f)
        os.replace(path + ".tmp", path)

    with sync_playwright() as pw:
        b, p = start(pw, args, insecure, MODES[0])
        try:
            crawl_page(p, page, part, save)
        except Exception as e:
            part["rows"].append({"page": page, "result": "crawl error: " + str(e)[:200]})
        part["session_only"] = sorted(set(p.session_only))
        part["done"] = True
        save()
        b.close()


def run_worker(i_page):
    i, page = i_page
    path = os.path.join(OUT, f"part-{i}.json")
    if os.path.exists(path):
        os.remove(path)
    try:
        subprocess.run([sys.executable, "-I", os.path.abspath(__file__), OUT], env={**{k: v for k, v in os.environ.items() if k != "OUTPOST_LAB_PASSWORD"}, "UIPASS_WORKER": json.dumps([page, path])}, timeout=PAGE_MINUTES * 60)
        why = "stopped early"
    except subprocess.TimeoutExpired:
        why = f"ran over {PAGE_MINUTES} minutes"
    try:
        with open(path) as f:
            part = json.load(f)
    except (OSError, ValueError):
        part = {"pages": {}, "rows": [], "session_only": []}
    if not part.get("done"):  # keep what it did get through
        part["rows"].append({"page": page, "result": f"crawl error: {why}, after {len(part['rows'])} clicks"})
    return part


def main():
    if os.environ.get("UIPASS_WORKER"):
        worker(*json.loads(os.environ["UIPASS_WORKER"]))
        return
    global SESSION
    args, insecure = pin()
    if os.environ.get("OUTPOST_LAB_PASSWORD") and not OWN:  # own-item runs write, so they keep to what a token may do
        SESSION = os.environ["UIPASS_SESSION"] = sign_in()
        signal.signal(signal.SIGTERM, lambda *_: (sign_out(), os._exit(143)))  # stopped from outside: still sign out; workers see it and stop
    try:
        run(args, insecure)
    finally:
        if SESSION:
            sign_out()


def run(args, insecure):
    report = {"url_host": "(controller)", "started": time.strftime("%Y-%m-%d %H:%M:%S"), "pages": {}, "rows": [], "loads": []}
    session_only = set()
    with ThreadPoolExecutor(WORKERS) as pool, sync_playwright() as pw:
        parts, pages = None, []
        for mode in MODES:
            b, p = start(pw, args, insecure, mode)
            if parts is None:
                names = own_names()  # now, before the pages change anything
                pages, st = pages_to_visit(p)
                report["version"] = st.get("version") or st.get("controller_version") or ""
                parts = pool.map(run_worker, enumerate(pages))  # clicks run beside the page loads below
            for pg in pages:
                row = {"page": pg, "mode": mode[0], "overflow_px": 0}
                try:
                    p.drain(); p.goto(pg)
                    row["overflow_px"] = p.pg.evaluate("document.documentElement.scrollWidth - document.documentElement.clientWidth")
                    p.pg.screenshot(path=f"{OUT}{re.sub(r'[^A-Za-z0-9_-]', '_', pg)[:60]}-{mode[0]}.png")
                except Exception as e:  # one slow page must not cost the whole report
                    p.errs.append("page load failed: " + str(e).split("\n")[0][:160])
                report["loads"].append({**row, **p.drain()})
            session_only.update(p.session_only)
            b.close()
        names |= own_names()  # and what appeared during the run
        for part in parts:
            report["pages"].update(part["pages"]); report["rows"] += part["rows"]; session_only.update(part["session_only"])
    report["session_only"] = sorted(session_only)  # 404 in the page, not a failure
    with open(OUT + "report.json", "w") as f:  # everything, for whoever is on the runner; it is not uploaded
        json.dump(report, f, indent=1)
    write_report(report, lab_scrub.Scrub(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "web"), names))


def own_names():
    """Every chat title, machine name and the like the controller knows, so that the report can leave them out."""
    h = {"cookie": SESSION} if SESSION else {"authorization": "Bearer " + TOKEN}
    names = set()
    for path in ("state", "chats", "projects", "users", "skills", "connectors", "groups", "me"):
        try:
            status, _, body = fetch_pinned("GET", URL + "/api/" + path, h)
            if status == 200:
                lab_scrub.private_names(json.loads(body), names)
        except Exception:
            pass  # control text is left out anyway unless it is the web UI's own
    return names


def write_report(report, scrub):
    """report.txt (the whole list) and short.txt (the same findings, grouped, for the log). Both may leave the lab:
    nothing of the cluster's goes into them (lab_scrub.py)."""
    lines = [f"version {report.get('version')}", "signed in with " + ("a session" if SESSION else "an API token")]
    groups = {}  # problem -> where it was seen

    def found(who, probs):
        lines.append(who + ": " + "; ".join(probs))
        for what in probs:
            groups.setdefault(what, []).append(who)

    for l in report["loads"]:
        probs = [f"overflow {l['overflow_px']}px"] if l["overflow_px"] > 1 else []
        probs += [scrub.text(x) for x in l["errors"] + l["bad"]]
        if probs:
            found(f"LOAD {scrub.page(l['page'])} [{l['mode']}]", probs)
    for r in report["rows"]:
        el = r.get("el", {})
        path = r.get("parents", []) + ([el] if el else [])
        who = f"{scrub.page(r['page'])} :: " + " > ".join(scrub.control(c) for c in path)
        probs = []
        if r.get("flag"): probs.append(r["flag"])
        if str(r.get("result", "")).startswith(("click failed", "crawl error")): probs.append(scrub.text(r["result"]))
        probs += [scrub.text(x) for x in r.get("errors", []) + r.get("bad", [])]
        if probs:
            found("CLICK " + who, probs)
    gone = [r for r in report["rows"] if r.get("result") == "gone"]
    if gone:
        lines.append(f"not reached ({len(gone)}): " + "; ".join(sorted({f"{scrub.page(r['page'])} {scrub.control(r['el'])}" for r in gone})[:40]))
    lines.append("session-only routes, not tested: " + (", ".join(sorted({scrub.text(x) for x in report["session_only"]})) or "none"))
    for pg, x in report["pages"].items():
        lines.append(f"page {scrub.page(pg)}: {x['clicks']} clicks, {x['found']} controls found, {x['dropped']} over the limit and not clicked, {x['seconds']} s")
    sent = [w for r in report["rows"] + report["loads"] for w in r.get("writes", [])]
    if OWN:
        lines.append(f"writes sent to our own items: {len(sent)}, refused: {sum(1 for w in sent if w >= '4')}")
    n = sum(1 for r in report["rows"] if r.get("result") != "gone" and not str(r.get("result", "")).startswith(("skipped", "crawl error", "click failed")))
    lines.append(f"{n} clicks over {len(report['pages'])} pages")
    with open(OUT + "report.txt", "w") as f:
        f.write("\n".join(lines) + "\n")
    short = [f"{len(at)} x {what} (first: {at[0]})" for what, at in sorted(groups.items(), key=lambda g: -len(g[1]))]
    if len(short) > SHORT:
        short = short[:SHORT] + [f"and {len(short) - SHORT} more kinds: see report.txt"]
    with open(OUT + "short.txt", "w") as f:
        f.write("".join(x + "\n" for x in short))
    if not os.environ.get("UIPASS_QUIET"):
        print("\n".join(lines[-60:]))


if __name__ == "__main__":
    main()
