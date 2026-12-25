# Releases that crash, with automatic install on, by hand and at the end of testing/e2e/upgrade_drill.py (linux/amd64).
#
# A controller and a node of version 9.1.0 (this tree) take their updates from a stand-in GitHub on this machine, and
# something that behaves like systemd starts them again 3 seconds after they end. The newest release is then 9.1.1,
# which crashes in one of three ways:
#   start   the controller ends at once on every start
#   late    the controller works for 30 seconds, then ends (less than the 90 seconds an update has to stay up)
#   node    the node ends at once on every start
# The machine that got it must go back to 9.1.0 by itself, automatic install must leave 9.1.1 alone from then on, also
# after a restart of the controller, scheduled tasks must stay on, and nothing saved may be lost. Then 9.1.2, which
# works, comes out and must install by itself on both.
#
#   python3 testing/bad_release.py              # all three side by side, about 4 minutes
#   python3 testing/bad_release.py late         # one
#
# The only change to the program besides the crash: the first look for updates comes after 15 seconds, not 2 minutes.
# State and logs are in testing/e2e/run-badrelease/<kind>/. Untested here: Windows, where a launcher does the restarts.
import hashlib, http.server, json, os, shutil, signal, subprocess, sys, tempfile, threading, time

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(HERE)
sys.path.insert(0, HERE + "/e2e")
os.environ.setdefault("OUTPOST_DRILL_DIR", HERE + "/e2e/run-badrelease")  # upgrade_drill.py ends everything that runs in its own folder
import upgrade_drill as ud
from upgrade_drill import check, until

KINDS = ["start", "late", "node"]
OLD, BAD, GOOD = "9.1.0", "9.1.1", "9.1.2"
LOOK = "ghFirstCheck    = 2 * time.Minute"
CTL, NODE = "\tc.loadReleases()\n", "\t\tlaunchNewest(n.agentDir(), n.args)"
CRASH = {
    "start": ("controller.go", CTL, '\tpanic("drill: this release crashes")\n' + CTL),
    "late": ("controller.go", CTL, '\ttime.AfterFunc(30*time.Second, func() { panic("drill: this release crashes") })\n' + CTL),
    "node": ("node.go", NODE, '\t\tpanic("drill: this release crashes")\n' + NODE),
}

def build(out, version, crash=None):
    edits = [("proto.go", None, version), ("controller_ghupdate.go", LOOK, LOOK.replace("2 * time.Minute", "15 * time.Second"))]
    if crash:
        edits.append(CRASH[crash])
    with tempfile.TemporaryDirectory() as tmp:
        replace = {}
        for name, find, put in edits:
            path = f"{ROOT}/cmd/outpost/{name}"
            src = open(path).read()
            if find is None:
                find = next(l for l in src.splitlines() if l.startswith("const Version = "))
                put = f'const Version = "{version}"'
            check(src.count(find) == 1, f"{name} no longer has {find.strip()!r} once: change this drill with it")
            open(f"{tmp}/{name}", "w").write(src.replace(find, put))
            replace[path] = f"{tmp}/{name}"
        json.dump({"Replace": replace}, open(tmp + "/overlay.json", "w"))
        # like a release: no e2e tag
        subprocess.run(["go", "build", "-trimpath", "-overlay", tmp + "/overlay.json", "-o", out, "./cmd/outpost"], cwd=ROOT,
                       env=dict(os.environ, CGO_ENABLED="0"), check=True)

class Service(threading.Thread):
    """Restart=always, RestartSec=3, and exit code 75 means stay off, as in the systemd units (install.go)."""
    def __init__(self, args, log, env, cwd):
        super().__init__(daemon=True)
        self.args, self.log, self.env, self.cwd = args, log, env, cwd
        self.stopped, self.ends = False, []
        self.start()
    def run(self):
        while not self.stopped:
            self.p = subprocess.Popen(self.args, stdout=open(self.log, "a"), stderr=subprocess.STDOUT, env=self.env, cwd=self.cwd, start_new_session=True)
            code = self.p.wait()
            self.ends.append(code)
            if code == 75:
                return
            time.sleep(3)
    def restart(self):
        self.p.send_signal(signal.SIGTERM)

def github(port, assets):
    """The stand-in GitHub: assets[version] is a file, assets['latest'] the newest version."""
    class H(http.server.BaseHTTPRequestHandler):
        def log_message(self, *a): pass
        def do_GET(self):
            base, parts = f"http://127.0.0.1:{port}", self.path.strip("/").split("/")
            v = assets["latest"]
            if self.path == "/repos/drill/outpost/releases/latest":
                files = [{"name": n, "url": f"{base}/file/{v}/{n}", "browser_download_url": f"{base}/file/{v}/{n}"} for n in ("outpost-linux-amd64", "SHA256SUMS")]
                body = json.dumps({"tag_name": "v" + v, "assets": files}).encode()
            elif parts[0] == "file" and parts[2] == "SHA256SUMS":
                body = (hashlib.sha256(open(assets[parts[1]], "rb").read()).hexdigest() + "  outpost-linux-amd64\n").encode()
            elif parts[0] == "file":
                body = open(assets[parts[1]], "rb").read()
            else:
                return self.send_error(404)
            self.send_response(200); self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
    s = http.server.ThreadingHTTPServer(("127.0.0.1", port), H)
    threading.Thread(target=s.serve_forever, daemon=True).start()

def drill(kind, bins):
    port = 18620 + 5 * KINDS.index(kind)
    D = f"{ud.RUN}/{kind}"
    shutil.rmtree(D, ignore_errors=True); os.makedirs(D + "/ctl"); os.makedirs(D + "/node")
    shutil.copy(bins[OLD], D + "/outpost")
    shutil.copytree(f"{ud.HERE}/fixtures/ctl-seed/models/tiny-test", f"{D}/ctl/models/tiny-test")
    ud.stub_runtime(D)
    ud.U = f"https://127.0.0.1:{port}"
    assets = {OLD: bins[OLD], BAD: bins[kind], GOOD: bins[GOOD], "latest": OLD}
    github(port + 1, assets)
    env = dict(os.environ, OUTPOST_GITHUB_API=f"http://127.0.0.1:{port + 1}", OUTPOST_ANTHROPIC_URL="http://127.0.0.1:1",
               OUTPOST_NO_PYLIBS="1", OUTPOST_PEER_PORT=str(port + 2), NO_PROXY="127.0.0.1", no_proxy="127.0.0.1")
    say = lambda m: print(f"  [{kind}] {m}", flush=True)
    log = lambda who: open(f"{D}/{who}.log").read()
    ctl = node = None
    try:
        ctl = Service([D + "/outpost", "controller", "--listen", f"127.0.0.1:{port}", "--advertise", ud.U, "--data", D + "/ctl"], D + "/ctl.log", env, D)
        a = ud.Api()
        until("the controller", lambda: a.raw("GET", "/api/setup")[0] == 200, 60)
        a.call("POST", "/api/setup", {"password": ud.PW}); ud.login(a)
        a.call("POST", "/api/settings", {"setup_wizard_done": True, "github_repo": "drill/outpost", "github_updates": False})
        code = a.call("POST", "/api/tokens", {})["token"]
        node = Service([D + "/outpost", "node", "--join", code, "--data", D + "/node"], D + "/node.log", env, D)
        nodes = lambda: a.call("GET", "/api/state")["nodes"]
        until("the node", lambda: nodes() and nodes()[0].get("online"), 60)
        nid = nodes()[0]["id"]
        a.call("POST", f"/api/nodes/{nid}/settings", {"exec_enabled": True})
        a.call("POST", f"/api/nodes/{nid}/load", {"name": "tiny-test", "ctx": 4096})
        until("the model", lambda: "model tiny-test loaded" in log("node"), 90)
        cid, answer = ud.chat(a, "drill: before the bad release")
        saved = ud.msgs(a, cid)

        def stands(what, ctl_ver, node_ver, secs):
            def now():
                n = nodes()[0]
                return ud.version_of(a) == ctl_ver and n.get("online") and n["hello"]["agent_version"] == node_ver
            until(f"{what}: controller on {ctl_ver}, node on {node_ver}", now, secs)
        def settled(what):
            check(ud.msgs(a, cid)[:len(saved)] == saved, f"{what}: the chat from before changed")
            # scheduled tasks and automatic resume are off in safe mode; nobody but the bad release did anything here
            check("Safe mode" not in json.dumps(a.call("GET", "/api/state")), f"{what}: the controller is in safe mode")
            ud.idle(a, what)
            check(ud.chat(a, f"drill: {what}")[1], f"{what}: empty answer")

        say(f"{BAD} comes out")
        assets["latest"] = BAD
        a.call("POST", "/api/settings", {"github_updates": True, "github_auto_install": True})
        ctl.restart()
        # the node tries it first; a controller that fails on it leaves the node there, which is fine for the node
        node_after = OLD if kind == "node" else BAD
        crashed = node if kind == "node" else ctl
        until("the crashes", lambda: crashed.ends.count(2) >= 3, 300)
        stands("after the crashes", OLD, node_after, 180)
        hold = lambda: json.load(open(D + "/ctl/settings.json")).get("github_hold_version")
        until(f"{BAD} to be held", lambda: hold() == BAD, 120)
        crashes = crashed.ends.count(2)
        say(f"back on {OLD} after {crashes} crashes, {BAD} is held")
        settled("after going back")

        for again in ("stays up", "is restarted"):
            if again == "is restarted":
                os.path.exists(D + "/ctl/starts.json") and os.remove(D + "/ctl/starts.json")  # this restart is the drill's own
                ctl.restart()
            time.sleep(50)  # past the next look for updates, and long enough for another rollout to begin
            a.call("POST", "/api/github-updates/check", {})
            stands(f"held while it {again}", OLD, node_after, 30)
            check(crashed.ends.count(2) == crashes, f"{BAD} was installed again after it had been held")
        say(f"{BAD} was left alone")

        os.path.exists(D + "/ctl/starts.json") and os.remove(D + "/ctl/starts.json")
        assets["latest"] = GOOD
        ctl.restart()
        stands("the release after it", GOOD, GOOD, 300)
        settled("on the next release")
        time.sleep(95)  # an update has to stay up for 90 seconds
        stands("the release after it stays", GOOD, GOOD, 10)
        check(not os.path.exists(D + "/ctl/agent/trial.json"), f"{GOOD} is still on trial")
        check(crashed.ends.count(2) == crashes, "it crashed again")
        say(f"{GOOD} installed by itself")
    except BaseException:
        for who in ("ctl", "node"):
            if os.path.exists(f"{D}/{who}.log"):
                print(f"  --- [{kind}] last lines of {who}.log\n" + "\n".join(l for l in log(who).splitlines() if "catalog model" not in l)[-3500:], flush=True)
        raise
    finally:
        for s in (ctl, node):
            if s: s.stopped = True
        for pid in [p for folder in ("/ctl", "/node") for p in ud.pids(D + folder)]:
            try: os.kill(pid, signal.SIGKILL)
            except ProcessLookupError: pass
        subprocess.run(["pkill", "-KILL", "-f", D + "/node/"])  # its stand-in model server

def main():
    if sys.platform != "linux" or os.uname().machine not in ("x86_64", "amd64"):
        print("skip: the drill makes linux/amd64 releases"); return 0
    kinds = sys.argv[1:] or KINDS
    cache = ud.RUN + "/cache"
    bins = {OLD: cache + "/bad-old", GOOD: cache + "/bad-good", **{k: f"{cache}/bad-{k}" for k in KINDS}}
    if os.environ.get("OUTPOST_BAD_CHILD"):
        try:
            drill(kinds[0], bins)
        except ud.Fail as e:
            print(f"  [{kinds[0]}] FAIL: {e}", flush=True); return 1
        return 0
    os.makedirs(cache, exist_ok=True)
    print("building the releases", flush=True)
    build(bins[OLD], OLD); build(bins[GOOD], GOOD)
    for k in kinds:
        build(bins[k], BAD, k)
    kids = {k: subprocess.Popen([sys.executable, os.path.abspath(__file__), k], env=dict(os.environ, OUTPOST_BAD_CHILD="1")) for k in kinds}
    codes = {k: p.wait() for k, p in kids.items()}
    for k, rc in codes.items():
        print(f"  a release that crashes ({k}): " + ("ok" if rc == 0 else "FAIL"))
    return max(codes.values())

if __name__ == "__main__":
    sys.exit(main())
