# The controller on a very small machine, through the API (no browser, no node). It starts a controller of its own on
# port 18464 in a control group with little memory (64 MB; the smallest that worked by hand was 32) and does what
# costs memory: setup, a page load, a few chats, five uploads of an Outpost program, a backup. The kernel must not end
# it once, and it must still answer at the end.
#
#   go build -o /tmp/outpost ./cmd/outpost && sudo python3 testing/small_machine.py /tmp/outpost
#
# With a data folder of years of work (OUTPOST_YEARS_DIR, cmd/outpost/perf_years_test.go) and more room:
#   sudo python3 testing/small_machine.py /tmp/outpost 160 /tmp/oneyear        (a copy is used)
#
# Linux only; needs root for the control group. About 5 seconds. Run by hand after changing how files or uploads are read.
# What it cannot show: a real board's processor, SD card and the memory its system takes.
import http.cookiejar, json, os, shutil, ssl, subprocess, sys, tempfile, time, urllib.request

PORT, PW = 18464, "small-machine-password"
U = f"https://127.0.0.1:{PORT}"
ctx = ssl.create_default_context(); ctx.check_hostname = False; ctx.verify_mode = ssl.CERT_NONE
op = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()), urllib.request.HTTPSHandler(context=ctx))


class Group:
    """A control group with a memory limit and no swap, on either cgroup version."""

    def __init__(self, mb):
        self.v2 = os.path.exists("/sys/fs/cgroup/cgroup.controllers")
        self.dir = "/sys/fs/cgroup/" + ("" if self.v2 else "memory/") + f"outpost-small-{os.getpid()}"
        if self.v2:
            self.put("/sys/fs/cgroup/cgroup.subtree_control", "+memory")
        os.mkdir(self.dir)
        for name, v in (("memory.max", mb << 20), ("memory.swap.max", 0)) if self.v2 else (("memory.limit_in_bytes", mb << 20), ("memory.memsw.limit_in_bytes", mb << 20)):
            if os.path.exists(f"{self.dir}/{name}"):  # no swap files in the group when the kernel does not count swap
                self.put(f"{self.dir}/{name}", v)

    @staticmethod
    def put(path, v):
        with open(path, "w") as f:
            f.write(str(v))

    def join(self):
        self.put(self.dir + "/cgroup.procs", os.getpid())

    def kills(self):
        with open(self.dir + ("/memory.events" if self.v2 else "/memory.oom_control")) as f:
            return int(dict(line.split() for line in f)["oom_kill"])


def call(method, path, body=None, headers=None):
    data = body if isinstance(body, (bytes, type(None))) else json.dumps(body).encode()
    with op.open(urllib.request.Request(U + path, data, method=method, headers=headers or {"Content-Type": "application/json"}), timeout=120) as r:
        return r.read()


def main():
    binary, mb = os.path.abspath(sys.argv[1]), int(sys.argv[2]) if len(sys.argv) > 2 else 64
    work = tempfile.mkdtemp(prefix="outpost-small-")
    data = work + "/data"
    shutil.copytree(sys.argv[3], data) if len(sys.argv) > 3 else os.mkdir(data)
    group, proc = Group(mb), None
    try:
        with open(work + "/log", "ab") as log:
            t0 = time.time()
            env = {**os.environ, "OUTPOST_GITHUB_API": "http://127.0.0.1:1"}
            if len(sys.argv) > 3:  # the limit it sets itself goes by this machine's RAM, not by the group's
                env["GOMEMLIMIT"] = f"{mb * 6 // 10}MiB"
            proc = subprocess.Popen([binary, "controller", "--listen", f"127.0.0.1:{PORT}", "--advertise", U, "--data", data], stdout=log, stderr=log, env=env, preexec_fn=group.join)
        while True:
            try:
                call("GET", "/healthz"); break
            except OSError:
                assert proc.poll() is None and time.time() < t0 + 60, "the controller did not start"
                time.sleep(0.1)
        print(f"{mb} MB: started in {time.time() - t0:.1f} s")
        call("POST", "/api/setup", {"password": PW})
        for path in ("/", "/style.css", "/app.js", "/chat.js", "/models.js", "/api/state", "/api/chats", "/api/tasks", "/api/models"):
            call("GET", path)
        for i in range(5):
            call("POST", "/api/chats", {"text": f"question {i}"})
        with open(binary, "rb") as f:
            program = f.read()
        for _ in range(5):
            call("POST", "/api/releases", program, {"X-Filename": "outpost-linux-amd64", "Content-Type": "application/octet-stream"})
        assert len(call("POST", "/api/backup", {"passphrase": "long enough"})) > 1000
        call("GET", "/api/state")
        assert proc.poll() is None and group.kills() == 0, f"ended by the kernel {group.kills()} times"
        print("small_machine: ok")
    except BaseException:
        print(f"kernel kills: {group.kills()}; log: {work}/log", file=sys.stderr)
        raise
    finally:
        if proc and proc.poll() is None:
            proc.kill()
        if proc:
            proc.wait()
        os.rmdir(group.dir)
    shutil.rmtree(work)


if __name__ == "__main__":
    main()
