# Clusters that stay on mixed versions, through the API (no browser): published releases beside a build of this tree.
#
#   1. A new controller with old nodes: each loads a model (with load options it is too old for), answers a chat, runs a
#      command with a big result, copies a model from another node and takes part in a pool, or is refused with the
#      reason; embeddings skip a node that cannot do them; the Nodes page is told what an old node ignores. Then the
#      nodes are updated one at a time while the others go on answering.
#   2. Old controllers with a new node beside an old one: the same normal use.
#
#   python3 testing/e2e/mixed_drill.py                # nodes 0.8.8, 1.0.0, 1.3.18 and the newest; controllers 1.0.0 and the newest
#   python3 testing/e2e/mixed_drill.py 1.2.19 1.5.0   # these as nodes, and as controllers
#   OUTPOST_DRILL_NEW=/path/outpost python3 testing/e2e/mixed_drill.py   # a given build instead of this tree
#
# llama.cpp is the stand-in of the e2e rig, so a pool here shows that the nodes agree on lending, not that a model runs on
# it. OUTPOST_E2E_LLAMA=<folder with llama-server and ggml-rpc-server> and OUTPOST_E2E_MODEL=<small.gguf> put the real ones in.
# Needs Linux amd64, Go and Python 3; about 2 minutes. Ports 18480 to 18519. Releases are fetched and cached by
# upgrade_drill.py, which also runs this at its end, so it runs every night. State: testing/e2e/run-drill/mixed-*/.
import hashlib, json, os, shutil, signal, subprocess, sys, tarfile, threading, time
import upgrade_drill as drill
from upgrade_drill import Fail, HERE, RUN, check

LLAMA, MODEL = os.environ.get("OUTPOST_E2E_LLAMA"), os.environ.get("OUTPOST_E2E_MODEL")
CLAUDE = "http://127.0.0.1:1"  # nothing here asks Claude
CACHE_TYPE = (0, 11, 2)  # the first release with a choice of cache type; an older node keeps the 16-bit cache
EMBED = "nomic-embed-text-v1.5"
RPC_STUB = """#!/usr/bin/env python3
import socket, sys
s = socket.create_server(("127.0.0.1", int(sys.argv[sys.argv.index("-p") + 1])))
while True:
    c = s.accept()[0]
    c.settimeout(5)
    try: c.sendall(c.recv(256, socket.MSG_WAITALL))
    except OSError: pass
    c.close()
"""

def num(v):
    return tuple(int(x) for x in v.split("-")[0].split("."))

def num_or_new(v): return (999,) if v == "new" else num(v)

def until(what, fn, secs=60):
    end, last = time.time() + secs, None
    while time.time() < end:
        try:
            if got := fn(): return got
        except Exception as e:
            last = e
        time.sleep(0.3)
    raise Fail(f"timed out waiting for {what}" + (f" (last error: {last})" if last else ""))

def side_by_side(fns):
    errs = []
    def run(f):
        try: f()
        except Exception as e: errs.append(e)
    ts = [threading.Thread(target=run, args=(f,)) for f in fns]
    for t in ts: t.start()
    for t in ts: t.join()
    if errs: raise Fail("; ".join(str(e) for e in errs))

class Cluster:
    """A controller of one version and nodes of others, each with a model of its own (m-<version>)."""
    def __init__(self, name, controller, nodes, port, new):
        self.dir, self.port, self.new, self.procs = f"{RUN}/mixed-{name}", port, new, []
        self.url = f"https://127.0.0.1:{port}"
        self.web = drill.Api()
        self.sweep()
        shutil.rmtree(self.dir, ignore_errors=True)
        os.makedirs(self.dir + "/ctl/models")
        self.runtime()
        for v in nodes: self.model("m-" + v)
        self.model(EMBED)
        self.start("ctl", controller, ["controller", "--listen", f"127.0.0.1:{port}", "--advertise", self.url, "--data", self.dir + "/ctl"])
        until("the controller", lambda: self.call("GET", "/api/setup"))
        self.call("POST", "/api/setup", {"password": drill.PW})
        self.call("POST", "/api/login", {"password": drill.PW})
        self.call("POST", "/api/settings", {"github_updates": False, "setup_wizard_done": True, "pooling_enabled": True, "keep_model_copies": True})
        self.ids = {}
        for i, v in enumerate(nodes):
            tok = self.call("POST", "/api/tokens", {})["token"]
            self.start("node-" + v, v, ["node", "--join", tok, "--data", f"{self.dir}/node-{v}"], str(port + 1 + i))
            self.ids[v] = until(f"the {v} node", lambda: [n["id"] for n in self.nodes().values() if n["online"] and n["id"] not in self.ids.values()])[0]
            self.call("POST", f"/api/nodes/{self.ids[v]}/settings", {"name": "n" + v, "exec_enabled": True})
        r = self.call("POST", "/api/apitokens", {"name": "drill"})
        self.api = drill.Api(r.get("token") or r.get("secret"))

    def runtime(self):
        drill.stub_runtime(self.dir)
        rt = self.dir + "/ctl/runtime/linux-x64-cpu"
        rec = json.load(open(rt + "/runtime.json"))
        pack = self.dir + "/ctl/pack/llama-fake"
        with open(pack + "/ggml-rpc-server", "w") as f: f.write(RPC_STUB)
        os.chmod(pack + "/ggml-rpc-server", 0o755)
        if LLAMA:
            for f in os.listdir(LLAMA): shutil.copy(f"{LLAMA}/{f}", pack)
        with tarfile.open(f"{rt}/{rec['archive']}", "w:gz", compresslevel=1) as t: t.add(pack, "llama-fake")
        b = open(f"{rt}/{rec['archive']}", "rb").read()
        rec["sha256"], rec["bytes"] = hashlib.sha256(b).hexdigest(), len(b)
        with open(rt + "/runtime.json", "w") as f: json.dump(rec, f)

    def model(self, name):
        b = open(MODEL or HERE + "/fixtures/ctl-seed/models/tiny-test/tiny.gguf", "rb").read()
        d = f"{self.dir}/ctl/models/{name}"
        os.makedirs(d)
        with open(d + "/m.gguf", "wb") as f: f.write(b)
        with open(d + "/model.json", "w") as f:
            json.dump({"name": name, "label": name, "repo": "local", "hf_files": ["m.gguf"], "ctx": 2048, "status": "ready", "bytes_done": len(b), "bytes_total": len(b),
                       "files": [{"path": "m.gguf", "sha256": hashlib.sha256(b).hexdigest(), "bytes": len(b)}], "added": "2026-10-24T00:00:00Z"}, f)

    def start(self, name, version, args, peer_port=""):
        exe = f"{self.dir}/{name}-outpost"
        shutil.copy(self.new if version == "new" else drill.release_binary(version), exe)
        env = dict(os.environ, OUTPOST_ANTHROPIC_URL=CLAUDE, OUTPOST_GITHUB_API="http://127.0.0.1:1", OUTPOST_NO_PYLIBS="1", OUTPOST_PEER_PORT=peer_port, OUTPOST_E2E_DIR=self.dir)
        with open(f"{self.dir}/{name}.log", "a") as log:
            self.procs.append(subprocess.Popen([exe, *args], stdout=log, stderr=log, cwd=self.dir, env=env, start_new_session=True))

    def call(self, method, path, body=None, api=None, **kw):
        drill.U = self.url  # one cluster at a time
        return (api or self.web).call(method, path, body, **kw)

    def refused(self, method, path, body, words):
        drill.U = self.url
        for _ in range(60):
            st, b = self.web.raw(method, path, body)
            if b"is setting up or measuring" not in b: break  # a load just before is only just over
            time.sleep(0.3)
        check(st >= 400 and words in b.decode(), f"{method} {path}: wanted a refusal with {words!r}, got {st} {b.decode()[:200]}")

    def nodes(self): return {n["id"]: n for n in self.call("GET", "/api/state")["nodes"]}
    def node(self, v): return self.nodes()[self.ids[v]]
    def beat(self, v): return self.node(v).get("heartbeat") or {}

    def load(self, v, model, **opts):
        body = {"name": model, "ctx": 2048, **opts}
        until(f"node {v} to take a load", lambda: self.call("POST", f"/api/nodes/{self.ids[v]}/load", body) or True)
        def done():
            op = (self.call("GET", "/api/state").get("ops") or {}).get(self.ids[v]) or {}
            if op.get("state") == "failed":
                why = op.get("error") or "failed"
                if "try again when the node is idle" not in why: return why
                # Outpost measured the speed of the model that runs there: ask again, as the message says
                self.call("POST", f"/api/nodes/{self.ids[v]}/load", body); time.sleep(1); return
            hb = self.beat(v)
            return hb.get("loaded_model") == model and hb.get("inference_ready") and "ready"
        got = until(f"{model} on node {v}", done)
        check(got == "ready", f"node {v} did not load {model} {opts}: {got}")

    def chat(self, model):
        r = self.call("POST", "/v1/chat/completions", {"model": model, "max_tokens": 16, "messages": [{"role": "user", "content": "hello"}]}, api=self.api)
        check(r["choices"][0]["message"]["content"], f"empty answer from {model}")

    def command(self, v):
        """A command with an input, output, a file sent inline and one fetched afterwards."""
        body = {"command": "cat in.txt; head -c 3000000 /dev/zero > big.bin; echo small > small.txt", "input_name": "in.txt", "input_text": "input", "collect": "big.bin,small.txt"}
        job = until(f"node {v} to take a command", lambda: self.call("POST", f"/api/nodes/{self.ids[v]}/jobs", body))["job_id"]
        def ended():
            j = self.call("GET", "/api/jobs/" + job)
            return j["status"] not in ("dispatched", "running") and j
        r = until(f"the command on node {v}", ended)["result"]
        check(r["status"] == "succeeded" and r["output"]["stdout_tail"] == "input" and [f["bytes"] for f in r["files"]] == [3000000, 6], f"command on node {v}: {json.dumps(r)[:400]}")

    def pool(self, main, helper):
        """main uses helper's memory; then both are free again."""
        self.load(main, "m-" + main, pool=[self.ids[helper]], gpu_layers="all")
        until(f"node {helper} to lend", lambda: self.beat(helper).get("rpc_endpoint"), 15)
        self.chat("m-" + main)
        self.call("POST", f"/api/nodes/{self.ids[main]}/unload")
        until(f"node {helper} to stop lending", lambda: not self.beat(helper).get("rpc_endpoint"), 20)

    def server_args(self, v):
        for pid in filter(str.isdigit, os.listdir("/proc")):
            try: a = open(f"/proc/{pid}/cmdline").read().split("\0")
            except OSError: continue
            if "--port" in a and any(f"{self.dir}/node-{v}/" in x for x in a): return a
        raise Fail(f"node {v} runs no llama-server")

    def sweep(self):
        for pid in filter(str.isdigit, os.listdir("/proc")):
            try: cmd = open(f"/proc/{pid}/cmdline", "rb").read()
            except OSError: continue
            if (self.dir + "/").encode() in cmd and int(pid) != os.getpid():
                try: os.kill(int(pid), signal.SIGKILL)
                except OSError: pass

    def close(self, failed):
        for p in self.procs:
            try: os.killpg(p.pid, signal.SIGTERM)
            except OSError: pass
        time.sleep(1)
        self.sweep()
        if failed:
            for f in sorted(os.listdir(self.dir)):
                if f.endswith(".log") and f != "prompts.log": print(f"  --- last lines of {f}\n" + "".join(open(f"{self.dir}/{f}", errors="replace").readlines()[-8:]))

def normal_use(c, vs):
    side_by_side([lambda v=v: (c.load(v, "m-" + v), c.chat("m-" + v), c.command(v)) for v in vs])
    # every node takes the model of the next one: from that node, or from the controller
    side_by_side([lambda v=v, w=w: (c.load(v, "m-" + w), c.load(v, "m-" + v)) for v, w in zip(vs, vs[1:] + vs[:1])])

def new_controller(c, olds, new_ver):
    vs = olds + ["new"]
    def step(s): print(f"  [new controller] {s}", flush=True)
    step("normal use of nodes " + ", ".join(vs)); normal_use(c, vs)

    step("load options that old nodes do not know")
    if not MODEL:  # the real llama-server of a new node may have the f8 cache
        for v in vs:
            c.call("POST", f"/api/nodes/{c.ids[v]}/unload")  # or the server that already runs would pass for the new one
            until(f"node {v} to unload", lambda: not c.beat(v).get("loaded_model"))
            c.load(v, "m-" + v, cpu_moe="off", cache_type="f8_e4m3")
            a = c.server_args(v)
            check("--n-cpu-moe" not in a and "f8_e4m3" not in a and ("q8_0" in a or num_or_new(v) < CACHE_TYPE), f"node {v}: llama-server was started with {a}")

    step("embeddings")
    if not MODEL:
        r = c.call("POST", "/v1/embeddings", {"model": EMBED, "input": ["hello"]}, api=c.api)
        check(len(r["data"][0]["embedding"]) > 0, "no embedding")

    step("what an old node ignores is said")
    c.call("POST", "/api/settings", {"local_only": True})
    for v in vs: c.call("POST", f"/api/nodes/{c.ids[v]}/settings", {"keep_free_ram_gb": 1})
    for v in vs:
        gap = c.node(v).get("version_gap")
        if v == "new":
            check(gap is None, f"the new node has a version gap: {gap}")
            continue
        said = " ".join((gap or {}).get("ignored") or [])
        for words, since in (("sandbox", (0, 9, 12)), ("Local-only", (1, 5, 0)), ("memory to keep free", (1, 5, 2))):
            check(gap is not None and (words in said) == (num(v) < since), f"node {v}: {words!r} is{'' if words in said else ' not'} in what it ignores: {gap}")
        if num(v) < (0, 19, 1): c.refused("POST", f"/api/nodes/{c.ids[v]}/gpu-recheck", {}, "older Outpost")
        if num(v) < (1, 5, 2): c.refused("POST", f"/api/nodes/{c.ids[v]}/pause-download", {}, "older Outpost")
    c.call("POST", "/api/settings", {"local_only": False})

    for v in olds:
        for main, helper in ((v, "new"), ("new", v)):
            if num(v) < (1, 3, 0):
                c.refused("POST", f"/api/nodes/{c.ids[main]}/load", {"name": "m-" + main, "pool": [c.ids[helper]]}, "cannot pool memory")
            else:
                step(f"a pool of {main} with helper {helper}"); c.pool(main, helper)

    c.call("POST", "/api/releases", data=open(c.new, "rb").read(), headers={"X-Filename": "outpost-linux-amd64", "Content-Type": "application/octet-stream"}, timeout=300)
    for v in olds:
        step(f"update node {v}, the others stay")
        others = [w for w in vs if w != v]
        side_by_side([lambda w=w: c.load(w, "m-" + w) for w in vs])
        until(f"node {v} to take the update", lambda: c.call("POST", f"/api/nodes/{c.ids[v]}/update") is not None)
        side_by_side([lambda w=w: c.chat("m-" + w) for w in others])
        until(f"node {v} on {new_ver} with its model", lambda: (n := c.node(v))["online"] and n["hello"]["agent_version"] == new_ver and (n.get("heartbeat") or {}).get("inference_ready"))
        check(c.node(v).get("version_gap") is None, f"node {v} still has a version gap after its update")
        c.chat("m-" + v); c.command(v)

def old_controller(c, ver, vs):
    print(f"  [controller {ver}] normal use of nodes {', '.join(vs)}", flush=True)
    normal_use(c, vs)
    if num(ver) >= (1, 3, 0) and num(vs[0]) >= (1, 3, 0):
        print(f"  [controller {ver}] pools", flush=True)
        c.pool("new", vs[0]); c.pool(vs[0], "new")

def main():
    if sys.platform != "linux" or os.uname().machine not in ("x86_64", "amd64"):
        print("skip: the drill runs the published linux-amd64 binaries"); return 0
    pick = lambda d: list(dict.fromkeys(drill.resolve(v) for v in (sys.argv[1:] or d)))
    olds, ctls = pick(["0.8.8", "1.0.0", "1.3.18", "latest"]), pick(["1.0.0", "latest"])
    if new := os.environ.get("OUTPOST_DRILL_NEW"):
        new_ver = subprocess.run([new, "version"], capture_output=True, text=True).stdout.split()[1]
    else:
        new_ver = drill.next_minor(olds + [drill.resolve("latest")])
        new = drill.build_new(new_ver)
    runs = [("new controller", lambda: Cluster("new", "new", olds + ["new"], 18480, new), lambda c: new_controller(c, olds, new_ver))]
    for i, v in enumerate(ctls):
        runs.append((f"controller {v}", lambda v=v, i=i: Cluster(v, v, [v, "new"], 18490 + 4 * i, new), lambda c, v=v: old_controller(c, v, [v, "new"])))
    bad = 0
    for name, make, run in runs:
        t, c, err = time.time(), None, None
        try:
            c = make(); run(c)
        except Exception as e:
            err = e; bad += 1
        finally:
            if c: c.close(err is not None)
        print(f"  {name}: " + (f"FAIL: {err}" if err else f"ok ({time.time() - t:.0f} s)"), flush=True)
    print("mixed drill: " + ("ok" if not bad else f"{bad} failed"))
    return 1 if bad else 0

if __name__ == "__main__":
    sys.exit(main())
