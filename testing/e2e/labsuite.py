# The lab "features" stage (testing/lab_suite.py) against the local rig, all tiers, then checks it left nothing behind.
# Run after `sh testing/e2e/run.sh up`. The one test user "lab-test-user" stays, disabled (users cannot be deleted).
import json, os, ssl, subprocess, sys, urllib.request, http.cookiejar
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
op = urllib.request.build_opener(urllib.request.HTTPSHandler(context=ssl._create_unverified_context()), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
def call(path, body=None):
    r = urllib.request.Request(U + path, json.dumps(body).encode() if body is not None else None, {"Content-Type": "application/json"})
    return json.load(op.open(r))
call("/api/login", {"password": pw})
made = call("/api/apitokens", {"name": "lab suite e2e", "scope": ""}); tok = made["token"]
# the nightly workflow sets GITHUB_EVENT_NAME=schedule, which makes the stage refuse the write and cluster tiers; this
# script runs against the throwaway rig, so it must not inherit that.
env = {k: v for k, v in os.environ.items() if k != "GITHUB_EVENT_NAME"}
env = dict(env, OUTPOST_LAB_URL=U, OUTPOST_LAB_TOKEN=tok, OUTPOST_LAB_PASSWORD=pw, OUTPOST_LAB_STAGES="features", OUTPOST_LAB_INSECURE="1",
           OUTPOST_LAB_FAKE_MODEL="1", OUTPOST_LAB_TIERS="read,account,write,cluster,live,prompts", OUTPOST_LAB_REPORT=E + "lab-report.md",
           OUTPOST_LAB_CLI=E + "outpost", OUTPOST_LAB_RESTORE_FILE=E + "lab-restore.json")  # not the file of this account's real lab runs
here = os.path.dirname(os.path.abspath(__file__))
r = subprocess.run([sys.executable, os.path.join(here, "..", "lab_smoke.py")], env=env)
op.open(urllib.request.Request(U + "/api/apitokens/" + made["id"], method="DELETE"))
assert r.returncode == 0, "the features stage failed on the rig"
left = []
for path, key in (("/api/chats", "title"), ("/api/projects", "name"), ("/api/templates", "name"), ("/api/groups", "name")):
    left += [i[key] for i in call(path) if i.get(key, "").startswith("lab-test-")]
left += [m["text"] for m in call("/api/memory")["memories"] if m["text"].startswith("lab-test-")]
left += [s["name"] for s in call("/api/skills")["skills"] if s["name"].startswith("lab-test-")]
left += [m["title"] for m in call("/api/cad")["models"] if m["title"].startswith("lab-test-")]
left += [s["name"] for s in call("/api/stash")["stashes"] if s["name"].startswith("lab-test-")]
assert not left, f"left behind: {left}"
users = call("/api/users"); users = users.get("users", users) if isinstance(users, dict) else users
t = [u for u in users if u["name"] == "lab-test-user"]
assert t and t[0].get("disabled"), "the test user should be left disabled"
assert "| 26 |" in open(E + "lab-report.md").read()
print("labsuite ok")
