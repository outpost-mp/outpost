# The lab "benchmark" stage (testing/lab_bench.py) against the local rig: the figures are of the fake llama-server, so
# only the machinery is tested. Run after `sh testing/e2e/run.sh up`; about 2 minutes.
#   1. a first run measures the node, writes one valid result with no node name in it, and puts the model back
#   2. against a history that was much faster, the run measures twice, names what is slower and fails
#   3. a node that does not exist fails the run and changes nothing
import json, os, ssl, subprocess, sys, tempfile, urllib.request, http.cookiejar
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
here = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(here, ".."))
import bench_history
pw = open(E + "pw.txt").read().strip()
op = urllib.request.build_opener(urllib.request.HTTPSHandler(context=ssl._create_unverified_context()), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
def call(path, body=None):
    r = urllib.request.Request(U + path, json.dumps(body).encode() if body is not None else None, {"Content-Type": "application/json"})
    return json.load(op.open(r))
call("/api/login", {"password": pw})
made = call("/api/apitokens", {"name": "lab bench e2e", "scope": ""})
tmp = tempfile.mkdtemp()
hist, out = tmp + "/history.jsonl", tmp + "/out.jsonl"
open(hist, "w").close()
base = {k: v for k, v in os.environ.items() if k != "GITHUB_EVENT_NAME"}  # the nightly sets it to schedule, which the stage refuses
def bench(**env):
    r = subprocess.run([sys.executable, os.path.join(here, "..", "lab_smoke.py")], capture_output=True, text=True, timeout=600,
                       env=dict(base, OUTPOST_LAB_URL=U, OUTPOST_LAB_TOKEN=made["token"], OUTPOST_LAB_STAGES="benchmark", OUTPOST_LAB_INSECURE="1", OUTPOST_LAB_POLL="1",
                                OUTPOST_LAB_BENCH_RUNS="1", OUTPOST_LAB_BENCH_HISTORY=hist, OUTPOST_LAB_BENCH_OUT=out, OUTPOST_LAB_CLUSTER="rig", **env))
    print(r.stdout, r.stderr, flush=True)
    return r
try:
    node = call("/api/state")["nodes"][0]
    had = node["load_prefs"]
    r = bench()
    assert r.returncode == 0 and "first result" in r.stdout, "the first run should pass"
    recs = bench_history.parse(open(out).read())
    assert len(recs) == 1 and recs[0]["model"] == "tiny-test" and recs[0]["prompt_tokens"] == 500, recs
    assert node["name"] not in open(out).read(), "a node name in the public results"
    assert bench_history.parse(r.stdout) == recs, "the log gives the same results as the file"
    after = call("/api/state")["nodes"][0]
    assert after["heartbeat"]["loaded_model"] == "tiny-test" and after["load_prefs"] == had, (had, after["load_prefs"])

    fast = dict(recs[0], outpost="0.0.1", gen_tps=recs[0]["gen_tps"] * 3, ttft_s=recs[0]["ttft_s"] / 3)
    bench_history.add([fast], hist)
    r = bench()
    assert r.returncode == 1 and "measuring again" in r.stdout, "a slower node should be measured twice and fail"
    assert "is slower: first word" in r.stdout and "is slower: writes" in r.stdout and "is slower: load" not in r.stdout
    assert call("/api/state")["nodes"][0]["load_prefs"] == had

    r = bench(OUTPOST_LAB_BENCH_NODES="no-such-node")
    assert r.returncode == 1 and "no node called no-such-node" in r.stdout
finally:
    op.open(urllib.request.Request(U + "/api/apitokens/" + made["id"], method="DELETE"))
print("labbench ok")
