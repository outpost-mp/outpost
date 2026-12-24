#!/usr/bin/env python3
"""A controller and nodes on a bad network, by hand (Linux, as root, about two minutes).

    go build -tags e2e -o /tmp/outpost ./cmd/outpost && go build -o /tmp/badnet ./testing/badnet
    sudo python3 testing/badnet_drill.py /tmp/outpost /tmp/badnet

Every machine is a network namespace; testing/badnet carries the packets between them and makes the links slow,
far away, lossy or cut. llama.cpp is the fake one of the e2e rig, and nothing outside this machine is asked. Each
check has a node of its own, all run side by side, and the numbers in docs/roadmap/bad-networks.md come from
longer runs of the same setup.
"""
import http.cookiejar, hashlib, json, os, shutil, signal, ssl, subprocess, sys, tempfile, threading, time, urllib.error, urllib.request

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
SEED = os.path.join(ROOT, "testing/e2e/fixtures/ctl-seed")
OUTPOST, BADNET = os.path.abspath(sys.argv[1]), os.path.abspath(sys.argv[2])
PRE = "bn"  # of the namespaces this script makes and removes


class Network:
    def __init__(self, names):
        self.ip = {n: f"10.77.0.{i + 1}" for i, n in enumerate(names)}
        for n in names:
            subprocess.run(["ip", "netns", "del", PRE + n], stderr=subprocess.DEVNULL)  # left by a run that was killed
            subprocess.run(["ip", "netns", "add", PRE + n], check=True)
        self.switch = subprocess.Popen([BADNET] + [f"{PRE}{n}={a}" for n, a in self.ip.items()], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
        assert self.switch.stdout.readline() == "ready\n"
        self.lock = threading.Lock()

    def link(self, node, **quality):
        """The node's link to everybody; without a quality it is perfect again."""
        with self.lock:
            self.switch.stdin.write(json.dumps({"a": "*", "b": PRE + node, **quality}) + "\n")
            self.switch.stdin.flush()
            assert self.switch.stdout.readline() == "ok\n"

    def reset(self, node, port):
        """Ends the node's open connections to a port, as a restarted router does."""
        subprocess.run(["ip", "netns", "exec", PRE + node, "ss", "-K", "dport", "=", f":{port}"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)

    def close(self):
        self.switch.kill()
        self.switch.wait()
        for n in self.ip:
            subprocess.run(["ip", "netns", "del", PRE + n], stderr=subprocess.DEVNULL)


def until(what, ok, seconds=60):
    end = time.monotonic() + seconds
    while time.monotonic() < end:
        try:
            if got := ok():
                return got
        except OSError:
            pass
        time.sleep(0.3)
    raise AssertionError(f"not within {seconds} s: {what}")


class Cluster:
    def __init__(self, nodes):
        self.dir = tempfile.mkdtemp(prefix="outpost-badnet-")
        self.net = Network(["ctl", "me", *nodes])
        self.url = f"https://{self.net.ip['ctl']}:8443"
        self.procs = []
        fd = os.open(f"/run/netns/{PRE}me", os.O_RDONLY)
        os.setns(fd, os.CLONE_NEWNET)  # this script is a machine of its own too; before any thread starts
        os.close(fd)
        tls = ssl.create_default_context()
        tls.check_hostname, tls.verify_mode = False, ssl.CERT_NONE
        self.web = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPSHandler(context=tls),
                                               urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
        self.seed()
        self.run("ctl", "controller", "--listen", "0.0.0.0:8443", "--advertise", self.url, "--data", self.dir + "/ctl")
        until("the controller answers", lambda: self.call("GET", "/healthz")[0] == 200)
        self.ok("POST", "/api/setup", {"password": "bad-network-drill"})
        for n in nodes:
            self.run(n, "node", "--join", self.ok("POST", "/api/tokens", {})["token"], "--name", n, "--data", f"{self.dir}/{n}")
        until("every node is online", lambda: sum(x["online"] for x in self.state()["nodes"]) == len(nodes))
        self.ids = {x["name"]: x["id"] for x in self.state()["nodes"]}
        for i in self.ids.values():
            self.ok("POST", f"/api/nodes/{i}/settings", {"exec_enabled": True})

    def seed(self):
        shutil.copytree(SEED, self.dir + "/ctl")
        runtime = self.dir + "/ctl/runtime/linux-x64-cpu"
        with open(runtime + "/runtime.json") as f:
            rec = json.load(f)
        os.makedirs(self.dir + "/pack/llama-fake")
        shutil.copy(ROOT + "/testing/e2e/fake_llama_server.py", self.dir + "/pack/llama-fake/llama-server")
        os.chmod(self.dir + "/pack/llama-fake/llama-server", 0o755)
        subprocess.run(["tar", "czf", f"{runtime}/{rec['archive']}", "-C", self.dir + "/pack", "llama-fake"], check=True)
        with open(f"{runtime}/{rec['archive']}", "rb") as f:
            b = f.read()
        rec["sha256"], rec["bytes"] = hashlib.sha256(b).hexdigest(), len(b)
        with open(runtime + "/runtime.json", "w") as f:
            json.dump(rec, f)
        with open(SEED + "/models/tiny-test/tiny.gguf", "rb") as f:
            b = f.read()
        b += os.urandom(20_000_000 - len(b))
        os.makedirs(self.dir + "/ctl/models/big")
        with open(self.dir + "/ctl/models/big/m.gguf", "wb") as f:
            f.write(b)
        with open(self.dir + "/ctl/models/big/model.json", "w") as f:
            json.dump({"name": "big", "label": "big", "repo": "local", "hf_files": ["m.gguf"], "ctx": 2048, "status": "ready",
                       "files": [{"path": "m.gguf", "sha256": hashlib.sha256(b).hexdigest(), "bytes": len(b)}],
                       "bytes_done": len(b), "bytes_total": len(b), "added": "2026-10-24T00:00:00Z"}, f)

    def run(self, name, *args):
        env = {k: v for k, v in os.environ.items() if not k.lower().endswith("_proxy")}
        env.update(HOME=self.dir, OUTPOST_GITHUB_API="http://127.0.0.1:1", OUTPOST_NO_PYLIBS="1")
        with open(f"{self.dir}/{name}.log", "ab") as log:
            self.procs.append(subprocess.Popen(["ip", "netns", "exec", PRE + name, OUTPOST, *args], stdout=log, stderr=log, env=env))

    def call(self, method, path, body=None):
        req = urllib.request.Request(self.url + path, None if body is None else json.dumps(body).encode(), {"Content-Type": "application/json"}, method=method)
        try:
            with self.web.open(req, timeout=100) as r:
                return r.status, json.loads(r.read() or b"{}")
        except urllib.error.HTTPError as e:
            return e.code, e.read().decode(errors="replace")

    def ok(self, *a):
        code, answer = self.call(*a)
        assert code == 200, (a[:2], code, answer)
        return answer

    def state(self):
        return self.ok("GET", "/api/state")

    def node(self, name):
        return next(x for x in self.state()["nodes"] if x["name"] == name)

    def start(self, name, command, **more):
        job = self.ok("POST", f"/api/nodes/{self.ids[name]}/jobs", {"command": command, "timeout_s": 300, **more})
        return job.get("id") or job["job_id"]

    def outcome(self, job, seconds):
        j = until("the command ends", lambda: (lambda j: j.get("ended") and j)(self.ok("GET", "/api/jobs/" + job)), seconds)
        result = j.get("result") or {}
        assert j["status"] == "succeeded", (j["status"], result.get("error"))
        return j, result

    def dropped(self, name):
        return [e["text"] for e in self.ok("GET", f"/api/nodes/{self.ids[name]}/events")["events"] if e["kind"] == "disconnected"]

    def close(self):
        for p in self.procs:
            p.send_signal(signal.SIGTERM)
        for p in self.procs:
            try:
                p.wait(15)
            except subprocess.TimeoutExpired:
                p.kill()
        for n in self.net.ip:
            for pid in subprocess.run(["ip", "netns", "pids", PRE + n], capture_output=True, text=True).stdout.split():
                if int(pid) != os.getpid():
                    subprocess.run(["kill", "-9", pid], stderr=subprocess.DEVNULL)  # it may have ended by itself
        self.net.close()


def steady(quality, seconds):
    """A link that is bad all the time: a command works, and the node is never taken for gone."""
    def check(c, name):
        c.net.link(name, **quality)
        time.sleep(45)
        c.outcome(c.start(name, "echo hello"), seconds)
        assert not c.dropped(name), c.dropped(name)
    return check


def result_after_cut(c, name):
    """A command ends while the link is cut for longer than it takes to show the node offline."""
    job = c.start(name, "sleep 10; echo finished")
    time.sleep(2)
    c.net.link(name, cut=True)
    time.sleep(42)
    assert not c.node(name)["online"], "still shown online after 42 s without a link"
    c.net.link(name)
    j, _ = c.outcome(job, 40)
    assert "finished" in "".join(x["data"] for x in j["chunks"]), j


def copy(cut):
    """A model copy goes on after its link broke."""
    def check(c, name):
        c.net.link(name, kbit=8000)
        c.ok("POST", f"/api/nodes/{c.ids[name]}/load", {"name": "big", "ctx": 2048})
        time.sleep(6)
        if cut:
            c.net.link(name, cut=True)
            time.sleep(cut)
            c.net.link(name, kbit=8000)
        else:
            for _ in range(3):
                c.net.reset(name, 8443)
                time.sleep(3)
        until("the model answers", lambda: (c.node(name).get("heartbeat") or {}).get("inference_ready"), 90)
    return check


def big_result(c, name):
    """A file that takes longer than 30 s to send does not make the node look dead."""
    c.net.link(name, kbit=256, delay_ms=20)
    _, result = c.outcome(c.start(name, "head -c 900000 /dev/urandom > o.bin; echo made", collect="o.bin"), 100)
    assert sum(f["bytes"] for f in result["files"]) == 900000, result
    assert not c.dropped(name), c.dropped(name)


CHECKS = {
    "lossy": steady({"loss": 15, "delay_ms": 10}, 30),
    "far": steady({"delay_ms": 500}, 30),
    "narrow": steady({"kbit": 32}, 60),
    "cut": result_after_cut,
    "copycut": copy(40),
    "copyreset": copy(0),
    "bigresult": big_result,
}


def main():
    c = Cluster(list(CHECKS))
    failed = {}

    def one(name):
        start = time.monotonic()
        try:
            CHECKS[name](c, name)
        except Exception as e:  # one line for each check, whatever went wrong
            failed[name] = e
        print(f"{'FAIL' if name in failed else 'ok  '} {name} ({time.monotonic() - start:.0f} s) {failed.get(name, '')}", flush=True)

    try:
        threads = [threading.Thread(target=one, args=(n,)) for n in CHECKS]
        for t in threads:
            t.start()
        for t in threads:
            t.join()
    finally:
        c.close()
        if failed:
            print("logs are in", c.dir)
        else:
            shutil.rmtree(c.dir)
    sys.exit(bool(failed))


main()
