# What Outpost uses while nobody uses it: processor time, wake-ups, disk writes, memory, and what an open page is sent.
# It starts clusters of its own on 127.0.0.1, all at once, leaves them alone and compares with the limits below, which are
# about three times what was measured when they were set (docs/roadmap/idle-use.md). Exit code 1 when one is passed.
#
#   python3 testing/idle_use.py                     # about a minute and a half; also the last step of "sh testing/run_all.sh perf"
#   SECS=600 SETTLE=330 python3 testing/idle_use.py # long enough to see what happens only every few minutes
#   BIN=/path/outpost python3 testing/idle_use.py   # another build (made with -tags e2e), to compare
#   ONLY=node,page200 python3 testing/idle_use.py   # some of the clusters
#
# A limit counts as passed when two measurements in a row are over it. Then look for what now happens on a timer, or for something in the pushed state that changes by
# itself (every page gets each change). Raise a limit only for something that is worth it on every machine all day.
# Linux only (it reads /proc). It does not see what a graphics driver, a real model server or Windows and macOS add.
import http.cookiejar, json, os, re, shutil, signal, ssl, subprocess, sys, tempfile, tarfile, hashlib, threading, time, urllib.request, zlib

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
SETTLE, SECS, PORT, PW = float(os.environ.get("SETTLE", 30)), float(os.environ.get("SECS", 40)), int(os.environ.get("IDLE_PORT", 18520)), "idle-use-password"
CTX = ssl._create_unverified_context()  # the clusters' own self-signed certificates
WORK = tempfile.mkdtemp(prefix="outpost-idle-", dir="/var/tmp")  # /tmp may be in memory, where writes are not counted
BIN, SIM = os.environ.get("BIN") or WORK + "/outpost", WORK + "/sim"

# cluster: (its make-up, limits of the controller, limits of the node, limits of the page)
# cpu: ms per second; wakes: times per second; disk: bytes written per second; mb: memory; bytes and pushes: to the page, per second
CLUSTERS = {
    "empty": ({}, dict(cpu=0.6, wakes=8, disk=3000, mb=60), None, None),
    "node": (dict(nodes=1), dict(cpu=0.8, wakes=20, disk=3000, mb=60), dict(cpu=1, wakes=28, disk=3000, mb=60), None),
    "model": (dict(nodes=1, model=True), dict(cpu=0.8, wakes=20, disk=3000, mb=60), dict(cpu=1, wakes=28, disk=3000, mb=60), None),
    "page10": (dict(sim=10, page="?patch=1"), dict(cpu=5, wakes=85, disk=3000, mb=75), None, dict(bytes=700, pushes=1.2)),
    "hidden10": (dict(sim=10, page="?patch=1&quiet=1"), dict(cpu=2.5, wakes=55, disk=3000, mb=75), None, dict(bytes=600, pushes=0.25)),
    "page200": (dict(sim=200, page="?patch=1"), dict(cpu=30, wakes=400, disk=8000, mb=180), None, dict(bytes=10000, pushes=1.2)),
}


def quiet_env(**kw):
    """The environment without a proxy, and with addresses that answer at once that there is no internet."""
    env = {k: v for k, v in os.environ.items() if not k.lower().endswith("_proxy")}
    nowhere = "http://127.0.0.1:1"
    env.update(OUTPOST_GITHUB_API=nowhere, OUTPOST_TEST_HF=nowhere, OUTPOST_TEST_DDG=nowhere, OUTPOST_PYPI_URL=nowhere, OUTPOST_NO_PYLIBS="1", **kw)
    return env


class Cluster:
    def __init__(self, name, port, nodes=0, sim=0, model=False, page=""):
        self.name, self.nodes, self.sim, self.model, self.page = name, nodes, sim, model, page
        self.port, self.url, self.dir, self.procs = port, f"https://127.0.0.1:{port}", f"{WORK}/{name}", {}
        self.got, self.error = [0, 0], None
        self.http = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()), urllib.request.HTTPSHandler(context=CTX))

    def start(self, tag, *cmd, **env):
        with open(f"{self.dir}/{tag}.log", "ab") as log:
            self.procs[tag] = subprocess.Popen(cmd, cwd=self.dir, env=quiet_env(HOME=self.dir, **env), stdout=log, stderr=log)

    def log(self, tag):
        with open(f"{self.dir}/{tag}.log", errors="replace") as f:
            return f.read()

    def call(self, method, path, body=None):
        req = urllib.request.Request(self.url + path, None if body is None else json.dumps(body).encode(), {"Content-Type": "application/json"}, method=method)
        with self.http.open(req, timeout=60) as r:
            b = r.read()
        return json.loads(b) if b[:1] in (b"{", b"[") else b

    def until(self, what, fn, secs=90):
        end = time.time() + secs
        while time.time() < end:
            try:
                if v := fn():
                    return v
            except OSError:
                pass
            time.sleep(0.2)
        raise AssertionError(f"timed out: {what}")

    def seed(self):
        """The e2e rig's small model and stand-in llama.cpp, whose program is packed again from its source as run.sh does."""
        shutil.copytree(ROOT + "/testing/e2e/fixtures/ctl-seed", self.dir + "/ctl")
        rt = self.dir + "/ctl/runtime/linux-x64-cpu"
        with open(rt + "/runtime.json") as f:
            rec = json.load(f)
        pack = self.dir + "/pack"; os.mkdir(pack)
        shutil.copy(ROOT + "/testing/e2e/fake_llama_server.py", pack + "/llama-server"); os.chmod(pack + "/llama-server", 0o755)
        arc = rt + "/llama-b99999-bin-ubuntu-x64.tar.gz"
        with tarfile.open(arc, "w:gz") as t:
            t.add(pack, "llama-fake")
        with open(arc, "rb") as f:
            b = f.read()
        rec["sha256"], rec["bytes"] = hashlib.sha256(b).hexdigest(), len(b)
        with open(rt + "/runtime.json", "w") as f:
            json.dump(rec, f)

    def up(self):
        try:
            os.mkdir(self.dir)
            if self.model:
                self.seed()
            self.start("controller", BIN, "controller", "--listen", f"127.0.0.1:{self.port}", "--advertise", self.url, "--data", self.dir + "/ctl")
            self.until("the controller answers", lambda: self.call("GET", "/healthz") or True)
            self.call("POST", "/api/setup", {"password": PW}); self.call("POST", "/api/settings", {"setup_wizard_done": True})
            if self.nodes:
                self.start("node", BIN, "node", "--join", self.call("POST", "/api/tokens", {})["token"], "--data", self.dir + "/node", OUTPOST_PEER_PORT=str(self.port + 100))
                node = self.until("the node is online", lambda: [n["id"] for n in self.call("GET", "/api/state")["nodes"] if n.get("online")])[0]
            if self.model:
                self.call("POST", f"/api/nodes/{node}/load", {"name": "tiny-test", "ctx": 4096})
                self.until("the model is loaded", lambda: "model tiny-test loaded" in self.log("node"))
            if self.sim:
                self.start("sim", SIM, "-test.run", "TestSimulatedCluster", "-test.v", "-test.timeout", "0", OUTPOST_SIM_URL=self.url, OUTPOST_SIM_PW=PW, OUTPOST_SIM_NODES=str(self.sim))
                self.until("the simulated nodes are connected", lambda: "nodes connected in" in self.log("sim"))
            if self.page:
                threading.Thread(target=self.read_page, daemon=True).start()
        except Exception as e:
            self.error = e

    def read_page(self):
        """What a page's stream brings: bytes as sent, and pushes."""
        unzip = zlib.decompressobj(31)
        try:
            r = self.http.open(urllib.request.Request(self.url + "/api/state/events" + self.page, headers={"Accept-Encoding": "gzip"}), timeout=60)
            while d := r.read1(65536):
                self.got[0] += len(d); self.got[1] += unzip.decompress(d).count(b"event: state\n")
            raise OSError("it ended")
        except Exception as e:
            self.error = self.error or AssertionError(f"the page's stream: {e}")


def usage(pid):
    cpu = wakes = 0
    with open(f"/proc/{pid}/schedstat") as f: assert f.read().split()[0] != "0", "this kernel does not count processor time"
    for t in os.listdir(f"/proc/{pid}/task"):
        try:
            with open(f"/proc/{pid}/task/{t}/schedstat") as f: cpu += int(f.read().split()[0]) / 1e6
            with open(f"/proc/{pid}/task/{t}/status") as f: wakes += int(re.search(r"\nvoluntary_ctxt_switches:\s+(\d+)", f.read())[1])
        except OSError:
            pass  # a thread that just ended
    with open(f"/proc/{pid}/io") as f: disk = int(re.search(r"\nwrite_bytes: (\d+)", f.read())[1])
    with open(f"/proc/{pid}/status") as f: mb = int(re.search(r"VmRSS:\s+(\d+)", f.read())[1]) / 1024
    return dict(cpu=cpu, wakes=wakes, disk=disk, mb=mb)


def stop_leftovers():
    """A node that is stopped by hand leaves its model server running (a service's stop ends both): end those of WORK."""
    for pid in filter(str.isdigit, os.listdir("/proc")):
        try:
            with open(f"/proc/{pid}/cmdline", "rb") as f: cmd = f.read()
            if WORK.encode() + b"/" in cmd: os.kill(int(pid), signal.SIGTERM)
        except OSError:
            pass  # it has ended


def measure(clusters):
    """One look at all clusters. Returns what is over its limit."""
    over = {}

    def check(who, values, limits):
        print(f"{who:20}" + "".join(f"{k} {v:.4g} (limit {limits[k]})".ljust(30) for k, v in values.items()))
        over.update({(who, k): f"{who}: {k} is {v:.4g}, limit {limits[k]}" for k, v in values.items() if v > limits[k]})
    watched = [(c, tag) for c in clusters for tag in ("controller", "node") if tag in c.procs]
    before, sent, t0 = [usage(c.procs[tag].pid) for c, tag in watched], [list(c.got) for c in clusters], time.time()
    time.sleep(SECS)
    after, took = [usage(c.procs[tag].pid) for c, tag in watched], time.time() - t0
    print(f"idle for {took:.0f} s; cpu in ms, wakes, disk and bytes per second")
    for (c, tag), a, b in zip(watched, before, after):
        assert b["cpu"] > a["cpu"] and b["wakes"] > a["wakes"] and (tag == "node" or a["disk"]), f"{c.name} {tag}: nothing was counted: {a} {b}"
        check(f"{c.name} {tag}", {k: b[k] if k == "mb" else (b[k] - a[k]) / took for k in b}, CLUSTERS[c.name][1 if tag == "controller" else 2])
    for c, a in zip(clusters, sent):
        assert not c.error, f"{c.name}: {c.error}"
        online = sum(bool(n.get("online")) for n in c.call("GET", "/api/state")["nodes"])
        assert online == c.nodes + c.sim, f"{c.name}: {online} nodes online"
        if c.page:
            assert c.got[1] > a[1], f"{c.name}: the page got nothing"
            check(f"{c.name} page", {"bytes": (c.got[0] - a[0]) / took, "pushes": (c.got[1] - a[1]) / took}, CLUSTERS[c.name][3])
    return over


def main():
    only = os.environ.get("ONLY")
    names = only.split(",") if only else list(CLUSTERS)
    env = {**os.environ, "CGO_ENABLED": "0"}
    builds = [subprocess.Popen(cmd, cwd=ROOT, env=env) for cmd in ([["go", "build", "-tags", "e2e", "-o", BIN, "./cmd/outpost"]] if "BIN" not in os.environ else []) + [["go", "test", "-c", "-tags", "perf", "-o", SIM, "./cmd/outpost"]]]
    assert not [b for b in builds if b.wait()], "the build failed"
    clusters, failed = [Cluster(n, PORT + i, **CLUSTERS[n][0]) for i, n in enumerate(names)], []
    try:
        ups = [threading.Thread(target=c.up) for c in clusters]
        for t in ups: t.start()
        for t in ups: t.join()
        for c in clusters: assert not c.error, f"{c.name}: {c.error}"
        time.sleep(SETTLE)
        if over := measure(clusters):
            print("over a limit: measuring once more, in case the machine was busy")
            again = measure(clusters)
            failed = [again[k] for k in over if k in again]
    finally:
        procs = [p for c in clusters for p in reversed(c.procs.values())]
        for p in procs: p.terminate()
        for p in procs:
            try: p.wait(15)
            except subprocess.TimeoutExpired: p.kill(); p.wait()
        stop_leftovers()
        if os.environ.get("KEEP"): print("kept:", WORK)
        else: shutil.rmtree(WORK, ignore_errors=True)
    if failed:
        sys.exit("idle_use: too much\n  " + "\n  ".join(failed))
    print("idle_use: ok")


if __name__ == "__main__":
    main()
