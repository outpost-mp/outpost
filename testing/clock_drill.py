# Wrong and jumping clocks, through the API (no browser). Starts controllers and nodes of its own on ports 18471 to 18474 from
# a build whose date can be moved while it runs (clock_build.py), and checks that
#   nodes   nodes hours, years behind and years ahead of the controller join, stay online and run commands, and the state
#           says whose clock is off;
#   boot    a controller that starts in 2020 (no battery clock) starts no saved task when the clock is put right, keeps the
#           time of the next run, and shows a certificate that is valid at the right date;
#   jump    a controller three years ahead for a moment deletes nothing (charts, usage, spending, node history, sign-ins),
#           and the schedule and the lists are right again afterwards, also after a restart;
#   sleep   a node and a controller frozen for a while, waking hours later, find each other again.
#
#   python3 testing/clock_drill.py [nodes boot jump sleep]
#
# linux/amd64 only, about 2 minutes (the four run side by side). OUTPOST_CLOCK_BIN=PATH uses a binary made earlier.
import datetime, http.cookiejar, json, os, shutil, signal, ssl, subprocess, sys, tempfile, threading, time, urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import clock_build

HOUR, DAY, YEAR, PW = 3600, 86400, 365 * 86400, "wrong-clock-password"
BIN = os.environ.get("OUTPOST_CLOCK_BIN", "")
utc = lambda off=0: datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(seconds=off)
iso = lambda t: t.strftime("%Y-%m-%dT%H:%M:%SZ")
when = lambda s: datetime.datetime.fromisoformat(s.replace("Z", "+00:00"))


def until(what, fn, secs=30):
    end = time.monotonic() + secs
    while time.monotonic() < end:
        try:
            got = fn()
            if got:
                return got
        except (OSError, ValueError, KeyError):
            pass
        time.sleep(0.3)
    raise AssertionError("timed out waiting for " + what)


class Rig:
    def __init__(self, name, port):
        self.name, self.port, self.url, self.bad = name, port, f"https://127.0.0.1:{port}", []
        self.dir = tempfile.mkdtemp(prefix=f"outpost-clock-{name}-")
        self.procs, self.ctl = {}, None
        ctx = ssl.create_default_context(); ctx.check_hostname = False; ctx.verify_mode = ssl.CERT_NONE
        self.jar = http.cookiejar.CookieJar()
        self.op = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(self.jar), urllib.request.HTTPSHandler(context=ctx))

    def call(self, method, path, body=None):
        req = urllib.request.Request(self.url + path, json.dumps(body).encode() if body is not None else None, method=method, headers={"Content-Type": "application/json"})
        try:
            with self.op.open(req, timeout=20) as r:
                return r.status, json.loads(r.read() or b"{}")
        except urllib.error.HTTPError as e:
            return e.code, json.loads(e.read() or b"{}")

    def ok(self, method, path, body=None):
        code, out = self.call(method, path, body)
        assert code == 200, f"{method} {path}: {code} {out}"
        return out

    def check(self, what, good, got=""):
        print(f"{'ok  ' if good else 'FAIL'} {self.name}: {what}{'' if good else f'  (got {got})'}", flush=True)
        if not good:
            self.bad.append(what)

    def clock(self, who, off):
        tmp = f"{self.dir}/{who}.clock.new"
        open(tmp, "w").write(str(int(off))); os.replace(tmp, f"{self.dir}/{who}.clock")

    def run(self, who, *args):
        env = {**os.environ, "OUTPOST_GITHUB_API": "http://127.0.0.1:1", "OUTPOST_NO_PYLIBS": "1", "OUTPOST_CLOCK_FILE": f"{self.dir}/{who}.clock", "OUTPOST_TEST_CLOCK_STEADY": "5s"}
        self.procs[who] = subprocess.Popen([BIN, *args, "--data", f"{self.dir}/{who}"], stdout=open(f"{self.dir}/{who}.log", "ab"), stderr=subprocess.STDOUT, env=env)

    def start(self):
        self.run("ctl", "controller", "--listen", f"127.0.0.1:{self.port}", "--advertise", self.url)
        until("the controller", lambda: self.call("GET", "/healthz")[0] == 200)

    def stop(self, who="ctl"):
        p = self.procs.pop(who); p.send_signal(signal.SIGTERM); p.wait(30)

    def join(self, who, off=0):
        self.clock(who, off)
        self.run(who, "node", "--name", who, "--join", self.ok("POST", "/api/tokens", {})["token"])

    def state(self):
        return self.ok("GET", "/api/state")

    def node(self, who):
        return next((n for n in self.state()["nodes"] if n.get("name") == who), {})

    def echo(self, who):
        n = self.node(who)
        self.ok("POST", f"/api/nodes/{n['id']}/settings", {"exec_enabled": True})
        job = self.ok("POST", f"/api/nodes/{n['id']}/jobs", {"command": "echo clock-$((40+2))"})["job_id"]
        return until("the command on " + who, lambda: (lambda j: j if j["status"] not in ("dispatched", "running") else None)(self.ok("GET", f"/api/jobs/{job}")))

    def end(self):
        for p in self.procs.values():
            try:
                p.send_signal(signal.SIGCONT); p.send_signal(signal.SIGTERM); p.wait(20)
            except subprocess.TimeoutExpired:
                p.kill()
        if self.bad:
            print(f"     logs of {self.name} kept in {self.dir}")
        else:
            shutil.rmtree(self.dir, ignore_errors=True)


def saved_task(r, minutes):
    """A daily saved task due in that many minutes. No planner is set up, so a started run is recorded as not started."""
    now = datetime.datetime.now()
    at = (now + datetime.timedelta(minutes=minutes)).strftime("%H:%M")
    return r.ok("POST", "/api/templates", {"name": "nightly", "request": {"prompt": "say hello"}, "schedule": {"every": "daily", "at": at}})


template = lambda r: r.state()["templates"][0]


def nodes(r):
    r.start(); r.ok("POST", "/api/setup", {"password": PW})
    offs = {"behind-3h": -3 * HOUR, "behind-2y": -2 * YEAR, "ahead-5y": 5 * YEAR, "right": 0}
    for who, off in offs.items():
        r.join(who, off)
    until("all nodes online", lambda: sum(n["online"] for n in r.state()["nodes"]) == 4, 40)
    for who in offs:
        j = r.echo(who)
        r.check(f"{who} runs a command", j["status"] == "succeeded" and "clock-42" in json.dumps(j), j)
    time.sleep(40)  # four heartbeats: the sweeper would have dropped a node it misjudges
    for who, off in offs.items():
        n = r.node(who)
        r.check(f"{who} is still online", n.get("online"), n.get("online"))
        r.check(f"{who}: clock {'named as off' if off else 'not complained about'}", abs(n.get("clock_off", 0) - off) < 30, n.get("clock_off"))
    r.check("the controller's own clock is not blamed", not r.state().get("clock_warning"), r.state().get("clock_warning"))


def boot(r):
    r.clock("ctl", 0); r.start(); r.ok("POST", "/api/setup", {"password": PW}); saved_task(r, 5)
    due = template(r)["next_run"]
    r.stop(); r.clock("ctl", -6 * YEAR); r.start()
    r.call("POST", "/api/login", {"password": PW})
    r.check("says the clock is wrong", "clock" in (r.state().get("clock_warning") or ""), r.state().get("clock_warning"))
    time.sleep(8); r.clock("ctl", 0); time.sleep(64)
    if r.call("GET", "/api/state")[0] != 200:
        r.check("a sign-in made before the correction still works", False); r.ok("POST", "/api/login", {"password": PW})
    t = template(r)
    r.check("no saved task started by the correction", not t.get("runs"), t.get("runs"))
    r.check("the next run is when it was", t["next_run"] == due, f"{t['next_run']}, was {due}")
    r.check("the warning is gone", not r.state().get("clock_warning"), r.state().get("clock_warning"))
    r.stop()
    for name, off in (("1970", 1000 - time.time()), ("nine years ahead", 9 * YEAR)):
        shutil.rmtree(r.dir + "/ctl"); r.clock("ctl", off); r.start(); r.stop()
        crt = subprocess.check_output(["openssl", "x509", "-in", r.dir + "/ctl/tls.crt", "-noout", "-dates"], text=True)
        a, b = (datetime.datetime.strptime(l.split("=")[1], "%b %d %H:%M:%S %Y %Z").replace(tzinfo=datetime.timezone.utc) for l in crt.split("\n")[:2])
        r.check(f"a certificate made in {name} is valid at the right date", a < utc() and b > utc(5 * YEAR), crt)


def jump(r):
    d, now = r.dir + "/ctl", utc()
    r.clock("ctl", 0); r.start(); r.ok("POST", "/api/setup", {"password": PW}); r.join("n1")
    nid = until("the node", lambda: r.node("n1").get("online") and r.node("n1")["id"])
    saved_task(r, -60)
    r.stop()
    ts = lambda days: int((now - datetime.timedelta(days=days)).timestamp())
    pt = lambda t: {"t": t, "cpu": 5, "ram": 5, "gpu": -1, "vram": -1, "temp": -1, "tps": -1, "ft": -1, "pp": -1, "n": [1, 1, 0, 0, 0, 0, 0]}
    day, month = lambda n: (now - datetime.timedelta(days=n)).strftime("%Y-%m-%d"), now.strftime("%Y-%m")
    put = lambda f, v: json.dump(v, open(d + "/" + f, "w"))
    put("nodehist.json", {"nodes": {nid: [pt(ts(2) // 300 * 300 + 300 * i) for i in range(50)]}, "daily": {nid: [pt(ts(i) // 86400 * 86400) for i in range(40, 1, -1)]}})
    put("energy.json", {"days": {day(i): {nid: 100.0} for i in range(2, 30)}})
    put("local-usage.json", {"days": {day(i): {"calls": 3, "in": 5, "cached": 0, "out": 9, "secs": 1} for i in range(2, 30)}})
    put("spend.json", {"months": {month: {"days": {"01": {"claude": 1.5, "calls": 2}}, "tasks": {}}}})
    put("node_events.json", {nid: [{"t": iso(now - datetime.timedelta(days=i)), "kind": "restart", "text": f"old {i}"} for i in (5, 4, 3)]})
    keeps = {"nodehist.json": 80, "energy.json": 28, "local-usage.json": 28, "spend.json": 1, "node_events.json": 3}

    def count(f):
        try:
            v = json.load(open(d + "/" + f))
        except FileNotFoundError:
            return 0
        if f == "nodehist.json":
            return sum(len(v[k].get(nid, [])) for k in ("nodes", "daily"))
        if f == "node_events.json":
            return sum("old" in e.get("text", "") for e in v.get(nid, []))
        return len(v.get("months", {}).keys() & {month}) if f == "spend.json" else len([k for k in v["days"] if k < day(1)])

    r.start()
    until("the node back", lambda: r.node("n1").get("online"))
    old = list(r.jar)
    r.clock("ctl", 3 * YEAR); time.sleep(62)
    r.ok("POST", "/api/login", {"password": PW})  # a sign-in from three years ago has run out
    r.check("the node stays online over the jump", r.node("n1").get("online"))
    r.stop(); r.start()  # a restart while ahead reads and writes everything with the wrong date
    until("the node back", lambda: r.node("n1").get("online")); time.sleep(12)
    r.stop(); r.clock("ctl", 0); r.start()
    r.jar.clear(); [r.jar.set_cookie(k) for k in old]
    r.check("the sign-in from before the jump works after it", r.call("GET", "/api/state")[0] == 200)
    r.call("POST", "/api/login", {"password": PW})
    until("the node back", lambda: r.node("n1").get("online")); time.sleep(66)
    nxt = when(template(r)["next_run"])
    r.check("the next run is within a day", utc() < nxt < utc(DAY + HOUR), nxt)
    ev = r.ok("GET", f"/api/nodes/{nid}/events")["events"]
    r.check("the node's history lists nothing from the future first", when(ev[0]["t"]) < utc(HOUR), ev[0])
    r.stop()
    for f, n in keeps.items():
        r.check(f"{f} kept its {n} old entries", count(f) >= n, count(f))


def sleep(r):
    r.clock("ctl", 0); r.start(); r.ok("POST", "/api/setup", {"password": PW}); r.join("n1")
    until("the node", lambda: r.node("n1").get("online"))
    p = r.procs["n1"]
    p.send_signal(signal.SIGSTOP); time.sleep(40); r.check("a sleeping node shows as offline", not r.node("n1").get("online"))
    r.clock("n1", 0); p.send_signal(signal.SIGCONT)
    t0 = time.monotonic(); until("the node after its sleep", lambda: r.node("n1").get("online"), 60)
    r.check("the node is back soon after it wakes", time.monotonic() - t0 < 30, time.monotonic() - t0)
    j = r.echo("n1"); r.check("and runs a command", j["status"] == "succeeded", j)
    c = r.procs["ctl"]
    c.send_signal(signal.SIGSTOP); time.sleep(20); r.clock("ctl", 9 * HOUR); r.clock("n1", 9 * HOUR); c.send_signal(signal.SIGCONT)
    until("the node after the controller's sleep", lambda: r.node("n1").get("online"), 60)
    time.sleep(12)
    r.check("still online, still signed in", r.node("n1").get("online"))
    r.check("a machine that slept is not told its clock is wrong", not r.node("n1").get("clock_off"), r.node("n1").get("clock_off"))


def main():
    global BIN
    cases = {f.__name__: f for f in (nodes, boot, jump, sleep)}
    pick = sys.argv[1:] or list(cases)
    if not BIN:
        BIN = tempfile.mkdtemp(prefix="outpost-clock-bin-") + "/outpost"; clock_build.build(BIN)
    rigs = [Rig(n, 18471 + list(cases).index(n)) for n in pick]

    def one(r):
        try:
            cases[r.name](r)
        except Exception as e:
            r.check(f"finished ({type(e).__name__}: {e})", False)
        finally:
            r.end()

    ths = [threading.Thread(target=one, args=(r,)) for r in rigs]
    [t.start() for t in ths]; [t.join() for t in ths]
    bad = sum(len(r.bad) for r in rigs)
    print(f"{bad} check(s) failed" if bad else "all good")
    sys.exit(bool(bad))


if __name__ == "__main__":
    main()
